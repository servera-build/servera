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
	"net/netip"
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
	// Mark is what this edge calls itself where a check asks which one answers.
	Mark string
	// ChallengesTo is where a former home's edge passes on the certificate checks of the names it serves
	// that are not its own (protocol.DesiredState.ChallengesTo).
	ChallengesTo string
	// SharesNames: other servers' edges serve the same names, so a certificate check may be about an order of
	// theirs. The agent asks them (challenges.go).
	SharesNames bool
	// Inside are the subnets of the environment networks, whose containers alone get a route that is
	// for them only (protocol.Route.Inside).
	Inside []string
	// Wildcard is the free name's certificate (ADR 0094): one for the name and every app under it,
	// got through DNS challenges. Nil on edges no free name points at.
	Wildcard *protocol.WildcardCert

	http        *http.Client
	adminListen string
	lastHash    string
	// served and certs are what Apply loaded last.
	served []protocol.Route
	certs  []CertHost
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
	// An edge image without one of Servera's modules refuses the whole config: it is loaded again
	// without what the edge lacks, rather than not at all. Without the stream guard, streams are
	// cut on reloads as Caddy does by default (ADR 0096); without rate limits, domains are served
	// without them, and that is reported (ADR 0063).
	opts := renderOpts{limits: true, guard: true, wildcard: true}
	degraded := ""
	for {
		err = e.load(ctx, body)
		if err == nil {
			break
		}
		switch msg := err.Error(); {
		case opts.guard && strings.Contains(msg, "servera_stream"):
			opts.guard = false
		case opts.limits && strings.Contains(msg, "rate_limit") && hasRateLimits(routes):
			opts.limits = false
			degraded = "edge has no rate limit module: domains are served without their rate limits until the edge runs Servera's edge image"
		case opts.wildcard && e.Wildcard != nil && strings.Contains(msg, "acmedns"):
			// Each app's name then gets a certificate of its own, as before (ADR 0094).
			opts.wildcard = false
			degraded = "edge has no acme-dns module: the free name's apps get a certificate each until the edge runs Servera's edge image"
		default:
			return err
		}
		if body, err = json.Marshal(e.renderWith(routes, opts, certs...)); err != nil {
			return err
		}
	}
	e.lastHash, e.degraded, e.served, e.certs = hash, degraded, routes, certs
	if degraded != "" {
		return errors.New(degraded)
	}
	return nil
}

// Ahead loads the routes that a new container asks from its first moment on, those to single networks
// (ADR 0129), beside what the edge serves now: the others wait until their containers run. A restarted agent
// does not know what the edge serves, and leaves all of it to Apply.
func (e *Edge) Ahead(ctx context.Context, routes []protocol.Route) error {
	if e.lastHash == "" {
		return nil
	}
	with, more := slices.Clone(e.served), false
	for _, r := range routes {
		if len(r.InsideOf) == 0 {
			continue
		}
		i := slices.IndexFunc(with, func(s protocol.Route) bool { return s.Host == r.Host && len(s.InsideOf) > 0 })
		switch {
		case i < 0:
			with, more = append(with, r), true
		case slices.ContainsFunc(r.InsideOf, func(n string) bool { return !slices.Contains(with[i].InsideOf, n) }):
			with[i], more = r, true
		}
	}
	if !more {
		return nil
	}
	return e.Apply(ctx, with, e.certs...)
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
// connection comes from Cloudflare (see trustedProxies). One client has many IPv6 addresses to choose from,
// so those count together by the /64 around them, which clientNetwork finds.
func rateLimit(host string, rl protocol.RateLimit) []obj {
	return []obj{clientNetwork(), {
		"handler": "rate_limit",
		"rate_limits": obj{host: obj{
			"key":        "{servera.client_network}",
			"window":     fmt.Sprintf("%ds", rl.WindowSeconds),
			"max_events": rl.Requests,
		}},
	}}
}

// clientNetwork gives {servera.client_network} the client's IPv4 address, or the first four groups of its
// IPv6 address, always written the same way. Caddy writes the address in its shortest form, where "::"
// stands for two groups of zeros or more, so the patterns tell where in the address it is.
func clientNetwork() obj {
	const g = `([0-9a-f]+)`
	mapping := func(pattern, network string) obj {
		return obj{"input_regexp": "^" + pattern, "outputs": []string{network}}
	}
	return obj{
		"handler": "map", "source": "{http.vars.client_ip}", "destinations": []string{"{servera.client_network}"},
		"defaults": []string{"{http.vars.client_ip}"},
		"mappings": []obj{
			mapping(g+":"+g+":"+g+":"+g+":", "$1:$2:$3:$4"),
			mapping(g+":"+g+":"+g+"::", "$1:$2:$3:0"),
			mapping(g+":"+g+"::", "$1:$2:0:0"),
			mapping(g+"::"+g+"(:[0-9a-f]+){4}$", "$1:0:0:$2"),
			mapping(g+"::", "$1:0:0:0"),
		},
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
	return e.renderWith(routes, renderOpts{limits: true, guard: true, wildcard: true}, certs...)
}

// renderOpts says which of Servera's edge modules the configuration uses: an edge image from
// before one of them refuses a configuration naming it.
type renderOpts struct {
	limits   bool // rate limits (ADR 0063)
	guard    bool // streams that outlive reloads (ADR 0096)
	wildcard bool // the free name's certificate through acme-dns (ADR 0094)
}

// coveredBy says whether host is served with the certificate for domain and *.domain: the domain
// itself, or a name one level under it (a wildcard certificate covers no deeper).
func coveredBy(host, domain string) bool {
	if domain == "" {
		return false
	}
	if host == domain || host == "*."+domain {
		return true
	}
	label, ok := strings.CutSuffix(host, "."+domain)
	return ok && label != "" && !strings.Contains(label, ".")
}

// streamCloseDelay is how long a proxy's WebSockets outlive the configuration that opened them;
// the stream guard ends sooner those whose route lost its access (ADR 0096).
const streamCloseDelay = "24h"

// accessKey is what a stream through a route was let in for: its host, the service and
// environment it reaches, and the sign-in it passed. A reload that changes it ends the stream; one
// that changes only upstreams, rate limits or sleep does not (ADR 0096).
func accessKey(r protocol.Route) string {
	return strings.Join([]string{r.Host, r.ServiceID, r.EnvironmentID, r.AuthURL}, "\x00")
}

// renderWith is render with only the modules opts allows.
func (e *Edge) renderWith(routes []protocol.Route, opts renderOpts, certs ...CertHost) obj {
	limits := opts.limits
	sorted := append([]protocol.Route(nil), routes...)
	sortRoutes(sorted)

	var httpRoutes, httpsRoutes []obj
	var acmeHosts, internalHosts []string
	for _, r := range sorted {
		ups := make([]obj, 0, len(r.Upstreams))
		for _, u := range r.Upstreams {
			ups = append(ups, obj{"dial": onSystemNetwork(u)})
		}
		if r.Asleep {
			// A service that sleeps is woken by the agent, which sends the client back (ADR 0066).
			wake, ok := e.wakeUpstream()
			if !ok {
				continue
			}
			ups = []obj{{"dial": wake}}
		}
		inside := e.Inside
		if len(r.InsideOf) > 0 {
			inside = r.InsideOf
		}
		if len(ups) == 0 && !r.Unavailable || r.Inside && len(inside) == 0 {
			continue
		}
		handlers := []obj{}
		if opts.guard {
			// First: every request, a stream above all, is registered under the route's access.
			handlers = append(handlers, obj{"handler": "servera_stream_guard", "key": accessKey(r)})
		}
		// Before sign-in too: a client hammering a protected host is turned away here.
		if limits && r.RateLimit != nil && r.RateLimit.Requests > 0 && r.RateLimit.WindowSeconds > 0 {
			handlers = append(handlers, rateLimit(r.Host, *r.RateLimit)...)
		}
		if r.AuthURL != "" {
			auth, ok := forwardAuth(r.AuthURL, e.scheme(r.Host))
			if !ok {
				continue // never serve a protected host unprotected
			}
			handlers = append(handlers, auth)
		}
		if r.Unavailable {
			// Every server running it is offline: say so at once (Retry-After for clients that
			// honour it), rather than trying replicas that cannot answer.
			route := obj{"match": []obj{{"host": []string{r.Host}}}, "terminal": true, "handle": append(handlers, pageOr(awayPage, obj{
				"handler":     "static_response",
				"status_code": 503,
				"headers":     obj{"Retry-After": []string{"30"}, "Content-Type": []string{"text/plain; charset=utf-8"}, "Cache-Control": []string{"no-store"}},
				"body":        "The server running this service is offline. It answers again when the server is back.\n",
			}))}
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
			if opts.guard {
				proxy["stream_close_delay"] = streamCloseDelay
			}
			proxy["headers"] = obj{"request": aboutVisitor(obj{
				wakeHeader:          []string{r.ServiceID + "/" + r.EnvironmentID},
				"X-Forwarded-Proto": []string{e.scheme(r.Host)},
			})}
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
					"request": aboutVisitor(obj{
						// With its port: the address in the visitor's browser, which apps compare its Origin with.
						"X-Forwarded-Host": []string{"{http.request.hostport}"},
						"X-Request-Id":     []string{"{http.request.uuid}"},
					}),
					"response": obj{"set": obj{"X-Request-Id": []string{"{http.request.uuid}"}}},
				},
			}),
			"terminal": true,
		}
		if r.Inside {
			route["match"] = []obj{insideMatch(r.Host, inside)}
		}
		if opts.guard {
			handle := route["handle"].([]obj)
			handle[len(handle)-1]["stream_close_delay"] = streamCloseDelay
		}
		if r.AuthURL != "" {
			// The access cookie is the edge's: the service never sees it, so its logs cannot leak it.
			proxy := route["handle"].([]obj)[len(route["handle"].([]obj))-1]
			proxy["headers"].(obj)["request"].(obj)["replace"].(obj)["Cookie"] =
				[]obj{{"search_regexp": `(^|;\s*)` + edgeAccessCookie + `=[^;]*;?\s*`, "replace": "$1"}}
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

	if hosts := servedHosts(httpRoutes); len(hosts) > 0 {
		httpRoutes = append([]obj{e.checkRoute(hosts)}, httpRoutes...)
	}
	if hosts := servedHosts(httpsRoutes); len(hosts) > 0 {
		httpsRoutes = append([]obj{e.checkRoute(hosts)}, httpsRoutes...)
	}
	if e.TunnelSubnet != "" {
		// Cloudflare reached over HTTP: on to HTTPS, which Cloudflare serves (ADR 0086). Only the
		// connector is believed about the scheme.
		toHTTPS := obj{
			"match": []obj{{"header": obj{"X-Forwarded-Proto": []string{"http"}}, "remote_ip": obj{"ranges": containers(e.TunnelSubnet)}}},
			"handle": []obj{{
				"handler":     "static_response",
				"status_code": 308,
				"headers":     obj{"Location": []string{"https://{http.request.host}{http.request.uri}"}},
			}},
			"terminal": true,
		}
		httpRoutes = append([]obj{toHTTPS}, httpRoutes...)
	}
	notFound := obj{"handle": []obj{pageOr(emptyPage, obj{
		"handler":     "static_response",
		"status_code": 404,
		"body":        "No service is deployed at this address.\n",
	})}}
	servers := obj{
		"http": e.withEdgeTimeouts(obj{
			"listen":          []string{":80"},
			"routes":          append(httpRoutes, notFound),
			"errors":          errorPages(),
			"automatic_https": obj{"disable_redirects": len(httpsRoutes) == 0},
			"logs":            obj{},
		}),
	}
	if len(httpsRoutes) > 0 {
		servers["https"] = e.withEdgeTimeouts(obj{
			"listen": []string{":443"},
			"routes": append(httpsRoutes, notFound),
			"errors": errorPages(),
			"logs":   obj{},
		})
	}
	apps := obj{"http": obj{"servers": servers}}
	if opts.guard {
		apps["servera_streams"] = obj{}
	}

	var policies []obj
	var wildcardHosts []string
	if w := e.Wildcard; opts.wildcard && w != nil && w.Domain != "" {
		// The free name and its apps: one certificate, its challenge in DNS through the names
		// service, so a new app costs no certificate of its own (ADR 0094). Its hosts get none on
		// demand, which would spend the shared domain's Let's Encrypt limit.
		onDemand := acmeHosts[:0:0]
		for _, h := range acmeHosts {
			if coveredBy(h, w.Domain) {
				wildcardHosts = append(wildcardHosts, h)
			} else {
				onDemand = append(onDemand, h)
			}
		}
		acmeHosts = onDemand
		issuer := obj{"module": "acme", "challenges": obj{
			"dns": obj{"provider": obj{"name": "acmedns", "server_url": w.ACMEDNS.ServerURL, "username": w.ACMEDNS.Username,
				"password": w.ACMEDNS.Password, "subdomain": w.ACMEDNS.Subdomain}},
			"http":     obj{"disabled": true},
			"tls-alpn": obj{"disabled": true},
		}}
		if e.ACMEEmail != "" {
			issuer["email"] = e.ACMEEmail
		}
		policies = append(policies, obj{"subjects": []string{w.Domain, "*." + w.Domain}, "issuers": []obj{issuer}})
		if srv, ok := servers["https"].(obj); ok && len(wildcardHosts) > 0 {
			srv["automatic_https"] = obj{"skip_certificates": wildcardHosts}
			// Caddy leaves out its own redirects when no host needs a certificate of its own.
			toHTTPS := obj{
				"match": []obj{{"host": wildcardHosts}},
				"handle": []obj{{
					"handler":     "static_response",
					"status_code": 308,
					"headers":     obj{"Location": []string{"https://{http.request.host}{http.request.uri}"}},
				}},
				"terminal": true,
			}
			servers["http"].(obj)["routes"] = append(slices.Clone(httpRoutes), toHTTPS, notFound)
		}
	}
	if agent, ok := e.wakeUpstream(); len(acmeHosts) > 0 && (e.ChallengesTo != "" || e.SharesNames && ok) {
		// Caddy answers the checks of its own orders before any route: these are another server's.
		pass := obj{
			"match":    []obj{{"host": acmeHosts, "path": []string{challengePath + "*"}}},
			"handle":   []obj{{"handler": "reverse_proxy", "upstreams": []obj{{"dial": e.ChallengesTo}}}},
			"terminal": true,
		}
		if e.SharesNames && ok {
			// One that another server passed on ends here, or two that both do not know it would go on asking.
			pass["match"].([]obj)[0]["not"] = []obj{{"header": obj{protocol.ChallengeHeader: []string{"*"}}}}
			// Only the edge says which service to wake.
			pass["handle"] = []obj{{"handler": "reverse_proxy", "upstreams": []obj{{"dial": agent}},
				"headers": obj{"request": obj{"delete": []string{wakeHeader}}},
				// The agent may be restarting, in an update say.
				"load_balancing": obj{"try_duration": "3s", "try_interval": "250ms"}}}
		}
		srv := servers["http"].(obj)
		srv["routes"] = append([]obj{pass}, srv["routes"].([]obj)...)
	}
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
	if e.Wildcard != nil && opts.wildcard && e.Wildcard.Domain != "" {
		automate = append(automate, e.Wildcard.Domain, "*."+e.Wildcard.Domain)
	}
	if len(policies) > 0 {
		tlsApp := obj{"automation": obj{"policies": policies}}
		if e.AskURL != "" {
			tlsApp["automation"].(obj)["on_demand"] = obj{"permission": obj{"module": "http", "endpoint": e.askEndpoint()}}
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

// servedHosts are the names visitors are served at: one for the apps alone is not told to anybody else.
func servedHosts(routes []obj) []string {
	var out []string
	for _, r := range routes {
		m := r["match"].([]obj)[0]
		if _, inside := m["remote_ip"]; !inside {
			out = append(out, m["host"].([]string)...)
		}
	}
	return out
}

// checkRoute answers the control plane's look at a domain (ADR 0101) in the app's place: the app is
// not asked, one that sleeps is not woken, and nobody has to sign in first.
func (e *Edge) checkRoute(hosts []string) obj {
	headers := obj{"Cache-Control": []string{"no-store"}}
	if e.Mark != "" {
		headers[protocol.EdgeMarkHeader] = []string{e.Mark}
	}
	return obj{
		"match": []obj{{"host": hosts, "path": []string{protocol.DomainCheckPath}}},
		"handle": []obj{{
			"handler":     "static_response",
			"status_code": 204,
			"headers":     headers,
		}},
		"terminal": true,
	}
}

// askEndpoint is AskURL as the edge calls it.
func (e *Edge) askEndpoint() string {
	u, err := url.Parse(e.AskURL)
	if err != nil {
		return e.AskURL
	}
	u.Host = onSystemNetwork(u.Host)
	return u.String()
}

// wakeUpstream is the agent's own endpoint, which wakes sleeping services: the host of AskURL.
func (e *Edge) wakeUpstream() (string, bool) {
	u, err := url.Parse(e.AskURL)
	if err != nil || u.Host == "" {
		return "", false
	}
	if u.Port() == "" {
		return onSystemNetwork(u.Host + ":80"), true
	}
	return onSystemNetwork(u.Host), true
}

// aboutVisitor adds to the headers a service gets what the edge knows of the visitor, and takes away
// what else a request says about the way it came: an app that trusts its proxy believes all of it, and
// only the edge knows. The address is one, the visitor's own, also behind Cloudflare or a tunnel
// (client_ip in withEdgeTimeouts): an app that looks one proxy back must not find Cloudflare there.
// Other names for the address, which some libraries read first, hold the same where a request has them.
func aboutVisitor(set obj) obj {
	const visitor = "{http.vars.client_ip}"
	set["X-Forwarded-For"] = []string{visitor}
	set["X-Real-Ip"] = []string{visitor}
	same := obj{}
	for _, name := range []string{"Cf-Connecting-Ip", "True-Client-Ip", "X-Client-Ip", "X-Cluster-Client-Ip"} {
		same[name] = []obj{{"search_regexp": "^.*$", "replace": visitor}}
	}
	return obj{"set": set, "replace": same, "delete": []string{"Forwarded", "Front-End-Https", "X-Forwarded-Port", "X-Forwarded-Prefix",
		"X-Forwarded-Protocol", "X-Forwarded-Scheme", "X-Forwarded-Server", "X-Forwarded-Ssl", "X-Url-Scheme"}}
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
		"upstreams": []obj{{"dial": onSystemNetwork(dial)}},
		"transport": transport,
		"rewrite":   obj{"method": "GET", "uri": path},
		"headers": obj{"request": aboutVisitor(obj{
			// The control plane is reached by its own name, not the protected host's.
			"Host":             []string{u.Host},
			"X-Servera-Host":   []string{"{http.request.hostport}"},
			"X-Servera-Uri":    []string{"{http.request.uri}"},
			"X-Servera-Proto":  []string{scheme},
			"X-Servera-Method": []string{"{http.request.method}"},
		})},
		// A 2xx is an empty handle_response route: the request goes on to the service.
		"handle_response": []obj{{"match": obj{"status_code": []int{2}}, "routes": []obj{}}},
	}, true
}

// insideMatch matches what a container in one of the subnets asks. A network's first address is not a
// container's: it is this server's own, which visitors also come from where Docker passes their
// connections on by itself (IPv6).
func insideMatch(host string, subnets []string) obj {
	var gateways []string
	for _, s := range subnets {
		if p, err := netip.ParsePrefix(s); err == nil {
			gateways = append(gateways, p.Masked().Addr().Next().String()+"/32")
		}
	}
	return obj{"host": []string{host}, "remote_ip": obj{"ranges": subnets}, "not": []obj{{"remote_ip": obj{"ranges": gateways}}}}
}

// containers are the addresses of a network's containers: all but its first, which is this server's own
// and which visitors come from too (insideMatch).
func containers(subnet string) []string {
	p, err := netip.ParsePrefix(subnet)
	if err != nil {
		return nil
	}
	p = p.Masked()
	var out []string
	// The upper half each time, down to the gateway, which is left out with the network's own address.
	for own := p.Addr().Next(); p.Bits() < own.BitLen(); {
		half := netip.PrefixFrom(p.Addr(), p.Bits()+1)
		b := half.Addr().AsSlice()
		b[p.Bits()/8] |= 0x80 >> (p.Bits() % 8)
		upper, _ := netip.AddrFromSlice(b)
		if other := netip.PrefixFrom(upper, p.Bits()+1); !other.Contains(own) {
			out = append(out, other.String())
		}
		p = half
	}
	return out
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
		ranges = append(slices.Clone(cloudflareRanges), containers(e.TunnelSubnet)...)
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
// request's own. The computer's own names never come through the tunnel.
func (e *Edge) scheme(host string) string {
	if e.TunnelSubnet != "" && !strings.HasSuffix(host, ".localhost") {
		return "https"
	}
	return "{http.request.scheme}"
}
