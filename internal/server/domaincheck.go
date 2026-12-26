package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/publicsuffix"

	"github.com/servera-build/servera/internal/protocol"
)

// Domain checks: where a domain's DNS points and whether a certificate answers for it, so the
// dashboard says whether a domain really works (an imported custom domain usually still points
// at its old host) and which records to create. Routing never waits for this: a domain is
// routed as soon as it is added, so the first request after the DNS change already works.

// Domain check states, from least to most working.
const (
	DNSUnchecked = "unchecked" // not looked at yet
	DNSLocal     = "local"     // served without a public certificate (.localhost, internal TLS)
	DNSMissing   = "missing"   // no A/AAAA record at all
	DNSElsewhere = "elsewhere" // resolves to addresses that are not this installation's
	DNSProxied   = "proxied"   // behind Cloudflare's proxy, and no server of ours answers through it
	DNSReady     = "ready"     // points here; no valid certificate answered yet
	DNSLive      = "live"      // points here and a valid certificate answered
	DNSError     = "error"     // the lookup itself failed (resolver unreachable)
)

// DomainDNS is the result of a check.
type DomainDNS struct {
	State string `json:"state" enum:"unchecked,local,missing,elsewhere,proxied,ready,live,error"`
	// Detail says what was found, or what failed, in a sentence.
	Detail string `json:"detail"`
	// Found lists the records seen ("CNAME api.up.railway.app.", "A 203.0.113.7").
	Found []string `json:"found" nullable:"false"`
	// Provider names a known host the records point at (Railway, Cloudflare, …).
	Provider string `json:"provider,omitempty"`
	// DNSHost names a known DNS provider that serves the domain's zone ("Cloudflare"), so the
	// dashboard can offer to set the record up there even before a token is configured.
	DNSHost       string     `json:"dnsHost,omitempty"`
	CheckedAt     *time.Time `json:"checkedAt"`
	CertExpiresAt *time.Time `json:"certExpiresAt"`
}

// DNSRecord is a record to create at the DNS provider.
type DNSRecord struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

// resolver is the part of net.Resolver a check uses (a fake in tests).
type resolver interface {
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupNS(ctx context.Context, name string) ([]*net.NS, error)
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// publicResolver asks public DNS servers, not the server's own (which may be a split-horizon
// or container resolver that knows nothing about the public record).
func publicResolver(servers []string) resolver {
	if len(servers) == 0 {
		return net.DefaultResolver
	}
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			var last error
			for _, s := range servers {
				c, err := d.DialContext(ctx, network, s)
				if err == nil {
					return c, nil
				}
				last = err
			}
			return nil, last
		},
	}
}

// cloudflareRanges are Cloudflare's published edge addresses (cloudflare.com/ips-v4, -v6).
var cloudflareRanges = mustPrefixes(
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18", "108.162.192.0/18",
	"190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13",
	"104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32",
)

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func inCloudflare(ip netip.Addr) bool {
	for _, p := range cloudflareRanges {
		if p.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

// knownHosts names the platform a CNAME points at, for "still points at Railway".
var knownHosts = []struct{ suffix, name string }{
	{".up.railway.app.", "Railway"}, {".railway.app.", "Railway"},
	{".vercel-dns.com.", "Vercel"}, {".vercel.app.", "Vercel"},
	{".herokudns.com.", "Heroku"}, {".netlify.app.", "Netlify"}, {".fly.dev.", "Fly.io"},
	{".onrender.com.", "Render"}, {".pages.dev.", "Cloudflare Pages"}, {".github.io.", "GitHub Pages"},
}

// domainChecker holds what a check needs; the Server builds one per run.
type domainChecker struct {
	lookup resolver
	// near is the server's own resolver, which knows the names of the network it stands in.
	near       resolver
	baseDomain string
	// ours are the installation's public addresses (servers' public endpoints and any set in
	// SERVERA_PUBLIC_IPS).
	ours []netip.Addr
	// probe dials the domain over TLS and returns its certificate's expiry when valid.
	probe func(ctx context.Context, host string) (time.Time, error)
	// through checks a domain served through Cloudflare's proxy end to end: an HTTPS request whose
	// answer is not one of Cloudflare's "cannot reach the origin" errors (520-530).
	through func(ctx context.Context, host string) error
	// ownProxy marks the hosts whose proxied records Servera itself set up (ADR 0023): for those,
	// Cloudflare's addresses mean "here, through the proxy", not "somewhere unknown".
	ownProxy func(host string) bool
	// here says whether one of our servers answers for the host through a proxy somebody else set up,
	// which has the addresses proxy.
	here  func(ctx context.Context, host string, proxy []netip.Addr) bool
	local func(host string) bool
	// ownCA: certificates are the edge's own, for a private network. Without it and without public
	// certificates, something in front of the edge ends TLS, and its address may be any.
	ownCA bool
	now   func() time.Time
}

// dnsHost names the known DNS provider serving the zone the host is in: the nameservers of the
// closest name that has any (the zone apex).
func (c domainChecker) dnsHost(ctx context.Context, host string) string {
	for name := host; strings.Contains(name, "."); name = name[strings.Index(name, ".")+1:] {
		ns, err := c.lookup.LookupNS(ctx, name)
		if err != nil || len(ns) == 0 {
			continue
		}
		for _, n := range ns {
			if strings.HasSuffix(strings.TrimSuffix(strings.ToLower(n.Host), "."), ".ns.cloudflare.com") {
				return "Cloudflare"
			}
		}
		return ""
	}
	return ""
}

func (c domainChecker) check(ctx context.Context, host string) DomainDNS {
	// A wildcard is checked through a name under it, which only its record can answer (ADR 0061).
	wildcard := strings.HasPrefix(host, "*.")
	if wildcard {
		host = "servera-check." + strings.TrimPrefix(host, "*.")
	}
	now := c.now()
	res := DomainDNS{State: DNSUnchecked, Found: []string{}, CheckedAt: &now}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if c.local(host) {
		res.State, res.Detail = c.checkLocal(ctx, host)
		return res
	}
	res.DNSHost = c.dnsHost(ctx, host)

	cname, _ := c.lookup.LookupCNAME(ctx, host)
	cname = strings.ToLower(cname)
	if cname != "" && strings.TrimSuffix(cname, ".") != host {
		res.Found = append(res.Found, "CNAME "+cname)
		for _, k := range knownHosts {
			if strings.HasSuffix(cname, k.suffix) {
				res.Provider = k.name
			}
		}
	}
	addrs, err := c.lookup.LookupIPAddr(ctx, host)
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		res.State, res.Detail = DNSMissing, "There is no DNS record for this name yet."
		return res
	case err != nil:
		res.State, res.Detail = DNSError, "The DNS lookup failed: "+err.Error()
		return res
	case len(addrs) == 0:
		res.State, res.Detail = DNSMissing, "There is no A or AAAA record for this name yet."
		return res
	}
	ips := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		if ip, ok := netip.AddrFromSlice(a.IP); ok {
			ips = append(ips, ip.Unmap())
			if ip.Unmap().Is4() {
				res.Found = append(res.Found, "A "+ip.Unmap().String())
			} else {
				res.Found = append(res.Found, "AAAA "+ip.String())
			}
		}
	}

	byName := cname != "" && c.baseDomain != "" && strings.HasSuffix(strings.TrimSuffix(cname, "."), "."+c.baseDomain)
	byAddr := slices.ContainsFunc(ips, func(ip netip.Addr) bool { return slices.Contains(c.ours, ip) })
	if !byName && !byAddr {
		if slices.ContainsFunc(ips, inCloudflare) && c.ownProxy != nil && c.ownProxy(host) && c.through != nil {
			res.Provider = "Cloudflare"
			if err := c.through(ctx, host); err != nil {
				res.State = DNSProxied
				res.Detail = "Proxied by Cloudflare, which cannot reach this server: " + shortErr(err) + ". Check that the zone's SSL/TLS mode is Full (strict), or turn the proxy off."
				return res
			}
			res.State = DNSLive
			res.Detail = "Served through Cloudflare's proxy, which reaches this server."
			return res
		}
		if slices.ContainsFunc(ips, inCloudflare) {
			res.Provider = "Cloudflare"
			if c.here != nil && c.here(ctx, host, ips) {
				res.State = DNSLive
				res.Detail = "Served through Cloudflare's proxy, which reaches this server."
				return res
			}
			res.State = DNSProxied
			res.Detail = "Proxied by Cloudflare, and this server does not answer through it. Check that the service runs, that the record leads here and that the zone's SSL/TLS mode is Full (strict). If no certificate is issued, set the record to DNS only until it is."
			return res
		}
		res.State = DNSElsewhere
		if res.Provider != "" {
			res.Detail = "Still points at " + res.Provider + "."
		} else {
			res.Detail = "Points at addresses that are not this server's."
		}
		return res
	}

	if wildcard {
		// Each name under it gets its certificate on its first HTTPS visit: probing one would spend
		// a certificate on a name nobody uses.
		res.State = DNSLive
		res.Detail = "Points here. Each name under it gets its own certificate on its first HTTPS visit."
		return res
	}
	expires, err := c.probe(ctx, host)
	if err != nil {
		res.State = DNSReady
		res.Detail = "Points here. The certificate is issued on the first HTTPS visit; it did not answer yet (" + shortErr(err) + ")."
		return res
	}
	res.State, res.CertExpiresAt = DNSLive, &expires
	res.Detail = "Points here and serves a valid certificate."
	return res
}

// checkLocal is the check of a domain served without a public certificate. A name no DNS server is asked
// for (app.localhost, nas.local, shop.lan) is not looked up: a computer on this network finds it in its
// own way.
func (c domainChecker) checkLocal(ctx context.Context, host string) (state, detail string) {
	const served = "Served on this network without a public certificate."
	if suffix, icann := publicsuffix.PublicSuffix(host); !icann && !strings.Contains(suffix, ".") {
		return DNSLocal, served
	}
	addrs, err := c.near.LookupIPAddr(ctx, host)
	if len(addrs) == 0 {
		if public, publicErr := c.lookup.LookupIPAddr(ctx, host); publicErr == nil {
			addrs = public
		}
	}
	var dnsErr *net.DNSError
	switch {
	case len(addrs) > 0 && c.ownCA && !slices.ContainsFunc(addrs, c.reachesHere):
		return DNSElsewhere, "Points at addresses that are not this server's."
	case len(addrs) > 0:
		return DNSLocal, served
	case err != nil && !(errors.As(err, &dnsErr) && dnsErr.IsNotFound):
		// The one resolver that knows this network's names did not answer: that is no missing record.
		return DNSError, "The DNS lookup failed: " + shortErr(err)
	}
	return DNSMissing, "There is no DNS record for this name yet."
}

// carrierNAT is 100.64.0.0/10, which private networks such as Tailscale's use too.
var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// reachesHere says whether an address can be this installation's when only its own network opens it.
func (c domainChecker) reachesHere(a net.IPAddr) bool {
	ip, ok := netip.AddrFromSlice(a.IP)
	ip = ip.Unmap()
	return ok && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || carrierNAT.Contains(ip) || slices.Contains(c.ours, ip))
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && len(s)-i < 80 {
		s = s[i+2:]
	}
	return s
}

// httpsThroughProxy requests the domain over HTTPS without following redirects. Cloudflare answers
// 520-530 when it cannot reach or verify the origin; anything else came from this server. The app is
// not asked: the edge answers this path itself.
func httpsThroughProxy(ctx context.Context, host string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+protocol.DomainCheckPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Servera domain check")
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests && strings.HasPrefix(string(body), "error code: 1027") {
		return errors.New("the free Cloudflare account's 100,000 requests for today are used up; it opens again at midnight UTC")
	}
	if resp.StatusCode >= 520 && resp.StatusCode <= 530 {
		return fmt.Errorf("Cloudflare answers %s", resp.Status)
	}
	return nil
}

// tlsProbe opens a TLS connection to the domain as a browser would (system roots, the host
// name verified). The handshake is also what asks the edge for a certificate the first time.
func tlsProbe(ctx context.Context, host string) (time.Time, error) {
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		return time.Time{}, err
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return time.Time{}, errors.New("no certificate")
	}
	return certs[0].NotAfter, nil
}

// records says what to create at the DNS provider: a CNAME to the service's generated
// domain for a subdomain, A/AAAA records to the server for the zone apex (a CNAME is not
// allowed there; providers that flatten CNAMEs may take one anyway).
func (s *Server) records(d Domain, generated string, ours []netip.Addr) []DNSRecord {
	target := s.freeTarget()
	if s.private() || d.Kind == "generated" || target == "" && s.tlsMode(d.Hostname) != "acme" {
		return nil
	}
	zone, err := publicsuffix.EffectiveTLDPlusOne(d.Hostname)
	if err != nil {
		return nil
	}
	name := "@"
	if d.Hostname != zone {
		name = strings.TrimSuffix(d.Hostname, "."+zone)
	}
	if target != "" { // published at the free name: any other name leads to the same project
		return []DNSRecord{{Type: "CNAME", Name: name, Value: target}}
	}
	// A CNAME needs a target the public can resolve; a local install's generated name is not one.
	if name != "@" && generated != "" && s.tlsMode(generated) == "acme" {
		return []DNSRecord{{Type: "CNAME", Name: name, Value: generated}}
	}
	var out []DNSRecord
	for _, ip := range ours {
		t := "A"
		if ip.Is6() {
			t = "AAAA"
		}
		out = append(out, DNSRecord{Type: t, Name: name, Value: ip.String()})
	}
	if len(out) == 0 {
		out = append(out, DNSRecord{Type: "A", Name: name, Value: "this server's public IP"})
	}
	return out
}

// publicAddrs are the installation's own public addresses: each server's public endpoint and
// any given in SERVERA_PUBLIC_IPS (a load balancer or floating IP in front of them).
func (s *Server) publicAddrs(ctx context.Context) []netip.Addr {
	var out []netip.Addr
	add := func(v string) {
		if ip, err := netip.ParseAddr(strings.TrimSpace(v)); err == nil && !ip.IsPrivate() && !ip.IsLoopback() && !slices.Contains(out, ip.Unmap()) {
			out = append(out, ip.Unmap())
		}
	}
	for _, v := range s.cfg.PublicIPs {
		add(v)
	}
	if nodes, err := s.store.ListNodes(ctx); err == nil {
		for _, n := range nodes {
			if !n.Public {
				continue // behind a router: no traffic from the internet reaches it (ADR 0085)
			}
			if host, _, err := net.SplitHostPort(n.MeshEndpoint); err == nil {
				add(host)
			}
		}
	}
	return out
}

func (s *Server) newDomainChecker(ctx context.Context) domainChecker {
	return domainChecker{
		lookup:     publicResolver(s.cfg.DNSResolvers),
		near:       net.DefaultResolver,
		baseDomain: s.baseDomain(),
		ours:       s.publicAddrs(ctx),
		probe:      tlsProbe,
		through:    httpsThroughProxy,
		here:       s.answersHere,
		local:      func(host string) bool { return s.tlsMode(host) != "acme" },
		ownCA:      s.cfg.TLSMode == "internal" && !s.cfg.DisableTLS,
		now:        time.Now,
	}
}

// ownProxy says that Servera itself put the domain behind Cloudflare's proxy.
func (d Domain) ownProxy() bool {
	return d.Cloudflare != nil && slices.ContainsFunc(d.Cloudflare.Created, func(r cfRecord) bool { return r.Proxied })
}

// checkDomain runs one check and stores it.
func (s *Server) checkDomain(ctx context.Context, d Domain) (Domain, error) {
	if s.private() {
		now := time.Now()
		d.DNS = DomainDNS{State: DNSLocal, Detail: "Opens on this computer only, until it is published.", Found: []string{}, CheckedAt: &now}
	} else if s.tunnelEnabled() {
		d.DNS = s.checkTunnelDomain(ctx, d.Hostname, s.askThroughCloudflare)
	} else {
		c := s.newDomainChecker(ctx)
		c.ownProxy = func(string) bool { return d.ownProxy() }
		d.DNS = c.check(ctx, d.Hostname)
	}
	if err := s.store.SaveDomainCheck(ctx, d.ID, d.DNS); err != nil {
		return d, err
	}
	return d, nil
}

// runDomainChecks looks at every domain again each ten minutes, so that "all addresses answer" is
// recent enough to say (ADR 0101). It begins a minute after Servera: until then the edge and the agent
// may still be starting, and an address that works would seem not to answer.
func (s *Server) runDomainChecks(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		ds, err := s.store.DomainsToCheck(ctx)
		if err != nil {
			s.log.Debug("domain checks", "err", err)
		}
		for _, d := range ds {
			if ctx.Err() != nil {
				return
			}
			if _, err := s.checkDomain(ctx, d); err != nil {
				s.log.Debug("domain check", "domain", d.Hostname, "err", err)
			}
		}
	}
}

// withRecords fills in each domain's DNS records, from its service's generated domain.
func (s *Server) withRecords(ctx context.Context, ds []Domain) []Domain {
	ours := s.publicAddrs(ctx)
	generated := map[uuid.UUID]string{}
	for _, d := range ds {
		if d.Kind == "generated" {
			generated[d.ServiceID] = d.Hostname
		}
	}
	for i := range ds {
		ds[i].Records = s.records(ds[i], generated[ds[i].ServiceID], ours)
	}
	s.withLocalHosts(ds)
	return ds
}

// withLocalHosts fills in where each domain opens while the installation is private (ADR 0099).
func (s *Server) withLocalHosts(ds []Domain) {
	if !s.private() {
		return
	}
	names := s.names()
	for i := range ds {
		ds[i].LocalHostname = names.localHost(ds[i].Hostname)
	}
}

func (s *Server) withLocalHost(d Domain) Domain {
	one := []Domain{d}
	s.withLocalHosts(one)
	return one[0]
}

// POST /domains/{domainID}/check runs a check now.
func (s *Server) recheckDomain(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "domainID")
	if err != nil {
		s.fail(w, err)
		return
	}
	d, err := s.store.GetDomain(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	sv, err := s.store.GetService(r.Context(), d.ServiceID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.authorizeProject(r, sv.ProjectID, routeAccess(r)); err != nil {
		s.fail(w, err)
		return
	}
	d, err = s.checkDomain(r.Context(), d)
	if err != nil {
		s.fail(w, fmt.Errorf("check %s: %w", d.Hostname, err))
		return
	}
	all, _ := s.store.ListDomains(r.Context(), d.ServiceID, d.EnvironmentID)
	all = s.withRecords(r.Context(), all)
	s.withCloudflareZones(r.Context(), all)
	for _, x := range all {
		if x.ID == d.ID {
			d.Records, d.CloudflareZone, d.LocalHostname = x.Records, x.CloudflareZone, x.LocalHostname
		}
	}
	writeJSON(w, http.StatusOK, d)
}

// ownRecord is how far the CNAME record is that a domain's owner makes to target.
func ownRecord(ctx context.Context, lookup resolver, host, target string) (state, detail string) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cname, _ := lookup.LookupCNAME(ctx, host)
	if strings.EqualFold(strings.TrimSuffix(cname, "."), target) {
		return DNSReady, "Its CNAME record is there. Cloudflare is making its certificate, which takes a few minutes."
	}
	var dnsErr *net.DNSError
	switch addrs, err := lookup.LookupIPAddr(ctx, host); {
	case err != nil && !(errors.As(err, &dnsErr) && dnsErr.IsNotFound):
		return DNSError, "The DNS lookup failed: " + shortErr(err)
	case len(addrs) == 0:
		return DNSMissing, "There is no DNS record for this name yet."
	}
	return DNSElsewhere, "Its record does not point to " + target + "."
}

// checkTunnelDomain is a domain's check on an installation with no public server (ADR 0086): its
// record is the tunnel's to keep, and Cloudflare answers for it, so the check is whether the record
// is in place and a request through Cloudflare reaches this server.
func (s *Server) checkTunnelDomain(ctx context.Context, host string, through func(context.Context, string) error) DomainDNS {
	now := time.Now()
	res := DomainDNS{State: DNSUnchecked, Found: []string{}, CheckedAt: &now, Provider: "Cloudflare"}
	h, ok := s.tunnelHostStatus(host)
	switch {
	case !ok:
		res.Detail = "Waiting for the Cloudflare tunnel to route it."
		return res
	case h.Pending != "":
		res.State, res.Detail = DNSReady, h.Pending
		return res
	case h.Record != "":
		lookup := s.lookupDNS
		if lookup == nil {
			lookup = publicResolver(s.cfg.DNSResolvers)
		}
		res.Provider = ""
		res.State, res.Detail = ownRecord(ctx, lookup, host, h.Record)
		return res
	case !h.Routed:
		res.State, res.Detail = DNSError, "Not routed through the Cloudflare tunnel: "+h.Problem+"."
		return res
	}
	if target := s.freeTarget(); target != "" {
		res.Found = append(res.Found, "CNAME to "+target)
	} else {
		res.Found = append(res.Found, "CNAME (proxied) to the Cloudflare tunnel")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := through(ctx, host); err != nil {
		res.State, res.Detail = DNSReady, "Routed through the Cloudflare tunnel; it did not answer through Cloudflare yet ("+shortErr(err)+")."
		return res
	}
	res.State, res.Detail = DNSLive, "Served through your Cloudflare tunnel."
	return res
}
