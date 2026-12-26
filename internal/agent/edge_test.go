package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/protocol"
)

func TestEdgeRender(t *testing.T) {
	e := NewEdge("unix:///run/servera-edge/admin.sock", "ops@example.com", "http://servera-agent:9090/ask")
	cfg := e.render([]protocol.Route{
		{Host: "app.example.com", Upstreams: []string{"srv-app-x-0:8080"}, TLS: "acme"},
		{Host: "web.servera.localhost", Upstreams: []string{"srv-web-y-0:3000"}, TLS: "none"},
		{Host: "empty.example.com", TLS: "acme"}, // no upstreams: must be skipped
	})
	raw, _ := json.Marshal(cfg)
	s := string(raw)
	for _, want := range []string{
		`"listen":"unix//run/servera-edge/admin.sock"`,
		`"on_demand":true`,
		`"endpoint":"http://servera-agent.servera-system:9090/ask"`,
		`"dial":"srv-app-x-0:8080"`,
		`"dial":"srv-web-y-0:3000"`,
		`"read_header_timeout":"15s"`,
		`"idle_timeout":"2m"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered config missing %s", want)
		}
	}
	if strings.Contains(s, "empty.example.com") {
		t.Error("route without upstreams must not be rendered")
	}
}

// An exact host wins over a wildcard that also matches it, and a narrower wildcard over a broader
// one; Caddy takes the first matching route.
func TestSortRoutesExactBeforeWildcard(t *testing.T) {
	routes := []protocol.Route{{Host: "*.example.com"}, {Host: "mcp.example.com"}, {Host: "*.dev.example.com"},
		{Host: "example.com"}, {Host: "dev.example.com"}}
	sortRoutes(routes)
	var got []string
	for _, r := range routes {
		got = append(got, r.Host)
	}
	want := "dev.example.com example.com mcp.example.com *.dev.example.com *.example.com"
	if strings.Join(got, " ") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}
}

func TestRenderTCPCertHosts(t *testing.T) {
	e := &Edge{ACMEEmail: "ops@example.com"}
	cfg := e.render([]protocol.Route{{Host: "app.example.com", Upstreams: []string{"a:80"}, TLS: "acme"}},
		CertHost{Host: "tcp.example.com", TLS: "acme"}, CertHost{Host: "203.0.113.7", TLS: "acme"},
		CertHost{Host: "tcp.dev.localhost", TLS: "internal"}, CertHost{Host: "app.example.com", TLS: "acme"})
	tlsApp := cfg["apps"].(obj)["tls"].(obj)
	automate := tlsApp["certificates"].(obj)["automate"].([]string)
	if strings.Join(automate, ",") != "tcp.example.com,203.0.113.7,tcp.dev.localhost" {
		t.Fatalf("automate: %v", automate)
	}
	issuers := map[string]obj{}
	for _, p := range tlsApp["automation"].(obj)["policies"].([]obj) {
		issuers[p["subjects"].([]string)[0]] = p["issuers"].([]obj)[0]
	}
	if iss := issuers["203.0.113.7"]; iss["module"] != "acme" || iss["profile"] != "shortlived" || iss["email"] != "ops@example.com" {
		t.Fatalf("an IP gets Let's Encrypt's six-day profile: %v", iss)
	}
	if iss := issuers["tcp.example.com"]; iss["module"] != "acme" || iss["profile"] != nil {
		t.Fatalf("a name gets a regular certificate: %v", iss)
	}
	if iss := issuers["tcp.dev.localhost"]; iss["module"] != "internal" {
		t.Fatalf("development uses the edge's own CA: %v", iss)
	}
}

// A protected route asks the control plane first, by its own name; one whose address cannot be used
// is left out rather than served open (ADR 0058).
func TestEdgeForwardAuth(t *testing.T) {
	e := NewEdge("unix:///run/servera-edge/admin.sock", "", "")
	cfg := e.render([]protocol.Route{
		{Host: "preview.example.com", Upstreams: []string{"srv-web-x-0:3000"}, TLS: "acme", AuthURL: "https://panel.example.com/api/edge/check"},
		{Host: "local.example.com", Upstreams: []string{"srv-web-y-0:3000"}, TLS: "acme", AuthURL: "http://servera-server:8080/api/edge/check"},
		{Host: "broken.example.com", Upstreams: []string{"srv-web-z-0:3000"}, TLS: "acme", AuthURL: "panel/check"},
	})
	raw, _ := json.Marshal(cfg)
	s := string(raw)
	for _, want := range []string{
		`"dial":"panel.example.com:443"`,
		`"server_name":"panel.example.com"`,
		`"Host":["panel.example.com"]`,
		`"dial":"servera-server.servera-system:8080"`,
		`"uri":"/api/edge/check"`,
		`"X-Servera-Host":["{http.request.hostport}"]`,
		`"handle_response":[{"match":{"status_code":[2]},"routes":[]}]`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered config missing %s", want)
		}
	}
	if strings.Contains(s, "broken.example.com") {
		t.Error("a protected route with an unusable auth address was served")
	}
}

func TestEdgeHidesAccessCookie(t *testing.T) {
	e := NewEdge("unix:///run/servera-edge/admin.sock", "", "")
	raw, _ := json.Marshal(e.render([]protocol.Route{
		{Host: "preview.example.com", Upstreams: []string{"srv-web-x-0:3000"}, TLS: "acme", AuthURL: "https://panel.example.com/api/edge/check"},
		{Host: "open.example.com", Upstreams: []string{"srv-web-y-0:3000"}, TLS: "acme"},
	}))
	if n := strings.Count(string(raw), `servera_access=[^;]*`); n != 1 {
		t.Errorf("the access cookie is stripped on %d routes, want only the protected one", n)
	}
}

func TestHostMatches(t *testing.T) {
	for _, c := range []struct {
		route, host string
		want        bool
	}{
		{"app.example.com", "APP.example.com", true},
		{"*.example.com", "a.example.com", true},
		{"*.example.com", "example.com", false},
		{"*.example.com", "a.b.example.com", false},
		{"*.example.com", ".example.com", false},
		{"*.example.com", "a.example.org", false},
	} {
		if got := hostMatches(c.route, c.host); got != c.want {
			t.Errorf("hostMatches(%q, %q) = %v", c.route, c.host, got)
		}
	}
}

// A route whose servers are all offline answers 503 itself, at once, with no upstreams (ADR 0085).
func TestEdgeRendersUnavailable(t *testing.T) {
	e := NewEdge("unix:///run/servera-edge/admin.sock", "", "")
	raw, _ := json.Marshal(e.render([]protocol.Route{{Host: "gone.example.com", TLS: "acme", Unavailable: true}}))
	s := string(raw)
	for _, want := range []string{`"gone.example.com"`, `"status_code":503`, `"Retry-After":["30"]`, `The server running this service is offline`} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered config missing %s", want)
		}
	}
	if strings.Contains(s, `"reverse_proxy"`) {
		t.Error("an unavailable route proxies")
	}
}

// Behind a Cloudflare Tunnel (ADR 0086): the connector's network is believed, a request that reached
// Cloudflare over HTTP goes on to HTTPS, and the scheme passed on is HTTPS.
func TestEdgeBehindTunnel(t *testing.T) {
	e := NewEdge("unix:///run/servera-edge/admin.sock", "", "http://servera-agent:9090/ask")
	e.TunnelSubnet = "10.200.0.0/24"
	raw, _ := json.Marshal(e.render([]protocol.Route{
		{Host: "web-shop.example.com", Upstreams: []string{"srv-web:80"}, TLS: "none", AuthURL: "http://servera-server:8080/api/v1/edge/auth"},
		{Host: "sleepy.example.com", TLS: "none", Asleep: true, ServiceID: "s", EnvironmentID: "e"},
	}))
	// The computer's own names do not come through it: they are what they are.
	local, _ := json.Marshal(e.render([]protocol.Route{
		{Host: "web-shop.localhost", Upstreams: []string{"srv-web:80"}, TLS: "none", AuthURL: "http://servera-server:8080/api/v1/edge/auth"},
		{Host: "sleepy.localhost", TLS: "none", Asleep: true, ServiceID: "s", EnvironmentID: "e"},
	}))
	for _, want := range []string{`"X-Servera-Proto":["{http.request.scheme}"]`, `"X-Forwarded-Proto":["{http.request.scheme}"]`} {
		if !strings.Contains(string(local), want) {
			t.Errorf("local names: missing %s", want)
		}
	}
	s := string(raw)
	for _, want := range []string{
		`"10.200.0.2/31"`, `"10.200.0.128/25"`, `"173.245.48.0/20"`, // believed: the connector and Cloudflare
		`"status_code":308`, `"Location":["https://{http.request.host}{http.request.uri}"]`,
		`"X-Forwarded-Proto":["http"]`,
		`"X-Servera-Proto":["https"]`, `"X-Forwarded-Proto":["https"]`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered config missing %s", want)
		}
	}
	if strings.Contains(s, "{http.request.scheme}") {
		t.Error("the request's own scheme (http behind the tunnel) is passed on")
	}
	// Without a tunnel nothing of it.
	e.TunnelSubnet = ""
	raw, _ = json.Marshal(e.render([]protocol.Route{{Host: "a.example.com", Upstreams: []string{"x:80"}, TLS: "acme"}}))
	if strings.Contains(string(raw), `"status_code":308`) {
		t.Error("redirect without a tunnel")
	}
}

// A domain check is answered by the edge itself, before a sleeping app is woken, a visitor is sent to
// sign in or an app is asked; only on names that lead somewhere.
func TestEdgeAnswersDomainChecks(t *testing.T) {
	e := NewEdge("unix:///run/servera-edge/admin.sock", "", "http://servera-agent:9090/ask")
	cfg := e.render([]protocol.Route{
		{Host: "sleepy.example.com", TLS: "acme", Asleep: true, ServiceID: "s", EnvironmentID: "e"},
		{Host: "*.example.com", TLS: "acme", Upstreams: []string{"web:80"}, AuthURL: "https://panel.example.com/api/edge/check"},
	})
	servers := cfg["apps"].(obj)["http"].(obj)["servers"].(obj)
	first := servers["https"].(obj)["routes"].([]obj)[0]
	raw, _ := json.Marshal(first)
	if want := `{"handle":[{"handler":"static_response","headers":{"Cache-Control":["no-store"]},"status_code":204}],"match":[{"host":["sleepy.example.com","*.example.com"],"path":["` + protocol.DomainCheckPath + `"]}],"terminal":true}`; string(raw) != want {
		t.Errorf("the first route is %s\nwant %s", raw, want)
	}
	if raw, _ = json.Marshal(servers["http"]); strings.Contains(string(raw), protocol.DomainCheckPath) {
		t.Error("checks are answered where nothing is served")
	}
}

// A route for the apps alone is matched by where the request comes from, beside the one visitors get at
// the same name; without a network of apps there is none (ADR 0115).
func TestRenderInsideRoute(t *testing.T) {
	routes := []protocol.Route{
		{Host: "s3.example.com", Upstreams: []string{"store:80"}, TLS: "acme"},
		{Host: "s3.example.com", Upstreams: []string{"store:80"}, TLS: "none", Inside: true},
	}
	e := &Edge{Inside: []string{"10.129.3.0/24", "10.129.4.0/24"}}
	raw, _ := json.Marshal(e.render(routes))
	want := `{"host":["s3.example.com"],"not":[{"remote_ip":{"ranges":["10.129.3.1/32","10.129.4.1/32"]}}],"remote_ip":{"ranges":["10.129.3.0/24","10.129.4.0/24"]}}`
	if strings.Count(string(raw), want) != 1 {
		t.Errorf("no route for the apps:\n%s", raw)
	}
	// The check of a domain, which anybody can ask for, does not tell of a name for the apps alone.
	if raw, _ := json.Marshal(e.render(routes[1:])); strings.Contains(string(raw), protocol.DomainCheckPath) {
		t.Errorf("the check answers for the apps' name:\n%s", raw)
	}
	e.Inside = nil
	if raw, _ := json.Marshal(e.render(routes[1:])); strings.Contains(string(raw), "store:80") {
		t.Errorf("served to everybody:\n%s", raw)
	}
}

// A route for single environments is matched by their networks alone, whatever others the edge is in
// (ADR 0129): the others' containers, and visitors who send the name, find nothing there.
func TestRenderInsideRouteOfOneNetwork(t *testing.T) {
	e := &Edge{Inside: []string{"10.129.3.0/24", "10.129.4.0/24"}}
	raw, _ := json.Marshal(e.render([]protocol.Route{{Host: protocol.ExtensionsPrivateHost, Upstreams: []string{"servera-server:8082"}, TLS: "none", Inside: true, InsideOf: []string{"10.129.4.0/24"}}}))
	want := `{"host":["api.extensions.servera.internal"],"not":[{"remote_ip":{"ranges":["10.129.4.1/32"]}}],"remote_ip":{"ranges":["10.129.4.0/24"]}}`
	if strings.Count(string(raw), want) != 1 || strings.Contains(string(raw), "10.129.3.") {
		t.Errorf("not for that network alone:\n%s", raw)
	}
}

// An extension calls Servera the moment its container runs, which is before the routes of the new state are
// loaded: its own is there by then, and the others are as they were. Nothing is loaded without need.
func TestTheWayForExtensionsIsThereFirst(t *testing.T) {
	var loads []string
	admin := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		loads = append(loads, string(body))
	}))
	defer admin.Close()
	e := NewEdge(admin.URL, "", "")
	app := func(host, at string) protocol.Route {
		return protocol.Route{Host: host, Upstreams: []string{at}, TLS: "none"}
	}
	way := func(subnets ...string) protocol.Route {
		return protocol.Route{Host: protocol.ExtensionsPrivateHost, Upstreams: []string{"servera-server:8082"}, TLS: "none", Inside: true, InsideOf: subnets}
	}
	one, two := "10.129.4.0/24", "10.129.5.0/24"
	next := []protocol.Route{app("a.test", "10.129.3.9:80"), app("b.test", "10.129.3.8:80"), way(one)}
	for _, step := range []struct {
		when   string
		do     func() error
		has    []string
		hasNot []string
	}{
		{"after a restart it is not known what is served", func() error { return e.Ahead(t.Context(), next) }, nil, nil},
		{"before", func() error { return e.Apply(t.Context(), []protocol.Route{app("a.test", "10.129.3.2:80")}) }, []string{"10.129.3.2:80"}, []string{one}},
		{"ahead", func() error { return e.Ahead(t.Context(), next) }, []string{one, "10.129.3.2:80"}, []string{"10.129.3.9:80", "b.test"}},
		{"ahead again", func() error { return e.Ahead(t.Context(), next) }, nil, nil},
		{"then the rest", func() error { return e.Apply(t.Context(), next) }, []string{one, "10.129.3.9:80", "b.test"}, []string{"10.129.3.2:80"}},
		{"another extension", func() error { return e.Ahead(t.Context(), []protocol.Route{way(one, two)}) }, []string{one, two, "b.test"}, nil},
		{"one that goes", func() error { return e.Ahead(t.Context(), []protocol.Route{way(two)}) }, nil, nil},
	} {
		loads = nil
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.when, err)
		}
		if step.has == nil {
			if len(loads) > 0 {
				t.Errorf("%s: loaded %s", step.when, loads)
			}
			continue
		}
		if len(loads) != 1 {
			t.Fatalf("%s: %d loads", step.when, len(loads))
		}
		for _, s := range step.has {
			if !strings.Contains(loads[0], s) {
				t.Errorf("%s: no %s in %s", step.when, s, loads[0])
			}
		}
		for _, s := range step.hasNot {
			if strings.Contains(loads[0], s) {
				t.Errorf("%s: %s in %s", step.when, s, loads[0])
			}
		}
	}
}

// Names still lead to a server that was the home once: it passes the certificate checks for them on, so
// that the new home has its certificates before they lead there (ADR 0115).
func TestAFormerHomePassesCertificateChecksOn(t *testing.T) {
	routes := []protocol.Route{{Host: "panel.example.com", Upstreams: []string{"10.127.0.2:51880"}, TLS: "acme"}, {Host: "k7f3q.servera.run", Upstreams: []string{"a:80"}, TLS: "acme"},
		{Host: "plain.example.com", Upstreams: []string{"a:80"}, TLS: "none"}}
	first := func(e *Edge) string {
		rs := e.render(routes)["apps"].(obj)["http"].(obj)["servers"].(obj)["http"].(obj)["routes"].([]obj)
		b, _ := json.Marshal(rs[0])
		return string(b)
	}
	const want = `{"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"203.0.113.9:80"}]}],"match":[{"host":["panel.example.com"],"path":["/.well-known/acme-challenge/*"]}],"terminal":true}`
	if got := first(&Edge{ChallengesTo: "203.0.113.9:80", Wildcard: &protocol.WildcardCert{Domain: "k7f3q.servera.run"}}); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := first(&Edge{}); got == want {
		t.Error("an ordinary server passes them on")
	}
}

// A name may lead to several servers, so the check of another one's order may arrive here: the agent asks
// the others. One that was passed on already is not, and no visitor says which service to wake.
func TestCertificateChecksOfOtherServersGoToTheAgent(t *testing.T) {
	routes := []protocol.Route{{Host: "app.example.com", Upstreams: []string{"a:80"}, TLS: "acme"}, {Host: "plain.example.com", Upstreams: []string{"a:80"}, TLS: "none"}}
	for _, e := range []*Edge{{SharesNames: true, AskURL: "http://servera-agent:9090/ask"}, {SharesNames: true, ChallengesTo: "203.0.113.9:80", AskURL: "http://servera-agent:9090/ask"}} {
		rs := e.render(routes)["apps"].(obj)["http"].(obj)["servers"].(obj)["http"].(obj)["routes"].([]obj)
		got, _ := json.Marshal(rs[0])
		want := `{"handle":[{"handler":"reverse_proxy","headers":{"request":{"delete":["X-Servera-Wake"]}},"load_balancing":{"try_duration":"3s","try_interval":"250ms"},"upstreams":[{"dial":"` + onSystemNetwork("servera-agent:9090") + `"}]}],` +
			`"match":[{"host":["app.example.com"],"not":[{"header":{"Servera-Challenge":["*"]}}],"path":["/.well-known/acme-challenge/*"]}],"terminal":true}`
		if string(got) != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// A service, one that wakes and the question whether a visitor may in all get the visitor's address as
// the edge knows it, and nothing a visitor claims about the way the request came.
func TestEdgeTellsWhatItKnowsOfTheVisitor(t *testing.T) {
	e := &Edge{AskURL: "http://servera-agent:9090/ask", TunnelSubnet: "172.30.0.0/16"}
	raw, _ := json.Marshal(e.render([]protocol.Route{
		{Host: "up.example.com", Upstreams: []string{"a:80"}, ServiceID: "s1", EnvironmentID: "e1"},
		{Host: "sleeps.example.com", Asleep: true, ServiceID: "s2", EnvironmentID: "e1"},
		{Host: "closed.example.com", Upstreams: []string{"c:80"}, ServiceID: "s3", EnvironmentID: "e1", AuthURL: "http://servera-server:8080/edge/auth"},
	}))
	var proxies int
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			if v["handler"] == "reverse_proxy" {
				proxies++
				b, _ := json.Marshal(v["headers"])
				for _, want := range []string{`"X-Forwarded-For":["{http.vars.client_ip}"]`, `"X-Real-Ip":["{http.vars.client_ip}"]`,
					`"True-Client-Ip":[{"replace":"{http.vars.client_ip}"`, `"Forwarded",`, `"X-Forwarded-Scheme"`, `"X-Forwarded-Prefix"`} {
					if !strings.Contains(string(b), want) {
						t.Errorf("a proxy without %s: %s", want, b)
					}
				}
			}
			for _, x := range v {
				walk(x)
			}
		}
	}
	var cfg any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	walk(cfg)
	if proxies != 4 {
		t.Errorf("%d proxies, want the three services' and the question", proxies)
	}
}

// Behind a tunnel the connector is believed, which is a container. The network's gateway is none.
func TestEdgeBelievesNoGateway(t *testing.T) {
	for subnet, inside := range map[string][]string{
		"10.200.0.0/24":  {"10.200.0.2", "10.200.0.3", "10.200.0.4", "10.200.0.127", "10.200.0.200", "10.200.0.255"},
		"172.18.0.0/16":  {"172.18.0.2", "172.18.1.1", "172.18.255.254"},
		"fd00:5::/64":    {"fd00:5::2", "fd00:5::ffff:1"},
		"192.168.7.8/29": {"192.168.7.10", "192.168.7.14"},
	} {
		believed := func(a string) bool {
			for _, r := range containers(subnet) {
				if netip.MustParsePrefix(r).Contains(netip.MustParseAddr(a)) {
					return true
				}
			}
			return false
		}
		for _, a := range inside {
			if !believed(a) {
				t.Errorf("%s: %s is a container's and not believed", subnet, a)
			}
		}
		p := netip.MustParsePrefix(subnet)
		if believed(p.Addr().Next().String()) || believed("8.8.8.8") {
			t.Errorf("%s: more than containers believed: %v", subnet, containers(subnet))
		}
	}
	if containers("") != nil {
		t.Error("no network, and still something believed")
	}
}
