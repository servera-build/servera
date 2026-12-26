package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/protocol"
)

// The public door (ADR 0097) is how visitors reach the installation. None is a private
// installation (ADR 0099): a computer at home before anything is published (publish.go). It has its names, held
// at the names service without records, and asks for no certificate. Its edge listens on the
// computer only, where every address also opens under .localhost as plain HTTP.

const settingDoor = "door"

const (
	doorNone       = "none"
	doorAddress    = "address"    // the server's own public address
	doorCloudflare = "cloudflare" // a tunnel in the owner's account (ADR 0086)
)

type doorSetting struct {
	Kind string `json:"kind"`
	// Private are the names from before the installation was published here, kept for when it is
	// made private again; Renamed, the domains that were renamed with them.
	Private *domainPair `json:"private,omitempty"`
	Renamed []uuid.UUID `json:"renamed,omitempty"`
	// Free: published at the free name, through Account at Cloudflare (freedoor.go).
	Free    bool   `json:"free,omitempty"`
	Account string `json:"account,omitempty"`
	// What is still to follow a door that was opened or closed (settleDoor): the services that hold
	// the old addresses, and the tunnel left at Cloudflare.
	Redeploy bool `json:"redeploy,omitempty"`
	// Switched is when the buckets' address at the free name moved from the edge to Cloudflare for apps
	// too (storageInside): what was deployed before holds the old one.
	Switched *time.Time `json:"switched,omitempty"`
	Closing  bool       `json:"closing,omitempty"`
	// Node is the server whose edge visitors come in through while the installation is private or
	// behind a tunnel, when that is not the home: the computer the home moved away from (ADR 0115).
	Node *uuid.UUID `json:"node,omitempty"`
	// Opening: the home's own address is being made ready beside that way in: its edge gets its
	// certificate and answers before any name leads there.
	Opening bool `json:"opening,omitempty"`
	// PointedAt is when the free name was pointed at the home. The old way in stays for as long as
	// somebody may still have the old answer.
	PointedAt *time.Time `json:"pointedAt,omitempty"`
	// Both: the tunnel has a connector at Node and one at the home, until the home's carries visitors.
	Both *time.Time `json:"both,omitempty"`
	// Inside: apps go on reaching the buckets at the edge inside their own networks until they are
	// deployed again (storageInside), although the installation has its own address now.
	Inside bool `json:"inside,omitempty"`
	// Left is what an earlier door left at Cloudflare for good: its account was not connected any more
	// when it was to be taken away.
	Left *doorLeft `json:"left,omitempty"`
}

type doorLeft struct {
	Account string `json:"account"`
	Free    bool   `json:"free,omitempty"`
}

// stillLeft is what stays left when a door opens in account: one of the same kind in the same account
// finds what was there by its name, and takes it away with its own.
func (s *Server) stillLeft(account string, free bool) *doorLeft {
	d := s.doorNow.Load()
	if d == nil || d.Left == nil || *d.Left == (doorLeft{Account: account, Free: free}) {
		return nil
	}
	return d.Left
}

// loadDoor reads the stored door, seeding it from SERVERA_DOOR the first time. False says it could
// not be read and the caller tries again: guessing "public" would have the edge order a certificate
// for a private installation.
func (s *Server) loadDoor(ctx context.Context) bool {
	var d doorSetting
	switch err := s.store.GetSetting(ctx, settingDoor, &d); {
	case errors.Is(err, ErrNotFound):
		if s.cfg.Door != doorNone {
			d.Kind = doorAddress // every installation from before there was a choice
			break
		}
		d.Kind = doorNone
		if err := s.store.SetSetting(ctx, settingDoor, d); err != nil {
			s.log.Warn("door: keep the installer's choice; trying again", "err", err)
			return false
		}
	case err != nil:
		s.log.Warn("door: read the setting; trying again", "err", err)
		return false
	}
	if d.Kind == doorNone && !d.Closing && s.cfg.Tunnel == "" {
		// Stopped in the middle of publishing: what stands at Cloudflare already is taken away.
		var left tunnelState
		if ok, err := s.loadSealed(ctx, settingTunnel, &left); err == nil && ok {
			d.Closing = true
		}
	}
	s.doorNow.Store(&d)
	return true
}

// door is how visitors reach the installation.
func (s *Server) door() string {
	if s.cfg.Tunnel == doorCloudflare {
		return doorCloudflare // installed with --tunnel (ADR 0086)
	}
	if d := s.doorNow.Load(); d != nil {
		return d.Kind
	}
	return doorAddress
}

// tunnelEnabled: visitors come through a Cloudflare Tunnel, chosen when it was installed or opened
// by Publish.
func (s *Server) tunnelEnabled() bool { return s.door() == doorCloudflare }

// privateNames are the names the installation goes back to when it stops being published; nil when it
// was not published from the dashboard.
func (s *Server) privateNames() *domainPair {
	if d := s.doorNow.Load(); d != nil && s.cfg.Tunnel == "" && d.Kind == doorCloudflare {
		return d.Private
	}
	return nil
}

// private: nothing is published, every address opens on the server itself only.
func (s *Server) private() bool { return s.door() == doorNone }

// localToo: every address opens on the server itself as well, under .localhost. It goes on when the
// installation is published from there: a page open on that computer stays, and works without internet.
func (s *Server) localToo() bool { return s.private() || s.privateNames() != nil }

// localPanels are the dashboard's names on that computer: the present one's, and the one it had
// before it was published under another domain.
func (s *Server) localPanels() []string {
	n, out := s.names(), []string{}
	if !s.localToo() || n.Panel == "" {
		return out
	}
	out = append(out, n.localHost(n.Panel))
	if p := s.privateNames(); p != nil && p.Panel != "" {
		if h := (domainNames{Panel: p.Panel, Base: p.Base}).localHost(p.Panel); h != out[0] {
			out = append(out, h)
		}
	}
	return out
}

// errPrivate is why something that needs visitors from outside is refused, what being its subject.
func errPrivate(what string) string {
	return "this installation is private, on this computer only: " + what + " once it is published"
}

// routeTLS is how a route is served: as plain HTTP while the installation is private, so its edge
// asks for no certificate. Addresses shown and stored keep their public form (tlsMode).
func (s *Server) routeTLS(host string) string {
	if s.private() {
		return "none"
	}
	return s.tlsMode(host)
}

// isDoorNode: visitors of a private installation, or of one behind a tunnel, come in at this server.
func (s *Server) isDoorNode(ctx context.Context, nodeID uuid.UUID) bool {
	if d := s.doorNow.Load(); d != nil && d.Node != nil && (*d.Node == nodeID || d.Both == nil) {
		return *d.Node == nodeID
	}
	return s.isControlPlaneNode(ctx, nodeID)
}

// isLocalNode: the computer whose browser opens the addresses under .localhost.
func (s *Server) isLocalNode(ctx context.Context, nodeID uuid.UUID) bool {
	if d := s.doorNow.Load(); d != nil && d.Node != nil {
		return *d.Node == nodeID
	}
	return s.isControlPlaneNode(ctx, nodeID)
}

// edgeServes says how a server's edge serves the installation's addresses: at the way in as it always
// did; elsewhere not at all while only that way in may lead to them, or already as it will be once the
// home answers at its own address.
func (s *Server) edgeServes(ctx context.Context, nodeID uuid.UUID) (serves bool, tls func(host string) string) {
	if s.door() == doorAddress || s.isDoorNode(ctx, nodeID) {
		return true, s.routeTLS
	}
	d := s.doorNow.Load()
	return d != nil && d.Opening && s.isControlPlaneNode(ctx, nodeID), s.directTLS
}

// edgePeers are the other servers whose edges get certificates for the same names: a name may lead to all of
// them, and the check of one's order may arrive at any (protocol.DesiredState.EdgePeers). They are asked on
// the mesh: whoever got the public address of a server that is gone could answer there, and so get
// certificates for the installation's names.
func (s *Server) edgePeers(ctx context.Context, nodeID uuid.UUID) ([]string, error) {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range nodes {
		if n.ID != nodeID && n.Public && n.Extension == nil && n.Status != "disabled" && n.MeshIndex != nil {
			out = append(out, fmt.Sprintf("10.127.0.%d:80", *n.MeshIndex))
		}
	}
	slices.Sort(out)
	return out, nil
}

// localHost is the name a host also answers to on the computer of a private installation: a name
// under the apps domain by its own label (shop.k7f3q.servera.run → shop.localhost), any other in
// full (shop.example → shop.example.localhost). hostOfLocal is the way back.
func (n domainNames) localHost(host string) string {
	if strings.HasSuffix(host, ".localhost") {
		return host
	}
	if label, ok := strings.CutSuffix(host, "."+n.Base); ok && n.Base != "" && label != "*" && !strings.Contains(label, ".") {
		return label + ".localhost"
	}
	return host + ".localhost"
}

// openURL is a host's address as a browser opens it now: over plain HTTP where nothing else is
// served, and by its name on this computer while the installation is private.
func (s *Server) openURL(host string) string {
	switch {
	case s.private():
		return "http://" + s.names().localHost(host)
	case s.outsideTLS(host) == "none":
		return "http://" + host
	}
	return "https://" + host
}

func (n domainNames) hostOfLocal(local string) string {
	host, ok := strings.CutSuffix(local, ".localhost")
	if !ok {
		return local
	}
	if !strings.Contains(host, ".") {
		return host + "." + n.Base
	}
	return host
}

// domainServed is the domain a request's host is served by, under its own name or its
// local one.
func (s *Server) domainServed(ctx context.Context, host string) (Domain, error) {
	d, err := s.store.DomainByHost(ctx, host)
	if errors.Is(err, ErrNotFound) && s.localToo() {
		return s.store.DomainByHost(ctx, s.names().hostOfLocal(host))
	}
	return d, err
}

// withLocalRoutes adds each route's twin under .localhost: the same route, so sign-in, limits, sleep
// and logs are the same through either name.
func withLocalRoutes(routes []protocol.Route, names domainNames) []protocol.Route {
	taken := map[string]bool{}
	for _, r := range routes {
		taken[r.Host] = true
	}
	for _, r := range routes[:len(routes):len(routes)] {
		r.Host = names.localHost(r.Host)
		if !taken[r.Host] {
			taken[r.Host] = true
			routes = append(routes, r)
		}
	}
	return routes
}

// requestURL is this installation's address as the caller reached it, for links that must come back
// to the same browser. While private, the public address leads nowhere, so the computer's own is
// used, which goes on working once it is published; a Host that is not the computer's own is never
// believed.
func (s *Server) requestURL(r *http.Request) string {
	if s.localToo() && localRequestHost(r.Host) {
		return "http://" + r.Host
	}
	return s.publicURL()
}

func localRequestHost(hostport string) bool {
	if !requestHostRe.MatchString(hostport) { // it also goes into /cli/install.sh
		return false
	}
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
