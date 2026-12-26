package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/protocol"
)

// Every route named as long work exists: a renamed one would start work the move then breaks off.
func TestLongWorkRoutesExist(t *testing.T) {
	have := map[string]bool{}
	for _, r := range declaredRoutes {
		have[r.Method+" "+r.Path] = true
	}
	for r := range longWork {
		if !have[r] {
			t.Errorf("no route %s", r)
		}
	}
}

func TestNothingLongStartsWhileHeld(t *testing.T) {
	s := &Server{}
	long := route{Method: http.MethodPost, Path: "/services/{serviceID}/backups"}
	end, ok := s.beginLong(httptest.NewRecorder(), long)
	if !ok || s.longRequests.Load() != 1 {
		t.Fatal("refused, or not counted, while nothing moves")
	}
	end()
	s.holdUntil.Store(time.Now().Add(time.Minute).UnixNano())
	w := httptest.NewRecorder()
	if _, ok := s.beginLong(w, long); ok || w.Code != http.StatusConflict || s.longRequests.Load() != 0 {
		t.Fatalf("started while held: %d, %d", w.Code, s.longRequests.Load())
	}
	if _, ok := s.beginLong(httptest.NewRecorder(), route{Method: http.MethodPatch, Path: "/services/{serviceID}"}); !ok {
		t.Fatal("an ordinary change was refused")
	}
	s.holdUntil.Store(time.Now().Add(-time.Second).UnixNano())
	if s.held() {
		t.Fatal("still held after the mover went silent")
	}
}

// The mover's go-ahead and a person's cancel cannot both win (ADR 0115).
func TestCancelOrSwitchNotBoth(t *testing.T) {
	st := newTestStore(t)
	ctx := t.Context()
	s := New(Config{Version: "v0.0.0-test"}, st.db.Pool, st.box, http.NotFoundHandler(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.homeNow.Store(&homeSetting{})
	owner, _, err := st.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	from, err := st.CreateNode(ctx, "small", []byte("a"), true)
	if err != nil {
		t.Fatal(err)
	}
	to, err := st.CreateNode(ctx, "big", []byte("b"), true)
	if err != nil {
		t.Fatal(err)
	}
	begin := func() {
		t.Helper()
		if err := st.SetSetting(ctx, settingHomeMove, homeMoveRecord{HomeMove: HomeMove{Attempt: "one", FromID: from.ID, ToID: to.ID, State: homeMoveRunning, Step: "check", UpdatedAt: time.Now()},
			Token: tokenSum("token"), Term: 1}); err != nil {
			t.Fatal(err)
		}
	}
	report := func(token string, in protocol.HomeMoverReport) (int, protocol.HomeMoverAnswer) {
		t.Helper()
		b, _ := json.Marshal(in)
		r := httptest.NewRequest(http.MethodPost, "/api/home/move", strings.NewReader(string(b)))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.homeMoverReport(w, r)
		var a protocol.HomeMoverAnswer
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		return w.Code, a
	}
	cancel := func() int {
		w := httptest.NewRecorder()
		s.cancelHomeMove(w, httptest.NewRequest(http.MethodPost, "/", nil).WithContext(context.WithValue(ctx, userKey, &Principal{Kind: "session", UserID: owner.ID})))
		return w.Code
	}
	state := func() HomeMove {
		t.Helper()
		m, _, err := s.homeMove(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return m.HomeMove
	}

	begin()
	if c, _ := report("wrong", protocol.HomeMoverReport{Attempt: "one", Step: "prepare"}); c != http.StatusGone {
		t.Fatalf("a wrong token: %d", c)
	}
	if c, _ := report("token", protocol.HomeMoverReport{Attempt: "two", Step: "prepare"}); c != http.StatusGone {
		t.Fatalf("another attempt: %d", c)
	}
	if c, a := report("token", protocol.HomeMoverReport{Attempt: "one", Step: "prepare", Detail: "Buckets", Percent: 40}); c != 200 || a.Cancelled {
		t.Fatalf("a report: %d %+v", c, a)
	}
	if m := state(); m.Detail != "Buckets" || m.Percent != 40 {
		t.Fatalf("%+v", m)
	}
	if !s.upgradeUnderWay(ctx) {
		t.Error("an update may start beside a move")
	}
	// Cancelled first: the mover is told, and does not get its go-ahead.
	if c := cancel(); c != http.StatusNoContent {
		t.Fatalf("cancel: %d", c)
	}
	if _, a := report("token", protocol.HomeMoverReport{Attempt: "one", Step: "hold", Hold: true}); !a.Cancelled || a.Held {
		t.Fatalf("after a cancel: %+v", a)
	}
	// Work under way: it waits, and can still be cancelled.
	begin()
	s.longRequests.Store(1)
	if _, a := report("token", protocol.HomeMoverReport{Attempt: "one", Step: "hold", Hold: true}); !a.Held || len(a.WaitsFor) != 1 {
		t.Fatalf("work under way: %+v", a)
	}
	if m := state(); m.Step != "hold" {
		t.Fatalf("step %q", m.Step)
	}
	s.longRequests.Store(0)
	// The go-ahead first: the cancel comes too late.
	if _, a := report("token", protocol.HomeMoverReport{Attempt: "one", Step: "hold", Hold: true}); !a.Held || len(a.WaitsFor) != 0 {
		t.Fatalf("nothing under way: %+v", a)
	}
	if c := cancel(); c != http.StatusConflict {
		t.Fatalf("a cancel after the go-ahead: %d", c)
	}
	if _, a := report("token", protocol.HomeMoverReport{Attempt: "one", Step: "switch", Error: "the line was cut"}); a.Cancelled {
		t.Fatalf("%+v", a)
	}
	if m := state(); m.State != homeMoveFailed || m.Error != "the line was cut" || s.held() {
		t.Fatalf("%+v, held %v", m, s.held())
	}

	// A mover that is gone for good does not keep updates away for ever.
	begin()
	if _, err := st.db.Exec(ctx, `UPDATE settings SET value = jsonb_set(value, '{updatedAt}', to_jsonb($2::text)) WHERE key = $1`, settingHomeMove, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	s.startedAt = time.Now().Add(-time.Hour)
	s.tendHomeMove(ctx)
	if m := state(); m.State != homeMoveFailed {
		t.Fatalf("a silent move: %+v", m)
	}
}

// After a move the old home's server leads on to the new one, whatever name or address a visitor or a
// server still has; the new one answers itself (ADR 0115).
func TestAFormerHomeLeadsToTheNewOne(t *testing.T) {
	st := newTestStore(t)
	ctx := t.Context()
	var nodes []Node
	for i, name := range []string{"small", "big", "third"} {
		n, err := st.CreateNode(ctx, name, hashToken(name), true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetNodeMesh(ctx, n.ID, fmt.Sprintf("%043d=", i+1), fmt.Sprintf("192.0.2.%d:51820", i+1)); err != nil {
			t.Fatal(err)
		}
		n, _ = st.GetNode(ctx, n.ID)
		nodes = append(nodes, n)
	}
	small, big, third := nodes[0], nodes[1], nodes[2]
	s := newDomainsServer(t, st, "panel.example.com", "apps.example.com")
	s.cfg.BootstrapNodeName, s.cfg.StorageAdminToken = "big", "token"
	if err := st.SetSetting(ctx, settingHome, homeSetting{Term: 1, From: &small.ID, Fresh: true}); err != nil {
		t.Fatal(err)
	}
	if !s.loadDomains(ctx) || !s.loadDoor(ctx) || !s.loadHome(ctx) {
		t.Fatal("settings not loaded")
	}
	if err := s.settleHome(ctx); err != nil {
		t.Fatal(err)
	}
	h := s.home()
	if h.Fresh || h.MovedAt == nil || h.TCPNode == nil || *h.TCPNode != small.ID || !slices.Equal(h.Former, []uuid.UUID{small.ID}) || !slices.Equal(h.Copies, []uuid.UUID{small.ID}) {
		t.Fatalf("%+v", h)
	}
	up := func(n Node, host string) string {
		t.Helper()
		ds, err := s.desiredState(ctx, n.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range ds.Routes {
			if r.Host == host {
				return strings.Join(r.Upstreams, ",")
			}
		}
		return ""
	}
	door := fmt.Sprintf("10.127.0.%d:%d", *big.MeshIndex, protocol.HomeDoorPort)
	for _, n := range []Node{small, third} {
		if got := up(n, "panel.example.com"); got != door {
			t.Errorf("the dashboard on %s leads to %q, want %q", n.Name, got, door)
		}
	}
	if got := up(big, "panel.example.com"); got == "" || got == door {
		t.Errorf("the dashboard on the home leads to %q", got)
	}
	for n, want := range map[*Node]string{&small: door, &big: "", &third: ""} {
		checks := ""
		if want != "" {
			checks = "192.0.2.2:80" // the home gets its certificates while names still lead to the old one
		}
		if ds, err := s.desiredState(ctx, n.ID); err != nil || ds.HomeDoor != want || ds.ChallengesTo != checks {
			t.Errorf("%s passes on to %q, checks to %q (%v), want %q and %q", n.Name, ds.HomeDoor, ds.ChallengesTo, err, want, checks)
		}
	}
	// A name may lead to all of them, so each knows where the others answer a certificate check. One behind a
	// router is no place for such a check, nor is one that is switched off.
	// They are asked on the mesh, where nobody else has their address.
	on := func(n Node) string { return fmt.Sprintf("10.127.0.%d:80", *n.MeshIndex) }
	peers := func(n Node) []string {
		t.Helper()
		ds, err := s.desiredState(ctx, n.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ds.EdgePeers
	}
	if got := peers(big); !slices.Equal(got, []string{on(small), on(third)}) {
		t.Errorf("the home asks %q", got)
	}
	if _, err := st.db.Pool.Exec(ctx, `UPDATE nodes SET public = false WHERE id = $1`, third.ID); err != nil {
		t.Fatal(err)
	}
	if got := peers(small); !slices.Equal(got, []string{on(big)}) {
		t.Errorf("beside a server behind a router: %q", got)
	}
	if _, err := st.db.Pool.Exec(ctx, `UPDATE nodes SET public = true, status = 'disabled' WHERE id = $1`, third.ID); err != nil {
		t.Fatal(err)
	}
	if got := peers(small); !slices.Equal(got, []string{on(big)}) {
		t.Errorf("beside a disabled server: %q", got)
	}
	if err := s.forgetFormerHome(ctx, small.ID); err != nil {
		t.Fatal(err)
	}
	if h := s.home(); h.TCPNode != nil || len(h.Former)+len(h.Copies) != 0 || h.Term != 1 {
		t.Fatalf("after removing the old server: %+v", h)
	}
}

// The new home ends a move by itself when the old server stays away. That server still comes back, and is
// told to go on. Until it is an ordinary one, nothing long starts (ADR 0115).
func TestAMoveWhoseOldServerComesBackLate(t *testing.T) {
	t.Parallel()
	s, small, big, _ := twoServers(t)
	st, ctx := s.store, t.Context()
	s.deployer = newDeployer(s)
	moved := time.Now().UTC()
	record := func(updated time.Time) {
		t.Helper()
		if err := st.SetSetting(ctx, settingHomeMove, homeMoveRecord{HomeMove: HomeMove{Attempt: "one", FromID: small.ID, FromName: "small", ToID: big.ID, ToName: "big", State: homeMoveRunning, Step: "start", UpdatedAt: updated},
			Token: tokenSum("token"), Term: 1}); err != nil {
			t.Fatal(err)
		}
	}
	set := func(h homeSetting) {
		t.Helper()
		if err := st.SetSetting(ctx, settingHome, h); err != nil || !s.loadHome(ctx) {
			t.Fatal(err)
		}
	}
	state := func() homeMoveRecord {
		t.Helper()
		m, _, err := s.homeMove(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	report := func(step string) protocol.HomeMoverAnswer {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/home/move", strings.NewReader(`{"attempt":"one","step":"`+step+`"}`))
		r.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		s.homeMoverReport(w, r)
		var a protocol.HomeMoverAnswer
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %v", step, w.Code, err)
		}
		return a
	}
	hold := func(want bool) {
		t.Helper()
		if err := s.holdUntilFollowed(ctx); err != nil || s.held() != want {
			t.Fatalf("held %v (%v), want %v", s.held(), err, want)
		}
	}

	// Before the move, and at the old home: its own work goes on.
	record(moved)
	hold(false)
	set(homeSetting{Term: 1, MovedAt: &moved, From: &small.ID})
	hold(true)
	if a := report("follow"); a.Cancelled || !s.held() {
		t.Fatalf("on its way: %+v, held %v", a, s.held())
	}
	if a := report("done"); a.Cancelled || s.held() || state().State != homeMoveDone {
		t.Fatalf("done: %+v, held %v, %+v", a, s.held(), state())
	}

	long := time.Now().Add(-time.Hour)
	set(homeSetting{Term: 1, MovedAt: &long, From: &small.ID})
	record(long)
	hold(false) // it never came: work goes on without it
	s.startedAt = long
	s.tendHomeMove(ctx)
	if m := state(); m.State != homeMoveDone || m.Left {
		t.Fatalf("a move that arrived: %+v", m)
	}
	if a := report("follow"); a.Cancelled || a.Term != 1 {
		t.Fatalf("back after an hour: %+v", a)
	}
	if m := state(); m.State != homeMoveDone || m.Step != "done" {
		t.Fatalf("%+v", m)
	}
	if a := report("prepare"); !a.Cancelled {
		t.Fatalf("a step from before the line: %+v", a)
	}

	// The old server was made the home again: its term is higher, and yet nothing arrived.
	for _, n := range [][2]string{{"big", "was big"}, {"small", "big"}} { // the end of a move reads the setting in the background
		if _, err := st.db.Exec(ctx, `UPDATE nodes SET name=$2 WHERE name=$1`, n[0], n[1]); err != nil {
			t.Fatal(err)
		}
	}
	set(homeSetting{Term: 2, MovedAt: &moved})
	record(long)
	hold(false)
	s.tendHomeMove(ctx)
	if m := state(); m.State != homeMoveFailed || !m.Left {
		t.Fatalf("a move that was undone: %+v", m)
	}
}

// What came due while Servera moved runs at the new home, and no part of it twice.
func TestTheScheduleGoesOnAfterAMove(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Minute)
	from := func() (*scheduleMark, time.Time) {
		t.Helper()
		m := &scheduleMark{}
		at, err := m.from(ctx, st, now)
		if err != nil {
			t.Fatal(err)
		}
		return m, at
	}
	old := &scheduleMark{}
	if err := old.keep(ctx, st); err != nil {
		t.Fatal(err)
	}
	if _, at := from(); !at.Equal(now) {
		t.Fatalf("nothing was kept, and it goes on from %s", at)
	}
	if err := old.goOn(ctx, st, now.Add(-7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := old.keep(ctx, st); err != nil {
		t.Fatal(err)
	}
	next, at := from()
	if !at.Equal(now.Add(-7 * time.Minute)) {
		t.Fatalf("from %s, want seven minutes ago", at)
	}
	if err := next.goOn(ctx, st, now); err != nil {
		t.Fatal(err)
	}
	if _, at := from(); !at.Equal(now) {
		t.Fatalf("a second time from %s", at)
	}
	if err := old.goOn(ctx, st, now.Add(-5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := old.keep(ctx, st); err != nil {
		t.Fatal(err)
	}
	if _, at := from(); !at.Equal(now) {
		t.Fatalf("one from long ago counts: %s", at)
	}
}

// Every server follows the home by itself, so every one that is there must know how.
func TestAMoveNeedsEveryAgentToKnowIt(t *testing.T) {
	t.Parallel()
	s, small, big, _ := twoServers(t)
	ctx := t.Context()
	third, err := s.store.CreateNode(ctx, "third", hashToken("third"), true)
	if err != nil {
		t.Fatal(err)
	}
	said := func() bool {
		t.Helper()
		c, err := s.homeCheck(ctx, small)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(c.Problems, "third needs an update first.")
	}
	connect := func(id uuid.UUID, features ...string) {
		s.hub.mu.Lock()
		s.hub.agents[id] = &agentConn{nodeID: id, features: features}
		s.hub.mu.Unlock()
	}
	connect(big.ID, protocol.FeatureHome)
	connect(small.ID, protocol.FeatureHome)
	if said() {
		t.Error("one that is offline stops the move")
	}
	connect(third.ID)
	if !said() {
		t.Error("an older agent does not stop the move")
	}
	connect(third.ID, protocol.FeatureHome)
	if said() {
		t.Error("one that knows how stops the move")
	}
}

func TestOnlyServersThatWereThereAreWaitedFor(t *testing.T) {
	at := func(ago time.Duration) *time.Time { v := time.Now().Add(-ago); return &v }
	all := []Node{{LastSeenAt: at(72 * time.Hour)}, {LastSeenAt: at(73 * time.Hour)}, {LastSeenAt: at(72*time.Hour + time.Minute)}, {}}
	for i, want := range []bool{true, false, true, false} { // the installation itself was off for three days
		if got := heardLately(all[i], all); got != want {
			t.Errorf("%d: %v, want %v", i, got, want)
		}
	}
}
