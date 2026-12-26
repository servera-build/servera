package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/protocol"
)

// "All fine" is said only when nothing needs a person and everything was checked recently.
func TestNeedsListState(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	mine, theirs, me, other := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	member := needsViewer{user: me, projects: map[uuid.UUID]string{mine: "member"}, snoozed: map[string]bool{}}
	admin := needsViewer{user: me, admin: true, projects: map[uuid.UUID]string{mine: "admin", theirs: "admin"}, snoozed: map[string]bool{"idea": true, "down": true}}
	newest := now.Add(-2 * time.Hour)
	snap := func(rows ...Need) *needsSnapshot {
		return &needsSnapshot{at: now.Add(-10 * time.Second), rows: rows,
			services:  map[uuid.UUID][2]int{mine: {3, 3}, theirs: {1, 2}},
			addresses: []addressSeen{{mine, true, false, now.Add(-9 * time.Minute)}, {mine, true, false, now.Add(-time.Minute)}, {theirs, false, false, now.Add(-time.Minute)}},
			traffic:   map[uuid.UUID]protocol.HTTPSummary{mine: {Requests: 14310, Failed: 2}},
			trafficAt: now.Add(-10 * time.Second),
			backups:   map[uuid.UUID]projectBackups{mine: {databases: 1, newest: &newest}},
			disks:     []diskForecast{{name: "home"}}, disksAt: now.Add(-5 * time.Minute)}
	}
	row := func(id, rank string, set func(*Need)) Need {
		n := Need{ID: id, Rank: rank, Title: id}
		if set != nil {
			set(&n)
		}
		return n
	}
	in := func(p uuid.UUID) func(*Need) { return func(n *Need) { n.ProjectID = &p } }

	for name, c := range map[string]struct {
		snap   *needsSnapshot
		viewer needsViewer
		state  string
		count  int
		rows   int
	}{
		"nothing":                         {snap(), member, "fine", 0, 0},
		"something is down":               {snap(row("down", needBroken, in(mine))), member, "needs", 1, 1},
		"another workspace's trouble":     {snap(row("down", needBroken, in(theirs))), member, "fine", 0, 0},
		"an idea is not counted":          {snap(row("idea", needIdea, in(mine))), member, "fine", 0, 1},
		"the installation, for a member":  {snap(row("disk", needWaiting, func(n *Need) { n.adminOnly = true })), member, "fine", 0, 0},
		"the installation, for its admin": {snap(row("disk", needWaiting, func(n *Need) { n.adminOnly = true })), admin, "needs", 1, 1},
		"an approval, for a member":       {snap(row("pr", needWaiting, func(n *Need) { in(mine)(n); n.projectAdm = true })), member, "fine", 0, 0},
		"an approval, for its admin":      {snap(row("pr", needWaiting, func(n *Need) { in(mine)(n); n.projectAdm = true })), admin, "needs", 1, 1},
		"the server says it better":       {snap(row("away", needBroken, func(n *Need) { in(mine)(n); n.notAdmin = true })), admin, "fine", 0, 0},
		"somebody else's account":         {snap(row("two-step", needIdea, func(n *Need) { n.user = &other })), admin, "fine", 0, 0},
		"hidden for a month":              {snap(row("idea", needIdea, func(n *Need) { in(mine)(n); n.Snoozable = true })), admin, "fine", 0, 0},
		"what is broken cannot be hidden": {snap(row("down", needBroken, in(mine))), admin, "needs", 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			got := c.snap.listFor(c.viewer, now)
			if got.State != c.state || got.Count != c.count || len(got.Rows) != c.rows {
				t.Errorf("%s, count %d, %d rows; want %s, %d, %d", got.State, got.Count, len(got.Rows), c.state, c.count, c.rows)
			}
		})
	}

	facts := func(l NeedsList) map[string]string {
		out := map[string]string{}
		for _, f := range l.Facts {
			out[f.ID] = f.Text
		}
		return out
	}
	want := map[string]string{"services": "All 3 services online", "addresses": "All 2 addresses answer",
		"requests": "2 of 14,310 requests in the last hour failed", "backups": "Newest backup 2 hr ago"}
	got := facts(snap().listFor(member, now))
	if len(got) != len(want) {
		t.Errorf("facts %v, want %v", got, want)
	}
	for id, text := range want {
		if got[id] != text {
			t.Errorf("%s: %q, want %q", id, got[id], text)
		}
	}
	all := facts(snap().listFor(admin, now))
	if all["services"] != "4 of 5 services online" || all["addresses"] != "2 of 3 addresses answer" || all["disks"] != "No disk fills up within a month" {
		t.Errorf("an administrator's facts: %v", all)
	}

	// Nobody knows yet how the disk of a new server fills up, which is no reason to doubt the rest.
	fresh := snap()
	fresh.disks = append(fresh.disks, diskForecast{name: "new", early: true})
	fresh.addresses = nil
	if got := fresh.listFor(admin, now); got.State != needsFine || facts(got)["disks"] != "" {
		t.Errorf("a server that is new: %s %v", got.State, got.Facts)
	}

	// A lookup that failed says nothing about an address, unless none succeeds.
	odd := snap()
	odd.addresses = append(odd.addresses, addressSeen{project: mine, unseen: true, at: now})
	if got := odd.listFor(member, now); got.State != needsFine || facts(got)["addresses"] != "All 2 addresses answer" {
		t.Errorf("one lookup that failed: %s %v", got.State, got.Facts)
	}
	odd.addresses = []addressSeen{{project: mine, unseen: true, at: now}}
	if got := odd.listFor(member, now); got.State != needsUnknown {
		t.Errorf("no lookup succeeds: %s, want unknown", got.State)
	}
	// Only what a check can judge counts among the addresses that answer.
	at, hour := now.Add(-time.Minute), now.Add(-2*time.Hour)
	for want, ds := range map[bool][]Domain{
		true: {{DNS: DomainDNS{State: DNSLive}}, {DNS: DomainDNS{State: DNSMissing}}, {DNS: DomainDNS{State: DNSReady}, CreatedAt: hour}, {DNS: DomainDNS{State: DNSReady}, CreatedAt: at, ReachedAt: &hour},
			{DNS: DomainDNS{State: DNSProxied}, Cloudflare: &DomainCloudflare{Created: []cfRecord{{Proxied: true}}}}, {DNS: DomainDNS{State: DNSProxied}, ReachedAt: &hour}, {DNS: DomainDNS{State: DNSError, Provider: "Cloudflare"}}},
		false: {{DNS: DomainDNS{State: DNSProxied, Provider: "Cloudflare"}}, {DNS: DomainDNS{State: DNSUnchecked}}, {DNS: DomainDNS{State: DNSError}}, {DNS: DomainDNS{State: DNSReady}, CreatedAt: at}, {DNS: DomainDNS{State: DNSLocal}}},
	} {
		for _, d := range ds {
			if d.judged(now) != want {
				t.Errorf("%+v: judged %v", d.DNS, !want)
			}
		}
	}

	// One old fact is enough not to say it, and so is a list nobody has worked out for a while.
	old := snap()
	old.addresses[0].at = now.Add(-time.Hour)
	if got := old.listFor(member, now); got.State != needsUnknown {
		t.Errorf("with an old fact: %s, want unknown", got.State)
	}
	if got := snap().listFor(member, now.Add(10*time.Minute)); got.State != needsUnknown {
		t.Errorf("with an old list: %s, want unknown", got.State)
	}
	// Nothing is installed yet: that is fine too, and nothing is claimed.
	if got := (&needsSnapshot{at: now}).listFor(member, now); got.State != needsFine || len(got.Facts) != 0 {
		t.Errorf("an empty installation: %s with %v", got.State, got.Facts)
	}
}

// A server that does not say how its requests go is not passed over: its last word stands for a few
// minutes, growing old, and then nobody knows.
func TestTrafficOfASilentServer(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	a, b := uuid.New(), uuid.New()
	online := []uuid.UUID{a, b}
	said := func(ids ...uuid.UUID) map[uuid.UUID]json.RawMessage {
		out := map[uuid.UUID]json.RawMessage{}
		for _, id := range ids {
			out[id] = json.RawMessage(`[{"requests":3}]`)
		}
		return out
	}
	known, at, unread := trafficNow(now, online, said(a), nil)
	if len(known) != 1 || !unread {
		t.Errorf("one never answered: %v, unread %v", known, unread)
	}
	known, at, unread = trafficNow(now, online, said(a, b), known)
	if len(known) != 2 || !at.Equal(now) || unread {
		t.Errorf("both answered: %v at %v, unread %v", known, at, unread)
	}
	later := now.Add(4 * time.Minute)
	again, at, unread := trafficNow(later, online, said(a), known)
	if len(again) != 2 || !at.Equal(now) || unread {
		t.Errorf("silent for a while: %v at %v, unread %v", again, at, unread)
	}
	if _, _, unread = trafficNow(now.Add(11*time.Minute), online, said(a), again); !unread {
		t.Error("silent for long: still taken for known")
	}
	if gone, _, unread := trafficNow(later, online[:1], said(a), known); len(gone) != 1 || unread {
		t.Errorf("one that is not connected any more: %v, unread %v", gone, unread)
	}

	p := uuid.New()
	v := needsViewer{projects: map[uuid.UUID]string{p: "owner"}}
	snap := &needsSnapshot{at: now, addresses: []addressSeen{{p, true, false, now}}, trafficAt: now, trafficUnread: true}
	if got := snap.listFor(v, now); got.State != needsUnknown {
		t.Errorf("with a server that says nothing: %s, want unknown", got.State)
	}
}
