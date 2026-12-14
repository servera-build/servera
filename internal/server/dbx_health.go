package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Health for MySQL, MariaDB and MongoDB (ADR 0026): the same verdicts-then-numbers report as
// Postgres's, in one shape for both engines.

// EngineHealth is a database's health: findings first, then what they come from.
type EngineHealth struct {
	Engine        string `json:"engine" enum:"mysql,mongo"`
	Version       string `json:"version"`
	UptimeSeconds int64  `json:"uptimeSeconds"`
	SizeBytes     int64  `json:"sizeBytes"`
	Connections   struct {
		Current int64 `json:"current"`
		Max     int64 `json:"max"`
	} `json:"connections"`
	// Numbers are the engine's own counters worth reading, in words.
	Numbers  []HealthNumber `json:"numbers" nullable:"false"`
	Objects  []HealthObject `json:"objects" nullable:"false"` // the largest tables or collections
	Long     []LongOp       `json:"long" nullable:"false"`    // queries running for 30 seconds or more
	Findings []Finding      `json:"findings" nullable:"false"`
}

type HealthNumber struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Hint  string `json:"hint,omitempty"`
}

type HealthObject struct {
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Rows       int64  `json:"rows"`
	Bytes      int64  `json:"bytes"`
	IndexBytes int64  `json:"indexBytes"`
	HasPK      bool   `json:"hasPk"`
}

type LongOp struct {
	ID      string `json:"id"`
	Seconds int64  `json:"seconds"`
	State   string `json:"state"`
	Query   string `json:"query"`
}

// ---- MySQL and MariaDB -----------------------------------------------------------------------------

func (s *Server) myHealth(ctx context.Context, t *dbTarget) (*EngineHealth, error) {
	script := `SHOW GLOBAL STATUS WHERE Variable_name IN ('Uptime', 'Threads_connected', 'Threads_running', 'Max_used_connections',
  'Slow_queries', 'Questions', 'Innodb_buffer_pool_read_requests', 'Innodb_buffer_pool_reads', 'Aborted_connects');
SHOW GLOBAL VARIABLES WHERE Variable_name IN ('max_connections', 'long_query_time', 'slow_query_log');
SELECT VERSION() AS version;
SELECT COALESCE(JSON_ARRAYAGG(JSON_OBJECT('schema', t.TABLE_SCHEMA, 'name', t.TABLE_NAME, 'rows', COALESCE(t.TABLE_ROWS, 0),
  'bytes', COALESCE(t.DATA_LENGTH, 0) + COALESCE(t.INDEX_LENGTH, 0), 'indexBytes', COALESCE(t.INDEX_LENGTH, 0),
  'hasPk', IF(EXISTS(SELECT 1 FROM information_schema.TABLE_CONSTRAINTS c WHERE c.TABLE_SCHEMA = t.TABLE_SCHEMA
    AND c.TABLE_NAME = t.TABLE_NAME AND c.CONSTRAINT_TYPE = 'PRIMARY KEY'), 1, 0))), JSON_ARRAY()) AS objects
FROM information_schema.TABLES t WHERE t.TABLE_SCHEMA NOT IN ` + mySystemSchemas + ` AND t.TABLE_TYPE = 'BASE TABLE';
SELECT COALESCE(JSON_ARRAYAGG(JSON_OBJECT('id', ID, 'seconds', TIME, 'state', COALESCE(STATE, COMMAND), 'query', LEFT(COALESCE(INFO, ''), 500))), JSON_ARRAY()) AS long_ops
FROM information_schema.PROCESSLIST WHERE COMMAND NOT IN ('Sleep', 'Daemon', 'Binlog Dump') AND TIME >= 30 AND ID <> CONNECTION_ID();
`
	sets, _, err := s.myRun(ctx, t, script, 20*time.Second)
	if err != nil {
		return nil, err
	}
	vals := map[string]string{}
	h := &EngineHealth{Engine: "mysql", Numbers: []HealthNumber{}, Objects: []HealthObject{}, Long: []LongOp{}}
	for _, set := range sets {
		switch {
		case len(set.Columns) == 2 && set.Columns[0] == "Variable_name":
			for _, r := range set.Rows {
				if r[0] != nil && r[1] != nil {
					vals[strings.ToLower(*r[0])] = *r[1]
				}
			}
		case len(set.Columns) == 1 && len(set.Rows) == 1 && set.Rows[0][0] != nil:
			v := *set.Rows[0][0]
			switch set.Columns[0] {
			case "version":
				h.Version = v
			case "objects":
				var objs []struct {
					HealthObject
					HasPK int `json:"hasPk"`
				}
				if err := jsonUnmarshal([]byte(v), &objs); err == nil {
					for _, o := range objs {
						o.HealthObject.HasPK = o.HasPK == 1
						h.Objects = append(h.Objects, o.HealthObject)
						h.SizeBytes += o.Bytes
					}
				}
			case "long_ops":
				var ops []struct {
					ID      int64  `json:"id"`
					Seconds int64  `json:"seconds"`
					State   string `json:"state"`
					Query   string `json:"query"`
				}
				if err := jsonUnmarshal([]byte(v), &ops); err == nil {
					for _, o := range ops {
						h.Long = append(h.Long, LongOp{ID: strconv.FormatInt(o.ID, 10), Seconds: o.Seconds, State: o.State, Query: o.Query})
					}
				}
			}
		}
	}
	num := func(k string) int64 { n, _ := strconv.ParseInt(vals[k], 10, 64); return n }
	h.UptimeSeconds = num("uptime")
	h.Connections.Current, h.Connections.Max = num("threads_connected"), num("max_connections")
	if up := h.UptimeSeconds; up > 0 {
		h.Numbers = append(h.Numbers, HealthNumber{Label: "Queries", Value: fmt.Sprintf("%.1f/s", float64(num("questions"))/float64(up)), Hint: "since it started"})
	}
	h.Numbers = append(h.Numbers,
		HealthNumber{Label: "Running now", Value: vals["threads_running"], Hint: "connections running a query"},
		HealthNumber{Label: "Most connections", Value: fmt.Sprintf("%d of %d", num("max_used_connections"), h.Connections.Max), Hint: "at once, since it started"},
		HealthNumber{Label: "Slow queries", Value: vals["slow_queries"], Hint: "longer than long_query_time (" + strings.TrimSuffix(vals["long_query_time"], ".000000") + " s)"},
	)
	reads, misses := num("innodb_buffer_pool_read_requests"), num("innodb_buffer_pool_reads")
	if reads > 0 {
		h.Numbers = append(h.Numbers, HealthNumber{Label: "Read from memory", Value: fmt.Sprintf("%.1f%%", 100*float64(reads-misses)/float64(reads)), Hint: "InnoDB buffer pool hits"})
	}
	sortObjects(h.Objects)
	h.Findings = myFindings(h, reads, misses)
	return h, nil
}

func sortObjects(objs []HealthObject) {
	sort.Slice(objs, func(i, j int) bool { return objs[i].Bytes > objs[j].Bytes })
}

func myFindings(h *EngineHealth, reads, misses int64) []Finding {
	out := []Finding{}
	out = append(out, connectionFinding(h)...)
	out = append(out, longFindings(h.Long)...)
	if reads > 100_000 && float64(misses)/float64(reads) > 0.05 {
		out = append(out, Finding{Level: "info", Title: "Many reads go to disk",
			Detail: fmt.Sprintf("%.1f%% of reads missed the buffer pool. Giving the database more memory (innodb_buffer_pool_size) keeps more of it in memory.", 100*float64(misses)/float64(reads))})
	}
	var noPK []string
	for _, o := range h.Objects {
		if !o.HasPK {
			noPK = append(noPK, o.Schema+"."+o.Name)
		}
	}
	if len(noPK) > 0 {
		out = append(out, Finding{Level: "info", Title: plural(len(noPK), "table") + " without a primary key",
			Detail: strings.Join(firstN(noPK, 5), ", ") + ". Rows of these tables cannot be edited in Data, and InnoDB and replication work better with one."})
	}
	if len(out) == 0 {
		out = append(out, Finding{Level: "good", Title: "Nothing needs attention", Detail: "Connections, running queries and the tables look fine."})
	}
	return out
}

func connectionFinding(h *EngineHealth) []Finding {
	c := h.Connections
	if c.Max > 0 && float64(c.Current)/float64(c.Max) >= 0.8 {
		return []Finding{{Level: "warning", Title: "Connections are nearly used up",
			Detail: fmt.Sprintf("%d of %d connections are open. When none is left, new ones fail: check the app's connection pool.", c.Current, c.Max)}}
	}
	return nil
}

func longFindings(ops []LongOp) []Finding {
	out := []Finding{}
	for _, op := range ops {
		q := op.Query
		if q == "" {
			q = op.State
		}
		out = append(out, Finding{Level: "warning", Title: "A query has been running for " + humanSeconds(op.Seconds),
			Detail: truncate(q, 300), Action: "cancel:" + op.ID})
	}
	return out
}

// ---- MongoDB -------------------------------------------------------------------------------------------

const mongoHealthJS = `const s = db.adminCommand({ serverStatus: 1 });
const objects = [];
let size = 0;
for (const d of db.adminCommand({ listDatabases: 1 }).databases) {
  if (["admin", "config", "local"].includes(d.name)) continue;
  size += Number(d.sizeOnDisk ?? 0);
  const sdb = db.getSiblingDB(d.name);
  for (const c of sdb.getCollectionInfos({ type: "collection" })) {
    if (c.name.startsWith("system.")) continue;
    try {
      const st = sdb.getCollection(c.name).aggregate([{ $collStats: { storageStats: {} } }]).toArray()[0].storageStats;
      objects.push({ schema: d.name, name: c.name, rows: Number(st.count ?? 0), bytes: Number(st.totalSize ?? 0), indexBytes: Number(st.totalIndexSize ?? 0), hasPk: true });
    } catch (e) {}
  }
}
const long = db.getSiblingDB("admin").aggregate([{ $currentOp: { allUsers: true, idleConnections: false } },
  { $match: { active: true, secs_running: { $gte: 30 }, op: { $nin: ["none"] }, ns: { $not: /^(admin|local|config)\./ } } }]).toArray()
  .map((o) => {
    // The command as it was written: without the driver's session, cluster time and database.
    const cmd = { ...(o.command ?? {}) };
    for (const k of ["lsid", "$db", "$clusterTime", "$readPreference", "txnNumber"]) delete cmd[k];
    return { id: String(o.opid), seconds: Number(o.secs_running), state: o.op, query: EJSON.stringify(cmd).slice(0, 500) };
  });
const cache = (s.wiredTiger ?? {}).cache ?? {};
({
  version: s.version, uptime: Number(s.uptime), size, objects, long,
  connections: { current: Number(s.connections.current), available: Number(s.connections.available) },
  opcounters: Object.fromEntries(Object.entries(s.opcounters ?? {}).map(([k, v]) => [k, Number(v)])),
  cache: { used: Number(cache["bytes currently in the cache"] ?? 0), max: Number(cache["maximum bytes configured"] ?? 0), readInto: Number(cache["pages read into cache"] ?? 0) },
})`

func (s *Server) mongoHealth(ctx context.Context, t *dbTarget) (*EngineHealth, error) {
	var r struct {
		Version     string         `json:"version"`
		Uptime      float64        `json:"uptime"`
		Size        float64        `json:"size"`
		Objects     []HealthObject `json:"objects"`
		Long        []LongOp       `json:"long"`
		Connections struct {
			Current   int64 `json:"current"`
			Available int64 `json:"available"`
		} `json:"connections"`
		Opcounters map[string]float64 `json:"opcounters"`
		Cache      struct {
			Used, Max, ReadInto float64
		} `json:"cache"`
	}
	if _, err := s.mongoRun(ctx, t, "admin", mongoHealthJS, 20*time.Second, &r); err != nil {
		return nil, err
	}
	h := &EngineHealth{Engine: "mongo", Version: r.Version, UptimeSeconds: int64(r.Uptime), SizeBytes: int64(r.Size),
		Numbers: []HealthNumber{}, Objects: r.Objects, Long: r.Long}
	if h.Objects == nil {
		h.Objects = []HealthObject{}
	}
	if h.Long == nil {
		h.Long = []LongOp{}
	}
	h.Connections.Current, h.Connections.Max = r.Connections.Current, r.Connections.Current+r.Connections.Available
	if up := r.Uptime; up > 0 {
		ops := r.Opcounters["query"] + r.Opcounters["getmore"]
		writes := r.Opcounters["insert"] + r.Opcounters["update"] + r.Opcounters["delete"]
		h.Numbers = append(h.Numbers,
			HealthNumber{Label: "Reads", Value: fmt.Sprintf("%.1f/s", ops/up), Hint: "queries and cursor reads, since it started"},
			HealthNumber{Label: "Writes", Value: fmt.Sprintf("%.1f/s", writes/up), Hint: "inserts, updates and deletes, since it started"},
		)
	}
	if r.Cache.Max > 0 {
		h.Numbers = append(h.Numbers, HealthNumber{Label: "Cache", Value: fmt.Sprintf("%s of %s", humanBytes(int64(r.Cache.Used)), humanBytes(int64(r.Cache.Max))), Hint: "WiredTiger's memory for data and indexes"})
	}
	sortObjects(h.Objects)
	h.Findings = connectionFinding(h)
	h.Findings = append(h.Findings, longFindings(h.Long)...)
	if r.Cache.Max > 0 && r.Cache.Used/r.Cache.Max > 0.95 && r.Cache.ReadInto > 1_000_000 {
		h.Findings = append(h.Findings, Finding{Level: "info", Title: "The cache is full",
			Detail: "Data and indexes no longer fit in WiredTiger's cache, so reads go to disk. More memory for the database keeps more of it in memory."})
	}
	if len(h.Findings) == 0 {
		h.Findings = append(h.Findings, Finding{Level: "good", Title: "Nothing needs attention", Detail: "Connections, running operations and the cache look fine."})
	}
	return h, nil
}

// ---- cancel ---------------------------------------------------------------------------------------------

// cancelOp stops a long query (MySQL's KILL QUERY, MongoDB's killOp); the connection stays.
func (s *Server) cancelOp(ctx context.Context, t *dbTarget, id string) (string, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return "", validationError{errors.New("say which query to cancel")}
	}
	switch t.engine {
	case "mysql":
		if _, _, err := s.myRun(ctx, t, fmt.Sprintf("KILL QUERY %d;\n", n), 10*time.Second); err != nil {
			return "", err
		}
	case "mongo":
		var ok any
		if _, err := s.mongoRun(ctx, t, "admin", fmt.Sprintf("db.killOp(%d)", n), 10*time.Second, &ok); err != nil {
			return "", err
		}
	default:
		return "", validationError{errors.New("not available for this database")}
	}
	return "The query was cancelled.", nil
}
