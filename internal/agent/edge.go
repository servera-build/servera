package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/servera-build/servera/internal/protocol"
)

// Edge configures the node's Caddy edge proxy through its admin API.
//
// The whole configuration is rendered from the desired routes and loaded atomically with
// POST /load, so the proxy never holds a half-applied state. Caddy keeps serving the
// previous config if a load fails.
type Edge struct {
	AdminURL string // e.g. http://servera-edge:2019
	// ACMEEmail enables automatic HTTPS for routes with TLS "acme".
	ACMEEmail string
	// AskURL is served by the agent itself (never by the control plane) so certificate
	// decisions keep working when the control plane is unreachable.
	AskURL string
	// AccessSocket is where Caddy streams access logs (next to the admin socket); empty
	// when the admin API is reached over TCP.
	AccessSocket string
	// TunnelSubnet is servera-system's subnet when requests come through a Cloudflare Tunnel's
	// connector there (ADR 0086): its forwarded headers are believed, and a request that reached
	// Cloudflare over HTTP is sent on to HTTPS. Empty otherwise.
	TunnelSubnet string

	http        *http.Client
	adminListen string
	lastHash    string
	// degraded says what the edge could not do with the last config it took (its image has no rate
	// limit module): reported with every apply until the config changes.
	degraded string
}

// NewEdge creates an edge client. adminURL may be http://host:port or unix:///path/to.sock;
// a unix socket keeps the admin API unreachable from workloads that share a network with
// the proxy.
func NewEdge(adminURL, acmeEmail, askURL string) *Edge {
	e := &Edge{AdminURL: adminURL, ACMEEmail: acmeEmail, AskURL: askURL, http: &http.Client{Timeout: 30 * time.Second}}
	if strings.HasPrefix(adminURL, "unix://") {
		sock := strings.TrimPrefix(adminURL, "unix://")
		e.adminListen = "unix/" + sock
		e.AccessSocket = filepath.Join(filepath.Dir(sock), "access.sock")
		e.AdminURL = "http://caddy-admin"
		e.http.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}}
	} else if u, err := url.Parse(adminURL); err == nil {
		e.adminListen = ":" + u.Port()
	}
	return e
}

// CertHost is a name the edge keeps a certificate for without serving HTTP on it: a TCP
// proxy's host (ADR 0037). TLS is acme or internal.
type CertHost struct{ Host, TLS string }

// Apply loads the routes into Caddy if they changed since the last successful load, with
// certificates kept for certs as well.
func (e *Edge) Apply(ctx context.Context, routes []protocol.Route, certs ...CertHost) error {
	body, err := json.Marshal(e.render(routes, certs...))
	if err != nil {
		return err
	}
	hash := fmt.Sprintf("%x", body)
	if hash == e.lastHash {
		if e.degraded != "" {
			return errors.New(e.degraded)
		}
		return nil
	}
	err = e.load(ctx, body)
	if err != nil && strings.Contains(err.Error(), "rate_limit") && hasRateLimits(routes) {
		// An edge image without the rate limit module (stock Caddy) refuses the whole config: it
		// serves the routes without their limits rather than not at all (ADR 0063).
		plain, merr := json.Marshal(e.renderWith(routes, false, certs...))
		if merr != nil {
			return merr
		}
		if err = e.load(ctx, plain); err == nil {
			e.lastHash = hash
			e.degraded = "edge has no rate limit module: domains are served without their rate limits until the edge runs Servera's edge image"
			return errors.New(e.degraded)
		}
	}
	if err != nil {
		return err
	}
	e.lastHash, e.degraded = hash, ""
	return nil
}

// load replaces Caddy's whole configuration; Caddy keeps the old one if it refuses the new one.
func (e *Edge) load(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.AdminURL+"/load", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.HasPrefix(e.adminListen, "unix/") {
		req.Host = "" // Caddy accepts only an empty Host on unix-socket admin endpoints
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return fmt.Errorf("edge admin api: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("edge rejected config: %s: %s", resp.Status, msg)
	}
	return nil
}

func hasRateLimits(routes []protocol.Route) bool {
	return slices.ContainsFunc(routes, func(r protocol.Route) bool { return r.RateLimit != nil })
}

// rateLimit is the edge handler that turns away a client address's requests beyond the route's
// limit with 429 (caddy-ratelimit, in Servera's edge image; ADR 0063). The window slides, and the
// client is who Caddy takes it to be: the connection's address, or Cloudflare's word for it when the
// connection comes from Cloudflare (see trustedProxies).
func rateLimit(host string, rl protocol.RateLimit) obj {
	return obj{
		"handler": "rate_limit",
		"rate_limits": obj{host: obj{
			"key":        "{http.vars.client_ip}",
			"window":     fmt.Sprintf("%ds", rl.WindowSeconds),
			"max_events": rl.Requests,
		}},
	}
}

type obj = map[string]any

// sortRoutes orders routes the way the first matching one should win: exact hosts before
// wildcards, and a more specific wildcard before a broader one (*.dev.example.com before
// *.example.com), so mcp.example.com reaches its own service even when *.example.com is another
// service's. Ties sort by name, so the config is stable.
func sortRoutes(routes []protocol.Route) {
	sort.SliceStable(routes, func(i, j int) bool {
		a, b := routes[i].Host, routes[j].Host
		wa, wb := strings.HasPrefix(a, "*."), strings.HasPrefix(b, "*.")
		if wa != wb {
			return !wa
		}
		if wa {
			if la, lb := strings.Count(a, "."), strings.Count(b, "."); la != lb {
				return la > lb
			}
		}
		return a < b
	})
}

// render is Caddy's configuration for the routes.
func (e *Edge) render(routes []protocol.Route, certs ...CertHost) obj {
	return e.renderWith(routes, true, certs...)
}

// renderWith is render; limits false leaves out the routes' rate limits.
func (e *Edge) renderWith(routes []protocol.Route, limits bool, certs ...CertHost) obj {
	sorted := append([]protocol.Route(nil), routes...)
	sortRoutes(sorted)

	var httpRoutes, httpsRoutes []obj
	var acmeHosts, internalHosts []string
	for _, r := range sorted {
		ups := make([]obj, 0, len(r.Upstreams))
		for _, u := range r.Upstreams {
			ups = append(ups, obj{"dial": u})
		}
		if r.Asleep {
			// A service that sleeps is woken by the agent, which sends the client back (ADR 0066).
			wake, ok := e.wakeUpstream()
			if !ok {
				continue
			}
			ups = []obj{{"dial": wake}}
		}
		if len(ups) == 0 && !r.Unavailable {
			continue
		}
		handlers := []obj{}
		// Before sign-in too: a client hammering a protected host is turned away here.
		if limits && r.RateLimit != nil && r.RateLimit.Requests > 0 && r.RateLimit.WindowSeconds > 0 {
			handlers = append(handlers, rateLimit(r.Host, *r.RateLimit))
		}
		if r.AuthURL != "" {
			auth, ok := forwardAuth(r.AuthURL, e.scheme())
			if !ok {
				continue // never serve a protected host unprotected
			}
			handlers = append(handlers, auth)
		}
		if r.Unavailable {
			// Every server running it is offline: say so at once (Retry-After for clients that
			// honour it), rather than trying replicas that cannot answer.
			route := obj{"match": []obj{{"host": []string{r.Host}}}, "terminal": true, "handle": append(handlers, obj{
				"handler":     "static_response",
				"status_code": 503,
				"headers":     obj{"Retry-After": []string{"30"}, "Content-Type": []string{"text/plain; charset=utf-8"}, "Cache-Control": []string{"no-store"}},
				"body":        "The server running this service is offline. It answers again when the server is back.\n",
			})}
			switch r.TLS {
			case "acme":
				acmeHosts = append(acmeHosts, r.Host)
				httpsRoutes = append(httpsRoutes, route)
			case "internal":
				internalHosts = append(internalHosts, r.Host)
				httpsRoutes = append(httpsRoutes, route)
			default:
				httpRoutes = append(httpRoutes, route)
			}
			continue
		}
		if r.Asleep {
			proxy := route0(ups)
			proxy["headers"] = obj{"request": obj{"set": obj{
				wakeHeader:          []string{r.ServiceID + "/" + r.EnvironmentID},
				"X-Forwarded-Proto": []string{e.scheme()},
			}}}
			handlers = append(handlers, proxy)
			route := obj{"match": []obj{{"host": []string{r.Host}}}, "handle": handlers, "terminal": true}
			switch r.TLS {
			case "acme":
				acmeHosts = append(acmeHosts, r.Host)
				httpsRoutes = append(httpsRoutes, route)
			case "internal":
				internalHosts = append(internalHosts, r.Host)
				httpsRoutes = append(httpsRoutes, route)
			default:
				httpRoutes = append(httpRoutes, route)
			}
			continue
		}
		route := obj{
			"match": []obj{{"host": []string{r.Host}}},
			"handle": append(handlers, obj{
				"handler":   "reverse_proxy",
				"upstreams": ups,
				// Retry other replicas briefly instead of failing the request during a rollout, each try
				// on the next replica (round robin), so a replica on a server that just died costs a
				// request one short dial timeout, not the whole try (ADR 0031).
				"load_balancing": obj{"selection_policy": obj{"policy": "round_robin"}, "try_duration": "5s", "try_interval": "250ms"},
				"transport":      obj{"protocol": "http", "dial_timeout": "1s"},
				// Every request gets an ID, passed to the app and returned to the client,
				// so a request can be found in the HTTP logs (servera logs --http --request-id).
				"headers": obj{
					"request": obj{"set": obj{
						"X-Forwarded-Host": []string{"{http.request.host}"},
						"X-Request-Id":     []string{"{http.request.uuid}"},
					}},
					"response": obj{"set": obj{"X-Request-Id": []string{"{http.request.uuid}"}}},
				},
			}),
			"terminal": true,
		}
		if r.AuthURL != "" {
			// The access cookie is the edge's: the service never sees it, so its logs cannot leak it.
			proxy := route["handle"].([]obj)[len(route["handle"].([]obj))-1]
			proxy["headers"].(obj)["request"].(obj)["replace"] = obj{
				"Cookie": []obj{{"search_regexp": `(^|;\s*)` + edgeAccessCookie + `=[^;]*;?\s*`, "replace": "$1"}},
			}
		}
		switch r.TLS {
		case "acme":
			acmeHosts = append(acmeHosts, r.Host)
			httpsRoutes = append(httpsRoutes, route)
		case "internal":
			internalHosts = append(internalHosts, r.Host)
			httpsRoutes = append(httpsRoutes, route)
		default:
			httpRoutes = append(httpRoutes, route)
		}
	}

	if e.TunnelSubnet != "" {
		// Cloudflare reached over HTTP: on to HTTPS, which Cloudflare serves (ADR 0086). Only the
		// connector is believed about the scheme.
		toHTTPS := obj{
			"match": []obj{{"header": obj{"X-Forwarded-Proto": []string{"http"}}, "remote_ip": obj{"ranges": []string{e.TunnelSubnet}}}},
			"handle": []obj{{
				"handler":     "static_response",
				"status_code": 308,
				"headers":     obj{"Location": []string{"https://{http.request.host}{http.request.uri}"}},
			}},
			"terminal": true,
		}
		httpRoutes = append([]obj{toHTTPS}, httpRoutes...)
	}
	notFound := obj{"handle": []obj{{
		"handler":     "static_response",
		"status_code": 404,
		"body":        "No service is deployed at this address.\n",
	}}}
	servers := obj{
		"http": e.withEdgeTimeouts(obj{
			"listen":          []string{":80"},
			"routes":          append(httpRoutes, notFound),
			"automatic_https": obj{"disable_redirects": len(httpsRoutes) == 0},
			"logs":            obj{},
		}),
	}
	if len(httpsRoutes) > 0 {
		servers["https"] = e.withEdgeTimeouts(obj{
			"listen": []string{":443"},
			"routes": append(httpsRoutes, notFound),
			"logs":   obj{},
		})
	}
	apps := obj{"http": obj{"servers": servers}}

	var policies []obj
	if len(acmeHosts) > 0 {
		issuer := obj{"module": "acme"}
		if e.ACMEEmail != "" {
			issuer["email"] = e.ACMEEmail
		}
		// On-demand: a certificate is requested only when the first TLS handshake for the
		// host arrives (and the agent's ask endpoint approves it). Imported or newly added
		// domains whose DNS does not point here yet therefore never trigger failing ACME
		// orders that would burn Let's Encrypt rate limits.
		policies = append(policies, obj{"subjects": acmeHosts, "issuers": []obj{issuer}, "on_demand": true})
	}
	if len(internalHosts) > 0 {
		policies = append(policies, obj{"subjects": internalHosts, "issuers": []obj{{"module": "internal"}}})
	}
	// TCP proxy hosts: requested up front, since no HTTP request ever asks for them. Let's
	// Encrypt issues an IP address only a six-day certificate (the shortlived profile).
	var automate []string
	routed := map[string]bool{}
	for _, h := range append(acmeHosts, internalHosts...) {
		routed[h] = true
	}
	for _, c := range certs {
		if c.Host == "" || routed[c.Host] || slices.Contains(automate, c.Host) {
			continue
		}
		automate = append(automate, c.Host)
		issuer := obj{"module": "internal"}
		if c.TLS == "acme" {
			issuer = obj{"module": "acme"}
			if e.ACMEEmail != "" {
				issuer["email"] = e.ACMEEmail
			}
			if net.ParseIP(c.Host) != nil {
				issuer["profile"] = "shortlived"
			}
		}
		policies = append(policies, obj{"subjects": []string{c.Host}, "issuers": []obj{issuer}})
	}
	if len(policies) > 0 {
		tlsApp := obj{"automation": obj{"policies": policies}}
		if e.AskURL != "" {
			tlsApp["automation"].(obj)["on_demand"] = obj{"permission": obj{"module": "http", "endpoint": e.AskURL}}
		}
		if len(automate) > 0 {
			tlsApp["certificates"] = obj{"automate": automate}
		}
		apps["tls"] = tlsApp
	}
	cfg := obj{
		"admin": obj{"listen": e.adminListen, "config": obj{"persist": true}},
		"apps":  apps,
	}
	if e.AccessSocket != "" {
		// Access logs go only to the agent's socket (not the container log). soft_start
		// lets Caddy load the config and keep serving while the agent is not listening.
		cfg["logging"] = obj{"logs": obj{
			"default": obj{"exclude": []string{"http.log.access"}},
			"access": obj{
				"writer":  obj{"output": "net", "address": "unix/" + e.AccessSocket, "soft_start": true},
				"encoder": obj{"format": "json"},
				"include": []string{"http.log.access"},
			},
		}}
	}
	return cfg
}

// wakeUpstream is the agent's own endpoint, which wakes sleeping services: the host of AskURL.
func (e *Edge) wakeUpstream() (string, bool) {
	u, err := url.Parse(e.AskURL)
	if err != nil || u.Host == "" {
		return "", false
	}
	if u.Port() == "" {
		return u.Host + ":80", true
	}
	return u.Host, true
}

// route0 is a plain reverse proxy to ups, long enough to wait for a service that wakes.
func route0(ups []obj) obj {
	return obj{"handler": "reverse_proxy", "upstreams": ups,
		"transport": obj{"protocol": "http", "dial_timeout": "3s", "response_header_timeout": "120s"}}
}

// withEdgeTimeouts bounds what a client can hold open without sending a request: its headers must
// arrive within 15 seconds (a client trickling them in, slowloris, cannot tie up connections),
// and an idle keep-alive connection closes after two minutes. Bodies and responses have no limit:
// uploads, server-sent events and WebSockets run as long as they need.
// edgeAccessCookie is the control plane's cookie for a protected host (server/edgeauth.go).
const edgeAccessCookie = "servera_access"

// forwardAuth asks authURL whether a request may pass (ADR 0058), as Caddy's forward_auth does: the
// request goes there as a GET with its host, path and cookies; a 2xx answer lets it on to the
// service, anything else (a redirect to sign in, the cookie that ends it) goes back to the client.
func forwardAuth(authURL, scheme string) (obj, bool) {
	u, err := url.Parse(authURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, false
	}
	dial := u.Host
	if u.Port() == "" {
		dial += map[string]string{"http": ":80", "https": ":443"}[u.Scheme]
	}
	transport := obj{"protocol": "http", "dial_timeout": "3s"}
	if u.Scheme == "https" {
		transport["tls"] = obj{"server_name": u.Hostname()}
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return obj{
		"handler":   "reverse_proxy",
		"upstreams": []obj{{"dial": dial}},
		"transport": transport,
		"rewrite":   obj{"method": "GET", "uri": path},
		"headers": obj{"request": obj{"set": obj{
			// The control plane is reached by its own name, not the protected host's.
			"Host":             []string{u.Host},
			"X-Servera-Host":   []string{"{http.request.host}"},
			"X-Servera-Uri":    []string{"{http.request.uri}"},
			"X-Servera-Proto":  []string{scheme},
			"X-Servera-Method": []string{"{http.request.method}"},
		}}},
		// A 2xx is an empty handle_response route: the request goes on to the service.
		"handle_response": []obj{{"match": obj{"status_code": []int{2}}, "routes": []obj{}}},
	}, true
}

func (e *Edge) withEdgeTimeouts(server obj) obj {
	server["read_header_timeout"] = "15s"
	server["idle_timeout"] = "2m"
	// A request through Cloudflare's proxy (a domain with the orange cloud) comes from Cloudflare:
	// the client is the address Cloudflare names. Only Cloudflare's own addresses are believed, so
	// a client that connects directly cannot claim to be someone else (ADR 0063). Behind a tunnel,
	// the connector on servera-system is the one that names it (ADR 0086).
	ranges := cloudflareRanges
	if e.TunnelSubnet != "" {
		ranges = append(slices.Clone(cloudflareRanges), e.TunnelSubnet)
	}
	server["trusted_proxies"] = obj{"source": "static", "ranges": ranges}
	server["client_ip_headers"] = []string{"Cf-Connecting-Ip"}
	return server
}

// cloudflareRanges are Cloudflare's addresses, as published at https://www.cloudflare.com/ips/.
var cloudflareRanges = []string{
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
	"108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
	"162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
	"2a06:98c0::/29", "2c0f:f248::/32",
}

// scheme is how the visitor reached the edge, as passed on to the agent and the control plane:
// behind a tunnel always HTTPS (Cloudflare served it; HTTP is redirected first), otherwise the
// request's own.
func (e *Edge) scheme() string {
	if e.TunnelSubnet != "" {
		return "https"
	}
	return "{http.request.scheme}"
}
