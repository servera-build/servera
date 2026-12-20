package server

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/protocol"
)

// Servers behind routers (ADR 0085): two public servers, a and b, and two home machines, h1 and h2.
type homeCluster struct {
	s              *Server
	a, b, h1, h2   Node
	idx            map[uuid.UUID]int
	keys           map[uuid.UUID]string
	online         func(ids ...uuid.UUID)
	reportHandshak func(from uuid.UUID, hs map[uuid.UUID]int64)
}

func newHomeCluster(t *testing.T) homeCluster {
	t.Helper()
	store := newTestStore(t)
	ctx := t.Context()
	c := homeCluster{idx: map[uuid.UUID]int{}, keys: map[uuid.UUID]string{}}
	mk := func(name string, public bool, endpoint string) Node {
		n, err := store.CreateNode(ctx, name, hashToken(name), public)
		if err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%043d=", len(c.keys)+1)
		if c.idx[n.ID], err = store.SetNodeMesh(ctx, n.ID, key, endpoint); err != nil {
			t.Fatal(err)
		}
		c.keys[n.ID] = key
		n, _ = store.GetNode(ctx, n.ID)
		return n
	}
	c.a = mk("a", true, "192.0.2.1:51820")
	c.b = mk("b", true, "192.0.2.2:51820")
	c.h1 = mk("h1", false, "")
	c.h2 = mk("h2", false, "")
	c.s = &Server{store: store, log: slog.New(slog.DiscardHandler)}
	c.s.hub = newHub(c.s)
	c.online = func(ids ...uuid.UUID) {
		c.s.hub.mu.Lock()
		defer c.s.hub.mu.Unlock()
		clear(c.s.hub.agents)
		for _, id := range ids {
			c.s.hub.agents[id] = &agentConn{nodeID: id, connected: time.Now().Add(-time.Hour), pending: map[string]*pendingRequest{}}
		}
	}
	c.reportHandshak = func(from uuid.UUID, hs map[uuid.UUID]int64) {
		m := map[string]int64{}
		for id, t := range hs {
			m[c.keys[id]] = t
		}
		c.s.hub.mu.Lock()
		c.s.hub.status[from] = protocol.NodeStatus{MeshHandshakes: m}
		c.s.hub.mu.Unlock()
	}
	return c
}

func (c homeCluster) ranges(n Node) []string {
	return []string{fmt.Sprintf("10.127.0.%d/32", c.idx[n.ID]), fmt.Sprintf("10.%d.0.0/16", 128+c.idx[n.ID])}
}

func peerByIndex(m *protocol.Mesh, idx int) *protocol.MeshPeer {
	for i := range m.Peers {
		if m.Peers[i].Index == idx {
			return &m.Peers[i]
		}
	}
	return nil
}

// A home server reaches the public servers directly, and the other home server through the hub:
// the online public server with the lowest mesh index.
func TestHomeServerMeshGoesThroughTheHub(t *testing.T) {
	c := newHomeCluster(t)
	ctx := t.Context()
	c.online(c.a.ID, c.b.ID, c.h1.ID, c.h2.ID)

	ds, err := c.s.desiredState(ctx, c.h1.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := ds.Mesh
	if m == nil {
		t.Fatal("no mesh")
	}
	if m.ListenPort != 0 {
		t.Errorf("listen port %d: a home server listens on any port", m.ListenPort)
	}
	if peerByIndex(m, c.idx[c.h2.ID]) != nil {
		t.Error("h2 is a direct peer of h1: neither can reach the other")
	}
	pa, pb := peerByIndex(m, c.idx[c.a.ID]), peerByIndex(m, c.idx[c.b.ID])
	if pa == nil || pb == nil {
		t.Fatalf("public servers missing from the peers: %+v", m.Peers)
	}
	if pa.Endpoint != "192.0.2.1:51820" || pb.Endpoint != "192.0.2.2:51820" {
		t.Errorf("endpoints %q %q", pa.Endpoint, pb.Endpoint)
	}
	// a has the lowest index: it carries h2's ranges for h1.
	want := append(c.ranges(c.a), c.ranges(c.h2)...)
	if !slices.Equal(pa.AllowedIPs, want) {
		t.Errorf("hub allowed IPs %v, want %v", pa.AllowedIPs, want)
	}
	if !slices.Equal(pb.AllowedIPs, c.ranges(c.b)) {
		t.Errorf("b carries %v", pb.AllowedIPs)
	}

	// a goes offline: b is the hub now.
	c.online(c.b.ID, c.h1.ID, c.h2.ID)
	ds, err = c.s.desiredState(ctx, c.h1.ID)
	if err != nil {
		t.Fatal(err)
	}
	pa, pb = peerByIndex(ds.Mesh, c.idx[c.a.ID]), peerByIndex(ds.Mesh, c.idx[c.b.ID])
	if !slices.Equal(pa.AllowedIPs, c.ranges(c.a)) || !slices.Equal(pb.AllowedIPs, append(c.ranges(c.b), c.ranges(c.h2)...)) {
		t.Errorf("after a left: a %v, b %v", pa.AllowedIPs, pb.AllowedIPs)
	}

	// A public server lists both home servers, with no endpoint: it learns theirs from their packets.
	ds, err = c.s.desiredState(ctx, c.b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ds.Mesh.ListenPort != meshListenPort {
		t.Errorf("public listen port %d", ds.Mesh.ListenPort)
	}
	for _, h := range []Node{c.h1, c.h2} {
		p := peerByIndex(ds.Mesh, c.idx[h.ID])
		if p == nil || p.Endpoint != "" || !slices.Equal(p.AllowedIPs, c.ranges(h)) {
			t.Errorf("%s as b's peer: %+v", h.Name, p)
		}
	}
}

// A home server takes no work on its own, does not vote, and is not one of the installation's
// public addresses; a service moved there stays there, and waits while it is away.
func TestHomeServerTakesNoWorkOnItsOwn(t *testing.T) {
	c := newHomeCluster(t)
	ctx := t.Context()
	c.online(c.h1.ID, c.h2.ID)
	if _, err := c.s.pickNode(ctx, uuid.Nil); err == nil {
		t.Error("picked a home server for work")
	}
	if _, err := c.s.standbyNode(ctx, c.h2.ID, c.h1.ID); err == nil {
		t.Error("a home server can take a standby")
	}
	c.online(c.a.ID, c.b.ID, c.h1.ID, c.h2.ID)
	for range 20 {
		if id, err := c.s.pickNode(ctx, uuid.Nil); err != nil || (id != c.a.ID && id != c.b.ID) {
			t.Fatalf("picked %v, %v", id, err)
		}
	}
	ok, not, err := c.s.takeoverCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range ok {
		if !n.Public {
			t.Errorf("%s votes", n.Name)
		}
	}
	reasons := map[string]string{}
	for _, n := range not {
		reasons[n.Name] = n.Reason
	}
	if reasons["h1"] != "no public address" || reasons["h2"] != "no public address" {
		t.Errorf("reasons %v", reasons)
	}
	for _, ip := range c.s.publicAddrs(ctx) {
		if ip.String() != "192.0.2.1" && ip.String() != "192.0.2.2" {
			t.Errorf("public address %s", ip)
		}
	}
}

// The dashboard names the servers a server has had no handshake with for a while, both connected;
// two home servers are not compared (the hub carries their traffic).
func TestMeshUnreachable(t *testing.T) {
	c := newHomeCluster(t)
	ctx := t.Context()
	c.online(c.a.ID, c.b.ID, c.h1.ID, c.h2.ID)
	nodes, err := c.s.store.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	fresh, stale := now.Add(-time.Minute).Unix(), now.Add(-10*time.Minute).Unix()
	c.reportHandshak(c.h1.ID, map[uuid.UUID]int64{c.a.ID: fresh, c.b.ID: stale})
	if got := c.s.meshUnreachable(c.h1, nodes, now); !slices.Equal(got, []string{"b"}) {
		t.Errorf("h1 cannot reach %v, want [b]", got)
	}
	c.reportHandshak(c.a.ID, map[uuid.UUID]int64{c.b.ID: fresh, c.h1.ID: fresh, c.h2.ID: 0})
	if got := c.s.meshUnreachable(c.a, nodes, now); !slices.Equal(got, []string{"h2"}) {
		t.Errorf("a cannot reach %v, want [h2]", got)
	}
	// h2 not connected long enough: not judged yet.
	c.s.hub.mu.Lock()
	c.s.hub.agents[c.h2.ID].connected = now
	c.s.hub.mu.Unlock()
	if got := c.s.meshUnreachable(c.a, nodes, now); len(got) != 0 {
		t.Errorf("judged a server that just connected: %v", got)
	}
	// An agent that reports no handshakes reports nothing.
	c.s.hub.mu.Lock()
	c.s.hub.status[c.b.ID] = protocol.NodeStatus{}
	c.s.hub.mu.Unlock()
	if got := c.s.meshUnreachable(c.b, nodes, now); got != nil {
		t.Errorf("older agent: %v", got)
	}
}

// A domain whose service runs only on servers gone for a while answers at once that its server is
// offline (a 503 from the edge), even once the replicas' addresses have left with their reports;
// a shorter absence (an agent restarting) keeps the route as it is.
func TestDomainOfAnOfflineServerSaysSo(t *testing.T) {
	c := newHomeCluster(t)
	ctx := t.Context()
	store := c.s.store
	_, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "x")
	if err != nil {
		t.Fatal(err)
	}
	p, env, err := store.CreateProject(ctx, workspace.ID, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := store.CreateService(ctx, NewService{ProjectID: p.ID, Name: "web", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateDomain(ctx, sv.ID, env.ID, "shop.example.com", "generated", nil); err != nil {
		t.Fatal(err)
	}
	d := Deployment{ServiceID: sv.ID, EnvironmentID: env.ID, Trigger: "manual"}
	d.Config.Networking.Port = 80
	if err := store.CreateDeployment(ctx, &d); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDeploymentNode(ctx, d.ID, c.h1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(ctx, `UPDATE deployments SET status='active', image='web:1', finished_at=now() WHERE id=$1`, d.ID); err != nil {
		t.Fatal(err)
	}
	route := func() *protocol.Route {
		t.Helper()
		ds, err := c.s.desiredState(ctx, c.a.ID)
		if err != nil {
			t.Fatal(err)
		}
		for i := range ds.Routes {
			if ds.Routes[i].Host == "shop.example.com" {
				return &ds.Routes[i]
			}
		}
		return nil
	}
	h1ip := fmt.Sprintf("10.%d.0.2", 128+c.idx[c.h1.ID])
	connect := func(offlineFor time.Duration) {
		c.s.hub.mu.Lock()
		defer c.s.hub.mu.Unlock()
		c.s.hub.started = time.Now().Add(-time.Hour)
		c.s.hub.agents[c.a.ID].features = []string{protocol.FeatureUnavailable}
		if offlineFor == 0 {
			c.s.hub.agents[c.h1.ID] = &agentConn{nodeID: c.h1.ID, connected: time.Now().Add(-time.Hour), pending: map[string]*pendingRequest{}}
			c.s.hub.status[c.h1.ID] = protocol.NodeStatus{Workloads: []protocol.WorkloadStatus{
				{Name: "web-1", DeploymentID: d.ID.String(), State: protocol.StateHealthy, IP: h1ip}}}
			return
		}
		delete(c.s.hub.agents, c.h1.ID)
		delete(c.s.hub.status, c.h1.ID)
		c.s.hub.disconnectedAt[c.h1.ID] = time.Now().Add(-offlineFor)
	}

	c.online(c.a.ID, c.h1.ID)
	connect(0)
	if r := route(); r == nil || r.Unavailable || !slices.Equal(r.Upstreams, []string{h1ip + ":80"}) {
		t.Fatalf("online: %+v", r)
	}
	connect(10 * time.Second)
	if r := route(); r != nil && r.Unavailable {
		t.Errorf("unavailable after 10 s: %+v", r)
	}
	connect(2 * time.Minute)
	if r := route(); r == nil || !r.Unavailable || len(r.Upstreams) != 0 {
		t.Errorf("after 2 min: %+v", r)
	}
	// An edge that does not know the flag keeps the old behaviour.
	c.s.hub.mu.Lock()
	c.s.hub.agents[c.a.ID].features = nil
	c.s.hub.mu.Unlock()
	if r := route(); r != nil && r.Unavailable {
		t.Errorf("sent to an older agent: %+v", r)
	}
}
