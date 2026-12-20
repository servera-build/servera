package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

// fakeCloudflare is enough of Cloudflare's v4 API for the DNS flow: zones and the records of one
// zone, with Cloudflare's rule that a CNAME cannot share its name with A, AAAA or CNAME records.
type fakeCloudflare struct {
	mu      sync.Mutex
	zones   []cfZone
	records map[string]cfRecord // by ID
	next    int
	failOn  string // "POST" makes the next record creation fail
	// tunnels by id, and the ingress last written to each (ADR 0086)
	tunnels map[string]cfTunnel
	ingress map[string]string
}

func newFakeCloudflare(records ...cfRecord) (*fakeCloudflare, *httptest.Server) {
	f := &fakeCloudflare{zones: []cfZone{{ID: "z1", Name: "example.com"}, {ID: "z2", Name: "shop.example.co.uk"}}, records: map[string]cfRecord{},
		tunnels: map[string]cfTunnel{}, ingress: map[string]string{}}
	for i := range f.zones {
		f.zones[i].Account.ID = "acc1"
	}
	for _, r := range records {
		f.next++
		r.ID = fmt.Sprintf("r%d", f.next)
		f.records[r.ID] = r
	}
	return f, httptest.NewServer(f)
}

func (f *fakeCloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ok := func(v any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": v})
	}
	fail := func(code int, msg string) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": code, "message": msg}}})
	}
	if r.Header.Get("Authorization") != "Bearer good-token" {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": 9109, "message": "Invalid access token"}}})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // zones[/z1/dns_records[/id]]
	if parts[0] == "accounts" {
		f.tunnelAPI(w, r, parts, ok, fail)
		return
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		ok(f.zones)
	case len(parts) == 3 && r.Method == http.MethodGet:
		var out []cfRecord
		q := r.URL.Query()
		zone := ""
		for _, z := range f.zones {
			if z.ID == parts[1] {
				zone = z.Name
			}
		}
		for _, rec := range f.records {
			inZone := rec.Name == zone || strings.HasSuffix(rec.Name, "."+zone)
			if inZone && (q.Get("name") == "" || rec.Name == q.Get("name")) && (q.Get("type") == "" || rec.Type == q.Get("type")) {
				out = append(out, rec)
			}
		}
		ok(out)
	case len(parts) == 4 && r.Method == http.MethodGet:
		rec, found := f.records[parts[3]]
		if !found {
			fail(81044, "Record does not exist.")
			return
		}
		ok(rec)
	case len(parts) == 3 && r.Method == http.MethodPost, len(parts) == 4 && r.Method == http.MethodPut:
		if f.failOn == r.Method {
			f.failOn = "" // once: the rollback that follows must work
			fail(1004, "DNS Validation Error")
			return
		}
		var rec cfRecord
		_ = json.NewDecoder(r.Body).Decode(&rec)
		id := ""
		if len(parts) == 4 {
			id = parts[3]
		}
		for oid, o := range f.records {
			address := func(t string) bool { return t == "A" || t == "AAAA" || t == "CNAME" }
			if oid != id && o.Name == rec.Name && (o.Type == "CNAME" || rec.Type == "CNAME") && address(o.Type) && address(rec.Type) {
				fail(81053, "An A, AAAA, or CNAME record with that host already exists.")
				return
			}
		}
		if id == "" {
			f.next++
			id = fmt.Sprintf("r%d", f.next)
		}
		rec.ID = id
		f.records[id] = rec
		ok(rec)
	case len(parts) == 4 && r.Method == http.MethodDelete:
		delete(f.records, parts[3])
		ok(map[string]string{"id": parts[3]})
	default:
		fail(7000, "No route")
	}
}

func (f *fakeCloudflare) byName(name string) []cfRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []cfRecord
	for _, r := range f.records {
		if r.Name == name {
			out = append(out, r)
		}
	}
	return out
}

func TestZoneFor(t *testing.T) {
	zs := []cfZone{{ID: "1", Name: "example.com"}, {ID: "2", Name: "sub.example.com"}, {ID: "3", Name: "other.org"}}
	for host, want := range map[string]string{"example.com": "1", "api.example.com": "1", "a.sub.example.com": "2", "sub.example.com": "2", "notexample.com": "", "x.other.org.": "3"} {
		z, _ := zoneFor(zs, host)
		if z.ID != want {
			t.Errorf("%s: zone %q, want %q", host, z.ID, want)
		}
	}
}

func TestCloudflareTargets(t *testing.T) {
	s := &Server{cfg: Config{TLSMode: "acme"}}
	d := Domain{Hostname: "example.com", Kind: "custom"}
	if ts, _ := s.cfTargets(d, "api-shop.apps.example.net", nil); len(ts) != 1 || ts[0].Type != "CNAME" || ts[0].Content != "api-shop.apps.example.net" {
		t.Errorf("a CNAME to the generated domain, also at the apex: %+v", ts)
	}
	ours := []netip.Addr{netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("2001:db8::7")}
	if ts, _ := s.cfTargets(d, "api-shop.servera.localhost", ours); len(ts) != 2 || ts[0].Type != "A" || ts[1].Type != "AAAA" {
		t.Errorf("A/AAAA when the generated domain is local: %+v", ts)
	}
	if _, err := s.cfTargets(d, "", nil); err == nil {
		t.Error("no target without a public generated domain or address")
	}
}

func TestCloudflareApplyAndMoveBack(t *testing.T) {
	ctx := context.Background()
	// Moving a domain off Railway: a proxied CNAME to Railway plus a TXT that must survive.
	f, srv := newFakeCloudflare(
		cfRecord{Type: "CNAME", Name: "api.example.com", Content: "abc123.up.railway.app", Proxied: true, TTL: 1},
		cfRecord{Type: "TXT", Name: "api.example.com", Content: "verification=1", TTL: 1},
	)
	defer srv.Close()
	c := &cfClient{base: srv.URL, token: "good-token", http: srv.Client()}
	target := []cfRecord{{Type: "CNAME", Name: "api.example.com", Content: "api-shop.apps.example.net", TTL: 1}}

	current, err := c.addressRecords(ctx, "z1", "api.example.com")
	if err != nil || len(current) != 1 {
		t.Fatalf("address records (the TXT is not one): %+v %v", current, err)
	}
	p := planCloudflare("example.com", current, target)
	if p.Done || len(p.Changes) != 1 || p.Changes[0].Action != "update" || p.Changes[0].After.Proxied {
		t.Fatalf("plan: one in-place update to a DNS-only CNAME: %+v", p.Changes)
	}
	created, previous, err := applyCloudflare(ctx, c, "z1", p)
	if err != nil {
		t.Fatal(err)
	}
	recs := f.byName("api.example.com")
	if len(recs) != 2 {
		t.Fatalf("the TXT record is kept: %+v", recs)
	}
	for _, r := range recs {
		if r.Type == "CNAME" && (r.Content != "api-shop.apps.example.net" || r.Proxied) {
			t.Errorf("CNAME after apply: %+v", r)
		}
	}
	if again := planCloudflare("example.com", mustRecords(t, c, "api.example.com"), target); !again.Done {
		t.Errorf("applying twice changes nothing: %+v", again.Changes)
	}

	st := DomainCloudflare{ZoneID: "z1", Created: created, Previous: previous}
	if err := revertCloudflare(ctx, c, st); err != nil {
		t.Fatal(err)
	}
	back := mustRecords(t, c, "api.example.com")
	if len(back) != 1 || back[0].Content != "abc123.up.railway.app" || !back[0].Proxied {
		t.Errorf("Move Back restores the proxied CNAME to Railway: %+v", back)
	}
}

func TestCloudflareReplacesAddressRecords(t *testing.T) {
	ctx := context.Background()
	f, srv := newFakeCloudflare(
		cfRecord{Type: "A", Name: "example.com", Content: "66.33.22.11", TTL: 1},
		cfRecord{Type: "A", Name: "example.com", Content: "66.33.22.12", TTL: 1},
		cfRecord{Type: "MX", Name: "example.com", Content: "mail.example.com", TTL: 1},
	)
	defer srv.Close()
	c := &cfClient{base: srv.URL, token: "good-token", http: srv.Client()}
	target := []cfRecord{{Type: "CNAME", Name: "example.com", Content: "web-shop.apps.example.net", TTL: 1}}
	p := planCloudflare("example.com", mustRecords(t, c, "example.com"), target)
	actions := []string{}
	for _, ch := range p.Changes {
		actions = append(actions, ch.Action)
	}
	if strings.Join(actions, ",") != "delete,delete,create" {
		t.Fatalf("A records go first, then the CNAME: %v", actions)
	}
	created, previous, err := applyCloudflare(ctx, c, "z1", p)
	if err != nil || len(previous) != 2 || len(created) != 1 {
		t.Fatalf("apply: %v %+v %+v", err, created, previous)
	}
	if err := revertCloudflare(ctx, c, DomainCloudflare{ZoneID: "z1", Created: created, Previous: previous}); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, r := range f.byName("example.com") {
		got[r.Type]++
	}
	if got["A"] != 2 || got["MX"] != 1 || got["CNAME"] != 0 {
		t.Errorf("after Move Back: %v", got)
	}
}

func TestCloudflareFailedApplyChangesNothing(t *testing.T) {
	ctx := context.Background()
	f, srv := newFakeCloudflare(cfRecord{Type: "A", Name: "www.example.com", Content: "66.33.22.11", TTL: 1})
	defer srv.Close()
	c := &cfClient{base: srv.URL, token: "good-token", http: srv.Client()}
	f.failOn = http.MethodPost
	p := planCloudflare("example.com", mustRecords(t, c, "www.example.com"), []cfRecord{{Type: "CNAME", Name: "www.example.com", Content: "x.apps.example.net", TTL: 1}})
	if _, _, err := applyCloudflare(ctx, c, "z1", p); err == nil || !strings.Contains(err.Error(), "DNS Validation Error") {
		t.Fatalf("the create fails: %v", err)
	}
	if recs := f.byName("www.example.com"); len(recs) != 1 || recs[0].Content != "66.33.22.11" {
		t.Errorf("the deleted A record is put back: %+v", recs)
	}
}

func TestCloudflareMoveBackRefusesEditedRecords(t *testing.T) {
	ctx := context.Background()
	f, srv := newFakeCloudflare(cfRecord{Type: "CNAME", Name: "app.example.com", Content: "old.up.railway.app", TTL: 1})
	defer srv.Close()
	c := &cfClient{base: srv.URL, token: "good-token", http: srv.Client()}
	p := planCloudflare("example.com", mustRecords(t, c, "app.example.com"), []cfRecord{{Type: "CNAME", Name: "app.example.com", Content: "app.apps.example.net", TTL: 1}})
	created, previous, err := applyCloudflare(ctx, c, "z1", p)
	if err != nil {
		t.Fatal(err)
	}
	// Someone points it elsewhere by hand in Cloudflare.
	edited := created[0]
	edited.Content = "somewhere.else.net"
	if _, err := c.update(ctx, "z1", edited); err != nil {
		t.Fatal(err)
	}
	err = revertCloudflare(ctx, c, DomainCloudflare{ZoneID: "z1", Created: created, Previous: previous})
	if err == nil || !strings.Contains(err.Error(), "somewhere.else.net") {
		t.Fatalf("Move Back must refuse and say what changed: %v", err)
	}
	if recs := f.byName("app.example.com"); recs[0].Content != "somewhere.else.net" {
		t.Errorf("the hand edit is untouched: %+v", recs)
	}
}

func TestCloudflareBadToken(t *testing.T) {
	_, srv := newFakeCloudflare()
	defer srv.Close()
	c := &cfClient{base: srv.URL, token: "wrong", http: srv.Client()}
	if _, err := c.zones(context.Background()); err == nil || !strings.Contains(err.Error(), "Invalid access token") {
		t.Errorf("Cloudflare's own message is passed on: %v", err)
	}
}

func mustRecords(t *testing.T, c *cfClient, name string) []cfRecord {
	t.Helper()
	rs, err := c.addressRecords(context.Background(), "z1", name)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// tunnelAPI is accounts/acc1/cfd_tunnel[/id[/token|/configurations]].
func (f *fakeCloudflare) tunnelAPI(w http.ResponseWriter, r *http.Request, parts []string, ok func(any), fail func(int, string)) {
	if len(parts) < 3 || parts[1] != "acc1" || parts[2] != "cfd_tunnel" {
		fail(7000, "No route")
		return
	}
	switch {
	case len(parts) == 3 && r.Method == http.MethodGet:
		out := []cfTunnel{}
		for _, t := range f.tunnels {
			if t.Name == r.URL.Query().Get("name") && t.DeletedAt == nil {
				out = append(out, t)
			}
		}
		ok(out)
	case len(parts) == 3 && r.Method == http.MethodPost:
		var in struct {
			Name      string `json:"name"`
			ConfigSrc string `json:"config_src"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.ConfigSrc != "cloudflare" {
			fail(1000, "config_src must be cloudflare for a remotely managed tunnel")
			return
		}
		f.next++
		t := cfTunnel{ID: fmt.Sprintf("tun%d", f.next), Name: in.Name}
		f.tunnels[t.ID] = t
		ok(t)
	case len(parts) == 4 && r.Method == http.MethodGet:
		t, found := f.tunnels[parts[3]]
		if !found {
			fail(1003, "Tunnel not found")
			return
		}
		ok(t)
	case len(parts) == 5 && parts[4] == "token" && r.Method == http.MethodGet:
		if _, found := f.tunnels[parts[3]]; !found {
			fail(1003, "Tunnel not found")
			return
		}
		ok("token-of-" + parts[3])
	case len(parts) == 5 && parts[4] == "configurations" && r.Method == http.MethodPut:
		var in struct {
			Config struct {
				Ingress []map[string]string `json:"ingress"`
			} `json:"config"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if len(in.Config.Ingress) == 0 {
			fail(1000, "at least one ingress rule")
			return
		}
		f.ingress[parts[3]] = in.Config.Ingress[len(in.Config.Ingress)-1]["service"]
		ok(map[string]any{})
	default:
		fail(7000, "No route")
	}
}
