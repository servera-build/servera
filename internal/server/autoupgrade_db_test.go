package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/wire"
)

// answeringAgent connects a node to the hub with an agent that answers every request with answer.
func answeringAgent(t *testing.T, h *Hub, node uuid.UUID, features []string, answer func(kind string) (any, error)) {
	t.Helper()
	ctx := t.Context()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := wire.New(ws)
		for {
			env, err := conn.Recv(ctx)
			if err != nil {
				return
			}
			var req protocol.Request
			_ = json.Unmarshal(env.Data, &req)
			res := protocol.Result{OK: true}
			if data, err := answer(req.Kind); err != nil {
				res = protocol.Result{Error: err.Error()}
			} else if data != nil {
				res.Data, _ = json.Marshal(data)
			}
			if conn.Send(ctx, protocol.TypeResult, env.ID, res) != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	ws, _, err := websocket.Dial(ctx, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	ac := &agentConn{nodeID: node, features: features, conn: wire.New(ws), pending: map[string]*pendingRequest{}}
	h.mu.Lock()
	h.agents[node] = ac
	h.mu.Unlock()
	go func() {
		for {
			env, err := ac.conn.Recv(ctx)
			if err != nil {
				return
			}
			var res protocol.Result
			_ = json.Unmarshal(env.Data, &res)
			if p := ac.take(env.ID); p != nil {
				p.done <- res
			}
		}
	}()
}

// autoFixture is an installation on v0.4.2 whose own server's agent is connected, with v0.4.3 out.
type autoFixture struct {
	s  *Server
	cp Node

	mu      sync.Mutex
	started int                    // upgraders started
	fail    error                  // what starting one answers
	status  protocol.UpgradeStatus // what the upgrader last reported
}

func (f *autoFixture) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *autoFixture) starts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started
}

func newAutoFixture(t *testing.T) *autoFixture {
	t.Helper()
	d := strings.Repeat("a", 64)
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "server ghcr.io/acme/servera-server@sha256:"+d+"\nagent ghcr.io/acme/servera-agent@sha256:"+d+"\n")
	}))
	t.Cleanup(feed.Close)
	store := newTestStore(t)
	f := &autoFixture{s: &Server{store: store, log: slog.New(slog.DiscardHandler), gitHTTP: feed.Client(),
		cfg: Config{Version: "v0.4.2", UpdateCheck: true, BootstrapNodeName: "cp"}}}
	f.s.hub = newHub(f.s)
	f.s.updates.releases = []Release{{Version: "v0.4.3", ImagesURL: feed.URL}, {Version: "v0.4.2", ImagesURL: feed.URL}}
	f.s.updates.latest = &f.s.updates.releases[0]
	var err error
	if f.cp, err = store.CreateNode(t.Context(), "cp", []byte("cp"), true); err != nil {
		t.Fatal(err)
	}
	answeringAgent(t, f.s.hub, f.cp.ID, []string{protocol.FeatureUpgrader}, func(kind string) (any, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if kind == protocol.RequestUpgradeStatus {
			return f.status, nil
		}
		if f.fail != nil {
			return nil, f.fail
		}
		f.started++
		return nil, nil
	})
	return f
}

func (f *autoFixture) plan(t *testing.T) UpgradePlan {
	t.Helper()
	var p UpgradePlan
	if err := f.s.store.GetSetting(t.Context(), upgradePlanKey, &p); err != nil && !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	return p
}

func (f *autoFixture) turnOn(t *testing.T, a autoUpgrade) {
	t.Helper()
	if err := f.s.store.SetSetting(t.Context(), autoUpgradeKey, a); err != nil {
		t.Fatal(err)
	}
}

func (f *autoFixture) look(t *testing.T, at time.Time) {
	t.Helper()
	if err := f.s.upgradeIfDue(t.Context(), at); err != nil {
		t.Fatal(err)
	}
}

var (
	noon  = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	night = time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
)

// Off by default, only inside the window, and each release once (ADR 0104).
func TestUpdatesByItselfInItsWindow(t *testing.T) {
	t.Parallel()
	f := newAutoFixture(t)
	ctx := t.Context()
	f.look(t, night)
	if f.starts() != 0 || f.s.autoUpgradeInfo(ctx) != nil {
		t.Fatal("it is on without having been turned on")
	}
	f.turnOn(t, autoUpgrade{Window: &model.UpdateWindow{StartHour: 2, EndHour: 5}})
	if i := f.s.autoUpgradeInfo(ctx); i == nil || i.Next != "v0.4.3" || i.Asks != "" {
		t.Fatalf("what it would take: %+v", i)
	}
	f.look(t, noon)
	if f.starts() != 0 {
		t.Fatal("outside its window")
	}
	f.look(t, night)
	if p := f.plan(t); f.starts() != 1 || p.Phase != planServera || p.Version != "v0.4.3" || p.From != "v0.4.2" || !p.Auto {
		t.Fatalf("inside its window: %d started, plan %+v", f.starts(), p)
	}
	if i := f.s.autoUpgradeInfo(ctx); i == nil || i.Next != "" {
		t.Errorf("a release already gone for is still next: %+v", i)
	}
	f.s.savePlan(ctx, UpgradePlan{Version: "v0.4.3", Phase: planFailed})
	f.look(t, night.Add(time.Hour))
	if f.starts() != 1 {
		t.Error("a release that failed was tried again")
	}
}

// What only has to wait is looked at again: nothing is marked as tried.
func TestUpdatesByItselfWaits(t *testing.T) {
	t.Parallel()
	f := newAutoFixture(t)
	ctx := t.Context()
	f.turnOn(t, autoUpgrade{Window: &model.UpdateWindow{}})

	f.s.savePlan(ctx, UpgradePlan{Version: "v0.4.3", Phase: planServers})
	f.look(t, night)
	if f.starts() != 0 {
		t.Fatal("a second upgrade while one is under way")
	}
	f.s.savePlan(ctx, UpgradePlan{Version: "v0.4.2", Phase: planDone})

	_, ws, err := f.s.store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	p, env, err := f.s.store.CreateProject(ctx, ws.ID, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := f.s.store.CreateService(ctx, NewService{ProjectID: p.ID, Name: "web", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	dep := Deployment{ServiceID: sv.ID, EnvironmentID: env.ID, Trigger: "manual"}
	if err := f.s.store.CreateDeployment(ctx, &dep); err != nil {
		t.Fatal(err)
	}
	f.look(t, night)
	if f.starts() != 0 {
		t.Fatal("it restarted a deploy on its way")
	}
	// One that waits for a server that stays away does not stop updates for ever.
	if _, err := f.s.store.db.Exec(ctx, `UPDATE deployments SET status='deploying', created_at=now() - interval '2 days' WHERE id=$1`, dep.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := f.s.store.DeploysInProgress(ctx); n != 0 || err != nil {
		t.Errorf("a deployment from the day before yesterday counts: %d (%v)", n, err)
	}
	if _, err := f.s.store.db.Exec(ctx, `UPDATE deployments SET status='failed' WHERE id=$1`, dep.ID); err != nil {
		t.Fatal(err)
	}

	// What a restart would break off, one at a time; the button says what it is.
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.s.store.db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	key := sv.ID.String() + "/" + env.ID.String()
	backup, err := f.s.store.CreateBackup(ctx, sv.ID, env.ID, "logical", "schedule")
	if err != nil {
		t.Fatal(err)
	}
	finish := func() { exec(`UPDATE backups SET status='succeeded', finished_at=now() WHERE id=$1`, backup.ID) }
	finish()
	rebuild := uuid.New()
	exec(`INSERT INTO rebuilds (id, service_id, environment_id, status) VALUES ($1,$2,$3,'finished')`, rebuild, sv.ID, env.ID)
	m := &Migration{ProjectID: p.ID, Source: sourceRailway, SourceProjectID: "r", SourceProjectName: "shop", Environments: []MigrationEnv{{Name: "production", EnvironmentID: env.ID, Copies: []MigrationCopy{{ServiceID: sv.ID, State: "done"}}}}}
	if err := f.s.store.CreateMigration(ctx, m, "token"); err != nil {
		t.Fatal(err)
	}
	copying := func(state string) func() {
		return func() {
			if _, err := f.s.store.UpdateMigration(ctx, p.ID, func(m *Migration) error { m.Environments[0].Copies[0].State = state; return nil }); err != nil {
				t.Fatal(err)
			}
		}
	}
	ran := func(ago time.Duration, status string) {
		exec(`INSERT INTO cron_runs (id, service_id, environment_id, trigger, status, started_at) VALUES ($1,$2,$3,'schedule',$4,now()-$5::interval)`,
			uuid.New(), sv.ID, env.ID, status, ago.String())
	}
	noRuns := func() { exec(`DELETE FROM cron_runs`) }
	for _, c := range []struct {
		starts, ends func()
		says         string
	}{
		{func() { exec(`UPDATE backups SET status='running' WHERE id=$1`, backup.ID) }, finish, "the backup of web"},
		{func() { exec(`UPDATE rebuilds SET status='running' WHERE id=$1`, rebuild) }, func() { exec(`UPDATE rebuilds SET status='finished' WHERE id=$1`, rebuild) }, "the rebuild of web"},
		{func() { exec(`UPDATE deployments SET status='moving' WHERE id=$1`, dep.ID) }, func() { exec(`UPDATE deployments SET status='failed' WHERE id=$1`, dep.ID) }, "the move of web to another server"},
		{copying("running"), copying("done"), "the move of shop from Railway"},
		{func() { f.s.restores.by = map[string]*RestoreState{key: {Kind: "moment"}} }, func() { f.s.restores.by = nil }, "the restore of web"},
		{func() { f.s.restores.by = map[string]*RestoreState{key: {Kind: "import"}} }, func() { f.s.restores.by = nil }, "the import into web"},
		{func() { now := time.Now(); f.s.ownBackup.Store(&now) }, func() { f.s.ownBackup.Store(nil) }, "the backup of Servera itself"},
		{func() {
			ran(5*time.Minute, cronRunning)
			ran(time.Hour, cronSucceeded)
			ran(7*time.Minute, cronSkipped)
		}, noRuns, "the run of web"},
	} {
		c.starts()
		f.look(t, night)
		if under, err := f.s.brokenOff(ctx); err != nil || len(under) != 1 || under[0] != c.says || f.starts() != 0 {
			t.Errorf("%s: it says %q (%v), %d started", c.says, under, err, f.starts())
		}
		w := httptest.NewRecorder()
		if !f.s.waitsForWork(w, httptest.NewRequest(http.MethodPost, "/", nil)) || w.Code != http.StatusConflict || !strings.Contains(strings.ToLower(w.Body.String()), strings.ToLower(c.says)+" is still running") {
			t.Errorf("the button during %s: %d %s", c.says, w.Code, w.Body)
		}
		c.ends()
		if under, err := f.s.brokenOff(ctx); err != nil || len(under) != 0 {
			t.Fatalf("after %s: %q %v", c.says, under, err)
		}
	}
	// What would hold updates back for ever does not: a job that takes hours, and one that is on its
	// next run within minutes.
	for _, runs := range [][2]time.Duration{{time.Hour, 25 * time.Hour}, {30 * time.Second, 90 * time.Second}} {
		ran(runs[0], cronRunning)
		ran(runs[1], cronFailed)
		if under, err := f.s.brokenOff(ctx); err != nil || len(under) != 0 {
			t.Errorf("runs from %v ago hold an update back: %q %v", runs, under, err)
		}
		noRuns()
	}
	// Nor does a rebuild whose server went away while it switched.
	exec(`UPDATE rebuilds SET status='running', step='switching', updated_at=now() - interval '20 minutes' WHERE id=$1`, rebuild)
	if under, err := f.s.brokenOff(ctx); err != nil || len(under) != 1 {
		t.Errorf("a rebuild that switches: %q %v", under, err)
	}
	exec(`UPDATE rebuilds SET updated_at=now() - interval '40 minutes' WHERE id=$1`, rebuild)
	if under, err := f.s.brokenOff(ctx); err != nil || len(under) != 0 {
		t.Errorf("a rebuild that waits for its server holds an update back: %q %v", under, err)
	}
	exec(`UPDATE rebuilds SET status='finished', step='' WHERE id=$1`, rebuild)

	f.s.updates.releases[0].Notes = "### Upgrade notes\n\n- Save your keys first.\n"
	f.look(t, night)
	if i := f.s.autoUpgradeInfo(ctx); f.starts() != 0 || i.Asks != "v0.4.3" || i.Next != "" {
		t.Fatalf("a release that asks for a person: %d started, %+v", f.starts(), i)
	}
	f.s.updates.releases[0].Notes = "### Upgrade notes\n\n- Nothing to do.\n"
	f.look(t, night)
	if f.starts() != 1 {
		t.Error("what it waited for is over, and it did not go on")
	}
}

// An upgrade that cannot start, or ends before it moved Servera, does not stay "under way".
func TestUpdatesByItselfSaysWhatFailed(t *testing.T) {
	t.Parallel()
	f := newAutoFixture(t)
	ctx := t.Context()
	f.turnOn(t, autoUpgrade{Window: &model.UpdateWindow{}})
	f.set(func() { f.fail = errors.New("pull the upgrader: no such host") })
	if err := f.s.upgradeIfDue(ctx, night); err == nil {
		t.Error("the failure was not reported")
	}
	if p := f.plan(t); p.Phase != planFailed || p.Detail != "pull the upgrader: no such host" || p.FinishedAt == nil || !p.Auto {
		t.Fatalf("plan %+v", p)
	}

	// Started, and then its images cannot be pulled: only the upgrader's report says so.
	begun := time.Now().UTC().Add(-time.Minute)
	f.s.savePlan(ctx, UpgradePlan{Version: "v0.4.3", From: "v0.4.2", StartedAt: begun, Phase: planServera})
	report := func(state string, at time.Time) {
		f.set(func() {
			f.status = protocol.UpgradeStatus{State: state, Version: "v0.4.3", Detail: "cannot pull it", UpdatedAt: at.Format(time.RFC3339), Running: state == "running"}
		})
		f.s.closeFailedPlan(ctx)
	}
	report("failed", begun.Add(-time.Hour))
	if p := f.plan(t); p.Phase != planServera {
		t.Fatalf("the report of the try before it ended it: %+v", p)
	}
	report("running", time.Now())
	if p := f.plan(t); p.Phase != planServera {
		t.Fatalf("it runs: %+v", p)
	}
	report("failed", time.Now())
	if p := f.plan(t); p.Phase != planFailed || p.Detail != "cannot pull it" || p.FinishedAt == nil {
		t.Fatalf("plan %+v", p)
	}
	f.s.savePlan(ctx, UpgradePlan{Version: "v0.4.3", From: "v0.4.2", StartedAt: time.Now().Add(-time.Hour), Phase: planServera})
	report("failed", time.Now().Add(-2*time.Hour))
	if p := f.plan(t); p.Phase != planFailed {
		t.Errorf("one that never said anything stays under way: %+v", p)
	}
}

// A server that is away is left behind, and the ones after it still get their turn.
func TestUpgradeNodesPassesOverOfflineServers(t *testing.T) {
	t.Parallel()
	f := newAutoFixture(t)
	ctx := t.Context()
	for _, name := range []string{"a", "b"} {
		if _, err := f.s.store.CreateNode(ctx, name, []byte(name), true); err != nil {
			t.Fatal(err)
		}
	}
	nodes, err := f.s.store.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var others []Node
	for _, n := range nodes {
		if n.ID != f.cp.ID {
			others = append(others, n)
		}
	}
	f.s.upgradeNodes(ctx, others, "ghcr.io/acme/servera-agent@sha256:"+strings.Repeat("a", 64))
	if d := f.s.nodeUp.done; len(d) != 2 || d[0].OK || d[1].OK || d[1].Detail != errOffline.Error() {
		t.Errorf("outcomes %+v", d)
	}
}

// The setting is an administrator's: with the password to turn it on, without it to turn it off.
func TestPutAutoUpgrade(t *testing.T) {
	t.Parallel()
	f := newAutoFixture(t)
	ctx := t.Context()
	u, _, err := f.s.store.CreateOwner(ctx, "owner@example.com", "Owner", hashPassword("correct horse battery"))
	if err != nil {
		t.Fatal(err)
	}
	f.s.accountLimiter = newLimiter(10, time.Minute)
	put := func(kind, body string) int {
		r := httptest.NewRequest(http.MethodPut, "/api/v1/system/upgrade/auto", strings.NewReader(body))
		r = r.WithContext(context.WithValue(ctx, userKey, &Principal{Kind: kind, UserID: u.ID}))
		w := httptest.NewRecorder()
		f.s.putAutoUpgrade(w, r)
		return w.Code
	}
	window := `{"window":{"startHour":2,"endHour":5,"days":[0]},"password":"correct horse battery"}`
	if c := put("token", window); c != http.StatusForbidden {
		t.Errorf("an API token: %d", c)
	}
	if c := put("session", strings.Replace(window, "correct", "wrong", 1)); c != http.StatusUnprocessableEntity {
		t.Errorf("a wrong password: %d", c)
	}
	if c := put("session", strings.Replace(window, "[0]", "[7]", 1)); c != http.StatusUnprocessableEntity {
		t.Errorf("a day that is none: %d", c)
	}
	if f.s.autoUpgradeInfo(ctx) != nil {
		t.Fatal("it was turned on without the password")
	}
	if c := put("session", window); c != http.StatusNoContent {
		t.Fatalf("on: %d", c)
	}
	if i := f.s.autoUpgradeInfo(ctx); i == nil || i.Window.StartHour != 2 || len(i.Window.Days) != 1 {
		t.Fatalf("on: %+v", i)
	}
	f.turnOn(t, autoUpgrade{Window: &model.UpdateWindow{StartHour: 2, EndHour: 5}, Tried: "v0.4.3"})
	if c := put("session", `{}`); c != http.StatusNoContent || f.s.autoUpgradeInfo(ctx) != nil {
		t.Errorf("off: %d", c)
	}
	if c := put("session", window); c != http.StatusNoContent {
		t.Fatalf("on again: %d", c)
	}
	if i := f.s.autoUpgradeInfo(ctx); i == nil || i.Next != "v0.4.3" {
		t.Errorf("turned on again, the release it failed at gets another try: %+v", i)
	}
}

// Two presses, or a press as the window opens, start one update; and what the second try runs into does
// not end the first.
func TestOneUpdateAtATime(t *testing.T) {
	t.Parallel()
	f := newAutoFixture(t)
	ctx := t.Context()
	u, _, err := f.s.store.CreateOwner(ctx, "owner@example.com", "Owner", hashPassword("correct horse battery"))
	if err != nil {
		t.Fatal(err)
	}
	f.s.accountLimiter = newLimiter(10, time.Minute)
	f.turnOn(t, autoUpgrade{Window: &model.UpdateWindow{}})
	// All have read the release's images before the first goes on.
	var read sync.WaitGroup
	read.Add(4)
	var reads atomic.Int32
	images := f.s.updates.releases[0].ImagesURL
	together := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) <= 4 {
			read.Done()
		}
		read.Wait()
		res, err := http.Get(images)
		if err != nil {
			return
		}
		defer res.Body.Close()
		_, _ = io.Copy(w, res.Body)
	}))
	t.Cleanup(together.Close)
	f.s.updates.releases[0].ImagesURL = together.URL
	var wg sync.WaitGroup
	codes := make(chan int, 4)
	for range 4 {
		wg.Go(func() {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/system/upgrade", strings.NewReader(`{"version":"v0.4.3","password":"correct horse battery"}`))
			w := httptest.NewRecorder()
			f.s.startUpgrade(w, r.WithContext(context.WithValue(ctx, userKey, &Principal{Kind: "session", UserID: u.ID})))
			codes <- w.Code
		})
	}
	wg.Go(func() { f.look(t, night) })
	wg.Wait()
	close(codes)
	accepted := 0
	for c := range codes {
		if c == http.StatusAccepted {
			accepted++
		} else if c != http.StatusConflict {
			t.Errorf("answered %d", c)
		}
	}
	for range 100 {
		if f.starts() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if p := f.plan(t); f.starts() != 1 || accepted > 1 || p.Phase != planServera {
		t.Fatalf("%d started, %d accepted, plan %+v", f.starts(), accepted, p)
	}

	f.set(func() { f.fail = errors.New("an update is already running") })
	late := UpgradePlan{Version: "v0.4.3", StartedAt: time.Now().Add(-time.Minute), Phase: planServera}
	if err := f.s.runUpgrader(ctx, f.cp.ID, late, "", ""); err == nil {
		t.Error("the refusal was not reported")
	}
	if p := f.plan(t); p.Phase != planServera {
		t.Errorf("it ended the update that runs: %+v", p)
	}
}
