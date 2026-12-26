package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/wire"
)

// fakeDocker answers for the containers (by name, their addresses by network) and the networks (by
// name, their subnet) it is given, and says yes to the rest.
type fakeDocker struct {
	mu         sync.Mutex
	containers map[string]map[string]string
	networks   map[string]string
	created    []string
}

func (f *fakeDocker) client(t *testing.T) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case strings.HasSuffix(r.URL.Path, "/networks"):
			nets := []map[string]any{}
			for name, subnet := range f.networks {
				nets = append(nets, map[string]any{"Name": name, "IPAM": map[string]any{"Config": []map[string]string{{"Subnet": subnet}}}})
			}
			_ = json.NewEncoder(w).Encode(nets)
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			var in struct{ Image string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.created = append(f.created, in.Image)
			_, _ = io.WriteString(w, `{"Id":"x"}`)
		case len(parts) == 4 && parts[1] == "containers" && parts[3] == "json":
			at, ok := f.containers[parts[2]]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"no such container"}`)
				return
			}
			nets := map[string]any{}
			for name, ip := range at {
				nets[name] = map[string]any{"IPAddress": ip}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": "/" + parts[2], "NetworkSettings": map[string]any{"Networks": nets},
				"Config": map[string]any{"Labels": map[string]string{"com.docker.compose.project.working_dir": "/opt/servera"}}})
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := client.New(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithAPIVersion("1.44"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The control plane's container is found through Docker, on Servera's own network: a service that
// answers to its name in a network the agent shares is never dialled. Its address is asked for on
// every dial, since it changes when the container is made again.
func TestControlPlaneIsDialledAtItsContainer(t *testing.T) {
	const service = "10.128.0.9"
	d := &fakeDocker{
		containers: map[string]map[string]string{"servera-server": {systemNetwork: "172.18.0.4", "servera-env-a": "10.128.0.4"}, "tool": {"bridge": "172.17.0.5"}},
		networks:   map[string]string{systemNetwork: "172.18.0.0/16", "servera-env-a": "10.128.0.0/24"},
	}
	names := map[string]string{"servera-server": service, "homeserver": service, "nas": "192.168.1.20", "tool": "172.17.0.5", "panel.example.com": "203.0.113.7", "sneaky.example.com": service}
	var dialled []string
	dialer := &controlPlaneDialer{docker: d.client(t),
		lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			if ip, ok := names[host]; ok {
				return []netip.Addr{netip.MustParseAddr(ip)}, nil
			}
			return nil, errors.New("no such host")
		},
		dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialled = append(dialled, addr)
			return nil, errors.New("not dialled in a test")
		}}
	try := func(addr string) (string, string) {
		dialled = nil
		_, err := dialer.DialContext(t.Context(), "tcp", addr)
		return strings.Join(dialled, " "), err.Error()
	}
	for addr, want := range map[string]string{
		"servera-server:8080":                "172.18.0.4:8080",
		"SERVERA-SERVER:8080":                "172.18.0.4:8080",
		"servera-server.servera-system:8080": "172.18.0.4:8080",
		"nas:8080":                           "192.168.1.20:8080",
		"tool:8080":                          "172.17.0.5:8080",
		"panel.example.com:80":               "203.0.113.7:80",
		"10.127.0.1:51880":                   "10.127.0.1:51880",
		"homeserver:8080":                    "",
		"sneaky.example.com:80":              "",
	} {
		got, err := try(addr)
		if got != want {
			t.Errorf("%s dialled %q, want %q (%s)", addr, got, want, err)
		}
		if want == "" && !strings.Contains(err, "a service has that name") {
			t.Errorf("%s: %s", addr, err)
		}
	}
	d.mu.Lock()
	d.containers["servera-server"] = map[string]string{systemNetwork: "172.18.0.7"}
	d.mu.Unlock()
	if got, _ := try("servera-server:8080"); got != "172.18.0.7:8080" {
		t.Errorf("after a restart it dialled %q", got)
	}
	d.mu.Lock()
	d.containers["servera-server"] = map[string]string{systemNetwork: ""}
	d.mu.Unlock()
	if got, err := try("servera-server:8080"); got != "" || !strings.Contains(err, "not running") {
		t.Errorf("a stopped control plane: dialled %q, %s", got, err)
	}
	d.mu.Lock()
	delete(d.containers, "servera-server")
	d.mu.Unlock()
	if got, err := try("servera-server:8080"); got != "" {
		t.Errorf("without a control plane here it dialled %q (%s)", got, err)
	}
}

// answering is a control plane, or something in its place.
type answering struct {
	key       []byte // of the node it knows; nil: it knows no handshake
	takesAll  bool   // it accepts anyone, and proves nothing
	mu        sync.Mutex
	auth      []string // the Authorization headers it saw
	hello     chan protocol.Hello
	downloads []string
	desired   *protocol.DesiredState // what it sends before it asks
	request   *protocol.Request      // what it asks; nothing any agent knows if nil
	result    protocol.Result        // the agent's answer to it
}

func (s *answering) start(t *testing.T) string {
	t.Helper()
	s.hello = make(chan protocol.Hello, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if strings.HasPrefix(r.URL.Path, "/api/agent/bundles/") {
			s.mu.Lock()
			s.downloads = append(s.downloads, auth)
			s.mu.Unlock()
			return
		}
		s.mu.Lock()
		s.auth = append(s.auth, auth)
		s.mu.Unlock()
		var keys *wire.Keys
		if s.key != nil {
			offer, ok := wire.ParseOffer(r.Header.Get(wire.HandshakeHeader))
			if !ok || !offer.From(s.key) {
				w.Header().Set(wire.HandshakeHeader, wire.HandshakeVersion)
				http.Error(w, "invalid node token", http.StatusUnauthorized)
				return
			}
			var answer string
			answer, keys, _ = offer.Answer(s.key)
			w.Header().Set(wire.HandshakeHeader, answer)
		} else if !s.takesAll && auth != "Bearer node-token" {
			http.Error(w, "invalid node token", http.StatusUnauthorized)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c := wire.New(ws)
		if keys != nil {
			c = wire.NewSealed(ws, keys)
		}
		env, err := c.Recv(context.Background())
		if err != nil {
			return
		}
		var h protocol.Hello
		_ = json.Unmarshal(env.Data, &h)
		_ = c.Send(context.Background(), protocol.TypeWelcome, "", protocol.Welcome{NodeID: "node-1"})
		if s.desired != nil {
			_ = c.Send(context.Background(), protocol.TypeDesiredState, "", s.desired)
		}
		ask := protocol.Request{Kind: "nothing it knows"}
		if s.request != nil {
			ask = *s.request
		}
		_ = c.Send(context.Background(), protocol.TypeRequest, "1", ask)
		for env.Type != protocol.TypeResult { // the agent took the welcome and the request
			if env, err = c.Recv(context.Background()); err != nil {
				return
			}
		}
		_ = json.Unmarshal(env.Data, &s.result)
		s.hello <- h
		_, _ = c.Recv(context.Background())
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/agent/connect"
}

func (s *answering) sawToken() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.auth, func(a string) bool { return strings.Contains(a, "node-token") })
}

func agentFor(t *testing.T, dir, url string) *Agent {
	t.Helper()
	docker, log := (&fakeDocker{}).client(t), slog.New(slog.DiscardHandler)
	return &Agent{cfg: Config{DataDir: dir, Token: "node-token"}, log: log, docker: docker, runtime: NewRuntime(docker, log, nil),
		urls: loadServerURLs(dir, url), cp: newControlPlane(docker, dir, "node-token", log), shipper: newLogShipper(docker, newContainerList(docker, log), dir, log),
		access: NewAccessLog("", log), kick: make(chan struct{}, 1), requests: map[string]context.CancelFunc{}, finished: map[string]keptResult{}}
}

// sessionWith runs one session until the other side has heard the agent, or it ended.
func sessionWith(t *testing.T, a *Agent, s *answering) (*protocol.Hello, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- a.session(ctx) }()
	select {
	case h := <-s.hello:
		cancel()
		<-ended
		return &h, nil
	case err := <-ended:
		return nil, err
	}
}

// The control plane proves itself first, and only then gets the token, sealed. What takes its place
// gets neither the token nor a word of the agent, also when it says it is an earlier release's, once
// the real one has proven itself.
func TestTheControlPlaneProvesItself(t *testing.T) {
	dir := t.TempDir()
	impostor := &answering{takesAll: true}
	h, err := sessionWith(t, agentFor(t, dir, impostor.start(t)), impostor)
	if h != nil || !errors.Is(err, wire.ErrUnproven) || impostor.sawToken() {
		t.Fatalf("an impostor heard %v, saw the token: %v (%v)", h, impostor.sawToken(), err)
	}
	stranger := &answering{key: wire.NodeKey("another node")}
	if h, err := sessionWith(t, agentFor(t, dir, stranger.start(t)), stranger); h != nil || err == nil || stranger.sawToken() {
		t.Fatalf("another installation heard %v, saw the token: %v", h, stranger.sawToken())
	}

	genuine := &answering{key: wire.NodeKey("node-token")}
	a := agentFor(t, dir, genuine.start(t))
	h, err = sessionWith(t, a, genuine)
	if err != nil || h == nil || h.Token != "node-token" || genuine.sawToken() {
		t.Fatalf("the control plane heard %+v, saw the token unsealed: %v (%v)", h, genuine.sawToken(), err)
	}
	if _, err := bundleDownloader(a.urls.http, a.cp)(t.Context(), "abc"); err != nil {
		t.Fatal(err)
	}
	if want := "Bearer " + wire.DownloadToken(wire.NodeKey("node-token")); len(genuine.downloads) != 1 || genuine.downloads[0] != want {
		t.Errorf("a download showed %q", genuine.downloads)
	}

	old := &answering{}
	b := agentFor(t, dir, old.start(t)) // the agent started again
	if h, err := sessionWith(t, b, old); h != nil || !errors.Is(err, wire.ErrUnproven) || old.sawToken() {
		t.Fatalf("one that proves nothing any more heard %v, saw the token: %v (%v)", h, old.sawToken(), err)
	}
	// With another token it is another installation's agent.
	if c := newControlPlane(nil, dir, "a new token", slog.New(slog.DiscardHandler)); c.proven.Load() {
		t.Error("the proof is kept for another token")
	}
	if err := os.WriteFile(filepath.Join(dir, provenFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := newControlPlane(nil, dir, "node-token", slog.New(slog.DiscardHandler)); !c.proven.Load() {
		t.Error("a broken record lets anyone be an earlier release")
	}
}

// A control plane of v0.1.0-rc.45 knows only the token in the request: an agent that has not seen a
// newer one connects as before.
func TestAnEarlierControlPlaneStillConnects(t *testing.T) {
	old := &answering{}
	a := agentFor(t, t.TempDir(), old.start(t))
	h, err := sessionWith(t, a, old)
	if err != nil || h == nil || h.Token != "" || !old.sawToken() {
		t.Fatalf("%+v %v", h, err)
	}
	if a.cp.proven.Load() || a.cp.bearer() != "node-token" {
		t.Error("it counts as proven")
	}
	for url, want := range map[string]bool{
		"wss://panel.example.com/api/agent/connect":  true,
		"ws://10.127.0.1:51880/api/agent/connect":    true,
		"ws://servera-server:8080/api/agent/connect": true,
		"ws://192.168.1.5:8080/api/agent/connect":    false,
		"ws://10.128.0.4:8080/api/agent/connect":     false,
	} {
		if vouched(url) != want {
			t.Errorf("vouched(%s) = %v", url, !want)
		}
	}
}

// Something on the way that says it is an earlier release gets the token, once. Neither an address it
// names nor a proof it makes from that token gives it the server (ADR 0117).
func TestAnUnprovenControlPlaneDoesNotBecomeCertain(t *testing.T) {
	dir := t.TempDir()
	receiver := request(t, protocol.RequestStartHomeReceiver, struct{}{})
	evil := "wss://evil.example/api/agent/connect"
	old := &answering{request: &receiver, desired: &protocol.DesiredState{Revision: 1, ControlPlane: &protocol.ControlPlaneURL{URL: evil, Only: true}}}
	url := old.start(t)
	a := agentFor(t, dir, url)
	if _, err := sessionWith(t, a, old); err != nil || old.result.Error != errNeedsProof.Error() {
		t.Fatalf("%+v %v", old.result, err)
	}
	if a.desired == nil || a.desired.ControlPlane != nil || a.urls.dialTarget() != url {
		t.Errorf("it follows to %s: %+v", a.urls.dialTarget(), a.desired)
	}

	thief := &answering{key: wire.NodeKey("node-token"), request: &receiver}
	b := agentFor(t, dir, thief.start(t)) // also after a restart
	if _, err := sessionWith(t, b, thief); err != nil || thief.result.Error != errNeedsProof.Error() {
		t.Fatalf("%+v %v", thief.result, err)
	}
	if c := newControlPlane(nil, dir, "node-token", slog.New(slog.DiscardHandler)); !c.proven.Load() || !c.shown.Load() {
		t.Errorf("remembered: proven %v, shown %v", c.proven.Load(), c.shown.Load())
	}
	if c := newControlPlane(nil, dir, "a new token", slog.New(slog.DiscardHandler)); !c.certain(true, url) {
		t.Error("a new token does not make it certain again")
	}

	// Nor does cutting off the address that says who answers.
	c := agentFor(t, t.TempDir(), url)
	c.urls.current, c.urls.fallback = "wss://panel.example.com/api/agent/connect", url
	if _, err := c.cp.connect(t.Context(), url, c.urls.better()); !errors.Is(err, wire.ErrUnproven) || c.cp.shown.Load() {
		t.Errorf("%v, the token went there: %v", err, c.cp.shown.Load())
	}
}

// The home's agent goes on with a control plane of rc.45 after a newer one had proven itself, as when
// an upgrade was rolled back and is tried again: Docker says which container it dials.
func TestTheHomesAgentTakesAnEarlierControlPlaneBack(t *testing.T) {
	c := newControlPlane(nil, t.TempDir(), "node-token", slog.New(slog.DiscardHandler))
	c.prove()
	old := &answering{}
	at := strings.TrimPrefix(old.start(t), "ws://")
	c.http = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, strings.TrimSuffix(at, "/api/agent/connect"))
	}}}
	conn, err := c.connect(t.Context(), "ws://servera-server:8080/api/agent/connect", true)
	if err != nil || conn.Sealed() || c.shown.Load() {
		t.Fatalf("%v, counts as shown: %v", err, c.shown.Load())
	}
	_ = conn.Close("bye")
	if _, err := c.connect(t.Context(), "ws://"+at, false); !errors.Is(err, wire.ErrUnproven) {
		t.Errorf("another address: %v", err)
	}
}

// The dashboard's new address is followed once it proves itself, with nothing of the token shown.
func TestFollowsAnAddressThatProvesItself(t *testing.T) {
	genuine, other := &answering{key: wire.NodeKey("node-token")}, &answering{takesAll: true}
	a := agentFor(t, t.TempDir(), "wss://panel.old.test/api/agent/connect")
	if err := a.cp.check(t.Context(), other.start(t), "node-1"); err == nil || other.sawToken() {
		t.Errorf("another's address: %v, it saw the token: %v", err, other.sawToken())
	}
	if err := a.cp.check(t.Context(), genuine.start(t), "node-1"); err != nil || genuine.sawToken() {
		t.Errorf("its own: %v, the token went along: %v", err, genuine.sawToken())
	}
}

// An upgrade runs Servera's own images, from a registry this server already uses.
func TestUpgradeTakesOnlyServerasImages(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	for _, c := range []struct {
		name, running, registry, agent, server string
		ok                                     bool
	}{
		{"the official ones", "ghcr.io/servera-build/servera-agent:v1", "", "ghcr.io/servera-build/servera-agent", "ghcr.io/servera-build/servera-server", true},
		{"another's", "ghcr.io/servera-build/servera-agent:v1", "", "docker.io/someone/servera-agent", "ghcr.io/servera-build/servera-server", false},
		{"another's server", "ghcr.io/servera-build/servera-agent:v1", "", "ghcr.io/servera-build/servera-agent", "docker.io/someone/servera-server", false},
		{"another image of the registry", "ghcr.io/servera-build/servera-agent:v1", "", "ghcr.io/servera-build/servera-edge", "ghcr.io/servera-build/servera-server", false},
		{"a longer name", "ghcr.io/servera-build/servera-agent:v1", "", "ghcr.io/servera-build/servera-agent-x", "ghcr.io/servera-build/servera-server", false},
		{"the mirror it runs from", "mirror.example:5000/x/servera-agent" + digest, "", "mirror.example:5000/x/servera-agent", "mirror.example:5000/x/servera-server", true},
		{"back from the mirror", "mirror.example:5000/x/servera-agent" + digest, "", "ghcr.io/servera-build/servera-agent", "ghcr.io/servera-build/servera-server", true},
		{"a mirror it was told of", "ghcr.io/servera-build/servera-agent:v1", "mirror.example:5000/servera", "mirror.example:5000/servera-agent", "mirror.example:5000/servera-server", true},
		{"built here", "servera/agent:v1", "", "servera/agent", "servera/server", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &fakeDocker{containers: map[string]map[string]string{"servera-agent": {}}}
			r := NewRuntime(d.client(t), slog.New(slog.DiscardHandler), nil)
			r.SetAgentImage(c.running)
			r.upgradeRegistry = c.registry
			err := r.StartUpgrade(t.Context(), protocol.StartUpgradeRequest{Version: "v2", AgentImage: c.agent + digest, ServerImage: c.server + digest})
			if (err == nil) != c.ok || (len(d.created) > 0) != c.ok {
				t.Errorf("err %v, started %v", err, d.created)
			}
		})
	}
	r := NewRuntime(nil, slog.New(slog.DiscardHandler), nil)
	for _, bad := range []string{"", "ghcr.io/servera-build/servera-agent:v2", "ghcr.io/servera-build/servera-agent@sha256:abc", "ghcr.io/servera-build/servera-agent" + digest + "@x"} {
		if r.StartUpgrade(t.Context(), protocol.StartUpgradeRequest{Version: "v2", AgentOnly: true, AgentImage: bad}) == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// The edge asks for Servera's own containers on Servera's own network: their bare names could be a
// service's in a network it shares.
func TestEdgeAsksForServerasContainersOnItsNetwork(t *testing.T) {
	e := NewEdge("http://localhost:2019", "", "http://servera-agent:9090/ask")
	raw, err := json.Marshal(e.renderWith([]protocol.Route{
		{Host: "panel.test", Upstreams: []string{"servera-server:8080"}, TLS: "acme"},
		{Host: "s3.test", Upstreams: []string{"servera-server:8081"}, TLS: "acme"},
		{Host: "app.test", Upstreams: []string{"srv-web-1:3000"}, TLS: "acme", AuthURL: "http://servera-server:8080/api/edge/check"},
		{Host: "asleep.test", Asleep: true, TLS: "acme"},
	}, renderOpts{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"dial":"servera-server.servera-system:8080"`, `"dial":"servera-server.servera-system:8081"`, `"dial":"srv-web-1:3000"`,
		`"dial":"servera-agent.servera-system:9090"`, `"endpoint":"http://servera-agent.servera-system:9090/ask"`, `"Host":["servera-server:8080"]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s", want)
		}
	}
	if strings.Contains(string(raw), `"dial":"servera-server:`) || strings.Contains(string(raw), `"dial":"servera-agent:`) {
		t.Error("a bare name is dialled")
	}
}

// upgrade.sh waits until the edge dials none of the names a service could have. A domain behind sign-in
// keeps one in places that are not dialled.
func TestTheUpgradeSeesWhatTheEdgeDials(t *testing.T) {
	script, err := os.ReadFile("../../scripts/upgrade.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`servera-edge grep -qE '([^']+)'`).FindSubmatch(script)
	if m == nil {
		t.Fatal("upgrade.sh does not look")
	}
	bare := regexp.MustCompile(string(m[1]))
	routes := []protocol.Route{
		{Host: "panel.test", Upstreams: []string{"servera-server:8080"}, TLS: "acme"},
		{Host: "app.test", Upstreams: []string{"srv-web-1:3000"}, TLS: "acme", AuthURL: "http://servera-server:8080/api/edge/check"},
		{Host: "asleep.test", Asleep: true, TLS: "acme"},
	}
	for i := range routes {
		raw, err := json.Marshal(NewEdge("http://localhost:2019", "", "http://servera-agent:9090/ask").renderWith(routes[i:i+1], renderOpts{}))
		if err != nil {
			t.Fatal(err)
		}
		if got := bare.Find(raw); got != nil {
			t.Errorf("%s: it would wait for %s", routes[i].Host, got)
		}
		if before := strings.ReplaceAll(string(raw), "."+systemNetwork, ""); before == string(raw) || !bare.MatchString(before) {
			t.Errorf("%s: it does not see the names of v0.1.0-rc.45", routes[i].Host)
		}
	}
}

// Only the edge may ask the agent: Docker says which addresses are its.
func TestOnlyTheEdgeAsks(t *testing.T) {
	d := &fakeDocker{containers: map[string]map[string]string{edgeContainer: {systemNetwork: "172.18.0.3", "servera-env-a": "10.128.0.3"}}}
	a := &Agent{docker: d.client(t)}
	for addr, want := range map[string]bool{"172.18.0.3:4000": true, "10.128.0.3:4000": true, "[::ffff:172.18.0.3]:4000": true, "10.128.0.9:4000": false, "127.0.0.1:4000": true, "x": false} {
		if got := a.fromEdge(&http.Request{RemoteAddr: addr}); got != want {
			t.Errorf("fromEdge(%s) = %v", addr, got)
		}
	}
}

func TestLongestWait(t *testing.T) {
	for addr, want := range map[string]time.Duration{"ws://servera-server:8080/api/agent/connect": 2 * time.Second, "wss://panel.example.com/api/agent/connect": 30 * time.Second} {
		if got := longestWait(addr); got != want {
			t.Errorf("%s: %s, want %s", addr, got, want)
		}
	}
}
