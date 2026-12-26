package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/protocol"
)

// Which names lead to a server (ADR 0115, sections 4 and 7). They go on working there after everything
// has moved, because its edge passes them on, and stop with the server: they have to lead elsewhere
// before it goes. Servera changes those it can, at Cloudflare; the others are a person's to change.

// NodeName is a DNS record that leads to a server.
type NodeName struct {
	// Record is the record's name: *.example.com for the names of apps.
	Record string `json:"record"`
	Kind   string `json:"kind" enum:"dashboard,apps,domain,databases"`
	Type   string `json:"type" enum:"A,AAAA"`
	// Value is what it says now; empty behind Cloudflare's proxy, where only Cloudflare knows.
	Value string `json:"value,omitempty"`
	// Cloudflare: Servera can change it itself.
	Cloudflare bool `json:"cloudflare,omitempty"`

	zone, id string
}

// NodeNames is what GET /nodes/{nodeID}/names returns.
type NodeNames struct {
	Names []NodeName `json:"names" nullable:"false"`
	// To is the address they should have: that of the server Servera runs on.
	To     string `json:"to,omitempty"`
	ToName string `json:"toName,omitempty"`
	// Unread names what could not be looked up, so nothing is known about it.
	Unread []string `json:"unread" nullable:"false"`
}

// edgeMark is how a server's edge says which one it is, to a check that comes through a proxy.
func edgeMark(id uuid.UUID) string {
	sum := sha256.Sum256(id[:])
	return hex.EncodeToString(sum[:6])
}

// servedNames are the records the installation's names need, each with a name to look up for it.
func (s *Server) servedNames(ctx context.Context) ([]servedName, error) {
	var out []servedName
	add := func(record, probe, kind string) {
		if record == "" || strings.HasSuffix(record, freeNameSuffix) || slices.ContainsFunc(out, func(o servedName) bool { return o.record == record }) {
			return // the names service follows a free name by itself
		}
		out = append(out, servedName{record: record, probe: probe, kind: kind})
	}
	n := s.names()
	for _, p := range []domainPair{{Panel: n.Panel, Base: n.Base}, {Panel: n.PrevPanel, Base: n.PrevBase}} {
		if p.Base != "" {
			add("*."+p.Base, "servera-check."+p.Base, "apps")
		}
		if p.Panel != "" {
			add(p.Panel, p.Panel, "dashboard")
		}
	}
	rows, err := s.store.db.Query(ctx, `SELECT DISTINCT d.hostname FROM domains d JOIN services sv ON sv.id=d.service_id AND sv.deleted_at IS NULL WHERE d.kind='custom' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, err
		}
		add(host, host, "domain")
	}
	if tcp := s.tcpProxyDomain(); net.ParseIP(tcp) == nil {
		add(tcp, tcp, "databases")
	}
	return out, rows.Err()
}

type servedName struct{ record, probe, kind string }

func (s *Server) namesLeadingTo(ctx context.Context, n Node) (NodeNames, error) {
	out := NodeNames{Names: []NodeName{}, Unread: []string{}}
	here, err := s.homeNode(ctx)
	if err != nil {
		return out, err
	}
	from, to := serverAddress(n), serverAddress(here)
	if here.ID == n.ID || from == "" || s.door() != doorAddress {
		return out, nil // through a tunnel, or nowhere: no record has a server's address
	}
	out.To, out.ToName = to, here.Name
	names, err := s.servedNames(ctx)
	if err != nil {
		return out, err
	}
	var c *cfClient
	var zones []cfZone
	if c, err = s.cloudflare(ctx); err == nil && c != nil {
		if zones, err = s.cloudflareZones(ctx, c); err != nil {
			zones = nil // looked up as everybody does
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	found := make([][]NodeName, len(names))
	unread := make([]bool, len(names))
	var wg sync.WaitGroup
	few := make(chan struct{}, 8)
	for i, v := range names {
		wg.Go(func() {
			few <- struct{}{}
			defer func() { <-few }()
			found[i], unread[i] = s.leadsTo(ctx, v, n, from, to, c, zones)
		})
	}
	wg.Wait()
	for i, fs := range found {
		if unread[i] {
			out.Unread = append(out.Unread, names[i].record)
		}
		for _, f := range fs { // several names may have one record
			if !slices.ContainsFunc(out.Names, func(o NodeName) bool { return o.Record == f.Record && o.Type == f.Type && o.Value == f.Value }) {
				out.Names = append(out.Names, f)
			}
		}
	}
	return out, nil
}

// leadsTo finds the records of one name that lead to n.
func (s *Server) leadsTo(ctx context.Context, v servedName, n Node, from, to string, c *cfClient, zones []cfZone) (found []NodeName, unread bool) {
	if z, ok := zoneFor(zones, v.probe); ok && c != nil {
		// The records themselves: exact, at once, and behind Cloudflare's proxy as well.
		for name := v.record; ; {
			rs, err := c.addressRecords(ctx, z.ID, name)
			if err != nil {
				break // asked as everybody does
			}
			if len(rs) == 0 {
				rest := strings.TrimPrefix(name, "*.")
				_, parent, more := strings.Cut(rest, ".")
				if strings.HasPrefix(name, "*.") && rest == z.Name || !more || parent != z.Name && !strings.HasSuffix(parent, "."+z.Name) {
					return nil, false
				}
				name = "*." + parent
				continue
			}
			ours := slices.ContainsFunc(rs, func(r cfRecord) bool { return r.Type == "A" && (r.Content == from || r.Content == to) })
			for _, r := range rs {
				// As below, an IPv6 address beside one of ours. What it should be instead is not known.
				if ip, err := netip.ParseAddr(r.Content); r.Type == "AAAA" && err == nil && ours && !slices.Contains(s.publicAddrs(ctx), ip) {
					found = append(found, NodeName{Record: r.Name, Kind: v.kind, Type: r.Type, Value: ip.String()})
				}
				if r.Type == "A" && r.Content == from {
					found = append(found, NodeName{Record: r.Name, Kind: v.kind, Type: r.Type, Value: r.Content, Cloudflare: true, zone: z.ID, id: r.ID})
				}
			}
			return found, false // a CNAME leads to a name that is looked at itself
		}
	}
	lookup := s.lookupDNS
	if lookup == nil {
		lookup = publicResolver(s.cfg.DNSResolvers)
	}
	ips, err := lookup.LookupIPAddr(ctx, v.probe)
	if err != nil {
		return nil, !isNotFound(err)
	}
	ours := map[string]bool{from: true, to: true}
	served, proxied := false, len(ips) > 0
	at := make([]netip.Addr, 0, len(ips))
	for _, a := range ips {
		ip, _ := netip.AddrFromSlice(a.IP)
		at = append(at, ip.Unmap())
		served = served || ours[ip.Unmap().String()]
		proxied = proxied && inCloudflare(ip)
	}
	if proxied {
		if m, err := s.edgeAnswering(ctx, v.probe, at); err != nil {
			return nil, true
		} else if m == edgeMark(n.ID) {
			found = append(found, NodeName{Record: v.record, Kind: v.kind, Type: "A"})
		}
		return found, false
	}
	if !served {
		return nil, false // it leads to neither of the two
	}
	for _, a := range ips {
		ip, _ := netip.AddrFromSlice(a.IP)
		// Servera knows no server's IPv6 address. One beside an address of ours is the old server's until
		// somebody changes it.
		if v6 := ip.Unmap().Is6(); v6 || ip.Unmap().String() == from {
			t := "A"
			if v6 {
				if slices.Contains(s.publicAddrs(ctx), ip) {
					continue
				}
				t = "AAAA"
			}
			found = append(found, NodeName{Record: v.record, Kind: v.kind, Type: t, Value: ip.Unmap().String()})
		}
	}
	return found, false
}

func isNotFound(err error) bool {
	d, ok := err.(*net.DNSError)
	return ok && d.IsNotFound
}

// edgeAnswering is askEdgeMark, unless a test says how.
func (s *Server) edgeAnswering(ctx context.Context, host string, at []netip.Addr) (string, error) {
	if s.askMark != nil {
		return s.askMark(ctx, host, at)
	}
	return askEdgeMark(ctx, host, at)
}

// answersHere says whether a host leads to one of this installation's servers through whatever stands
// before it: the edge that answers says whose it is.
func (s *Server) answersHere(ctx context.Context, host string, at []netip.Addr) bool {
	m, err := s.edgeAnswering(ctx, host, at)
	if err != nil || m == "" {
		return false
	}
	nodes, err := s.store.ListNodes(ctx)
	return err == nil && slices.ContainsFunc(nodes, func(n Node) bool { return edgeMark(n.ID) == m })
}

// askEdgeMark asks which server's edge answers for a host at the addresses public DNS gives it, through whatever
// stands there. The server's own resolver may know the name by another address, such as its own.
func askEdgeMark(ctx context.Context, host string, at []netip.Addr) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+protocol.DomainCheckPath, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Servera domain check")
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		err := errors.New("the name has no address")
		for _, ip := range at {
			var c net.Conn
			if c, err = (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, netip.AddrPortFrom(ip, 443).String()); err == nil {
				return c, nil
			}
		}
		return nil, err
	}}
	cl := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cl.Do(req)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	return resp.Header.Get(protocol.EdgeMarkHeader), nil
}

// GET /nodes/{nodeID}/names
func (s *Server) getNodeNames(w http.ResponseWriter, r *http.Request) {
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.namesLeadingTo(r.Context(), n)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /nodes/{nodeID}/names/point: what Servera can change itself leads to the home from now on.
func (s *Server) pointNodeNames(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	now, err := s.namesLeadingTo(r.Context(), n)
	if err != nil {
		s.fail(w, err)
		return
	}
	if now.To == "" {
		writeError(w, http.StatusConflict, "Servera does not know the address of the server it runs on")
		return
	}
	if name, err := s.store.publicDatabaseOn(r.Context(), n.ID); err != nil {
		s.fail(w, err)
		return
	} else if name != "" {
		writeError(w, http.StatusConflict, fmt.Sprintf("%s is still on %s, and its clients reach it by these names. Move it first.", name, n.Name))
		return
	}
	here, err := s.homeNode(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.edgeAnswers(r.Context(), here.ID, now.To, s.names().Panel); err != nil {
		writeError(w, http.StatusConflict, here.Name+" does not answer for the dashboard's address from outside: "+err.Error())
		return
	}
	c, err := s.cloudflare(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	changed := []string{}
	for _, v := range now.Names {
		if !v.Cloudflare || c == nil {
			continue
		}
		rec, err := c.record(r.Context(), v.zone, v.id)
		if err == nil && rec.Content == v.Value { // still what was looked at
			rec.Content = now.To
			_, err = c.update(r.Context(), v.zone, rec)
		}
		if err != nil {
			writeError(w, http.StatusBadGateway, fmt.Sprintf("%s could not be changed: %v", v.Record, err))
			return
		}
		changed = append(changed, v.Record)
	}
	s.audit(r, nil, "node.names.point", "node", &n.ID, map[string]any{"to": here.Name, "records": changed})
	out, err := s.namesLeadingTo(r.Context(), n)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// publicDatabaseOn names a service on a server that is reached from outside over TCP; "" for none.
func (s *Store) publicDatabaseOn(ctx context.Context, node uuid.UUID) (string, error) {
	var name string
	err := s.db.QueryRow(ctx, `SELECT coalesce((SELECT sv.name FROM tcp_proxies t JOIN services sv ON sv.id=t.service_id AND sv.deleted_at IS NULL
		JOIN service_instances si ON si.service_id=t.service_id AND si.environment_id=t.environment_id WHERE si.node_id=$1 ORDER BY sv.name LIMIT 1), '')`, node).Scan(&name)
	return name, err
}

// settleTCPName: the databases' name follows its record. While it still leads to the server the home
// moved away from, databases elsewhere are given by address (nodeTCPHost).
func (s *Server) settleTCPName(ctx context.Context) error {
	at := s.home().TCPNode
	if at == nil || s.door() != doorAddress {
		return nil
	}
	here, err := s.homeNode(ctx)
	if err != nil || here.ID == *at {
		return err
	}
	lookup := s.lookupDNS
	if lookup == nil {
		lookup = publicResolver(s.cfg.DNSResolvers)
	}
	ips, err := lookup.LookupIPAddr(ctx, s.tcpProxyDomain())
	if err != nil {
		return nil // no such name, or nobody to ask: it stays as it is
	}
	to := serverAddress(here)
	for _, a := range ips {
		if ip, ok := netip.AddrFromSlice(a.IP); ok && ip.Unmap().Is4() && ip.Unmap().String() != to {
			return nil
		}
	}
	if !slices.ContainsFunc(ips, func(a net.IPAddr) bool { return a.IP.String() == to }) {
		return nil
	}
	if err := s.changeHome(ctx, func(h *homeSetting) { h.TCPNode = nil }); err != nil {
		return err
	}
	s.log.Info("the databases' name leads to the new home", "name", s.tcpProxyDomain())
	s.hub.PushAll(ctx)
	return nil
}
