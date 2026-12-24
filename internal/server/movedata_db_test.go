package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/protocol"
)

// moveFixture is a project from Dokploy with a running Postgres that has a volume at /data.
type moveFixture struct {
	*keptFixture
	mu     sync.Mutex
	loads  []string // what the agent was told to put in place: its kind and what it downloads
	fail   error
	saves  int // backups of the volume
	nosave error
	wait   chan struct{} // a load goes on once it is closed
}

func newMoveFixture(t *testing.T) *moveFixture {
	f := &moveFixture{keptFixture: newKeptFixture(t)}
	f.s.cfg.DataDir, f.s.cfg.PublicURL = t.TempDir(), "https://panel.example.com"
	nodeToken, hash := newToken("svn_")
	if err := f.store.SetNodeToken(t.Context(), *f.deployment.NodeID, hash); err != nil {
		t.Fatal(err)
	}
	download := func(up *protocol.Upload) {
		req := httptest.NewRequest(http.MethodGet, "/api/agent/uploads/"+up.ID, nil)
		req.Header.Set("Authorization", "Bearer "+nodeToken)
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req)
		f.loads = append(f.loads, rec.Body.String())
	}
	fakeAgent(t, f.s, *f.deployment.NodeID, func(kind string, payload json.RawMessage) (any, error) {
		if f.wait != nil && kind == protocol.RequestImportDB {
			<-f.wait
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch kind {
		case protocol.RequestImportDB:
			var req protocol.ImportDBRequest
			_ = json.Unmarshal(payload, &req)
			download(req.Upload)
			return protocol.ImportDBResult{Counts: []protocol.ImportCount{{Name: "public.users", Source: -1, Target: 3}}}, f.fail
		case protocol.RequestVolumeRestore:
			var req protocol.VolumeRestoreRequest
			_ = json.Unmarshal(payload, &req)
			download(req.Upload)
			return struct{}{}, f.fail
		case protocol.RequestVolumeBackup:
			f.saves++
			return protocol.VolumeBackupResult{}, f.nosave
		}
		return struct{}{}, nil
	})
	f.takesUploads()
	m := &Migration{ProjectID: f.project.ID, Source: sourceDokploy, SourceURL: "https://dokploy.example.com", SourceProjectID: "p", SourceProjectName: "Shop",
		Environments: []MigrationEnv{{SourceID: "e", Name: "production", EnvironmentID: f.env.ID, Copies: []MigrationCopy{},
			Services: []MigrationService{{SourceID: "s", ServiceID: f.service.ID, Name: "It's db", Kind: "database", Engine: "postgres", Container: "shop-db-a1b2c3", Volumes: []string{"/data"}}}}}}
	if err := f.store.CreateMigration(t.Context(), m, "key"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *keptFixture) takesUploads() {
	f.s.hub.mu.Lock()
	defer f.s.hub.mu.Unlock()
	c := f.s.hub.agents[*f.deployment.NodeID]
	c.features = append(c.features, protocol.FeatureUploads)
}

func (f *moveFixture) send(token, method, path, body string) (int, string) {
	req := httptest.NewRequest(method, "https://panel.example.com/api/move"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// moveCommandLine makes a command for all there is to copy.
func (f *keptFixture) moveCommandLine(t *testing.T) string {
	t.Helper()
	var out migrationCommand
	code, body := f.post(t, "panel.example.com", "/command", "{}")
	if err := json.Unmarshal([]byte(body), &out); err != nil || code != http.StatusCreated {
		t.Fatalf("command: %d %s", code, body)
	}
	return out.Command
}

// post calls a route of the move as its owner, at a name of the dashboard.
func (f *keptFixture) post(t *testing.T, host, path, body string) (int, string) {
	t.Helper()
	token, hash := newToken(tokenPrefix)
	if _, err := f.store.CreateAPIToken(t.Context(), f.owner.ID, "test", hash, token[:8]); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "https://"+host+"/api/v1/projects/"+f.project.ID.String()+"/migration"+path+"?environment="+f.env.ID.String(), strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// command makes one, and returns the token that fetches its script.
func (f *moveFixture) command(t *testing.T) string {
	t.Helper()
	line := f.moveCommandLine(t)
	before, rest, ok := strings.Cut(line, "Bearer ")
	token, after, _ := strings.Cut(rest, "'")
	if !ok || before != "curl -fsSL -H 'Authorization: " || after != " https://panel.example.com/api/move/script | $(command -v sudo) bash" {
		t.Fatalf("command: %s", line)
	}
	return token
}

// itemTokens are those of the database and of the volume in a script.
func itemTokens(t *testing.T, script string) (db, vol string) {
	t.Helper()
	for line := range strings.Lines(script) {
		f := strings.Fields(line)
		switch {
		case strings.HasPrefix(line, "database svm_"):
			db = f[1]
			if want := compose.ShellJoin([]string{"It's db", "shop-db-a1b2c3", "", "postgres"}); !strings.HasSuffix(strings.TrimSpace(line), want) {
				t.Errorf("%s, want it to end with %s", line, want)
			}
		case strings.HasPrefix(line, "volume svm_"):
			vol = f[1]
		}
	}
	if db == "" || vol == "" {
		t.Fatalf("no tokens in %s", script)
	}
	return db, vol
}

// now is how the move of the environment stands.
func (f *moveFixture) now(t *testing.T) *MigrationEnv {
	t.Helper()
	m, err := f.store.ProjectMigration(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	return m.env(f.env.ID)
}

func (f *moveFixture) copied(t *testing.T, path string) MigrationCopy {
	t.Helper()
	for range 200 {
		if c := *f.now(t).copyAt(f.service.ID, path); c.State == "done" || c.State == "failed" {
			return c
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the copy did not end")
	return MigrationCopy{}
}

func TestMoveData(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	old := f.command(t)
	token := f.command(t)
	refused := func(token string) bool {
		_, script := f.send(token, http.MethodGet, "/script", "")
		out, err := exec.Command("bash", "-c", script).CombinedOutput()
		return err != nil && strings.TrimSpace(string(out)) == moveRefused
	}
	if !refused(old) || !refused("svm_nothing") {
		t.Error("the command before this one still works")
	}
	if c := f.now(t).Command; c == nil || time.Until(c.ExpiresAt) < 59*time.Minute {
		t.Errorf("the command that is out: %+v", c)
	}
	// Until something has arrived the script is there again, for a sudo that is missing; only the last one sends.
	_, script := f.send(token, http.MethodGet, "/script", "")
	before, _ := itemTokens(t, script)
	code, script := f.send(token, http.MethodGet, "/script", "")
	if code != http.StatusOK {
		t.Fatalf("script: %d %s", code, script)
	}
	db, vol := itemTokens(t, script)
	if code, _ := f.send(before, http.MethodPut, "/data/00000", "x"); code != http.StatusGone {
		t.Errorf("two runs send at once: %d", code)
	}

	for _, wrong := range []string{"", token, "svm_nothing"} {
		if code, _ := f.send(wrong, http.MethodPut, "/data/00000", "x"); code != http.StatusGone {
			t.Errorf("a piece with %q: %d", wrong, code)
		}
	}
	// A piece may be sent again, and none may be left out.
	for _, piece := range []struct {
		path, body string
		want       int
	}{{"/data/00001", "x", http.StatusConflict}, {"/data/00000", "half", http.StatusNoContent}, {"/data/00000", "the dump", http.StatusNoContent}, {"/data/00001", "x", http.StatusConflict}} {
		if code, _ := f.send(db, http.MethodPut, piece.path, piece.body); code != piece.want {
			t.Errorf("%s: %d, want %d", piece.path, code, piece.want)
		}
	}
	if code, _ := f.send(db, http.MethodPost, "/done", "count\tpublic.users\t5\ncount\tpublic.gone\t2\nwarn\tsomething stays\npieces\t1\n"); code != http.StatusNoContent {
		t.Errorf("done: %d", code)
	}
	want := []protocol.ImportCount{{Name: "public.gone", Source: 2, Target: -1}, {Name: "public.users", Source: 5, Target: 3}}
	if c := f.copied(t, ""); c.State != "done" || !slices.Equal(c.Counts, want) || !slices.Equal(c.Warnings, []string{"something stays"}) {
		t.Errorf("the database: %+v", c)
	}
	if !refused(token) {
		t.Error("the script is given out after it has begun")
	}
	if f.now(t).Command == nil {
		t.Error("nothing says that the volume is still to come")
	}
	if code, _ := f.send(db, http.MethodPut, "/data/00000", "again"); code != http.StatusGone {
		t.Errorf("a token takes data in twice: %d", code)
	}

	f.send(vol, http.MethodPut, "/data/00000", "the files")
	f.send(vol, http.MethodPost, "/done", "pieces\t1\n")
	if c := f.copied(t, "/data"); c.State != "done" {
		t.Errorf("the volume: %+v", c)
	}
	if c := f.now(t).Command; c != nil {
		t.Errorf("all of it is here, and the command is waited for: %+v", c)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.loads, []string{"the dump", "the files"}) {
		t.Errorf("the agent got %q", f.loads)
	}
	time.Sleep(100 * time.Millisecond)
	if left, _ := os.ReadDir(f.s.moveDir()); len(left) > 0 {
		t.Errorf("%d files stay on the server", len(left))
	}
}

// What did not arrive whole is never put in place, and says why.
func TestMoveDataFails(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	_, script := f.send(f.command(t), http.MethodGet, "/script", "")
	db, vol := itemTokens(t, script)
	f.send(db, http.MethodPut, "/data/00000", "half a dump")
	f.send(db, http.MethodPost, "/done", "failed\tpg_dump: error: connection lost\n")
	if c := f.copied(t, ""); c.State != "failed" || c.Error != "Pg_dump: error: connection lost" {
		t.Errorf("the database: %+v", c)
	}
	f.send(vol, http.MethodPut, "/data/00000", "x")
	f.send(vol, http.MethodPost, "/done", "pieces\t2\n")
	if c := f.copied(t, "/data"); c.State != "failed" || c.Error != "Not all of it arrived" {
		t.Errorf("the volume: %+v", c)
	}
	f.mu.Lock()
	if len(f.loads) > 0 {
		t.Errorf("the agent was told to load %q", f.loads)
	}
	f.fail = errors.New("the disk is full")
	f.mu.Unlock()

	_, script = f.send(f.command(t), http.MethodGet, "/script", "")
	db, _ = itemTokens(t, script)
	f.send(db, http.MethodPut, "/data/00000", "a dump")
	f.send(db, http.MethodPost, "/done", "pieces\t1\n")
	if c := f.copied(t, ""); c.State != "failed" || c.Error != "The disk is full. The database may hold only a part of the data now: its backup from before the copy can be restored" {
		t.Errorf("the database: %+v", c)
	}
}

// A failure that changed nothing does not speak of a backup.
func TestMoveDataUntouched(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	f.fail = errors.New(protocol.ImportUntouched + "no room")
	_, script := f.send(f.command(t), http.MethodGet, "/script", "")
	db, _ := itemTokens(t, script)
	f.send(db, http.MethodPut, "/data/00000", "a dump")
	f.send(db, http.MethodPost, "/done", "pieces\t1\n")
	if c := f.copied(t, ""); c.State != "failed" || c.Error != "Nothing was changed: no room" {
		t.Errorf("the database: %+v", c)
	}
}

// A volume that had a server is backed up first, also when its app is stopped; without the backup it stays.
func TestMovedVolumeIsBackedUp(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	f.exec(t, `UPDATE deployments SET status='removed' WHERE id=$1`, f.deployment.ID)
	fill := func() MigrationCopy {
		_, script := f.send(f.command(t), http.MethodGet, "/script", "")
		_, vol := itemTokens(t, script)
		f.send(vol, http.MethodPut, "/data/00000", "the files")
		f.send(vol, http.MethodPost, "/done", "pieces\t1\n")
		return f.copied(t, "/data")
	}
	if c := fill(); c.State != "done" || f.saves != 1 {
		t.Errorf("a stopped app: %+v, %d backups", c, f.saves)
	}
	f.nosave = errors.New("no room")
	f.exec(t, `UPDATE migrations SET doc = jsonb_set(doc, '{0,copies}', '[]')`)
	if c := fill(); c.State != "failed" || !strings.Contains(c.Error, "nothing was copied: no room") || len(f.loads) != 1 {
		t.Errorf("without a backup: %+v, loaded %q", c, f.loads)
	}
	// One that never had a server holds nothing.
	f.exec(t, `UPDATE volumes SET node_id=NULL WHERE id=$1`, f.volume.ID)
	f.exec(t, `UPDATE migrations SET doc = jsonb_set(doc, '{0,copies}', '[]')`)
	if c := fill(); c.State != "done" || f.saves != 2 {
		t.Errorf("a new volume: %+v, %d backups", c, f.saves)
	}
}

// A new command takes the place of one that was broken off, but not of a load.
func TestMoveCommandAgain(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	f.wait = make(chan struct{})
	_, script := f.send(f.command(t), http.MethodGet, "/script", "")
	db, vol := itemTokens(t, script)
	f.send(db, http.MethodPut, "/data/00000", "half")
	if c := f.now(t).copyAt(f.service.ID, ""); c.State != "running" {
		t.Fatalf("the first piece: %+v", c)
	}
	token := f.command(t)
	if c := f.copied(t, ""); c.State != "failed" || c.Error != "A newer command took its place" {
		t.Errorf("the one before: %+v", c)
	}
	if len(f.now(t).Copies) != 1 {
		t.Errorf("what had not begun is said to have failed: %+v", f.now(t).Copies)
	}
	for _, old := range []string{db, vol} {
		if code, _ := f.send(old, http.MethodPut, "/data/00000", "x"); code != http.StatusGone {
			t.Errorf("the one before still sends: %d", code)
		}
	}
	if f.now(t).Command == nil {
		t.Error("the end of the one before took the new one off")
	}
	_, script = f.send(token, http.MethodGet, "/script", "")
	db, _ = itemTokens(t, script)
	f.send(db, http.MethodPut, "/data/00000", "whole")
	f.send(db, http.MethodPost, "/done", "pieces\t1\n")
	for path, says := range map[string]string{"/command": "is being put in place", "/finish": "wait for the copy of It's db to finish"} {
		if code, body := f.post(t, "panel.example.com", path, "{}"); code != http.StatusConflict || !strings.Contains(body, says) {
			t.Errorf("%s while it loads: %d %s", path, code, body)
		}
	}
	close(f.wait)
	if c := f.copied(t, ""); c.State != "done" {
		t.Errorf("the new one: %+v", c)
	}
}

// The last copy, made again after everything was here, and broken off: what it did not get to is not here as
// it is on Dokploy now, and does not look like it.
func TestMoveBrokenOffLeavesTheRest(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	_, script := f.send(f.command(t), http.MethodGet, "/script", "")
	db, vol := itemTokens(t, script)
	for path, token := range map[string]string{"": db, "/data": vol} {
		f.send(token, http.MethodPut, "/data/00000", "first")
		f.send(token, http.MethodPost, "/done", "pieces\t1\n")
		if c := f.copied(t, path); c.State != "done" {
			t.Fatalf("the first copy: %+v", c)
		}
	}
	_, script = f.send(f.command(t), http.MethodGet, "/script", "")
	if n := len(f.now(t).Copies); n != 2 {
		t.Errorf("a command that has sent nothing yet leaves %d copies of 2", n)
	}
	db, _ = itemTokens(t, script)
	f.send(db, http.MethodPut, "/data/00000", "half")
	f.s.recoverMigrations(t.Context())
	if c := f.now(t).Copies; len(c) != 1 || c[0].Path != "" || c[0].State != "failed" {
		t.Errorf("after the second broke off: %+v", c)
	}
}

// A connection that hangs in the middle of a piece does not hold up the command that takes its place.
func TestMoveCommandAfterHanging(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	srv := httptest.NewServer(f.mux)
	defer srv.Close()
	_, script := f.send(f.command(t), http.MethodGet, "/script", "")
	db, _ := itemTokens(t, script)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "PUT /api/move/data/0 HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 1000\r\n\r\nhalf", db)
	for i := 0; f.now(t).copyAt(f.service.ID, "").State != "running"; i++ {
		if i > 200 {
			t.Fatal("the piece did not begin")
		}
		time.Sleep(20 * time.Millisecond)
	}
	start := time.Now()
	f.command(t)
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the new command took %s", took)
	}
	if c := f.copied(t, ""); c.Error != "A newer command took its place" {
		t.Errorf("the one before: %+v", c)
	}
}

// Once the move is finished, nothing of its commands replaces anything.
func TestMoveFinishedTakesNothing(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	token := f.command(t)
	_, script := f.send(token, http.MethodGet, "/script", "")
	db, _ := itemTokens(t, script)
	it := f.s.sends.item(db)
	if code, body := f.post(t, "panel.example.com", "/finish", ""); code != http.StatusOK {
		t.Fatalf("finish: %d %s", code, body)
	}
	if code, _ := f.send(db, http.MethodPut, "/data/00000", "x"); code != http.StatusGone {
		t.Errorf("a piece: %d", code)
	}
	if f.now(t).Command != nil {
		t.Error("a command is waited for")
	}
	if err := f.s.recordMove(it, func(*MigrationCopy) {}); err == nil {
		t.Error("a copy begins")
	}
	it.id = "x"
	if _, err := writePiece(f.s.moveFile("x"), 0, strings.NewReader("a dump")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.loadMoved(t.Context(), it, moveReport{}); err == nil || !strings.Contains(err.Error(), "is finished") {
		t.Errorf("loaded: %v", err)
	}
}

// The command leads to the installation, whatever address the dashboard was opened at.
func TestMoveCommandAddress(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	f.s.cfg.PublicURL = ""
	f.s.doorNow.Store(&doorSetting{Kind: doorCloudflare, Private: &domainPair{Panel: "k7f3q.servera.run", Base: "k7f3q.servera.run"}})
	const local = "k7f3q.servera.run.localhost"
	if got := f.s.requestURL(&http.Request{Host: local}); got != "http://"+local {
		t.Fatalf("the test's address is not local: %s", got)
	}
	code, body := f.post(t, local, "/command", "{}")
	if code != http.StatusCreated || strings.Contains(body, "localhost") || !strings.Contains(body, f.s.publicURL()+"/api/move/script") {
		t.Errorf("%d %s", code, body)
	}
	if strings.Contains(f.s.sends.list[0].url, "localhost") {
		t.Errorf("the script sends to %s", f.s.sends.list[0].url)
	}
}

// A restart leaves nothing of a copy: neither its files nor a command that is waited for.
func TestRestartEndsMoves(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t)
	_, script := f.send(f.command(t), http.MethodGet, "/script", "")
	db, _ := itemTokens(t, script)
	f.send(db, http.MethodPut, "/data/00000", "half")
	if left, _ := os.ReadDir(f.s.moveDir()); len(left) != 1 {
		t.Fatalf("%d files", len(left))
	}
	f.s.recoverMigrations(t.Context())
	if _, err := os.Stat(f.s.moveDir()); !os.IsNotExist(err) {
		t.Errorf("what had arrived stays: %v", err)
	}
	if e := f.now(t); e.Command != nil || e.copyAt(f.service.ID, "").State != "failed" {
		t.Errorf("%+v", e)
	}
}

// A token that asks is asked before a command that replaces volumes, by their names.
func TestAskMoveVolumes(t *testing.T) {
	t.Parallel()
	f := newAskFixture(t)
	f.s.cfg.PublicURL = "https://panel.example.com"
	m := &Migration{ProjectID: f.project.ID, Source: sourceDokploy, SourceProjectID: "p", Environments: []MigrationEnv{{EnvironmentID: f.env.ID, Name: "production", Copies: []MigrationCopy{},
		Services: []MigrationService{{ServiceID: f.files.ID, Name: "files", Kind: "app", Container: "files", Volumes: []string{"/data"}}, {ServiceID: f.service.ID, Name: "postgres", Kind: "database", Container: "db", Engine: "postgres"}}}}}
	if err := f.store.CreateMigration(t.Context(), m, ""); err != nil {
		t.Fatal(err)
	}
	path := "/projects/" + f.project.ID.String() + "/migration/command?environment=" + f.env.ID.String()
	only := `{"serviceIds":["` + f.files.ID.String() + `"]}`
	if a := f.call(t, f.asking, http.MethodPost, path, only); a.code != http.StatusCreated {
		t.Errorf("a volume that never had a server: %d %s", a.code, a.body)
	}
	f.exec(t, `UPDATE volumes SET node_id=$2 WHERE service_id=$1`, f.files.ID, f.deployment.NodeID)
	a := f.call(t, f.asking, http.MethodPost, path, only)
	if !a.waits() || !strings.Contains(a.body, "files (/data)") || strings.Contains(a.body, "postgres") {
		t.Errorf("a volume: %d %s", a.code, a.body)
	}
	if a := f.call(t, f.asking, http.MethodPost, path, `{}`); !a.waits() || !strings.Contains(a.body, "files (/data)") || !strings.Contains(a.body, "postgres") {
		t.Errorf("all of it: %d %s", a.code, a.body)
	}
}

func TestWritePiece(t *testing.T) {
	t.Parallel()
	name := t.TempDir() + "/x"
	for _, p := range []struct {
		at   int64
		body string
		want int64
	}{{0, "aaaa", 4}, {4, "bbbb", 8}, {4, "bb", 6}} { // the last one is sent again, and is shorter
		if n, err := writePiece(name, p.at, strings.NewReader(p.body)); err != nil || n != p.want {
			t.Errorf("%+v: %d %v", p, n, err)
		}
	}
	f, _ := os.Open(name)
	defer f.Close()
	if got, _ := io.ReadAll(f); string(got) != "aaaabb" {
		t.Errorf("%q", got)
	}
}
