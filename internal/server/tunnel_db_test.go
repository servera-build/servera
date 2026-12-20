package server

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

// An installation with no public server (ADR 0086): the reconciler takes the installer's token,
// creates the tunnel once, points it at the edge, keeps one proxied CNAME per hostname it serves
// (only its own), and makes the tunnel again when it is deleted at Cloudflare.
func TestTunnelKeepsTheTunnelAndItsRecords(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	// A record of someone else's in the zone: a generated domain may not take its name.
	f, srv := newFakeCloudflare(cfRecord{Type: "A", Name: "blog.example.com", Content: "192.0.2.9"})
	defer srv.Close()
	s := &Server{store: store, log: slog.New(slog.DiscardHandler), outbound: http.DefaultClient,
		cfg: Config{Tunnel: "cloudflare", PanelDomain: "servera.example.com", CloudflareAPI: srv.URL, CloudflareToken: "good-token", TunnelImage: "cloudflare/cloudflared:test"}}
	s.hub = newHub(s)
	s.tunnel = &tunnelKeeper{kick: make(chan struct{}, 1)}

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
	for _, h := range []string{"web-shop.example.com", "blog.example.com", "shop.other.org"} {
		if _, err := store.CreateDomain(ctx, sv.ID, env.ID, h, "custom", nil); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.reconcileTunnel(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.tunnels) != 1 {
		t.Fatalf("tunnels %v", f.tunnels)
	}
	var tunnelID string
	for id := range f.tunnels {
		tunnelID = id
	}
	if f.ingress[tunnelID] != tunnelEdge {
		t.Errorf("ingress %q", f.ingress[tunnelID])
	}
	comment, _ := s.tunnelComment(ctx)
	target := tunnelID + ".cfargotunnel.com"
	for _, h := range []string{"servera.example.com", "web-shop.example.com"} {
		rs := f.byName(h)
		if len(rs) != 1 || rs[0].Type != "CNAME" || rs[0].Content != target || !rs[0].Proxied || rs[0].Comment != comment {
			t.Errorf("%s: %+v", h, rs)
		}
		if st, ok := s.tunnelHostStatus(h); !ok || !st.Routed {
			t.Errorf("%s status %+v", h, st)
		}
	}
	if rs := f.byName("blog.example.com"); len(rs) != 1 || rs[0].Type != "A" {
		t.Errorf("someone else's record changed: %+v", rs)
	}
	if st, _ := s.tunnelHostStatus("blog.example.com"); st.Routed || !strings.Contains(st.Problem, "did not create") {
		t.Errorf("blog: %+v", st)
	}
	if st, _ := s.tunnelHostStatus("shop.other.org"); st.Routed || !strings.Contains(st.Problem, "not in a zone") {
		t.Errorf("other zone: %+v", st)
	}
	// The installer's token is now the installation's, and the connector runs with the tunnel's token.
	if c, _ := s.cloudflare(ctx); c == nil || c.token != "good-token" {
		t.Error("token not stored")
	}
	if tun := s.tunnelDesired(ctx, [16]byte{}); tun == nil || tun.Token != "token-of-"+tunnelID || tun.Image != "cloudflare/cloudflared:test" {
		t.Errorf("connector %+v", tun)
	}

	// Run again: nothing new; a removed domain's record goes.
	ds, _ := store.ListDomains(ctx, sv.ID, env.ID)
	for _, d := range ds {
		if d.Hostname == "web-shop.example.com" {
			if err := store.DeleteDomain(ctx, d.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.reconcileTunnel(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.tunnels) != 1 {
		t.Errorf("a second tunnel: %v", f.tunnels)
	}
	if rs := f.byName("web-shop.example.com"); len(rs) != 0 {
		t.Errorf("removed domain's record stays: %+v", rs)
	}
	if rs := f.byName("servera.example.com"); len(rs) != 1 {
		t.Errorf("panel record: %+v", rs)
	}

	// Deleted at Cloudflare: made again, and the records follow it.
	f.mu.Lock()
	delete(f.tunnels, tunnelID)
	f.mu.Unlock()
	if err := s.reconcileTunnel(ctx); err != nil {
		t.Fatal(err)
	}
	var next string
	for id := range f.tunnels {
		next = id
	}
	if next == "" || next == tunnelID || f.ingress[next] != tunnelEdge {
		t.Fatalf("not made again: %v", f.tunnels)
	}
	if rs := f.byName("servera.example.com"); len(rs) != 1 || rs[0].Content != next+".cfargotunnel.com" {
		t.Errorf("panel record after the new tunnel: %+v", rs)
	}
}
