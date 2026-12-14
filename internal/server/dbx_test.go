package server

import (
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestMongoPageDocumentJSON(t *testing.T) {
	const document = `{"_id":{"$oid":"123"},"number":9007199254740993}`
	const encoded = `{"documents":[` + document + `],"total":1,"exact":true}`
	var page MongoPage
	if err := json.Unmarshal([]byte(encoded), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Documents) != 1 || string(page.Documents[0].RawMessage) != document {
		t.Fatalf("decoded documents = %q, want %s", page.Documents, document)
	}
	got, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != encoded {
		t.Errorf("encoded page = %s, want %s", got, encoded)
	}
}

func TestSplitSQL(t *testing.T) {
	got := splitSQL(`select 1; select 'a;b' as "x;y"; -- comment; here
select $$ body; $$ ; /* block; */ select $tag$ x;y $tag$;
;  ; -- only a comment`)
	want := []string{"select 1", `select 'a;b' as "x;y"`, "-- comment; here\nselect $$ body; $$", "/* block; */ select $tag$ x;y $tag$"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if got := splitSQL("select 'it''s; fine'"); len(got) != 1 {
		t.Errorf("doubled quote: %q", got)
	}
	if got := splitSQL("select $1;"); !reflect.DeepEqual(got, []string{"select $1"}) {
		t.Errorf("positional parameter is not a dollar quote: %q", got)
	}
	// A statement wrapped in leading and trailing block comments must not be dropped as comment-only.
	if got := splitSQL("/* note */ SELECT 1 /* end */"); !reflect.DeepEqual(got, []string{"/* note */ SELECT 1 /* end */"}) {
		t.Errorf("wrapped in block comments: %q", got)
	}
	// PostgreSQL nested block comments: semicolons inside the outer comment must not split the statement.
	if got := splitSQL("/* outer /* inner */ ; still comment */ SELECT 1"); !reflect.DeepEqual(got, []string{"/* outer /* inner */ ; still comment */ SELECT 1"}) {
		t.Errorf("nested block comment: %q", got)
	}
	// readOnlyRefused must see past nested block comments.
	if kw := readOnlyRefused(splitSQL("/* outer /* inner */ */ COMMIT")); kw != "COMMIT" {
		t.Errorf("readOnlyRefused nested comment: got %q, want COMMIT", kw)
	}
	// Edge cases: /*/ is not a closed comment, and an unclosed nested comment consumes the rest.
	if got := splitSQL("/*/ SELECT 1"); len(got) != 0 {
		t.Errorf("unclosed /*/ comment: got %q, want empty", got)
	}
	if got := splitSQL("/* outer /* inner */ SELECT 1"); len(got) != 0 {
		t.Errorf("unclosed nested comment: got %q, want empty", got)
	}
}

func TestParseCSV(t *testing.T) {
	out := "id,name,note\n1,Ada,\"has, comma\"\n2," + pgNull + ",\"\"\n"
	rs, err := parseCSV(out, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rs.Columns, []string{"id", "name", "note"}) || len(rs.Rows) != 2 {
		t.Fatalf("got %+v", rs)
	}
	if rs.Rows[1][1] != nil || rs.Rows[1][2] == nil || *rs.Rows[1][2] != "" {
		t.Errorf("NULL and empty string must differ: %v %v", rs.Rows[1][1], rs.Rows[1][2])
	}
	if rs, _ := parseCSV("UPDATE 3\n", 0); rs.Status != "UPDATE 3" || len(rs.Columns) != 0 {
		t.Errorf("command tag: %+v", rs)
	}
	long := strings.Repeat("é", 30)
	rs, _ = parseCSV("v\n"+long+"\n", 10)
	if len([]rune(*rs.Rows[0][0])) != 10 || !reflect.DeepEqual(rs.Cut, [][2]int{{0, 0}}) {
		t.Errorf("cut: %+v", rs)
	}
}

func TestPsqlError(t *testing.T) {
	got := psqlError("psql:<stdin>:9: ERROR:  relation \"nope\" does not exist\nLINE 1: select * from nope\n                      ^\n")
	if !strings.HasPrefix(got, `relation "nope" does not exist`) || strings.Contains(got, "<stdin>") {
		t.Errorf("got %q", got)
	}
}

func TestSplitArgs(t *testing.T) {
	got, err := splitArgs(`SET "user:1 name" 'it''s' a\ b "x\"y"`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"SET", "user:1 name", "its", "a b", `x"y`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if _, err := splitArgs(`GET "open`); err == nil {
		t.Error("an unclosed quote is refused")
	}
}

func TestRedisValue(t *testing.T) {
	text := redisValue(hex.EncodeToString([]byte(`{"ok":true}`)), true)
	if text.Kind != "text" || text.Text == nil || *text.Text != `{"ok":true}` {
		t.Errorf("text: %+v", text)
	}
	png := redisValue(hex.EncodeToString([]byte("\x89PNG\r\n\x1a\nrest")), true)
	if png.Kind != "image" || png.Mime != "image/png" || png.Base64 == "" || png.Text != nil {
		t.Errorf("png: %+v", png)
	}
	if p := redisValue(hex.EncodeToString([]byte("\x89PNG\r\n\x1a\nrest")), false); p.Base64 != "" {
		t.Error("a list preview carries no image bytes")
	}
	bin := redisValue(hex.EncodeToString([]byte{0, 1, 2, 0xff}), true)
	if bin.Kind != "binary" || bin.Bytes != 4 {
		t.Errorf("binary: %+v", bin)
	}
}

func TestPGFindings(t *testing.T) {
	h := &PGHealth{MaxConnections: 100, Preload: "pg_stat_statements", StatementsInstalled: true}
	h.Cache.Hit, h.Cache.Read = 999_000, 1_000 // 99.9%
	if f := pgFindings(h); len(f) != 1 || f[0].Level != "good" {
		t.Errorf("a healthy database: %+v", f)
	}
	h.Cache.Hit, h.Cache.Read = 180_000, 20_000 // 90%
	h.Connections.Total, h.Connections.IdleInTransaction = 85, 1
	h.Tables = append(h.Tables, struct {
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
	}{Name: "events", Rows: 10_000, Dead: 5_000})
	h.StatementsInstalled = false
	var titles []string
	for _, f := range pgFindings(h) {
		titles = append(titles, f.Level+": "+f.Title)
	}
	want := []string{
		"warning: 1 connection is idle in a transaction",
		"warning: 85 of 100 connections in use",
		"warning: 1 table needs a vacuum",
		"warning: 90.0% of reads come from memory",
		"info: Query statistics are off",
	}
	if !reflect.DeepEqual(titles, want) {
		t.Errorf("got %q", titles)
	}
}

func TestRedisFindings(t *testing.T) {
	h := &RedisHealth{Info: parseRedisInfo("# Memory\r\nused_memory:950\r\nmaxmemory:1000\r\nmaxmemory_policy:noeviction\r\n# Stats\r\nkeyspace_hits:6001\r\nkeyspace_misses:4000\r\nrejected_connections:0\r\n# Persistence\r\nrdb_last_bgsave_status:err\r\n")}
	var titles []string
	for _, f := range redisFindings(h) {
		titles = append(titles, f.Level+": "+f.Title)
	}
	want := []string{"critical: The last snapshot failed", "warning: Memory is 95% full", "info: 60.0% of key reads find the key"}
	if !reflect.DeepEqual(titles, want) {
		t.Errorf("got %q", titles)
	}
}

func TestScanSQLMeta(t *testing.T) {
	for sql, want := range map[string]bool{
		`select 1`:                          false,
		`select '\'`:                        false, // a backslash inside a standard string
		`select 'a' \! id`:                  true,
		"select 1;\n\\! id":                 true,
		`select E'it\'s' \! id --'`:         true, // E-strings take backslash escapes
		`select E'it\'s ok'`:                false,
		`select $$ \! id $$`:                false,
		`select 1 -- \! id`:                 false,
		`select "a\b" from t`:               false,
		`select 1 /* \! id */`:              false,
		`select x FROM t WHERE nameE'\'' x`: false, // not an E-string: nameE is an identifier
	} {
		if _, got := scanSQL(sql); got != want {
			t.Errorf("%q: meta %v, want %v", sql, got, want)
		}
	}
}

func TestReadOnlyRefused(t *testing.T) {
	for sql, want := range map[string]string{
		"select 1":                             "",
		"commit; delete from users":            "COMMIT",
		"select 1; -- x\nEND":                  "END",
		"/* hi */ set transaction read write":  "SET",
		"copy t to program 'id'":               "COPY",
		"with x as (select 1) select * from x": "",
		"select 'commit'":                      "",
	} {
		if got := readOnlyRefused(splitSQL(sql)); got != want {
			t.Errorf("%q: %q, want %q", sql, got, want)
		}
	}
}
