package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/servera-build/servera/internal/dbengine"
)

// MongoDB for the database browser (ADR 0026): every request is a mongosh script run in the
// database's container with --json, its values passed as JSON string literals and read back as
// relaxed Extended JSON. Documents are shown and edited as Extended JSON, the way Compass does.

// mongoCmd runs mongosh as the container's root user on a database (SERVERA_DB) with a script
// (SERVERA_CODE), both from the environment, so nothing is quoted for a shell.
var mongoCmd = mongoCmdAs("$MONGO_INITDB_ROOT_USERNAME", "$MONGO_INITDB_ROOT_PASSWORD")

func mongoCmdAs(user, password string) []string {
	return []string{"sh", "-c", `exec mongosh "mongodb://127.0.0.1:27017/$SERVERA_DB?authSource=admin" -u "` + user + `" -p "` + password + `" --quiet --norc --json=relaxed --eval "$SERVERA_CODE"`}
}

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
	cmd, env := mongoCmd, map[string]string{"SERVERA_DB": database, "SERVERA_CODE": code}
	if t.reader != "" {
		cmd, env["SERVERA_READER"] = mongoCmdAs(dbengine.Reader, "$SERVERA_READER"), t.reader
	}
	res, err := s.dbExec(ctx, t, cmd, env, "", timeout+15*time.Second)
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

// mongoWrites names a mongosh call that changes data or the server, so that a read-only request is
// told so in plain words. What holds it to reading is the login it runs as (asReader).
var mongoWrites = regexp.MustCompile(`(?i)\b(insert(One|Many)?|update(One|Many)?|replaceOne|delete(One|Many)?|remove|bulkWrite|findOneAnd\w+|findAndModify|drop\w*|create\w*|rename\w*|runCommand|adminCommand|eval|killOp|shutdownServer|fsync\w*|compact|reIndex|setProfilingLevel|grantRolesToUser|revokeRolesFromUser|load)\s*\(|\$(out|merge)\b`)

// mongoReadOnly is the query to run for a read-only request, or what in it is refused.
func mongoReadOnly(code string) (query, refused string) {
	if m := mongoWrites.FindString(stripJSStrings(code)); m != "" {
		return "", strings.TrimRight(strings.TrimSpace(m), "( ")
	}
	return mongoOnlyQuery(code)
}

// The words a read-only mongosh request may use: mongosh runs JavaScript with Node's require, in
// the database's container, so a list of writing calls is not enough (require('child_process')
// is not one). A read-only request is a query, and nothing else: db, its read methods and
// collections, cursor methods, and values.
var (
	mongoDBMethods   = wordSet("getCollection getCollectionNames getCollectionInfos getSiblingDB getName stats")
	mongoReadMethods = wordSet("find findOne aggregate countDocuments estimatedDocumentCount distinct count getIndexes stats " +
		"dataSize storageSize totalSize totalIndexSize sort limit skip project projection toArray pretty size hint maxTimeMS " +
		"batchSize collation explain next hasNext itcount length getName")
	mongoValues = wordSet("db true false null undefined new ObjectId ISODate Date NumberLong NumberInt NumberDecimal " +
		"Long Int32 Double Decimal128 Timestamp UUID BinData MinKey MaxKey Infinity NaN")
	mongoShow = regexp.MustCompile(`(?i)^\s*show\s+(collections|tables|dbs|databases)\s*;?\s*$`)
)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// mongoOnlyQuery is the code of a read-only query, or names what in it is not part of one. mongosh
// runs in the database's container, whoever it signs in as, so it has to read the code as it was read
// here: comments come back as spaces (where one ends is JavaScript's own matter), and a string or a
// regular expression that does not end is no query.
func mongoOnlyQuery(code string) (query, refused string) {
	if mongoShow.MatchString(code) {
		return code, ""
	}
	b := []byte(code)
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if b[i] != '\n' { // the lines keep their numbers, for what mongosh says of them
				b[i] = ' '
			}
		}
	}
	prev := byte(0) // the last significant character
	prevWord := ""  // the word before it, when prev ends a word
	beforeDot := "" // the word before the last '.'
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
			continue
		case c == '"' || c == '\'':
			j := i + 1
			for j < len(b) && b[j] != c {
				if b[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(b) {
				return "", string(c)
			}
			if w := code[i+1 : j]; prev != ':' && (w == "$out" || w == "$merge") { // after a colon it is a value
				return "", w
			}
			i, prev, prevWord = j+1, '"', ""
			continue
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			end := i
			for end < len(b) && b[end] != '\n' {
				end++
			}
			blank(i, end)
			i = end
			continue
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			end := strings.Index(code[i+2:], "*/")
			if end < 0 {
				return "", "/*"
			}
			blank(i, i+end+4)
			i += end + 4
			continue
		case c == '/' && (prev == 0 || strings.IndexByte(":,([{;", prev) >= 0):
			// A regular expression: its letters are not words. In brackets, a slash does not end it.
			j, brackets := i+1, false
			for j < len(b) && b[j] != '\n' && (b[j] != '/' || brackets) {
				switch b[j] {
				case '\\':
					j++
				case '[':
					brackets = true
				case ']':
					brackets = false
				}
				j++
			}
			if j >= len(b) || b[j] == '\n' {
				return "", "/"
			}
			for j++; j < len(b) && b[j] >= 'a' && b[j] <= 'z'; j++ {
			}
			i, prev, prevWord = j, '/', ""
			continue
		case c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			j := i
			for j < len(b) && isIdentChar(b[j]) {
				j++
			}
			w := code[i:j]
			k := j
			for k < len(b) && (b[k] == ' ' || b[k] == '\t' || b[k] == '\n' || b[k] == '\r') {
				k++
			}
			next := byte(0)
			if k < len(b) {
				next = b[k]
			}
			switch {
			case next == ':' && (prev == '{' || prev == ','):
				// a key
			case prev == '.' && beforeDot == "db":
				// a collection, or one of db's methods
				if next == '(' && !mongoDBMethods[w] {
					return "", w
				}
			case prev == '.':
				if !mongoReadMethods[w] {
					return "", w
				}
			case !mongoValues[w]:
				return "", w
			}
			i, prev, prevWord = j, 'a', w
			continue
		case c >= '0' && c <= '9':
			for i < len(b) && (b[i] >= '0' && b[i] <= '9' || b[i] == '.' || b[i] == 'e' || b[i] == 'E' || b[i] == 'x') {
				i++
			}
			prev, prevWord = '0', ""
			continue
		case c == '.':
			beforeDot = prevWord
			if prev == 0 || strings.IndexByte("a)]\"", prev) < 0 {
				return "", "."
			}
		case c == '[':
			// An index after a value reaches any property: constructor, and from it Function.
			if prev == 'a' || prev == ')' || prev == ']' || prev == '"' {
				return "", "["
			}
		case strings.IndexByte("{}](),:;-+", c) >= 0:
		default:
			return "", string(c)
		}
		prev, prevWord = c, ""
		i++
	}
	return string(b), ""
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
  for (const c of sdb.getCollectionInfos().sort((a, b) => (a.name < b.name ? -1 : 1))) {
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

// mongoExact keeps 64-bit numbers whole: relaxed Extended JSON writes them as JavaScript numbers,
// which lose digits above 2^53, and a document that is saved again would lose them for good. Each
// is written as {"$numberLong": "…"}, which comes back as the same type.
const mongoExact = `const __exact = (v) => {
  if (Array.isArray(v)) return v.map(__exact);
  if (typeof v === "bigint" || v?._bsontype === "Long") return { $numberLong: v.toString() };
  if (!v || typeof v !== "object") return v;
  const p = Object.getPrototypeOf(v);
  if (p !== null && Object.getPrototypeOf(p) !== null) return v; // a date, an id, a cursor
  return Object.fromEntries(Object.keys(v).map((k) => [k, __exact(v[k])]));
};
`

// mongoValue is a script's value from Extended JSON text, its 64-bit numbers whole.
func mongoValue(extendedJSON string) string {
	return "EJSON.parse(" + jsLit(extendedJSON) + ", { useBigInt64: true })"
}

// mongoDocumentResponse holds a document as relaxed Extended JSON, 64-bit numbers as $numberLong.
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
	for _, src := range []*string{&q.Filter, &q.Sort} {
		query, refused := mongoReadOnly(*src)
		if refused != "" {
			return nil, validationError{fmt.Errorf("%s cannot run in a filter", refused)}
		}
		*src = query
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
`+mongoExact+`const documents = c.find(filter).sort(sort).skip(%d).limit(%d).maxTimeMS(20000).toArray().map((d) => {
  const size = EJSON.stringify(d, { relaxed: true }).length;
  return size > %d ? { _id: __exact(d._id), $serveraTooLarge: size } : __exact(d);
});
let total = -1, exact = false;
try { total = Number(c.countDocuments(filter, { maxTimeMS: 3000 })); exact = true; } catch (e) {
  if (Object.keys(filter).length === 0) total = Number(c.estimatedDocumentCount());
}
({ documents, total, exact })`, jsLit(q.Collection), q.Filter, q.Sort, q.Skip, q.Limit, mongoDocTooLarge)
	page := &MongoPage{}
	if err := s.asReader(ctx, t, func(t *dbTarget) error {
		_, err := s.mongoRun(ctx, t, q.Database, code, 25*time.Second, page)
		return err
	}); err != nil {
		return nil, err
	}
	if page.Documents == nil {
		page.Documents = []mongoDocumentResponse{}
	}
	return page, nil
}

// mongoDocument reads one document by its _id (Extended JSON) in full.
func (s *Server) mongoDocument(ctx context.Context, t *dbTarget, database, collection, id string) (mongoDocumentResponse, error) {
	code := mongoExact + fmt.Sprintf(`__exact(db.getCollection(%s).findOne({ _id: %s }))`, jsLit(collection), mongoValue(id))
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
		code = fmt.Sprintf(`const r = db.getCollection(%s).insertOne(%s); ({ id: __exact(r.insertedId) })`, jsLit(collection), mongoValue(w.Document))
	case "replace":
		code = fmt.Sprintf(`const doc = %s; const id = %s; const same = (a, b) => EJSON.stringify(a, { relaxed: false }) === EJSON.stringify(b, { relaxed: false });
if ("_id" in doc && !same(doc._id, id)) throw new Error("_id cannot be changed: insert a new document instead");
const r = db.getCollection(%s).replaceOne({ _id: id }, doc);
if (r.matchedCount !== 1) throw new Error("servera:nomatch");
({ id: __exact(id) })`, mongoValue(w.Document), mongoValue(w.ID), jsLit(collection))
	case "delete":
		code = fmt.Sprintf(`const id = %s; const r = db.getCollection(%s).deleteOne({ _id: id });
if (r.deletedCount !== 1) throw new Error("servera:nomatch");
({ id: __exact(id) })`, mongoValue(w.ID), jsLit(collection))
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
	if _, err := s.mongoRun(ctx, t, database, mongoExact+code, 15*time.Second, &out); err != nil {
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
		query, refused := mongoReadOnly(code)
		if refused != "" {
			return nil, validationError{fmt.Errorf("%s changes data or the server: turn on Allow Writes to run it", refused)}
		}
		code = query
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
` + mongoExact + `({ result: __r === undefined ? null : __exact(__r), more: __more })`
	out := &MongoResult{}
	run := func(t *dbTarget) error {
		_, err := s.mongoRun(ctx, t, database, wrapped, 30*time.Second, out)
		return err
	}
	if write {
		if err := run(t); err != nil {
			return nil, err
		}
	} else if err := s.asReader(ctx, t, run); err != nil {
		return nil, readerRefused(err)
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
