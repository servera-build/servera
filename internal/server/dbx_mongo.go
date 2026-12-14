package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// MongoDB for the database browser (ADR 0026): every request is a mongosh script run in the
// database's container with --json, its values passed as JSON string literals and read back as
// relaxed Extended JSON. Documents are shown and edited as Extended JSON, the way Compass does.

// mongoCmd runs mongosh as the container's root user on a database (SERVERA_DB) with a script
// (SERVERA_CODE), both from the environment, so nothing is quoted for a shell.
var mongoCmd = []string{"sh", "-c", `exec mongosh "mongodb://127.0.0.1:27017/$SERVERA_DB?authSource=admin" -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --quiet --norc --json=relaxed --eval "$SERVERA_CODE"`}

// mongoDBName is what MongoDB allows in a database name.
var mongoDBName = regexp.MustCompile(`^[^/\\. "$*<>:|?]{1,63}$`)

// mongoSystemDBs are the server's own; the browser lists the others.
var mongoSystemDBs = map[string]bool{"admin": true, "config": true, "local": true}

// jsLit is a JavaScript string literal (JSON's, which escapes U+2028 and U+2029 too).
func jsLit(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// mongoRun runs a script on a database and decodes the value of its last expression.
func (s *Server) mongoRun(ctx context.Context, t *dbTarget, database, code string, timeout time.Duration, out any) (bool, error) {
	if database == "" {
		database = "admin"
	}
	if !mongoDBName.MatchString(database) {
		return false, validationError{fmt.Errorf("%q is not a database name", database)}
	}
	res, err := s.dbExec(ctx, t, mongoCmd, map[string]string{"SERVERA_DB": database, "SERVERA_CODE": code}, "", timeout+15*time.Second)
	if err != nil {
		return false, err
	}
	if res.ExitCode != 0 {
		return res.Truncated, mongoError(res.Stdout, res.Stderr)
	}
	if res.Truncated {
		return true, validationError{errors.New("the result is larger than the browser takes (4 MiB): ask for fewer documents, or project fewer fields")}
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), out); err != nil {
		return false, fmt.Errorf("read the result: %w", err)
	}
	return false, nil
}

// mongoError keeps MongoDB's own message from mongosh's JSON error, without its stack.
func mongoError(stdout, stderr string) error {
	var e struct {
		Message string `json:"message"`
		Name    string `json:"name"`
		Code    any    `json:"code"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(stdout)), &e) == nil && e.Message != "" {
		msg := e.Message
		if e.Name == "SyntaxError" || e.Code == "BABEL_PARSE_ERROR" {
			if i := strings.Index(msg, "\n"); i > 0 {
				msg = msg[:i]
			}
			msg = "This is not a mongosh expression: " + msg
		}
		return validationError{errors.New(msg)}
	}
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		msg = strings.TrimSpace(stdout)
	}
	if msg == "" {
		msg = "the command failed"
	}
	return validationError{errors.New(msg)}
}

// splitCollection reads database.collection; a collection's own name may hold dots.
func splitCollection(v string) (string, string, error) {
	database, name, ok := strings.Cut(v, ".")
	if !ok || name == "" || !mongoDBName.MatchString(database) {
		return "", "", validationError{errors.New("collection must be database.name")}
	}
	return database, name, nil
}

// mongoWrites names a mongosh call that changes data or the server, for read-only requests. It
// guards against mistakes, like Postgres's read-only transactions; it is not a boundary against
// someone who may open a shell in the container (ADR 0026).
var mongoWrites = regexp.MustCompile(`(?i)\b(insert(One|Many)?|update(One|Many)?|replaceOne|delete(One|Many)?|remove|bulkWrite|findOneAnd\w+|findAndModify|drop\w*|create\w*|rename\w*|runCommand|adminCommand|eval|killOp|shutdownServer|fsync\w*|compact|reIndex|setProfilingLevel|grantRolesToUser|revokeRolesFromUser|load)\s*\(|\$(out|merge)\b`)

func mongoReadOnlyRefused(code string) string {
	if m := mongoWrites.FindString(stripJSStrings(code)); m != "" {
		return strings.TrimRight(strings.TrimSpace(m), "( ")
	}
	return ""
}

// stripJSStrings blanks string literals, so a word inside a value does not look like a call.
func stripJSStrings(code string) string {
	b := []byte(code)
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c != '"' && c != '\'' && c != '`' {
			continue
		}
		for i++; i < len(b) && b[i] != c; i++ {
			if b[i] == '\\' && i+1 < len(b) {
				b[i] = ' '
				i++
			}
			b[i] = ' '
		}
	}
	return string(b)
}

// ---- collections -----------------------------------------------------------------------------------

const mongoTablesJS = `const out = [];
for (const d of db.adminCommand({ listDatabases: 1, nameOnly: true }).databases) {
  if (["admin", "config", "local"].includes(d.name)) continue;
  const sdb = db.getSiblingDB(d.name);
  for (const c of sdb.getCollectionInfos()) {
    if (c.name.startsWith("system.")) continue;
    const row = { schema: d.name, name: c.name, kind: c.type === "collection" ? "table" : "view", estimate: -1, bytes: 0, hasPk: c.type === "collection" };
    if (c.type === "collection" || c.type === "timeseries") {
      try { row.estimate = Number(sdb.getCollection(c.name).estimatedDocumentCount()); } catch (e) {}
      try {
        const st = sdb.getCollection(c.name).aggregate([{ $collStats: { storageStats: {} } }]).toArray()[0];
        if (st) row.bytes = Number(st.storageStats.totalSize ?? 0);
      } catch (e) {}
    }
    out.push(row);
  }
}
out`

func (s *Server) mongoTables(ctx context.Context, t *dbTarget) ([]pgTable, error) {
	var ts []pgTable
	_, err := s.mongoRun(ctx, t, "admin", mongoTablesJS, 20*time.Second, &ts)
	if ts == nil {
		ts = []pgTable{}
	}
	return ts, err
}

// ---- documents -----------------------------------------------------------------------------------

// mongoDocumentResponse holds a document as relaxed Extended JSON.
type mongoDocumentResponse struct {
	json.RawMessage
}

// MongoPage is a page of documents, each as relaxed Extended JSON.
type MongoPage struct {
	Documents []mongoDocumentResponse `json:"documents" nullable:"false"`
	Total     int64                   `json:"total"`
	Exact     bool                    `json:"exact"`
}

type mongoQuery struct {
	Database, Collection string
	Filter, Sort         string // mongosh expressions ({} when empty)
	Skip, Limit          int
}

// mongoDocTooLarge: a document longer than this is shown by its _id; its detail has all of it.
const mongoDocTooLarge = 256 << 10

func (s *Server) mongoDocuments(ctx context.Context, t *dbTarget, q mongoQuery) (*MongoPage, error) {
	for _, src := range []string{q.Filter, q.Sort} {
		if kw := mongoReadOnlyRefused(src); kw != "" {
			return nil, validationError{fmt.Errorf("%s cannot run in a filter", kw)}
		}
	}
	if strings.TrimSpace(q.Filter) == "" {
		q.Filter = "{}"
	}
	if strings.TrimSpace(q.Sort) == "" {
		q.Sort = "{ _id: 1 }"
	}
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 20
	}
	if q.Skip < 0 {
		q.Skip = 0
	}
	code := fmt.Sprintf(`const c = db.getCollection(%s);
const filter = (%s);
const sort = (%s);
const documents = c.find(filter).sort(sort).skip(%d).limit(%d).maxTimeMS(20000).toArray().map((d) => {
  const size = EJSON.stringify(d, { relaxed: true }).length;
  return size > %d ? { _id: d._id, $serveraTooLarge: size } : d;
});
let total = -1, exact = false;
try { total = Number(c.countDocuments(filter, { maxTimeMS: 3000 })); exact = true; } catch (e) {
  if (Object.keys(filter).length === 0) total = Number(c.estimatedDocumentCount());
}
({ documents, total, exact })`, jsLit(q.Collection), q.Filter, q.Sort, q.Skip, q.Limit, mongoDocTooLarge)
	page := &MongoPage{}
	if _, err := s.mongoRun(ctx, t, q.Database, code, 25*time.Second, page); err != nil {
		return nil, err
	}
	if page.Documents == nil {
		page.Documents = []mongoDocumentResponse{}
	}
	return page, nil
}

// mongoDocument reads one document by its _id (Extended JSON) in full.
func (s *Server) mongoDocument(ctx context.Context, t *dbTarget, database, collection, id string) (mongoDocumentResponse, error) {
	code := fmt.Sprintf(`db.getCollection(%s).findOne({ _id: EJSON.parse(%s) })`, jsLit(collection), jsLit(id))
	var doc mongoDocumentResponse
	if _, err := s.mongoRun(ctx, t, database, code, 15*time.Second, &doc); err != nil {
		return mongoDocumentResponse{}, err
	}
	if string(doc.RawMessage) == "null" {
		return mongoDocumentResponse{}, ErrNotFound
	}
	return doc, nil
}

// MongoWrite is one change from the document view: a new document, one replaced, or one deleted,
// both by _id. Documents are Extended JSON text.
type MongoWrite struct {
	Collection string `json:"table"`
	Op         string `json:"op" enum:"insert,replace,delete"`
	ID         string `json:"id,omitempty"`
	Document   string `json:"document,omitempty"`
}

func (s *Server) mongoWrite(ctx context.Context, t *dbTarget, w MongoWrite) (json.RawMessage, error) {
	database, collection, err := splitCollection(w.Collection)
	if err != nil {
		return nil, err
	}
	var code string
	switch w.Op {
	case "insert":
		code = fmt.Sprintf(`const r = db.getCollection(%s).insertOne(EJSON.parse(%s)); ({ id: r.insertedId })`, jsLit(collection), jsLit(w.Document))
	case "replace":
		code = fmt.Sprintf(`const doc = EJSON.parse(%s); const id = EJSON.parse(%s);
if ("_id" in doc && EJSON.stringify(doc._id) !== EJSON.stringify(id)) throw new Error("_id cannot be changed: insert a new document instead");
const r = db.getCollection(%s).replaceOne({ _id: id }, doc);
if (r.matchedCount !== 1) throw new Error("servera:nomatch");
({ id })`, jsLit(w.Document), jsLit(w.ID), jsLit(collection))
	case "delete":
		code = fmt.Sprintf(`const id = EJSON.parse(%s); const r = db.getCollection(%s).deleteOne({ _id: id });
if (r.deletedCount !== 1) throw new Error("servera:nomatch");
({ id })`, jsLit(w.ID), jsLit(collection))
	default:
		return nil, validationError{fmt.Errorf("unknown change %q", w.Op)}
	}
	if (w.Op == "replace" || w.Op == "delete") && strings.TrimSpace(w.ID) == "" {
		return nil, validationError{errors.New("say which document (its _id)")}
	}
	if (w.Op == "insert" || w.Op == "replace") && !json.Valid([]byte(w.Document)) {
		return nil, validationError{errors.New("the document is not valid JSON")}
	}
	var out struct {
		ID json.RawMessage `json:"id"`
	}
	if _, err := s.mongoRun(ctx, t, database, code, 15*time.Second, &out); err != nil {
		if strings.Contains(err.Error(), "servera:nomatch") {
			return nil, conflictError{errors.New("the document is gone (it was removed since): nothing was saved")}
		}
		return nil, err
	}
	return out.ID, nil
}

// ---- query ---------------------------------------------------------------------------------------

// MongoResult is a mongosh expression's value; a cursor is read up to 200 documents.
type MongoResult struct {
	Result json.RawMessage `json:"result"`
	More   bool            `json:"more"`
}

func (s *Server) mongoQuery(ctx context.Context, t *dbTarget, database, code string, write bool) (*MongoResult, error) {
	code = strings.TrimSpace(code)
	code = strings.TrimSpace(strings.TrimSuffix(code, ";"))
	if code == "" {
		return nil, validationError{errors.New("there is nothing to run")}
	}
	if !write {
		if kw := mongoReadOnlyRefused(code); kw != "" {
			return nil, validationError{fmt.Errorf("%s changes data or the server: turn on Allow Writes to run it", kw)}
		}
	}
	if database == "" {
		database = "test"
	}
	// One expression: its value is the result, and a cursor is read here, not left to mongosh.
	wrapped := "let __r = (\n" + code + "\n);\n" + `let __more = false;
if (__r && typeof __r.hasNext === "function") {
  const a = [];
  while (a.length < 200 && __r.hasNext()) a.push(__r.next());
  __more = __r.hasNext();
  __r = a;
}
({ result: __r === undefined ? null : __r, more: __more })`
	out := &MongoResult{}
	if _, err := s.mongoRun(ctx, t, database, wrapped, 30*time.Second, out); err != nil {
		return nil, err
	}
	return out, nil
}

// mongoDatabases lists the databases a query can run on.
func (s *Server) mongoDatabases(ctx context.Context, t *dbTarget) ([]string, error) {
	var names []string
	_, err := s.mongoRun(ctx, t, "admin", `db.adminCommand({ listDatabases: 1, nameOnly: true }).databases.map((d) => d.name)`, 15*time.Second, &names)
	out := []string{}
	for _, n := range names {
		if !mongoSystemDBs[n] {
			out = append(out, n)
		}
	}
	return out, err
}
