package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// twoServers is an installation at example.com with a server to leave ("small") and its home ("big").
func twoServers(t *testing.T) (s *Server, small, big Node, ask func(h func(*Server, http.ResponseWriter, *http.Request), id uuid.UUID, body string) (int, string)) {
	t.Helper()
	st := newTestStore(t)
	ctx := t.Context()
	s = newDomainsServer(t, st, "panel.example.com", "apps.example.com")
	s.cfg.BootstrapNodeName = "big"
	for i, n := range []*Node{&small, &big} {
		name := []string{"small", "big"}[i]
		made, err := st.CreateNode(ctx, name, hashToken(name), true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetNodeMesh(ctx, made.ID, strings.Repeat(string(rune('A'+i)), 43)+"=", []string{"192.0.2.1:51820", "192.0.2.2:51820"}[i]); err != nil {
			t.Fatal(err)
		}
		if *n, err = st.GetNode(ctx, made.ID); err != nil {
			t.Fatal(err)
		}
	}
	if !s.loadDomains(ctx) || !s.loadDoor(ctx) || !s.loadHome(ctx) {
		t.Fatal("settings not loaded")
	}
	owner, _, err := st.CreateOwner(ctx, "owner@example.com", "Owner", "x")
	if err != nil {
		t.Fatal(err)
	}
	person := context.WithValue(ctx, userKey, &Principal{UserID: owner.ID, Kind: "session"})
	return s, small, big, func(h func(*Server, http.ResponseWriter, *http.Request), id uuid.UUID, body string) (int, string) {
		t.Helper()
		rc := chi.NewRouteContext()
		rc.URLParams.Add("nodeID", id.String())
		w := httptest.NewRecorder()
		h(s, w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(context.WithValue(person, chi.RouteCtxKey, rc)))
		return w.Code, w.Body.String()
	}
}

// Everything on a server moves, the data with it: one service at a time, what cannot move is named and
// stays, and a restart of Servera in between changes nothing (ADR 0115).
func TestEmptyAServer(t *testing.T) {
	t.Parallel()
	s, small, big, ask := twoServers(t)
	st, ctx := s.store, t.Context()
	s.deployer = newDeployer(s)
	var ws uuid.UUID
	if err := st.db.QueryRow(ctx, `SELECT id FROM workspaces`).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	p, env, err := st.CreateProject(ctx, ws, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	made := map[string]Service{}
	for i, name := range []string{"first", "last", "double"} {
		sv, err := st.CreateService(ctx, NewService{ProjectID: p.ID, Name: name, Kind: "app"})
		if err != nil {
			t.Fatal(err)
		}
		made[name] = sv
		for v := range map[string]int{"first": 1, "last": 1, "double": 2}[name] {
			vol, err := st.CreateVolume(ctx, p.ID, env.ID, sv.ID, name+itoa(v), "/data"+itoa(v))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.Exec(ctx, `UPDATE volumes SET node_id=$2, used_bytes=$3 WHERE id=$1`, vol.ID, small.ID, 1000*(i+1)); err != nil {
				t.Fatal(err)
			}
		}
	}
	body := `{"toId":"` + big.ID.String() + `"}`
	if c, b := ask((*Server).emptyNode, small.ID, body); c != http.StatusConflict || !strings.Contains(b, "offline") {
		t.Fatalf("to a server that is away: %d %s", c, b)
	}
	online := func(id uuid.UUID) {
		t.Helper()
		answeringAgent(t, s.hub, id, nil, func(string) (any, error) { return nil, nil })
	}
	online(big.ID)
	online(small.ID)
	if c, _ := ask((*Server).emptyNode, small.ID, `{"toId":"`+small.ID.String()+`"}`); c != http.StatusUnprocessableEntity {
		t.Fatalf("to itself: %d", c)
	}
	c, b := ask((*Server).emptyNode, small.ID, body)
	var e NodeEmptying
	if err := json.Unmarshal([]byte(b), &e); err != nil || c != http.StatusAccepted || e.State != emptyingRuns || e.Total != 3 || e.ToName != "big" {
		t.Fatalf("%d %s", c, b)
	}
	if n, _ := st.GetNode(ctx, small.ID); n.Schedulable {
		t.Error("it still takes new services")
	}
	if c, _ := ask((*Server).emptyNode, small.ID, body); c != http.StatusConflict {
		t.Errorf("a second time: %d", c)
	}
	todo, err := s.withData(ctx, small.ID)
	if err != nil || len(todo) != 3 || todo[0].ServiceName != "first" || todo[2].ServiceName != "double" {
		t.Fatalf("in the order %+v %v", todo, err)
	}

	// Each move is one that doMoveService made: here they are made by hand, and end as told.
	moving := func(name string) uuid.UUID {
		t.Helper()
		d := Deployment{ServiceID: made[name].ID, EnvironmentID: env.ID, Trigger: "move", Status: StatusMoving, Config: model.ServiceConfig{}, NodeID: &big.ID, StatusDetail: "Copying the data"}
		if err := st.CreateDeployment(ctx, &d); err != nil {
			t.Fatal(err)
		}
		rec, err := s.emptying(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rec.Current, rec.Now = &emptyingCurrent{ServiceID: made[name].ID, EnvironmentID: env.ID, Name: name, DeploymentID: d.ID, Stopped: name == "first"}, name
		if err := st.SetSetting(ctx, settingEmptying, rec); err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	tend := func() NodeEmptying {
		t.Helper()
		if err := s.tendEmptying(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := s.nodeContents(ctx, small.ID)
		if err != nil || got.Emptying == nil {
			t.Fatalf("%+v %v", got.Emptying, err)
		}
		return *got.Emptying
	}
	first := moving("first")
	if e := tend(); e.Now != "first" || e.Detail != "Copying the data" || e.Moved != 0 {
		t.Fatalf("on its way: %+v", e)
	}
	if _, err := st.db.Exec(ctx, `UPDATE volumes SET node_id=$2 WHERE service_id=$1`, made["first"].ID, big.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDeploymentStatus(ctx, first, StatusActive, ""); err != nil {
		t.Fatal(err)
	}
	s.hub.mu.Lock()
	delete(s.hub.agents, big.ID)
	s.hub.mu.Unlock()
	// It waits for a server that is away, and forgets nothing
	if e := tend(); e.Moved != 1 || e.State != emptyingRuns || e.Now != "" {
		t.Fatalf("arrived: %+v", e)
	}
	if d, err := st.GetDeployment(ctx, first); err != nil || d.Status != StatusRemoved {
		t.Errorf("a stopped service runs after its move: %s %v", d.Status, err)
	}
	last := moving("last")
	if err := st.SetDeploymentStatus(ctx, last, StatusFailed, "It did not start there"); err != nil {
		t.Fatal(err)
	}
	if e := tend(); len(e.Left) != 1 || e.Left[0].Name != "last" || e.Left[0].Why != "It did not start there" {
		t.Fatalf("one that failed: %+v", e)
	}
	online(big.ID)
	if e := tend(); e.State != emptyingDone || e.Moved != 1 || len(e.Left) != 2 || !strings.Contains(e.Left[1].Why, "more than one volume") {
		t.Fatalf("at the end: %+v", e)
	}
	// Again: what was left is tried once more, and it can be stopped.
	if c, b := ask((*Server).emptyNode, small.ID, body); c != http.StatusAccepted {
		t.Fatalf("again: %d %s", c, b)
	}
	if c, _ := ask((*Server).stopEmptying, small.ID, ""); c != http.StatusNoContent {
		t.Fatalf("stop: %d", c)
	}
	if e := tend(); e.State != emptyingStopped || e.EndedAt == nil {
		t.Fatalf("stopped: %+v", e)
	}

	// Stopped while one is on its way: that one is looked after until it has arrived, and ends as it was.
	if c, b := ask((*Server).emptyNode, small.ID, body); c != http.StatusAccepted {
		t.Fatalf("once more: %d %s", c, b)
	}
	first = moving("first")
	if c, _ := ask((*Server).stopEmptying, small.ID, ""); c != http.StatusNoContent {
		t.Fatalf("stop: %d", c)
	}
	if e := tend(); e.State != emptyingStopped || e.Moved != 0 || e.Now != "" {
		t.Fatalf("stopped on its way: %+v", e)
	}
	if c, _ := ask((*Server).emptyNode, small.ID, body); c != http.StatusConflict {
		t.Errorf("another before it has arrived: %d", c)
	}
	if err := st.SetDeploymentStatus(ctx, first, StatusActive, ""); err != nil {
		t.Fatal(err)
	}
	if e := tend(); e.State != emptyingStopped || e.Moved != 1 || len(e.Left) != 0 {
		t.Fatalf("arrived after the stop: %+v", e)
	}
	if d, err := st.GetDeployment(ctx, first); err != nil || d.Status != StatusRemoved {
		t.Errorf("a stopped service runs after its move: %s %v", d.Status, err)
	}

	// The server itself was removed meanwhile: nothing waits for it.
	rec, err := s.emptying(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec.State, rec.EndedAt, rec.NodeID = emptyingRuns, nil, uuid.New()
	if err := st.SetSetting(ctx, settingEmptying, rec); err != nil {
		t.Fatal(err)
	}
	if err := s.tendEmptying(ctx); err != nil {
		t.Fatal(err)
	}
	if rec, err = s.emptying(ctx); err != nil || rec.State != emptyingDone {
		t.Fatalf("without its server: %+v %v", rec, err)
	}
}

// A service that is being deployed, or waits for its checks, is moved once that is over: it does not stay
// behind for it, and the others do not wait.
func TestEmptyingWaitsForADeployment(t *testing.T) {
	t.Parallel()
	s, small, big, _ := twoServers(t)
	st, ctx := s.store, t.Context()
	s.deployer = newDeployer(s)
	var ws uuid.UUID
	if err := st.db.QueryRow(ctx, `SELECT id FROM workspaces`).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	p, env, err := st.CreateProject(ctx, ws, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	keeps := func(sv Service, path string, size int) {
		t.Helper()
		vol, err := st.CreateVolume(ctx, p.ID, env.ID, sv.ID, sv.Name+path[1:], path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.Exec(ctx, `UPDATE volumes SET node_id=$2, used_bytes=$3 WHERE id=$1`, vol.ID, small.ID, size); err != nil {
			t.Fatal(err)
		}
	}
	busy, err := st.CreateService(ctx, NewService{ProjectID: p.ID, Name: "busy", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	keeps(busy, "/a", 1000)
	double, err := st.CreateService(ctx, NewService{ProjectID: p.ID, Name: "double", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	keeps(double, "/a", 2000)
	keeps(double, "/b", 2000)
	d := Deployment{ServiceID: busy.ID, EnvironmentID: env.ID, Trigger: "push", Status: StatusWaiting}
	if err := st.CreateDeployment(ctx, &d); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{small.ID, big.ID} {
		answeringAgent(t, s.hub, id, nil, func(string) (any, error) { return nil, nil })
	}
	if err := st.SetSetting(ctx, settingEmptying, emptyingRecord{NodeEmptying: NodeEmptying{NodeID: small.ID, ToID: big.ID, ToName: "big", State: emptyingRuns, Total: 2, Left: []EmptyingLeft{}}}); err != nil {
		t.Fatal(err)
	}
	tend := func() *emptyingRecord {
		t.Helper()
		if err := s.tendEmptying(ctx); err != nil {
			t.Fatal(err)
		}
		e, err := s.emptying(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	for _, status := range []DeploymentStatus{StatusWaiting, StatusBuilding, StatusMoving} {
		if _, err := st.db.Exec(ctx, `UPDATE deployments SET status=$2 WHERE id=$1`, d.ID, status); err != nil {
			t.Fatal(err)
		}
		if e := tend(); e.State != emptyingRuns || e.Now != "busy" || e.Detail == "" || len(e.Left) != 1 || e.Left[0].Name != "double" {
			t.Fatalf("%s: %+v", status, e)
		}
	}
	// It is tried again after that: a reason that does not pass is what leaves it behind now.
	if err := st.SetDeploymentStatus(ctx, d.ID, StatusFailed, ""); err != nil {
		t.Fatal(err)
	}
	keeps(busy, "/b", 1000)
	if e := tend(); e.State != emptyingDone || e.Now != "" || len(e.Left) != 2 || e.Left[1].Name != "busy" || !strings.Contains(e.Left[1].Why, "more than one volume") {
		t.Fatalf("afterwards: %+v", e)
	}
}

// The records that lead to the server that goes are named, those at Cloudflare changed, and nothing is
// said to be free of it that could not be looked up (ADR 0115).
func TestNamesThatLeadToAServer(t *testing.T) {
	t.Parallel()
	s, small, big, ask := twoServers(t)
	st, ctx := s.store, t.Context()
	var ws uuid.UUID
	if err := st.db.QueryRow(ctx, `SELECT id FROM workspaces`).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	p, env, err := st.CreateProject(ctx, ws, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	web, err := st.CreateService(ctx, NewService{ProjectID: p.ID, Name: "web", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"shop.example.net", "moved.example.net", "six.example.net", "proxied.example.net", "elsewhere.example.net", "www.example.com"} {
		if _, err := st.CreateDomain(ctx, web.ID, env.ID, h, "custom", nil); err != nil {
			t.Fatal(err)
		}
	}
	dns := fakeDNS{ips: map[string][]string{
		"panel.example.com": {"192.0.2.1"}, "servera-check.apps.example.com": {"192.0.2.1"}, "tcp.apps.example.com": {"192.0.2.1"},
		"shop.example.net": {"192.0.2.1"}, "moved.example.net": {"192.0.2.2"}, "six.example.net": {"192.0.2.2", "2001:db8::1"},
		"proxied.example.net": {"104.16.1.1"}, "elsewhere.example.net": {"198.51.100.7", "2001:db8::7"}, "www.example.com": {"192.0.2.2"}}}
	s.lookupDNS = dns
	mark := small.ID
	s.askMark = func(context.Context, string, []netip.Addr) (string, error) { return edgeMark(mark), nil }
	// The domain check asks the same: one of our servers behind the proxy, not anybody's.
	if !s.answersHere(ctx, "proxied.example.net", nil) {
		t.Error("a proxied name that one of our servers answers is not known as ours")
	}
	mark = uuid.New()
	if s.answersHere(ctx, "proxied.example.net", nil) {
		t.Error("a proxied name that another installation answers is taken for ours")
	}
	mark = small.ID
	list := func() string {
		t.Helper()
		got, err := s.namesLeadingTo(ctx, small)
		if err != nil || got.To != "192.0.2.2" || got.ToName != "big" {
			t.Fatalf("%+v %v", got, err)
		}
		var out []string
		for _, n := range got.Names {
			w := n.Record + " " + n.Type + " " + n.Value
			if n.Cloudflare {
				w += " cf"
			}
			out = append(out, w)
		}
		slices.Sort(out)
		return strings.Join(append(out, got.Unread...), ", ")
	}
	const rest = "proxied.example.net A , shop.example.net A 192.0.2.1, six.example.net AAAA 2001:db8::1"
	if got, want := list(), "*.apps.example.com A 192.0.2.1, panel.example.com A 192.0.2.1, "+rest+", tcp.apps.example.com A 192.0.2.1"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got, err := s.namesLeadingTo(ctx, big); err != nil || len(got.Names) != 0 {
		t.Errorf("at the home itself: %+v %v", got, err)
	}

	// With a token the records are read where they are, one for all that a wildcard answers.
	cf, srv := newFakeCloudflare(cfRecord{Type: "A", Name: "panel.example.com", Content: "192.0.2.1", Proxied: true}, cfRecord{Type: "A", Name: "*.example.com", Content: "192.0.2.1", TTL: 300},
		cfRecord{Type: "A", Name: "*.apps.example.com", Content: "192.0.2.1"}, cfRecord{Type: "A", Name: "mail.example.com", Content: "192.0.2.1"}, cfRecord{Type: "AAAA", Name: "*.example.com", Content: "2001:db8::1"})
	t.Cleanup(srv.Close)
	s.cfg.CloudflareAPI, s.outbound = srv.URL, http.DefaultClient
	if err := s.saveSealed(ctx, settingCloudflare, cloudflareSettings{Token: "good-token"}); err != nil {
		t.Fatal(err)
	}
	if got, want := list(), "*.apps.example.com A 192.0.2.1 cf, *.example.com A 192.0.2.1 cf, *.example.com AAAA 2001:db8::1, panel.example.com A 192.0.2.1 cf, "+rest; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// Not before the home answers from outside.
	var problem error = context.DeadlineExceeded
	s.lookEdge = func(_ context.Context, r protocol.CheckEdgeRequest) error {
		if r.Address != "192.0.2.2:443" || r.Host != "panel.example.com" {
			t.Errorf("looked at %+v", r)
		}
		return problem
	}
	if c, b := ask((*Server).pointNodeNames, small.ID, ""); c != http.StatusConflict || !strings.Contains(b, "does not answer") {
		t.Fatalf("%d %s", c, b)
	}
	problem = nil
	if c, b := ask((*Server).pointNodeNames, small.ID, ""); c != http.StatusOK {
		t.Fatalf("%d %s", c, b)
	}
	if got := list(); got != "*.example.com AAAA 2001:db8::1, "+rest {
		t.Errorf("after: %s", got)
	}
	for _, r := range cf.records {
		want := "192.0.2.2"
		if r.Name == "mail.example.com" {
			want = "192.0.2.1" // no name of this installation's
		} else if r.Type == "AAAA" {
			want = "2001:db8::1" // Servera knows none to put in its place
		}
		if r.Content != want || r.Proxied != (r.Name == "panel.example.com") {
			t.Errorf("%+v, want %s", r, want)
		}
	}
	mark = big.ID
	if got := list(); strings.Contains(got, "proxied") {
		t.Errorf("a proxied name that leads to the home: %s", got)
	}

	// The databases' name is taken along once its record leads to the home.
	if err := st.SetSetting(ctx, settingHome, homeSetting{Term: 1, TCPNode: &small.ID}); err != nil {
		t.Fatal(err)
	}
	s.loadHome(ctx)
	if err := s.settleTCPName(ctx); err != nil || s.home().TCPNode == nil {
		t.Fatalf("while it leads to the old server: %+v %v", s.home(), err)
	}
	dns.ips["tcp.apps.example.com"] = []string{"192.0.2.2"}
	if err := s.settleTCPName(ctx); err != nil || s.home().TCPNode != nil {
		t.Fatalf("after its record changed: %+v %v", s.home(), err)
	}
}
