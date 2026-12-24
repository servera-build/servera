package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/protocol"
)

// Domains behind sign-in (ADR 0058). The edge asks /api/edge/check about every request to a
// protected domain (forward auth). A visitor without a valid access cookie for that host is sent
// to the dashboard, which, once they are signed in and can see the project, sends them back with a
// one-minute grant; the check turns the grant into the host's own cookie. Cookies of the dashboard
// never reach the protected host, nor the other way round.

const (
	edgeCookie      = "servera_access"
	edgeAuthPath    = "/.servera/auth"
	edgeGrantTTL    = time.Minute
	edgeAccessTTL   = 7 * 24 * time.Hour
	edgeAccessCache = time.Minute // how long a yes about a person's access is reused
)

// edgeToken is the sealed content of a grant or an access cookie.
type edgeToken struct {
	Kind   string    `json:"k"` // "grant" or "access"
	Host   string    `json:"h"`
	User   uuid.UUID `json:"u"`
	Expiry int64     `json:"e"`
	Path   string    `json:"p,omitempty"` // grant: where to go back to
	// Session is the dashboard session (its hash) it came from and ends with. Cookies made before
	// v0.1.0-rc.46 have none.
	Session []byte `json:"s,omitempty"`
}

// made is when the token was sealed.
func (t edgeToken) made() time.Time {
	ttl := edgeAccessTTL
	if t.Kind == "grant" {
		ttl = edgeGrantTTL
	}
	return time.Unix(t.Expiry, 0).Add(-ttl)
}

func edgeAAD(kind string) []byte { return []byte("edge-" + kind) }

func (s *Server) sealEdgeToken(t edgeToken) string {
	raw, _ := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(s.store.box.Seal(raw, edgeAAD(t.Kind)))
}

func (s *Server) openEdgeToken(kind, host, value string) (edgeToken, bool) {
	enc, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return edgeToken{}, false
	}
	raw, err := s.store.box.Open(enc, edgeAAD(kind))
	if err != nil {
		return edgeToken{}, false
	}
	var t edgeToken
	if json.Unmarshal(raw, &t) != nil || t.Kind != kind || t.Host != host || time.Now().Unix() > t.Expiry {
		return edgeToken{}, false
	}
	return t, true
}

// edgeAccess remembers recent answers to "may this person see this host's project".
type edgeAccess struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

var edgeAccessCacheMap = edgeAccess{seen: map[string]time.Time{}}

// usedGrants are grants already turned into a cookie, until they expire: a grant works once, so a
// sign-in link copied from someone's address bar or history opens nothing.
var usedGrants = struct {
	mu   sync.Mutex
	seen map[string]time.Time
}{seen: map[string]time.Time{}}

func useGrant(value string) bool {
	usedGrants.mu.Lock()
	defer usedGrants.mu.Unlock()
	now := time.Now()
	for k, exp := range usedGrants.seen {
		if now.After(exp) {
			delete(usedGrants.seen, k)
		}
	}
	if _, used := usedGrants.seen[value]; used {
		return false
	}
	usedGrants.seen[value] = now.Add(edgeGrantTTL + time.Second)
	return true
}

// letsPass says whether the holder of a grant or cookie gets through: still signed in where it came
// from, which is asked every time, and able to see the project of the protected domain.
func (s *Server) letsPass(ctx context.Context, t edgeToken, d Domain) bool {
	stands, err := s.store.sessionStands(ctx, t.User, t.Session, t.made())
	return err == nil && stands && s.mayPass(ctx, t.User, d)
}

// mayPass says whether the user can see the project of the protected domain.
func (s *Server) mayPass(ctx context.Context, user uuid.UUID, d Domain) bool {
	key := user.String() + "|" + d.ID.String()
	edgeAccessCacheMap.mu.Lock()
	at, ok := edgeAccessCacheMap.seen[key]
	edgeAccessCacheMap.mu.Unlock()
	if ok && time.Since(at) < edgeAccessCache {
		return true
	}
	sv, err := s.store.GetService(ctx, d.ServiceID)
	if err != nil {
		return false
	}
	role, err := s.store.ProjectRole(ctx, user, sv.ProjectID)
	if err != nil || !can(role, "viewer") {
		return false
	}
	edgeAccessCacheMap.mu.Lock()
	if len(edgeAccessCacheMap.seen) > 10000 {
		edgeAccessCacheMap.seen = map[string]time.Time{}
	}
	edgeAccessCacheMap.seen[key] = time.Now()
	edgeAccessCacheMap.mu.Unlock()
	return true
}

// safePath keeps a path on the host it came from: "/x?y", never "//elsewhere" or a full URL.
func safePath(p string) string {
	if !isLocalPath(p) {
		return "/"
	}
	return p
}

// edgeCheck answers the edge: 204 lets the request through; anything else goes to the visitor.
func (s *Server) edgeCheck(w http.ResponseWriter, r *http.Request) {
	host, port := strings.ToLower(r.Header.Get("X-Servera-Host")), ""
	if i := strings.LastIndexByte(host, ':'); i > 0 && !strings.Contains(host[i:], "]") {
		host, port = host[:i], host[i:]
	}
	uri := safePath(r.Header.Get("X-Servera-Uri"))
	d, err := s.domainServed(r.Context(), host)
	if err != nil {
		// Not a domain of ours: never let it through on a guess.
		http.Error(w, "Not found.\n", http.StatusNotFound)
		return
	}
	if !d.Protected {
		w.WriteHeader(http.StatusNoContent) // turned off since the edge was configured
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	secure := r.Header.Get("X-Servera-Proto") != "http"

	// Back from the dashboard with a grant: it becomes this host's cookie.
	if u, err := url.Parse(uri); err == nil && u.Path == edgeAuthPath {
		token := u.Query().Get("token")
		g, ok := s.openEdgeToken("grant", host, token)
		if !ok || !s.letsPass(r.Context(), g, d) || !useGrant(token) {
			http.Error(w, "This sign-in link has expired. Open the address again.\n", http.StatusForbidden)
			return
		}
		access := s.sealEdgeToken(edgeToken{Kind: "access", Host: host, User: g.User, Session: g.Session, Expiry: time.Now().Add(edgeAccessTTL).Unix()})
		http.SetCookie(w, &http.Cookie{Name: edgeCookie, Value: access, Path: "/", HttpOnly: true, Secure: secure,
			SameSite: http.SameSiteLaxMode, MaxAge: int(edgeAccessTTL.Seconds())})
		http.Redirect(w, r, safePath(g.Path), http.StatusFound)
		return
	}
	if c, err := r.Cookie(edgeCookie); err == nil {
		if t, ok := s.openEdgeToken("access", host, c.Value); ok && s.letsPass(r.Context(), t, d) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	// Not signed in for this host: to the dashboard, which sends the visitor back. A request that
	// is not a page (an API call, a POST) is refused instead: a redirect would only confuse it.
	dashboard := s.publicURL()
	if local := s.private() || s.localToo() && strings.HasSuffix(host, ".localhost"); local { // the dashboard's local name, at the same edge
		if hs := s.localPanels(); len(hs) > 0 { // the one it has when it is private, which never goes
			dashboard = "http://" + hs[len(hs)-1] + port
		}
	}
	signin := dashboard + "/api/edge/signin?" + url.Values{"host": {host}, "path": {uri}}.Encode()
	method := r.Header.Get("X-Servera-Method")
	if (method == "" || method == http.MethodGet || method == http.MethodHead) && !strings.Contains(r.Header.Get("Accept"), "application/json") {
		http.Redirect(w, r, signin, http.StatusFound)
		return
	}
	w.Header().Set("WWW-Authenticate", `Servera realm="`+host+`"`)
	http.Error(w, "Sign in to Servera to open this address: "+signin+"\n", http.StatusUnauthorized)
}

// edgeSignin runs on the dashboard: a signed-in person who can see the project goes back to the
// protected host with a grant; anyone else signs in first.
func (s *Server) edgeSignin(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(r.URL.Query().Get("host"))
	path := safePath(r.URL.Query().Get("path"))
	d, err := s.domainServed(r.Context(), host)
	if err != nil || !d.Protected {
		http.Error(w, "This address is not protected by Servera.\n", http.StatusNotFound)
		return
	}
	p, err := s.authenticate(r)
	if err != nil || p.Kind != "session" {
		next := "/api/edge/signin?" + url.Values{"host": {host}, "path": {path}}.Encode()
		http.Redirect(w, r, "/login?"+url.Values{"redirect": {next}}.Encode(), http.StatusFound)
		return
	}
	if !s.mayPass(r.Context(), p.UserID, d) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(host + " is open only to people who can see its project in Servera. Ask an admin of the project to invite you.\n"))
		return
	}
	scheme, port := "https://", ""
	local := s.private() || s.localToo() && strings.HasSuffix(host, ".localhost")
	if local || s.outsideTLS(host) == "none" {
		scheme = "http://"
	}
	if local { // the computer's edge is on a port of its own, which this request came through
		if _, p, err := net.SplitHostPort(r.Host); err == nil {
			port = ":" + p
		}
	}
	grant := s.sealEdgeToken(edgeToken{Kind: "grant", Host: host, User: p.UserID, Session: currentSessionHash(r),
		Expiry: time.Now().Add(edgeGrantTTL).Unix(), Path: path})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, scheme+host+port+edgeAuthPath+"?"+url.Values{"token": {grant}}.Encode(), http.StatusFound)
}

var domainRoutes = []route{
	{Method: http.MethodPatch, Path: "/domains/{domainID}", Access: accessMember, Ask: askPatchDomain,
		Description: "Changes a domain: protected puts it behind sign-in, open only to people who can see its project; rateLimit caps each client address's requests, and requests 0 removes the cap; keep leaves an address open that Servera had opened by itself.",
		Request:     patchDomainRequest{}, Response: Domain{}, Handler: (*Server).patchDomain},
}

type patchDomainRequest struct {
	DomainID  uuid.UUID           `path:"domainID" json:"-"`
	Protected *bool               `json:"protected,omitempty" description:"Only people who can see the project get through, after signing in to Servera."`
	Keep      bool                `json:"keep,omitempty" description:"An unasked address stays as it is, and is no longer something to look at."`
	RateLimit *protocol.RateLimit `json:"rateLimit,omitempty" description:"Requests one client address may make per window; beyond it the edge answers 429. Requests 0 removes the limit."`
}

// domainFromURL loads the domain in the URL and its service, for someone with at least role min.
func (s *Server) domainFromURL(r *http.Request, min string) (Domain, Service, error) {
	id, err := uuidParam(r, "domainID")
	if err != nil {
		return Domain{}, Service{}, err
	}
	d, err := s.store.GetDomain(r.Context(), id)
	if err != nil {
		return d, Service{}, err
	}
	sv, err := s.store.GetService(r.Context(), d.ServiceID)
	if err != nil {
		return d, sv, err
	}
	return d, sv, s.authorizeProject(r, sv.ProjectID, min)
}

// patchDomain turns sign-in protection on or off (ADR 0058).
func (s *Server) patchDomain(w http.ResponseWriter, r *http.Request) {
	d, sv, err := s.domainFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in patchDomainRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Protected == nil && in.RateLimit == nil && !in.Keep {
		s.fail(w, validationError{errors.New("nothing to change")})
		return
	}
	if rl := in.RateLimit; rl != nil && rl.Requests != 0 &&
		(rl.Requests < 1 || rl.Requests > 1_000_000 || rl.WindowSeconds < 1 || rl.WindowSeconds > 3600) {
		s.fail(w, validationError{errors.New("rateLimit: requests must be between 1 and 1000000, windowSeconds between 1 and 3600")})
		return
	}
	if in.Protected != nil {
		if err := s.store.SetDomainProtected(r.Context(), d.ID, *in.Protected); err != nil {
			s.fail(w, err)
			return
		}
		d.Protected, d.Unasked = *in.Protected, false
		s.audit(r, &sv.ProjectID, "domain.protect", "domain", &d.ID, map[string]any{"hostname": d.Hostname, "protected": d.Protected})
	}
	if in.Keep && d.Unasked {
		if _, err := s.store.db.Exec(r.Context(), `UPDATE domains SET unasked=false WHERE id=$1`, d.ID); err != nil {
			s.fail(w, err)
			return
		}
		d.Unasked = false
		s.audit(r, &sv.ProjectID, "domain.keep", "domain", &d.ID, map[string]any{"hostname": d.Hostname})
	}
	if in.RateLimit != nil {
		rl := in.RateLimit
		if rl.Requests == 0 {
			rl = nil
		}
		if err := s.store.SetDomainRateLimit(r.Context(), d.ID, rl); err != nil {
			s.fail(w, err)
			return
		}
		d.RateLimit = rl
		s.audit(r, &sv.ProjectID, "domain.rate_limit", "domain", &d.ID, map[string]any{"hostname": d.Hostname, "rateLimit": rl})
	}
	s.hub.PushAll(r.Context()) // the edges change at once
	writeJSON(w, http.StatusOK, s.withLocalHost(d))
}

// edgeAuthURL is where a node's edge asks about protected requests: the dashboard's upstream on
// the control plane's own node, its public address elsewhere. Empty: no way to ask, so protected
// domains are not routed there.
func (s *Server) edgeAuthURL(ctx context.Context, nodeID uuid.UUID) string {
	if s.cfg.PanelUpstream != "" && s.isControlPlaneNode(ctx, nodeID) {
		return "http://" + s.cfg.PanelUpstream + "/api/edge/check"
	}
	if s.home().Term > 0 {
		if door := s.homeDoor(ctx); door != "" {
			return "http://" + door + "/api/edge/check"
		}
	}
	if s.panelDomain() == "" && s.cfg.PublicURL == "" {
		return ""
	}
	return s.publicURL() + "/api/edge/check"
}

// DomainByHost is the domain a host is served by: its own, else the wildcard of its parent
// (ADR 0061).
func (s *Store) DomainByHost(ctx context.Context, host string) (Domain, error) {
	// Only a hostname is looked up: a string the edge or a link carries could be anything, and a
	// grant made for "evil%2ecom/.example.com" would send its token to evil.com.
	if !hostnameRe.MatchString(host) {
		return Domain{}, ErrNotFound
	}
	// A name still served after the apps domain moved is its domain's too (ADR 0095).
	d, err := scanDomain(s.db.QueryRow(ctx, `SELECT `+domainCols+` FROM domains WHERE hostname=lower($1) OR previous_hostname=lower($1)
		ORDER BY previous_hostname=lower($1) LIMIT 1`, host))
	if errors.Is(err, ErrNotFound) {
		if label, parent, ok := strings.Cut(host, "."); ok && strings.Contains(parent, ".") && hostLabelRe.MatchString(label) {
			return scanDomain(s.db.QueryRow(ctx, `SELECT `+domainCols+` FROM domains WHERE hostname=lower($1) OR previous_hostname=lower($1)
				ORDER BY previous_hostname=lower($1) LIMIT 1`, "*."+parent))
		}
	}
	return d, err
}

// hostLabelRe is one label of a hostname.
var hostLabelRe = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (s *Store) SetDomainProtected(ctx context.Context, id uuid.UUID, on bool) error {
	_, err := s.db.Exec(ctx, `UPDATE domains SET protected=$2, unasked=false WHERE id=$1`, id, on)
	return err
}

// SetDomainRateLimit sets a domain's rate limit (ADR 0063); nil removes it.
func (s *Store) SetDomainRateLimit(ctx context.Context, id uuid.UUID, rl *protocol.RateLimit) error {
	_, err := s.db.Exec(ctx, `UPDATE domains SET rate_limit=$2 WHERE id=$1`, id, rl)
	return err
}
