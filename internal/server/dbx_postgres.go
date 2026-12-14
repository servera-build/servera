package server

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Postgres for the database browser: every request is one psql script fed on stdin, read-only
// unless it changes data on purpose, with a statement timeout.

// psqlCmd connects as the container's own user over the local socket address.
var psqlCmd = []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" exec psql -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -X -v ON_ERROR_STOP=1 -f -`}

// pgNull marks NULL in CSV output, so it is told apart from an empty string.
const pgNull = "\x01servera-null\x01"

// cellLimit is how much of a value a page of rows carries; the row's detail has all of it.
const cellLimit = 2000

func pgIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// pgLit quotes a string literal (standard_conforming_strings is forced on for every script).
func pgLit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func pgOptions(timeout time.Duration) map[string]string {
	return map[string]string{"PGOPTIONS": fmt.Sprintf("-c statement_timeout=%d -c standard_conforming_strings=on -c application_name=servera-browser", timeout.Milliseconds())}
}

// pgRun runs a script and returns stdout; a failure carries psql's message.
func (s *Server) pgRun(ctx context.Context, t *dbTarget, script string, timeout time.Duration) (string, bool, error) {
	res, err := s.dbExec(ctx, t, psqlCmd, pgOptions(timeout), "\\set QUIET on\n"+script, timeout+15*time.Second)
	if err != nil {
		return "", false, err
	}
	if res.ExitCode != 0 {
		return res.Stdout, res.Truncated, validationError{errors.New(psqlError(res.Stderr))}
	}
	return res.Stdout, res.Truncated, nil
}

var psqlPrefix = regexp.MustCompile(`(?m)^psql:<stdin>:\d+: `)

// psqlError keeps PostgreSQL's own words: the ERROR line and its DETAIL/HINT, without psql's
// script line numbers (they count Servera's wrapper, not the person's query).
func psqlError(stderr string) string {
	msg := strings.TrimSpace(psqlPrefix.ReplaceAllString(stderr, ""))
	var keep []string
	for _, line := range strings.Split(msg, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "^" || strings.HasPrefix(line, "NOTICE:") {
			continue
		}
		keep = append(keep, strings.TrimPrefix(strings.TrimPrefix(line, "ERROR:  "), "FATAL:  "))
	}
	if len(keep) == 0 {
		return "the query failed"
	}
	return strings.Join(keep, "\n")
}

// sections splits output at "@@name" marker lines.
func sections(out string) map[string]string {
	got := map[string]string{}
	name := ""
	var b strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "@@") {
			if name != "" {
				got[name] = strings.TrimSpace(b.String())
			}
			name, b = strings.TrimPrefix(line, "@@"), strings.Builder{}
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if name != "" {
		got[name] = strings.TrimSpace(b.String())
	}
	return got
}

// ResultSet is a query's result: column names and rows of text values (nil is NULL).
type ResultSet struct {
	Columns []string `json:"columns" nullable:"false"`
	resultRows
}

// resultRows is shared by query results and table pages, which describe columns differently.
type resultRows struct {
	Rows [][]*string `json:"rows" nullable:"false"`
	// Cut lists the cells shortened to cellLimit characters, as [row, column].
	Cut       [][2]int `json:"cut" nullable:"false"`
	Truncated bool     `json:"truncated"` // the output was longer than the browser takes
	// Status is the command tag of a statement that returns no rows ("UPDATE 3").
	Status string `json:"status,omitempty"`
}

var commandTag = regexp.MustCompile(`^[A-Z]+( [A-Z]+)*( \d+)*$`)

// parseCSV reads psql's CSV output: a header and rows, or a lone command tag.
func parseCSV(out string, limit int) (*ResultSet, error) {
	rs := &ResultSet{Columns: []string{}, resultRows: resultRows{Rows: [][]*string{}, Cut: [][2]int{}}}
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return rs, nil
	}
	if !strings.Contains(trimmed, "\n") && commandTag.MatchString(trimmed) {
		rs.Status = trimmed
		return rs, nil
	}
	r := csv.NewReader(strings.NewReader(out))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	recs, err := r.ReadAll()
	if err != nil && len(recs) == 0 {
		return nil, err
	}
	for i, rec := range recs {
		if i == 0 {
			rs.Columns = rec
			continue
		}
		row := make([]*string, len(rec))
		for j, v := range rec {
			if v == pgNull {
				continue
			}
			if limit > 0 && len([]rune(v)) > limit {
				v = string([]rune(v)[:limit])
				rs.Cut = append(rs.Cut, [2]int{i - 1, j})
			}
			v := v
			row[j] = &v
		}
		rs.Rows = append(rs.Rows, row)
	}
	return rs, nil
}

// ---- tables ---------------------------------------------------------------------------------------

type pgTable struct {
	Schema   string `json:"schema"`
	Name     string `json:"name"`
	Kind     string `json:"kind" enum:"table,partitioned,view,materialized,foreign"`
	Estimate int64  `json:"estimate"` // rows, from the planner's statistics (-1: never analyzed)
	Bytes    int64  `json:"bytes"`
	HasPK    bool   `json:"hasPk"`
}

func (s *Server) pgTables(ctx context.Context, t *dbTarget) ([]pgTable, error) {
	out, _, err := s.pgRun(ctx, t, `\pset tuples_only on
\pset format unaligned
select coalesce(json_agg(x order by x.schema = 'public' desc, x.schema, x.name), '[]') from (
  select n.nspname as schema, c.relname as name,
    case c.relkind when 'r' then 'table' when 'p' then 'partitioned' when 'v' then 'view' when 'm' then 'materialized' else 'foreign' end as kind,
    c.reltuples::bigint as estimate, pg_total_relation_size(c.oid) as bytes,
    exists(select 1 from pg_index i where i.indrelid = c.oid and i.indisprimary) as "hasPk"
  from pg_class c join pg_namespace n on n.oid = c.relnamespace
  where c.relkind in ('r', 'p', 'v', 'm', 'f') and not c.relispartition
    and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_toast'
) x;
`, 15*time.Second)
	if err != nil {
		return nil, err
	}
	var ts []pgTable
	return ts, json.Unmarshal([]byte(strings.TrimSpace(out)), &ts)
}

type pgColumn struct {
	Name      string  `json:"name"`
	Type      string  `json:"type"`
	Nullable  bool    `json:"nullable"`
	Default   *string `json:"default"`
	PK        bool    `json:"pk"`
	Generated bool    `json:"generated"`
}

// RowsPage is one page of a table with what the grid needs to show and edit it.
type RowsPage struct {
	Columns []pgColumn `json:"columns" nullable:"false"`
	resultRows
	// Total is the number of rows that match; Exact is false when counting took too long and
	// Total is the planner's estimate.
	Total int64 `json:"total"`
	Exact bool  `json:"exact"`
}

type rowsQuery struct {
	Schema, Name string
	Offset       int
	Limit        int
	Sort         string
	Desc         bool
	Filters      []rowFilter
	Full         bool // no cell is shortened (a row's detail)
}

type rowFilter struct {
	Column string `json:"c"`
	Op     string `json:"op"` // eq | neq | contains | gt | lt | null | notnull
	Value  string `json:"v"`
}

func (q rowsQuery) table() string { return pgIdent(q.Schema) + "." + pgIdent(q.Name) }

const columnsSQL = `select coalesce(json_agg(json_build_object('name', a.attname, 'type', format_type(a.atttypid, a.atttypmod),
    'nullable', not a.attnotnull, 'default', pg_get_expr(d.adbin, d.adrelid),
    'pk', coalesce(a.attnum = any(i.indkey), false), 'generated', a.attgenerated <> '' or a.attidentity = 'a') order by a.attnum), '[]')
  from pg_attribute a
  left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
  left join pg_index i on i.indrelid = a.attrelid and i.indisprimary
  where a.attrelid = %s::regclass and a.attnum > 0 and not a.attisdropped`

func (s *Server) pgColumns(ctx context.Context, t *dbTarget, schema, name string) ([]pgColumn, error) {
	out, _, err := s.pgRun(ctx, t, "\\pset tuples_only on\n\\pset format unaligned\n"+
		fmt.Sprintf(columnsSQL, pgLit(pgIdent(schema)+"."+pgIdent(name)))+";\n", 15*time.Second)
	if err != nil {
		return nil, err
	}
	var cols []pgColumn
	return cols, json.Unmarshal([]byte(strings.TrimSpace(out)), &cols)
}

func (q rowsQuery) where(cols []pgColumn) (string, error) {
	known := map[string]bool{}
	for _, c := range cols {
		known[c.Name] = true
	}
	var conds []string
	for _, f := range q.Filters {
		if !known[f.Column] {
			return "", validationError{fmt.Errorf("no column %q", f.Column)}
		}
		c := pgIdent(f.Column)
		switch f.Op {
		case "eq":
			conds = append(conds, c+"::text = "+pgLit(f.Value))
		case "neq":
			conds = append(conds, c+"::text is distinct from "+pgLit(f.Value))
		case "contains":
			conds = append(conds, c+"::text ilike "+pgLit("%"+strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(f.Value)+"%"))
		case "gt":
			conds = append(conds, c+" > "+pgLit(f.Value))
		case "lt":
			conds = append(conds, c+" < "+pgLit(f.Value))
		case "null":
			conds = append(conds, c+" is null")
		case "notnull":
			conds = append(conds, c+" is not null")
		default:
			return "", validationError{fmt.Errorf("unknown filter %q", f.Op)}
		}
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " where " + strings.Join(conds, " and "), nil
}

func (s *Server) pgRows(ctx context.Context, t *dbTarget, q rowsQuery) (*RowsPage, error) {
	cols, err := s.pgColumns(ctx, t, q.Schema, q.Name)
	if err != nil {
		return nil, err
	}
	where, err := q.where(cols)
	if err != nil {
		return nil, err
	}
	order := ""
	if q.Sort != "" {
		found := false
		for _, c := range cols {
			found = found || c.Name == q.Sort
		}
		if !found {
			return nil, validationError{fmt.Errorf("no column %q", q.Sort)}
		}
		order = " order by " + pgIdent(q.Sort)
		if q.Desc {
			order += " desc nulls last"
		}
	} else {
		var pk []string
		for _, c := range cols {
			if c.PK {
				pk = append(pk, pgIdent(c.Name))
			}
		}
		if len(pk) > 0 {
			order = " order by " + strings.Join(pk, ", ")
		}
	}
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	script := fmt.Sprintf(`begin read only;
\pset tuples_only on
\pset format unaligned
\echo @@count
savepoint c;
set local statement_timeout = 3000;
\set ON_ERROR_STOP off
select count(*) from %[1]s%[2]s;
\set ON_ERROR_STOP on
rollback to savepoint c;
\echo @@rows
\pset tuples_only off
\pset format csv
\pset null '%[3]s'
select * from %[1]s%[2]s%[4]s limit %[5]d offset %[6]d;
commit;
`, q.table(), where, pgNull, order, q.Limit, q.Offset)
	out, truncated, err := s.pgRun(ctx, t, script, 20*time.Second)
	if err != nil {
		return nil, err
	}
	sec := sections(out)
	limit := cellLimit
	if q.Full {
		limit = 0
	}
	rs, err := parseCSV(sec["rows"], limit)
	if err != nil {
		return nil, err
	}
	rs.Truncated = truncated
	page := &RowsPage{Columns: cols, resultRows: rs.resultRows}
	if n, err := parseInt64(sec["count"]); err == nil {
		page.Total, page.Exact = n, true
	} else if ts, err := s.pgTables(ctx, t); err == nil {
		page.Total = -1
		for _, x := range ts {
			if x.Schema == q.Schema && x.Name == q.Name {
				page.Total = x.Estimate
			}
		}
	}
	return page, nil
}

func parseInt64(s string) (int64, error) {
	var n int64
	_, err := fmt.Sscan(strings.TrimSpace(s), &n)
	return n, err
}

// ---- query ----------------------------------------------------------------------------------------

// pgQuery runs the person's SQL in one transaction, read-only unless write is set, and returns
// the result of its last statement.
func (s *Server) pgQuery(ctx context.Context, t *dbTarget, sql string, write bool) (*ResultSet, error) {
	stmts, meta := scanSQL(sql)
	if len(stmts) == 0 {
		return nil, validationError{errors.New("there is no statement to run")}
	}
	if meta {
		return nil, validationError{errors.New("psql's backslash commands cannot run here; use the terminal (servera connect)")}
	}
	if !write {
		if kw := readOnlyRefused(stmts); kw != "" {
			return nil, validationError{fmt.Errorf("%s cannot run read-only: turn on Allow Writes to run it", kw)}
		}
	}
	run := func(tx bool) (string, bool, error) {
		begin, commit := "begin read only;", "commit;"
		if write {
			begin = "begin;"
		}
		if !tx {
			begin, commit = "", ""
		}
		var b strings.Builder
		fmt.Fprintf(&b, "\\pset format csv\n\\pset null '%s'\n\\o /dev/null\n%s\n", pgNull, begin)
		for _, st := range stmts[:len(stmts)-1] {
			b.WriteString(st + ";\n")
		}
		b.WriteString("\\o\n\\set QUIET off\n")
		b.WriteString(stmts[len(stmts)-1] + ";\n")
		b.WriteString("\\set QUIET on\n\\o /dev/null\n" + commit + "\n")
		return s.pgRun(ctx, t, b.String(), 30*time.Second)
	}
	out, truncated, err := run(true)
	var ve validationError
	if err != nil && write && errors.As(err, &ve) && strings.Contains(ve.Error(), "cannot run inside a transaction block") {
		// CREATE DATABASE, VACUUM, CREATE INDEX CONCURRENTLY and the like run on their own, outside
		// a transaction; the failed attempt changed nothing.
		if len(stmts) > 1 {
			return nil, validationError{errors.New(ve.Error() + "\nRun this statement on its own.")}
		}
		out, truncated, err = run(false)
	}
	if err != nil {
		if !write && errors.As(err, &ve) && strings.Contains(ve.Error(), "read-only transaction") {
			return nil, validationError{errors.New(ve.Error() + "\nThis query changes data: turn on Allow Writes to run it.")}
		}
		return nil, err
	}
	rs, err := parseCSV(out, cellLimit)
	if err != nil {
		return nil, err
	}
	rs.Truncated = truncated
	return rs, nil
}

// ---- changes ------------------------------------------------------------------------------------

// RowChange is one edit from the grid: a row (by its primary key) updated or deleted, or a new
// row. A nil value is NULL.
type RowChange struct {
	Op     string             `json:"op" enum:"update,delete,insert"`
	Key    map[string]string  `json:"key,omitempty"`
	Values map[string]*string `json:"values,omitempty"`
}

// pgApply applies edits in one transaction; each update and delete must touch exactly one row,
// or nothing is changed.
func (s *Server) pgApply(ctx context.Context, t *dbTarget, schema, name string, changes []RowChange) (int, error) {
	cols, err := s.pgColumns(ctx, t, schema, name)
	if err != nil {
		return 0, err
	}
	known, pk := map[string]pgColumn{}, []string{}
	for _, c := range cols {
		known[c.Name] = c
		if c.PK {
			pk = append(pk, c.Name)
		}
	}
	table := pgIdent(schema) + "." + pgIdent(name)
	lit := func(v *string) string {
		if v == nil {
			return "null"
		}
		return pgLit(*v)
	}
	var b strings.Builder
	b.WriteString("begin;\n")
	for i, ch := range changes {
		for c := range ch.Values {
			col, ok := known[c]
			if !ok {
				return 0, validationError{fmt.Errorf("no column %q", c)}
			}
			if col.Generated {
				return 0, validationError{fmt.Errorf("%s is generated by the database", c)}
			}
		}
		var where []string
		if ch.Op == "update" || ch.Op == "delete" {
			if len(pk) == 0 {
				return 0, validationError{errors.New("rows can be edited only in tables with a primary key")}
			}
			for _, c := range pk {
				v, ok := ch.Key[c]
				if !ok {
					return 0, validationError{fmt.Errorf("change %d does not say which row (%s)", i+1, c)}
				}
				where = append(where, pgIdent(c)+"::text = "+pgLit(v))
			}
		}
		switch ch.Op {
		case "update":
			if len(ch.Values) == 0 {
				continue
			}
			var sets []string
			for _, c := range sortedKeys(ch.Values) {
				sets = append(sets, pgIdent(c)+" = "+lit(ch.Values[c]))
			}
			fmt.Fprintf(&b, "update %s set %s where %s;\n", table, strings.Join(sets, ", "), strings.Join(where, " and "))
		case "delete":
			fmt.Fprintf(&b, "delete from %s where %s;\n", table, strings.Join(where, " and "))
		case "insert":
			if len(ch.Values) == 0 {
				fmt.Fprintf(&b, "insert into %s default values;\n", table)
			} else {
				var names, vals []string
				for _, c := range sortedKeys(ch.Values) {
					names = append(names, pgIdent(c))
					vals = append(vals, lit(ch.Values[c]))
				}
				fmt.Fprintf(&b, "insert into %s (%s) values (%s);\n", table, strings.Join(names, ", "), strings.Join(vals, ", "))
			}
		default:
			return 0, validationError{fmt.Errorf("unknown change %q", ch.Op)}
		}
		// Exactly one row, or the session ends and the transaction with it.
		fmt.Fprintf(&b, "select :ROW_COUNT = 1 as ok \\gset\n\\if :ok\n\\else\n\\echo @@failed %d\n\\q\n\\endif\n", i+1)
	}
	b.WriteString("commit;\n\\echo @@ok\n")
	out, _, err := s.pgRun(ctx, t, b.String(), 30*time.Second)
	if err != nil {
		return 0, err
	}
	if m := regexp.MustCompile(`@@failed (\d+)`).FindStringSubmatch(out); m != nil {
		return 0, conflictError{fmt.Errorf("change %s matched no row (it was changed or removed since): nothing was saved", m[1])}
	}
	if !strings.Contains(out, "@@ok") {
		return 0, errors.New("the changes did not finish")
	}
	return len(changes), nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---- health --------------------------------------------------------------------------------------

type PGHealth struct {
	Version        string `json:"version"`
	StartedAt      string `json:"startedAt"`
	Database       string `json:"database"`
	DatabaseBytes  int64  `json:"databaseBytes"`
	MaxConnections int    `json:"maxConnections"`
	Connections    struct {
		Total             int `json:"total"`
		Active            int `json:"active"`
		Idle              int `json:"idle"`
		IdleInTransaction int `json:"idleInTransaction"`
		Waiting           int `json:"waiting"`
	} `json:"connections"`
	Cache struct {
		Hit       int64 `json:"hit"`
		Read      int64 `json:"read"`
		Commits   int64 `json:"commits"`
		Rollbacks int64 `json:"rollbacks"`
		Deadlocks int64 `json:"deadlocks"`
		TempBytes int64 `json:"tempBytes"`
	} `json:"cache"`
	XIDAge              int64  `json:"xidAge"`
	Preload             string `json:"preload"`
	StatementsInstalled bool   `json:"statementsInstalled"`
	Tables              []struct {
		Schema      string  `json:"schema"`
		Name        string  `json:"name"`
		Rows        int64   `json:"rows"`
		Dead        int64   `json:"dead"`
		Bytes       int64   `json:"bytes"`
		DataBytes   int64   `json:"dataBytes"`
		IndexBytes  int64   `json:"indexBytes"`
		SeqScans    int64   `json:"seqScans"`
		IdxScans    int64   `json:"idxScans"`
		LastVacuum  *string `json:"lastVacuum"`
		LastAnalyze *string `json:"lastAnalyze"`
	} `json:"tables" nullable:"false"`
	UnusedIndexes []struct {
		Schema string `json:"schema"`
		Name   string `json:"name"`
		Table  string `json:"table"`
		Bytes  int64  `json:"bytes"`
	} `json:"unusedIndexes" nullable:"false"`
	LongQueries []struct {
		PID     int    `json:"pid"`
		Seconds int64  `json:"seconds"`
		State   string `json:"state"`
		Query   string `json:"query"`
	} `json:"longQueries" nullable:"false"`
	// Statements are the queries that took the most time (pg_stat_statements), when available.
	Statements []struct {
		Query   string  `json:"query"`
		Calls   int64   `json:"calls"`
		TotalMS float64 `json:"totalMs"`
		MeanMS  float64 `json:"meanMs"`
		Rows    int64   `json:"rows"`
	} `json:"statements"`
	Findings []Finding `json:"findings" nullable:"false"`
}

// Finding is one verdict of a health check, in words, with what to do about it.
type Finding struct {
	Level  string `json:"level" enum:"good,info,warning,critical"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	// Action is what the dashboard offers: vacuum, enable-statements, cancel:<pid>, …
	Action string `json:"action,omitempty"`
}

const pgHealthSQL = `begin read only;
\pset tuples_only on
\pset format unaligned
\echo @@main
select json_build_object(
  'version', current_setting('server_version'),
  'startedAt', pg_postmaster_start_time(),
  'database', current_database(),
  'databaseBytes', pg_database_size(current_database()),
  'maxConnections', current_setting('max_connections')::int,
  'connections', (select json_build_object('total', count(*), 'active', count(*) filter (where state = 'active'),
      'idle', count(*) filter (where state = 'idle'), 'idleInTransaction', count(*) filter (where state like 'idle in transaction%'),
      'waiting', count(*) filter (where wait_event_type = 'Lock'))
    from pg_stat_activity where backend_type = 'client backend'),
  'cache', (select json_build_object('hit', blks_hit, 'read', blks_read, 'commits', xact_commit, 'rollbacks', xact_rollback,
      'deadlocks', deadlocks, 'tempBytes', temp_bytes) from pg_stat_database where datname = current_database()),
  'xidAge', (select age(datfrozenxid) from pg_database where datname = current_database()),
  'preload', current_setting('shared_preload_libraries'),
  'statementsInstalled', exists(select 1 from pg_extension where extname = 'pg_stat_statements'),
  'tables', (select coalesce(json_agg(x order by x.bytes desc), '[]') from (
      select s.schemaname as schema, s.relname as name, s.n_live_tup as rows, s.n_dead_tup as dead,
        pg_total_relation_size(s.relid) as bytes, pg_relation_size(s.relid) as "dataBytes", pg_indexes_size(s.relid) as "indexBytes",
        coalesce(s.seq_scan, 0) as "seqScans", coalesce(s.idx_scan, 0) as "idxScans",
        greatest(s.last_vacuum, s.last_autovacuum) as "lastVacuum", greatest(s.last_analyze, s.last_autoanalyze) as "lastAnalyze"
      from pg_stat_user_tables s) x),
  'unusedIndexes', (select coalesce(json_agg(x order by x.bytes desc), '[]') from (
      select s.schemaname as schema, s.indexrelname as name, s.relname as "table", pg_relation_size(s.indexrelid) as bytes
      from pg_stat_user_indexes s join pg_index i on i.indexrelid = s.indexrelid
      where s.idx_scan = 0 and not i.indisunique and not i.indisprimary) x),
  'longQueries', (select coalesce(json_agg(x order by x.seconds desc), '[]') from (
      select pid, extract(epoch from now() - query_start)::bigint as seconds, state, left(query, 500) as query
      from pg_stat_activity where backend_type = 'client backend' and state <> 'idle' and pid <> pg_backend_pid()
        and now() - query_start > interval '30 seconds') x)
);
\echo @@statements
savepoint s;
\set ON_ERROR_STOP off
select coalesce(json_agg(x), '[]') from (
  select left(query, 1000) as query, calls, round(total_exec_time::numeric, 1) as "totalMs", round(mean_exec_time::numeric, 2) as "meanMs", rows
  from pg_stat_statements where dbid = (select oid from pg_database where datname = current_database())
    -- the app's queries: not catalog lookups (this browser's own, migrations' introspection)
    and query !~* '(pg_stat_|pg_catalog\.|pg_class|pg_attribute|pg_namespace|pg_available_extensions|information_schema|pg_extension)'
    and query !~* '^\s*(create|drop|alter) extension'
  order by total_exec_time desc limit 10) x;
\set ON_ERROR_STOP on
rollback to savepoint s;
commit;
`

func (s *Server) pgHealth(ctx context.Context, t *dbTarget) (*PGHealth, error) {
	out, _, err := s.pgRun(ctx, t, pgHealthSQL, 20*time.Second)
	if err != nil {
		return nil, err
	}
	sec := sections(out)
	h := &PGHealth{}
	if err := json.Unmarshal([]byte(sec["main"]), h); err != nil {
		return nil, fmt.Errorf("read the health report: %w", err)
	}
	if st := sec["statements"]; strings.HasPrefix(st, "[") {
		_ = json.Unmarshal([]byte(st), &h.Statements)
	}
	h.Findings = pgFindings(h)
	return h, nil
}

// pgFindings turns the numbers into verdicts, most pressing first.
func pgFindings(h *PGHealth) []Finding {
	out := []Finding{} // never null: the dashboard lists them
	if h.XIDAge > 1_500_000_000 {
		out = append(out, Finding{Level: "critical", Title: "Transaction IDs are close to wraparound",
			Detail: fmt.Sprintf("The oldest unfrozen transaction is %d old; at 2 billion PostgreSQL stops accepting writes. Vacuum the database now.", h.XIDAge), Action: "vacuum"})
	} else if h.XIDAge > 1_000_000_000 {
		out = append(out, Finding{Level: "warning", Title: "Transaction IDs are aging",
			Detail: "Autovacuum is not keeping up with freezing old rows. Vacuum the database.", Action: "vacuum"})
	}
	for _, q := range h.LongQueries {
		out = append(out, Finding{Level: "warning", Title: fmt.Sprintf("A query has been running for %s", humanSeconds(q.Seconds)),
			Detail: q.Query, Action: fmt.Sprintf("cancel:%d", q.PID)})
	}
	if c := h.Connections; c.IdleInTransaction > 0 {
		out = append(out, Finding{Level: "warning", Title: fmt.Sprintf("%s %s idle in a transaction", plural(c.IdleInTransaction, "connection"), map[bool]string{true: "is", false: "are"}[c.IdleInTransaction == 1]),
			Detail: "An open transaction holds its locks and keeps vacuum from cleaning up. Usually a missing commit in the app."})
	}
	if h.MaxConnections > 0 && h.Connections.Total*100 >= h.MaxConnections*80 {
		out = append(out, Finding{Level: "warning", Title: fmt.Sprintf("%d of %d connections in use", h.Connections.Total, h.MaxConnections),
			Detail: "New connections fail at the limit. A connection pool in the app, or fewer replicas, helps."})
	}
	var vacuum []string
	for _, t := range h.Tables {
		if t.Dead > 1000 && t.Dead*5 > t.Rows {
			vacuum = append(vacuum, t.Name)
		}
	}
	if len(vacuum) > 0 {
		title := fmt.Sprintf("%d tables need a vacuum", len(vacuum))
		if len(vacuum) == 1 {
			title = "1 table needs a vacuum"
		}
		out = append(out, Finding{Level: "warning", Title: title,
			Detail: "Dead rows take space and slow scans: " + strings.Join(firstN(vacuum, 5), ", ") + ".", Action: "vacuum"})
	}
	reads := h.Cache.Hit + h.Cache.Read
	if reads > 100_000 { // a young database has not warmed its cache yet
		ratio := float64(h.Cache.Hit) / float64(reads) * 100
		if ratio < 99 {
			out = append(out, Finding{Level: "warning", Title: fmt.Sprintf("%.1f%% of reads come from memory", ratio),
				Detail: "Below 99% the database reads from disk often; more memory (Settings → Scale) helps."})
		} else {
			out = append(out, Finding{Level: "good", Title: fmt.Sprintf("%.1f%% of reads come from memory", ratio)})
		}
	}
	if n := len(h.UnusedIndexes); n > 0 {
		var bytes int64
		for _, i := range h.UnusedIndexes {
			bytes += i.Bytes
		}
		title := fmt.Sprintf("%d indexes are never used", n)
		if n == 1 {
			title = "1 index is never used"
		}
		out = append(out, Finding{Level: "info", Title: title,
			Detail: fmt.Sprintf("%s that every write still maintains. Check before dropping: an index used rarely (monthly reports) shows here too.", humanBytes(bytes))})
	}
	if !h.StatementsInstalled || !strings.Contains(h.Preload, "pg_stat_statements") {
		out = append(out, Finding{Level: "info", Title: "Query statistics are off",
			Detail: "pg_stat_statements shows which queries take the most time.", Action: "enable-statements"})
	}
	if h.Cache.Deadlocks > 0 {
		out = append(out, Finding{Level: "info", Title: fmt.Sprintf("%s since the statistics were reset", plural(int(h.Cache.Deadlocks), "deadlock"))})
	}
	return out
}

func firstN(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return append(append([]string{}, s[:n]...), fmt.Sprintf("and %d more", len(s)-n))
}

func humanSeconds(s int64) string {
	switch {
	case s < 120:
		return fmt.Sprintf("%d seconds", s)
	case s < 7200:
		return fmt.Sprintf("%d minutes", s/60)
	}
	return fmt.Sprintf("%d hours", s/3600)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// ---- actions and extensions -----------------------------------------------------------------------

// preloadStatements is the start command option that loads pg_stat_statements.
const preloadStatements = "-c shared_preload_libraries=pg_stat_statements"

func (s *Server) pgAction(ctx context.Context, t *dbTarget, action, table string) (string, error) {
	switch {
	case action == "vacuum":
		target := ""
		if table != "" {
			schema, name, ok := strings.Cut(table, ".")
			if !ok {
				schema, name = "public", table
			}
			target = " " + pgIdent(schema) + "." + pgIdent(name)
		}
		if _, _, err := s.pgRun(ctx, t, "vacuum (analyze)"+target+";\n", 30*time.Minute); err != nil {
			return "", err
		}
		return "Vacuumed and analyzed.", nil
	case action == "enable-statements":
		return s.pgEnableStatements(ctx, t)
	case action == "reset-statements":
		_, _, err := s.pgRun(ctx, t, "select pg_stat_statements_reset();\n", 15*time.Second)
		return "Query statistics reset.", err
	case strings.HasPrefix(action, "cancel:"):
		var pid int
		if _, err := fmt.Sscan(strings.TrimPrefix(action, "cancel:"), &pid); err != nil || pid <= 0 {
			return "", validationError{errors.New("cancel needs a process id")}
		}
		_, _, err := s.pgRun(ctx, t, fmt.Sprintf("select pg_cancel_backend(%d);\n", pid), 15*time.Second)
		return "Asked the query to stop.", err
	}
	return "", validationError{fmt.Errorf("unknown action %q", action)}
}

// pgEnableStatements turns query statistics on: pg_stat_statements is declared, loaded at start
// (a deploy, for a database started before Servera loaded it) and created.
func (s *Server) pgEnableStatements(ctx context.Context, t *dbTarget) (string, error) {
	msg, err := s.pgInstallExtension(ctx, t, "pg_stat_statements")
	if err != nil || msg != "" {
		return msg, err
	}
	return "Query statistics are on.", nil
}

type pgExtension struct {
	Name      string  `json:"name"`
	Version   string  `json:"version"`
	Installed *string `json:"installed"`
	Comment   *string `json:"comment"`
	Category  string  `json:"category"`
	// Preload: it is loaded at start, so turning it on takes a deploy. Declared: the service asks
	// for it (it is created after each deploy if missing).
	Preload  bool `json:"preload"`
	Declared bool `json:"declared"`
}

func (s *Server) pgExtensions(ctx context.Context, t *dbTarget) ([]pgExtension, error) {
	out, _, err := s.pgRun(ctx, t, `\pset tuples_only on
\pset format unaligned
select coalesce(json_agg(json_build_object('name', name, 'version', default_version, 'installed', installed_version, 'comment', comment) order by name), '[]')
from pg_available_extensions where name !~ '-[0-9]+$';
`, 15*time.Second)
	if err != nil {
		return nil, err
	}
	var exts []pgExtension
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &exts); err != nil {
		return nil, err
	}
	var declared []string
	if inst, err := s.store.GetInstance(ctx, t.sv.ID, t.env.ID); err == nil && inst.Config.Database != nil {
		declared = inst.Config.Database.Extensions
	}
	for i := range exts {
		info := pgCatalog[exts[i].Name]
		exts[i].Category, exts[i].Preload = info.Category, info.Preload != ""
		if exts[i].Category == "" {
			exts[i].Category = "Other"
		}
		exts[i].Declared = slices.Contains(declared, exts[i].Name)
	}
	return exts, nil
}

var extName = regexp.MustCompile(`^[a-z0-9_-]{1,63}$`)

func (s *Server) pgSetExtension(ctx context.Context, t *dbTarget, name string, install bool) (string, error) {
	if !extName.MatchString(name) {
		return "", validationError{fmt.Errorf("invalid extension name %q", name)}
	}
	if install {
		return s.pgInstallExtension(ctx, t, name)
	}
	return "", s.pgRemoveExtension(ctx, t, name)
}
