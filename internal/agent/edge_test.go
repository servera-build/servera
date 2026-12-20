package agent

import (
	"encoding/json"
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
		`"endpoint":"http://servera-agent:9090/ask"`,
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
		`"dial":"servera-server:8080"`,
		`"uri":"/api/edge/check"`,
		`"X-Servera-Host":["{http.request.host}"]`,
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
	s := string(raw)
	for _, want := range []string{
		`"10.200.0.0/24"`, `"173.245.48.0/20"`, // believed: the connector and Cloudflare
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
