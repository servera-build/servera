package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron/v3"

	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/words"
)

// What needs a person (ADR 0101): one function per source, each adding rows. A row says one thing
// in one sentence and carries the button that leads to where it ends; what has no such button is
// not a row.

// needScope is what rows are written with: the names of things, and which environments count.
type needScope struct {
	now      time.Time
	projects map[uuid.UUID]Project
	services map[uuid.UUID]Service
	envs     map[uuid.UUID]needEnvironment
	live     map[uuid.UUID]int // project: environments that are not a pull request's preview
	// The servers that have a row because they do not answer, and by service and environment the one of
	// them it is on: what follows from that is not a row of its own.
	awayServers map[uuid.UUID]platformAlert
	away        map[[2]uuid.UUID]uuid.UUID
	unreached   map[uuid.UUID]map[uuid.UUID]bool // server: the services on it that visitors miss
}

type needEnvironment struct {
	id, project uuid.UUID
	name        string
	preview     bool
}

// where names a project, and the environment when there is more than one to mix up.
func (sc *needScope) where(env uuid.UUID) string {
	e := sc.envs[env]
	p := sc.projects[e.project].Name
	if sc.live[e.project] > 1 {
		return p + " · " + e.name
	}
	return p
}

// counts reports whether an environment's troubles belong on the list: a pull request's preview is
// its author's concern, and is reported on the pull request.
func (sc *needScope) counts(env uuid.UUID) bool {
	e, ok := sc.envs[env]
	return ok && !e.preview
}

func (sc *needScope) isAway(server uuid.UUID) bool {
	_, ok := sc.awayServers[server]
	return ok
}

// onAway reports whether a service is on a server that does not answer: its volume is there, or it runs
// there, or it last did.
func (sc *needScope) onAway(service, env uuid.UUID) bool {
	_, ok := sc.away[[2]uuid.UUID{service, env}]
	return ok
}

// service starts a row about a service: its kind, its place in the list and the screen it opens.
func (sc *needScope) service(kind, rank, title string, service, env uuid.UUID, a NeedAction) Need {
	project := sc.envs[env].project
	if a.Place == "" {
		a.Place = "service"
	}
	a.ProjectID, a.EnvironmentID, a.ServiceID = &project, &env, &service
	return Need{ID: kind + ":" + service.String() + ":" + env.String(), Rank: rank, Title: title, Where: sc.where(env), ProjectID: &project, Action: a}
}

func (s *Server) needScope(ctx context.Context) (*needScope, error) {
	sc := &needScope{now: time.Now(), projects: map[uuid.UUID]Project{}, services: map[uuid.UUID]Service{}, envs: map[uuid.UUID]needEnvironment{}, live: map[uuid.UUID]int{}}
	rows, err := s.store.db.Query(ctx, `SELECT id, workspace_id, name, slug FROM projects WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	var p Project
	if _, err := pgx.ForEachRow(rows, []any{&p.ID, &p.WorkspaceID, &p.Name, &p.Slug}, func() error { sc.projects[p.ID] = p; return nil }); err != nil {
		return nil, err
	}
	rows, err = s.store.db.Query(ctx, `SELECT id, project_id, name, kind, template FROM services WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	var sv Service
	if _, err := pgx.ForEachRow(rows, []any{&sv.ID, &sv.ProjectID, &sv.Name, &sv.Kind, &sv.Template}, func() error { sc.services[sv.ID] = sv; return nil }); err != nil {
		return nil, err
	}
	rows, err = s.store.db.Query(ctx, `SELECT e.id, e.project_id, e.name, EXISTS (SELECT 1 FROM previews p WHERE p.environment_id = e.id)
		FROM environments e JOIN projects p ON p.id = e.project_id AND p.deleted_at IS NULL WHERE e.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	var e needEnvironment
	_, err = pgx.ForEachRow(rows, []any{&e.id, &e.project, &e.name, &e.preview}, func() error {
		sc.envs[e.id] = e
		if !e.preview {
			sc.live[e.project]++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sc, s.awayScope(ctx, sc)
}

// awayScope finds the servers that do not answer and the services on them.
func (s *Server) awayScope(ctx context.Context, sc *needScope) error {
	sc.awayServers, sc.away, sc.unreached = map[uuid.UUID]platformAlert{}, map[[2]uuid.UUID]uuid.UUID{}, map[uuid.UUID]map[uuid.UUID]bool{}
	alerts, err := s.store.activeAlerts(ctx)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for _, a := range alerts {
		key, ok := strings.CutSuffix(strings.TrimPrefix(a.Key, "node:"), ":offline")
		if id, err := uuid.Parse(key); ok && err == nil {
			sc.awayServers[id] = a
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.store.db.Query(ctx, `SELECT i.service_id, i.environment_id, on_node.id FROM service_instances i
		CROSS JOIN LATERAL (SELECT coalesce(
			(SELECT node_id FROM volumes v WHERE v.service_id = i.service_id AND v.environment_id = i.environment_id AND v.deleted_at IS NULL AND v.node_id IS NOT NULL LIMIT 1),
			(SELECT node_id FROM deployments d WHERE d.service_id = i.service_id AND d.environment_id = i.environment_id AND d.node_id IS NOT NULL
				ORDER BY d.status = 'active' DESC, d.created_at DESC LIMIT 1)) AS id) on_node
		WHERE on_node.id = ANY($1)`, ids)
	if err != nil {
		return err
	}
	var service, env, node uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&service, &env, &node}, func() error {
		sc.away[[2]uuid.UUID{service, env}] = node
		return nil
	})
	return err
}

// lookForNeeds asks every source once.
func (s *Server) lookForNeeds(ctx context.Context) (*needsSnapshot, error) {
	sc, err := s.needScope(ctx)
	if err != nil {
		return nil, err
	}
	snap := &needsSnapshot{at: sc.now, services: map[uuid.UUID][2]int{}, traffic: map[uuid.UUID]protocol.HTTPSummary{}, backups: map[uuid.UUID]projectBackups{}}
	for _, source := range []func(context.Context, *needScope, *needsSnapshot) error{
		s.approvalNeeds, s.serviceNeeds, s.lossNeeds, s.secretNeeds, s.addressNeeds, s.requestNeeds, s.backupNeeds, s.bucketNeeds, s.watchNeeds, s.attentionNeeds, s.serverNeeds, s.installationNeeds, s.extensionNeeds, s.accountNeeds,
	} {
		if err := source(ctx, sc, snap); err != nil {
			return nil, err
		}
	}
	if err := s.needsOfExtensions(ctx, snap); err != nil {
		return nil, err
	}
	for i := range snap.rows {
		snap.rows[i].Action.URL = s.needURL(snap.rows[i].Action)
	}
	return snap, nil
}

// serviceNeeds: services that are down, whose last deployment failed, or whose server is away.
func (s *Server) serviceNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	states, err := s.instanceStates(ctx, nil)
	if err != nil {
		return err
	}
	visited, err := s.store.withAddress(ctx)
	if err != nil {
		return err
	}
	type place struct{ project, env uuid.UUID }
	away := map[place][]string{}
	buckets := map[place][]instanceState{}
	for _, n := range states {
		if !sc.counts(n.EnvironmentID) || n.State.Is == isNone {
			continue
		}
		server, onAway := sc.away[[2]uuid.UUID{n.ServiceID, n.EnvironmentID}]
		c := snap.services[n.ProjectID]
		if n.State.serves() && !onAway {
			c[0]++
		}
		if n.State.Is != isStopped {
			c[1]++
		}
		snap.services[n.ProjectID] = c
		name := sc.services[n.ServiceID].Name
		if onAway && n.State.Is != isStopped {
			if sc.unreached[server] == nil {
				sc.unreached[server] = map[uuid.UUID]bool{}
			}
			sc.unreached[server][n.ServiceID] = true
		}
		var row Need
		bucket := sc.services[n.ServiceID].Kind == "bucket"
		switch {
		case bucket && n.State.Is == isUnknown:
			k := place{n.ProjectID, n.EnvironmentID}
			buckets[k] = append(buckets[k], n)
			continue
		case n.State.Is == isUnknown, onAway && n.State.Is != isStopped:
			k := place{n.ProjectID, n.EnvironmentID}
			away[k] = append(away[k], name)
			continue
		case n.State.Doing != "": // a newer deployment is on its way: it decides
			continue
		case n.State.Is == isDown:
			row = sc.service("down", needBroken, name+" is down", n.ServiceID, n.EnvironmentID, NeedAction{Label: "See Why", Place: "deployment", DeploymentID: n.DeploymentID})
			row.Detail = words.Plain(n.Reason)
			if bucket { // its page says what became of it, and brings it back
				row.Action = sc.service("", "", "", n.ServiceID, n.EnvironmentID, NeedAction{Label: "Open Bucket"}).Action
			}
		case n.State.LastHeld: // the same row as below, with what the first visit saw (ADR 0105)
			row = sc.service("deploy-failed", needWaiting, "The last deployment of "+name+" was held back", n.ServiceID, n.EnvironmentID, NeedAction{Label: "See Why", Place: "deployment", DeploymentID: n.DeploymentID})
			row.Detail = upperFirst(strings.TrimPrefix(n.Reason, notSwitched))
		case n.State.LastFailed && n.node != nil && sc.isAway(*n.node): // it went to a server that does not answer
			continue
		case n.State.LastFailed:
			row = sc.service("deploy-failed", needWaiting, "The last deployment of "+name+" failed", n.ServiceID, n.EnvironmentID, NeedAction{Label: "See Why", Place: "deployment", DeploymentID: n.DeploymentID})
			// Why, as for one that is down; then what is so now, as for one that was held back.
			row.Detail = strings.TrimSpace(words.Plain(n.Reason) + " " + stillServed(visited[[2]uuid.UUID{n.ServiceID, n.EnvironmentID}]))
		default:
			continue
		}
		if n.FailedAt != nil {
			row.Since = *n.FailedAt
		}
		snap.rows = append(snap.rows, row)
	}
	for k, list := range buckets {
		row := sc.service("unreachable", needBroken, sc.services[list[0].ServiceID].Name+" cannot be reached", list[0].ServiceID, k.env, NeedAction{Label: "Open Bucket"})
		if row.Detail = "The storage it is in does not answer."; len(list) > 1 {
			row.ID, row.Title, row.Detail = "unreachable-buckets:"+k.env.String(), words.Plural(len(list), "bucket", "buckets")+" cannot be reached", "The storage they are in does not answer."
			row.Action = NeedAction{Label: "Open Project", Place: "project", ProjectID: row.Action.ProjectID, EnvironmentID: row.Action.EnvironmentID}
		}
		snap.rows = append(snap.rows, row)
	}
	for k, names := range away {
		title, detail := names[0]+" cannot be reached", "The server it runs on does not answer."
		if len(names) > 1 {
			title, detail = words.Plural(len(names), "service", "services")+" cannot be reached", "The server they run on does not answer."
		}
		p, e := k.project, k.env
		snap.rows = append(snap.rows, Need{ID: "unreachable:" + e.String(), Rank: needBroken, Title: title, Detail: detail,
			Where: sc.where(e), ProjectID: &p, notAdmin: true, Action: NeedAction{Label: "Open Project", Place: "project", ProjectID: &p, EnvironmentID: &e}})
	}
	return nil
}

// stillServed says that a deployment that failed took nothing away. A worker has no visitors.
func stillServed(visited bool) string {
	if visited {
		return "Visitors still have the version before."
	}
	return "The version before still runs."
}

// withAddress are the services people can open, each with its environment.
func (s *Store) withAddress(ctx context.Context) (map[[2]uuid.UUID]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT service_id, environment_id FROM domains`)
	if err != nil {
		return nil, err
	}
	out := map[[2]uuid.UUID]bool{}
	var at [2]uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&at[0], &at[1]}, func() error { out[at] = true; return nil })
	return out, err
}

// secretNeeds: services that show everybody a secret, as the last visit to the version that serves saw it
// (ADR 0105). The row goes with a version that does not, or once the variable is meant to be public.
func (s *Server) secretNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	rows, err := s.store.db.Query(ctx, `SELECT d.id, d.service_id, d.environment_id, coalesce(d.live_at, d.created_at), d.page_check->'leaks', sv.public_variables
		FROM deployments d JOIN services sv ON sv.id = d.service_id AND sv.deleted_at IS NULL
		WHERE d.status = 'active' AND d.page_check ? 'leaks'`)
	if err != nil {
		return err
	}
	var id, service, env uuid.UUID
	var since time.Time
	var seen []CheckedLeak
	var public []string
	_, err = pgx.ForEachRow(rows, []any{&id, &service, &env, &since, &seen, &public}, func() error {
		leaks := notPublic(seen, public)
		seen = nil
		if len(leaks) == 0 || !sc.counts(env) {
			return nil
		}
		dep := id
		row := sc.service("secret", needWaiting, sc.services[service].Name+" shows everybody a secret", service, env, NeedAction{Label: "Open", Place: "deployment", DeploymentID: &dep})
		row.Detail, row.Since = leaksDetail(leaks), since
		snap.rows = append(snap.rows, row)
		return nil
	})
	return err
}

// leaksDetail says what everybody can read and where: "STRIPE_KEY can be read in /app.js, and 2 more."
func leaksDetail(leaks []CheckedLeak) string {
	what := upperFirst(DeploymentCheck{Leaks: []CheckedLeak{{Name: leaks[0].Name, Path: leaks[0].Path}}}.finding())
	if n := len(leaks) - 1; n > 0 {
		what += fmt.Sprintf(", and %s more", words.Count(n))
	}
	return what + "."
}

// notPublic leaves out what somebody said is meant to be public.
func notPublic(leaks []CheckedLeak, public []string) []CheckedLeak {
	return slices.DeleteFunc(slices.Clone(leaks), func(l CheckedLeak) bool { return slices.Contains(public, l.Name) })
}

// certSoon is how close to its end a certificate has to be before it is a row. The edge renews one
// thirty days before it ends, so one this old means that renewing fails.
const certSoon = 14 * 24 * time.Hour

// addressLost is how long the checks of a domain that was live have to fail, one each minute, before it
// is a row: one that does not get through is no news.
const addressLost = 5 * time.Minute

// addressTrouble says what is wrong with a domain, or an empty title. One that was live and is not any
// more is broken; one that never was waits to be set up.
func addressTrouble(d Domain, now time.Time) (rank, title, detail, label string) {
	lost := d.ReachedAt != nil && d.FailingSince != nil && d.DNS.CheckedAt != nil && d.DNS.CheckedAt.Sub(*d.FailingSince) >= addressLost
	switch d.DNS.State {
	case DNSLive:
		if d.DNS.CertExpiresAt != nil && d.DNS.CertExpiresAt.Sub(now) < certSoon {
			return needWaiting, d.Hostname + "'s certificate is not renewing",
				"It ends " + d.DNS.CertExpiresAt.UTC().Format("2 January") + ". After that, browsers warn everyone who opens it.", "Open Domain"
		}
	case DNSMissing, DNSElsewhere:
		switch {
		case d.ReachedAt != nil && d.DNS.State == DNSMissing:
			return needBroken, d.Hostname + " does not lead here any more", "Its DNS record was removed.", "Set Up"
		case d.ReachedAt != nil:
			return needBroken, d.Hostname + " does not lead here any more", "Its DNS record points somewhere else.", "Set Up"
		case d.DNS.Provider != "":
			return needWaiting, d.Hostname + " still points at " + d.DNS.Provider, "Create the DNS record shown in its settings.", "Set Up"
		}
		return needWaiting, d.Hostname + " does not lead here yet", "Create the DNS record shown in its settings.", "Set Up"
	case DNSReady:
		switch {
		case lost:
			return needBroken, d.Hostname + " does not answer any more", "It still leads here, but https to it does not get through.", "Open Domain"
		case d.ReachedAt == nil && now.Sub(d.CreatedAt) > time.Hour:
			return needWaiting, d.Hostname + " has no certificate yet", "It points here, but https does not work until one is issued.", "Open Domain"
		}
	case DNSProxied:
		switch {
		case d.ownProxy() && lost:
			return needBroken, d.Hostname + " does not answer any more", "Cloudflare, which it goes through, cannot reach this server.", "Open Domain"
		case lost:
			// Something at Cloudflare that stops the check, such as Access, looks the same.
			return needWaiting, d.Hostname + " does not lead here through Cloudflare any more", "Its record may point somewhere else, or something at Cloudflare stops the check.", "Open Domain"
		}
	case DNSError:
		if d.outOfTunnel() && lost {
			return needBroken, d.Hostname + " does not answer any more", asSentence(d.DNS.Detail), "Open Domain"
		}
	}
	return "", "", "", "" // working, still being looked at, or behind a proxy it was never seen through
}

// judged says whether a check can tell if a domain answers: not one nobody has looked at, one whose
// lookup failed, one never seen through somebody's own proxy, or one still waiting for its first certificate.
func (d Domain) judged(now time.Time) bool {
	switch d.DNS.State {
	case DNSLive, DNSMissing, DNSElsewhere:
		return true
	case DNSReady:
		return d.ReachedAt != nil || now.Sub(d.CreatedAt) > time.Hour
	case DNSProxied:
		return d.ownProxy() || d.ReachedAt != nil
	case DNSError:
		return d.outOfTunnel()
	}
	return false
}

// outOfTunnel says that the Cloudflare tunnel does not route the domain (checkTunnelDomain); another
// error is a lookup that failed, which says nothing about the domain.
func (d Domain) outOfTunnel() bool {
	return d.DNS.State == DNSError && d.DNS.Provider == "Cloudflare"
}

// addressNeeds: domains that lead nowhere, or whose certificate is not renewed.
func (s *Server) addressNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	rows, err := s.store.db.Query(ctx, `SELECT `+domainCols+` FROM domains`)
	if err != nil {
		return err
	}
	domains, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Domain, error) { return scanDomain(r) })
	if err != nil {
		return err
	}
	var given []Domain // by Servera, and not answering
	for _, d := range domains {
		if !sc.counts(d.EnvironmentID) || d.DNS.CheckedAt == nil {
			continue
		}
		if seen := (addressSeen{project: sc.envs[d.EnvironmentID].project, live: d.DNS.State == DNSLive, at: *d.DNS.CheckedAt}); d.judged(sc.now) {
			snap.addresses = append(snap.addresses, seen)
		} else if d.DNS.State == DNSError {
			seen.unseen = true
			snap.addresses = append(snap.addresses, seen)
		}
		rank, title, detail, label := addressTrouble(d, sc.now)
		if label == "Set Up" && s.outsideTLS(d.Hostname) != "acme" { // its settings show no record to create: this network's DNS is somebody's own
			label = "Open Domain"
			if rank == needWaiting {
				detail = d.DNS.Detail
			}
		}
		leads := d.DNS.State != DNSMissing && d.DNS.State != DNSElsewhere
		if title == "" || leads && sc.onAway(d.ServiceID, d.EnvironmentID) {
			continue
		}
		if d.Kind == "generated" {
			given = append(given, d)
			continue
		}
		row := sc.service("domain", rank, title, d.ServiceID, d.EnvironmentID, NeedAction{Label: label, Tab: "settings", Section: "networking", Target: d.Hostname})
		row.ID, row.Detail = "domain:"+d.ID.String(), detail
		snap.rows = append(snap.rows, row)
	}
	s.givenAddressNeeds(sc, snap, given)
	return nil
}

// givenAddressNeeds: addresses Servera gave that do not answer. They hang on one record, so they are one
// row for those who keep the installation, and one a project for everybody else.
func (s *Server) givenAddressNeeds(sc *needScope, snap *needsSnapshot, given []Domain) {
	if len(given) == 0 {
		return
	}
	about := func(ds []Domain) Need {
		down := slices.DeleteFunc(slices.Clone(ds), func(d Domain) bool { return d.DNS.State == DNSLive })
		if len(down) == 0 { // they answer, and will not for long
			_, title, detail, _ := addressTrouble(ds[0], sc.now)
			if len(ds) > 1 {
				title = "The certificates of " + words.Count(len(ds)) + " addresses are not renewing"
				detail = "After they end, browsers warn everyone who opens them."
			}
			return Need{Rank: needWaiting, Title: title, Detail: detail}
		}
		ds = down
		n := Need{Rank: needBroken, Title: ds[0].Hostname + " does not answer", Detail: "It leads here, but https to it does not get through."}
		if len(ds) > 1 {
			n.Title, n.Detail = words.Count(len(ds))+" addresses do not answer", "They lead here, but https to them does not get through."
		}
		if st := ds[0].DNS.State; st == DNSMissing || st == DNSElsewhere {
			n.Detail = "The DNS record for *." + s.baseDomain() + " is missing or points somewhere else."
		}
		return n
	}
	all := about(given)
	all.ID, all.adminOnly, all.Action = "addresses", true, NeedAction{Label: "Open Domains", Place: "settings", Section: "domains"}
	snap.rows = append(snap.rows, all)
	perProject := map[uuid.UUID][]Domain{}
	for _, d := range given {
		p := sc.envs[d.EnvironmentID].project
		perProject[p] = append(perProject[p], d)
	}
	for p, ds := range perProject {
		n := about(ds)
		n.ID, n.Where, n.ProjectID, n.notAdmin = "addresses:"+p.String(), sc.projects[p].Name, &p, true
		n.Action = NeedAction{Label: "Open Project", Place: "project", ProjectID: &p}
		snap.rows = append(snap.rows, n)
	}
}

const (
	recentRequests    = 10 * time.Minute
	failingRequests   = 10  // fewer failures than this in recentRequests are not a row
	failingShare      = 0.1 // nor is a smaller share
	requestsNeedNodes = 5 * time.Second
)

// nodeTraffic is what a server last counted, and when.
type nodeTraffic struct {
	at   time.Time
	list []protocol.HTTPSummary
}

// requestNeeds: services that answer visitors with errors. It asks every connected server for its
// counts. For one that does not answer, or runs a version without them, what it said last stands for a
// few minutes; then nobody knows how its requests go, and the list says so.
func (s *Server) requestNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	ctx, cancel := context.WithTimeout(ctx, requestsNeedNodes)
	defer cancel()
	online := s.hub.OnlineNodes()
	answers, _ := s.askAllNodes(ctx, protocol.RequestHTTPSummary, protocol.HTTPSummaryRequest{Since: sc.now.Add(-time.Hour), RecentSince: sc.now.Add(-recentRequests)})
	s.needs.traffic, snap.trafficAt, snap.trafficUnread = trafficNow(sc.now, online, answers, s.needs.traffic)
	type target struct{ service, env uuid.UUID }
	sums := map[target]protocol.HTTPSummary{}
	for _, node := range s.needs.traffic {
		for _, h := range node.list {
			sid, err1 := uuid.Parse(h.ServiceID)
			eid, err2 := uuid.Parse(h.EnvironmentID)
			if err1 != nil || err2 != nil || !sc.counts(eid) {
				continue
			}
			k := target{sid, eid}
			sums[k] = addSummary(sums[k], h)
			p := sc.envs[eid].project
			snap.traffic[p] = addSummary(snap.traffic[p], h)
		}
	}
	for k, h := range sums {
		if h.RecentFailed < failingRequests || float64(h.RecentFailed) < failingShare*float64(h.RecentRequests) {
			continue
		}
		name := sc.services[k.service].Name
		if name == "" || sc.onAway(k.service, k.env) {
			continue
		}
		row := sc.service("requests", needBroken, "Requests to "+name+" fail", k.service, k.env, NeedAction{Label: "See Requests", Tab: "logs", Section: "http", Target: "5xx"})
		row.Detail = fmt.Sprintf("%s of %s in the last 10 minutes.", words.Count(h.RecentFailed), words.Plural(h.RecentRequests, "request", "requests"))
		snap.rows = append(snap.rows, row)
	}
	return nil
}

// trafficNow takes the servers' answers over what they said before. at is the age of the oldest count
// among them; unread says that one of them has none that is recent enough.
func trafficNow(now time.Time, online []uuid.UUID, answers map[uuid.UUID]json.RawMessage, before map[uuid.UUID]nodeTraffic) (known map[uuid.UUID]nodeTraffic, at time.Time, unread bool) {
	known = map[uuid.UUID]nodeTraffic{}
	for _, id := range online {
		var list []protocol.HTTPSummary
		have, ok := before[id]
		if raw, answered := answers[id]; answered && json.Unmarshal(raw, &list) == nil {
			have, ok = nodeTraffic{now, list}, true
		}
		if !ok || now.Sub(have.at) > recentRequests {
			unread = true
			continue
		}
		known[id] = have
		if at.IsZero() || have.at.Before(at) {
			at = have.at
		}
	}
	return known, at, unread
}

func addSummary(a, b protocol.HTTPSummary) protocol.HTTPSummary {
	a.Requests += b.Requests
	a.Failed += b.Failed
	a.RecentRequests += b.RecentRequests
	a.RecentFailed += b.RecentFailed
	return a
}

// backupLate says the two backups a schedule asks for after the last good one never came, and when the
// first was due. A schedule that never comes due asks for none.
func backupLate(sch cron.Schedule, good, now time.Time) (since time.Time, late bool) {
	since = sch.Next(good)
	second := sch.Next(since)
	return since, !since.IsZero() && !second.IsZero() && second.Add(2*time.Hour).Before(now)
}

// backupNeeds: backups that fail or stopped coming, and backups that could not be restored.
func (s *Server) backupNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	rows, err := s.store.db.Query(ctx, `SELECT i.service_id, i.environment_id, sv.kind = 'database' AND sv.standby_of IS NULL, coalesce(i.config->'backup'->>'schedule', ''),
		EXISTS (SELECT 1 FROM deployments d WHERE d.service_id = i.service_id AND d.environment_id = i.environment_id AND d.status = 'active'),
		good.at, coalesce(last.status, ''), coalesce(last.status_detail, ''), last.at,
		drill.passed, coalesce(drill.status, ''), coalesce(drill.detail, ''), drill.at, drill.node_id,
		v.id, CASE WHEN v.several THEN v.name ELSE '' END
		FROM service_instances i JOIN services sv ON sv.id = i.service_id AND sv.deleted_at IS NULL
		-- An app has a row for each of its volumes; a database's backups are its own.
		LEFT JOIN LATERAL (SELECT id, name, count(*) OVER () > 1 AS several FROM volumes
			WHERE sv.kind <> 'database' AND service_id = i.service_id AND environment_id = i.environment_id AND deleted_at IS NULL) v ON true
		LEFT JOIN LATERAL (SELECT max(coalesce(finished_at, created_at)) AS at FROM backups b
			WHERE b.service_id = i.service_id AND b.environment_id = i.environment_id AND (v.id IS NULL OR b.volume_id = v.id) AND b.status = 'succeeded') good ON true
		LEFT JOIN LATERAL (SELECT status, status_detail, coalesce(finished_at, created_at) AS at FROM backups b
			WHERE b.service_id = i.service_id AND b.environment_id = i.environment_id AND (v.id IS NULL OR b.volume_id = v.id) AND b.status IN ('succeeded', 'failed')
			ORDER BY created_at DESC LIMIT 1) last ON true
		LEFT JOIN LATERAL (SELECT status, detail, started_at AS at, (SELECT node_id FROM backups b WHERE b.id = r.backup_id) AS node_id,
			(SELECT max(finished_at) FROM restore_drills g WHERE g.service_id = i.service_id AND g.environment_id = i.environment_id AND g.status = 'succeeded') AS passed
			FROM restore_drills r WHERE r.service_id = i.service_id AND r.environment_id = i.environment_id AND r.status <> 'running'
			ORDER BY started_at DESC LIMIT 1) drill ON true
		-- What an app without a volume of its own shares with another one is backed up there (ADR 0138).
		WHERE v.id IS NOT NULL OR sv.kind = 'database' OR NOT EXISTS (SELECT 1 FROM volume_mounts m JOIN volumes o ON o.id = m.volume_id AND o.deleted_at IS NULL
			WHERE m.service_id = i.service_id AND o.environment_id = i.environment_id)`)
	if err != nil {
		return err
	}
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	var service, env uuid.UUID
	var database, live bool
	var schedule, last, lastDetail, drill, drillDetail string
	var goodAt, lastAt, passedAt, drillAt *time.Time
	var drillNode, volume *uuid.UUID
	var volumeName string
	_, err = pgx.ForEachRow(rows, []any{&service, &env, &database, &schedule, &live, &goodAt, &last, &lastDetail, &lastAt, &passedAt, &drill, &drillDetail, &drillAt, &drillNode, &volume, &volumeName}, func() error {
		if !sc.counts(env) {
			return nil
		}
		project := sc.envs[env].project
		b := snap.backups[project]
		if database && live {
			b.databases++
		}
		b.newest, b.drill = later(b.newest, goodAt), later(b.drill, passedAt)
		snap.backups[project] = b
		if sc.onAway(service, env) {
			return nil
		}
		name := sc.services[service].Name
		if volumeName != "" {
			name += "'s " + volumeName
		}
		add := func(row Need) {
			if volumeName != "" {
				row.ID += ":" + volume.String()
			}
			snap.rows = append(snap.rows, row)
		}
		open := NeedAction{Label: "Open Backups", Tab: "backups"}
		switch {
		case last == "failed":
			row := sc.service("backup-failed", needWaiting, "The last backup of "+name+" failed", service, env, open)
			row.Detail, row.Since = words.Plain(lastDetail), *lastAt
			add(row)
		case schedule != "" && live && goodAt != nil:
			// Two runs in a row that never happened: the scheduler, or the server, was not there.
			if sch, err := parser.Parse(schedule); err == nil {
				if since, late := backupLate(sch, goodAt.UTC(), sc.now); late {
					row := sc.service("backup-late", needWaiting, "The last backup of "+name+" is from "+words.Ago(*goodAt, sc.now), service, env, open)
					row.Since = since
					add(row)
				}
			}
		}
		if drill == "failed" {
			row := sc.service("drill-failed", needWaiting, "The last test restore of "+name+" failed", service, env, open)
			row.Detail, row.Since = words.Plain(drillDetail), *drillAt
			row.notAdmin = drillNode != nil && sc.isAway(*drillNode) // the backup is on it: administrators see the server's row
			snap.rows = append(snap.rows, row)
		}
		return nil
	})
	return err
}

// bucketNeeds: buckets whose backup, a copy in another storage, falls behind, and restores that broke
// off. A storage that does not answer fails every backup, and is one row for those who can mend it.
func (s *Server) bucketNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	if t, err := s.backupTarget(ctx); err != nil || t == nil {
		return err
	}
	rows, err := s.store.db.Query(ctx, `SELECT b.service_id, b.environment_id, b.mirror_error, b.restore_state = 'failed', b.restore_detail, coalesce(b.mirrored_at, b.created_at)
		FROM bucket_instances b JOIN services sv ON sv.id = b.service_id AND sv.deleted_at IS NULL
		WHERE b.revoked_at IS NULL AND (b.mirror_error <> '' OR b.restore_state = 'failed') ORDER BY b.service_id, b.environment_id`)
	if err != nil {
		return err
	}
	behind := map[string][]Need{}
	var reasons []string
	var service, env uuid.UUID
	var why, detail string
	var brokeOff bool
	var since time.Time
	if _, err := pgx.ForEachRow(rows, []any{&service, &env, &why, &brokeOff, &detail, &since}, func() error {
		if !sc.counts(env) {
			return nil
		}
		name, open := sc.services[service].Name, NeedAction{Label: "Open Bucket"}
		if brokeOff {
			row := sc.service("bucket-restore", needWaiting, "The last restore of "+name+" failed", service, env, open)
			how, why := restoreEnd(detail)
			row.Detail = asSentence(strings.TrimSuffix(how+": "+why, ": "))
			snap.rows = append(snap.rows, row)
			return nil
		}
		row := sc.service("bucket-backup", needWaiting, "The last backup of "+name+" failed", service, env, open)
		row.Detail, row.Since = asSentence(storageReason(why)), since
		if behind[why] == nil {
			reasons = append(reasons, why)
		}
		behind[why] = append(behind[why], row)
		return nil
	}); err != nil {
		return err
	}
	for _, why := range reasons {
		b := behind[why]
		if len(b) == 1 || strings.HasPrefix(why, emptiedBucket) {
			snap.rows = append(snap.rows, b...)
			continue
		}
		snap.rows = append(snap.rows, Need{ID: "bucket-backups:" + b[0].ID, Rank: needWaiting, Title: "The last backups of " + plural(len(b), "bucket") + " failed", Detail: b[0].Detail, Since: b[0].Since,
			adminOnly: true, Action: NeedAction{Label: "Open Backups", Place: "settings", Section: "backups"}})
	}
	return nil
}

func later(a, b *time.Time) *time.Time {
	if a == nil || b != nil && b.After(*a) {
		if b == nil {
			return nil
		}
		t := *b
		return &t
	}
	return a
}

// watchNeeds: what people asked Servera to watch (monitors), scheduled jobs whose last run failed,
// webhooks that take nothing, and pull requests that wait for an approval.
func (s *Server) watchNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	rows, err := s.store.db.Query(ctx, `SELECT `+monitorCols+` FROM monitors WHERE enabled AND state = 'alerting'`)
	if err != nil {
		return err
	}
	monitors, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Monitor, error) { return scanMonitor(r) })
	if err != nil {
		return err
	}
	for _, m := range monitors {
		if !sc.counts(m.EnvironmentID) || sc.onAway(m.ServiceID, m.EnvironmentID) {
			continue
		}
		row := sc.service("monitor", needWaiting, m.Name, m.ServiceID, m.EnvironmentID, NeedAction{Label: "Open Health", Place: "health"})
		row.ID = "monitor:" + m.ID.String()
		if m.LastValue != nil {
			row.Detail = fmt.Sprintf("%s is at %s.", sc.services[m.ServiceID].Name, metricText(m.Metric, *m.LastValue))
		}
		if m.StateChangedAt != nil {
			row.Since = *m.StateChangedAt
		}
		snap.rows = append(snap.rows, row)
	}

	rows, err = s.store.db.Query(ctx, `SELECT DISTINCT ON (r.service_id, r.environment_id) r.service_id, r.environment_id, r.status, r.detail, coalesce(r.finished_at, r.started_at)
		FROM cron_runs r JOIN deployments d ON d.service_id = r.service_id AND d.environment_id = r.environment_id
			AND d.status = 'active' AND coalesce(d.config->'deploy'->>'cronSchedule', '') <> ''
		JOIN services sv ON sv.id = r.service_id AND sv.deleted_at IS NULL
		WHERE r.status IN ('succeeded', 'failed') ORDER BY r.service_id, r.environment_id, r.started_at DESC`)
	if err != nil {
		return err
	}
	var service, env, id, project uuid.UUID
	var status, text string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&service, &env, &status, &text, &at}, func() error {
		if status == cronFailed && sc.counts(env) && !sc.onAway(service, env) {
			// Its runs are on its first page.
			row := sc.service("cron", needWaiting, "The last run of "+sc.services[service].Name+" failed", service, env, NeedAction{Label: "See Run"})
			row.Detail, row.Since = words.Plain(text), at
			if _, printed, ok := strings.Cut(text, lastPrinted); ok {
				row.Detail = asSentence(firstSentence(printed)) // the job's own words
			}
			snap.rows = append(snap.rows, row)
		}
		return nil
	}); err != nil {
		return err
	}

	rows, err = s.store.db.Query(ctx, `SELECT id, project_id, url_hint, coalesce(last_delivery_at, updated_at) FROM webhooks WHERE enabled AND last_error <> ''`)
	if err != nil {
		return err
	}
	if _, err := pgx.ForEachRow(rows, []any{&id, &project, &text, &at}, func() error {
		if p, ok := sc.projects[project]; ok {
			pid := project
			snap.rows = append(snap.rows, Need{ID: "webhook:" + id.String(), Rank: needWaiting, Title: "A webhook does not take messages", Detail: text, Where: p.Name, Since: at,
				ProjectID: &pid, projectAdm: true, Action: NeedAction{Label: "Open Webhooks", Place: "project", Section: "webhooks", ProjectID: &pid}})
		}
		return nil
	}); err != nil {
		return err
	}

	var number int
	var author string
	rows, err = s.store.db.Query(ctx, `SELECT id, project_id, number, title, author, updated_at FROM previews WHERE state IN ('fork', 'approval')`)
	if err != nil {
		return err
	}
	_, err = pgx.ForEachRow(rows, []any{&id, &project, &number, &text, &author, &at}, func() error {
		if p, ok := sc.projects[project]; ok {
			pid := project
			snap.rows = append(snap.rows, Need{ID: "preview:" + id.String(), Rank: needWaiting, Title: fmt.Sprintf("Pull request #%d is from a fork", number),
				Detail: fmt.Sprintf("%s, by %s. Its code runs only when you run it.", text, author), Where: p.Name, ProjectID: &pid, projectAdm: true,
				Action: NeedAction{Label: "Run…", Place: "previews", ProjectID: &pid}})
		}
		return nil
	})
	return err
}

func mirrorDetail(a protocol.RAIDArray) string {
	return fmt.Sprintf("%s runs on %d of %d disks: the next one that fails takes the data with it.", a.Name, a.Active, a.Devices)
}

// metricText writes a monitor's value with its unit.
func metricText(metric string, v float64) string {
	switch metric {
	case "cpu_percent":
		return fmt.Sprintf("%.0f%% CPU", v)
	case "memory_mb":
		return words.Bytes(v*(1<<20)) + " of memory"
	case "memory_percent":
		return fmt.Sprintf("%.0f%% of its memory", v)
	case "restarts":
		return words.Plural(int(v), "restart", "restarts")
	case "http_error_rate":
		return fmt.Sprintf("%.1f%% failed requests", v)
	case "http_p95_ms":
		return words.Latency(v) + " for 95% of requests"
	}
	return words.Count(int(math.Round(v))) + " requests a minute"
}

// attentionNeeds: what a service's settings say needs someone (attention.go). Reading them opens a
// project's variables, so a project is read again only after a change in it, or every ten minutes.
func (s *Server) attentionNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	s.needs.mu.Lock()
	dirty := s.needs.dirty
	s.needs.dirty = nil
	if s.needs.attention == nil {
		s.needs.attention = map[uuid.UUID]projectAttention{}
	}
	for id := range s.needs.attention {
		if _, ok := sc.projects[id]; !ok {
			delete(s.needs.attention, id)
		}
	}
	s.needs.mu.Unlock()
	for id, p := range sc.projects {
		s.needs.mu.Lock()
		have, ok := s.needs.attention[id]
		s.needs.mu.Unlock()
		if !ok || dirty[id] || sc.now.Sub(have.at) > attentionEvery {
			fresh, err := s.readAttention(ctx, sc, p)
			if err != nil {
				// What was true before still stands for as long as it would have, and it is read again the
				// next time.
				s.log.Warn("needs: read a project's settings", "project", id, "err", err)
				s.needs.touch(id)
				if !ok || sc.now.Sub(have.at) > attentionEvery {
					snap.unread = append(snap.unread, id)
				}
			} else {
				have = fresh
				s.needs.mu.Lock()
				s.needs.attention[id] = have
				s.needs.mu.Unlock()
			}
		}
		snap.rows = append(snap.rows, have.rows...)
	}
	return nil
}

func (s *Server) readAttention(ctx context.Context, sc *needScope, p Project) (projectAttention, error) {
	out := projectAttention{at: sc.now}
	for env, e := range sc.envs {
		if e.project != p.ID || e.preview {
			continue
		}
		list, _, _, err := s.environmentServices(ctx, p, env)
		if err != nil {
			return out, err
		}
		for _, n := range list {
			out.rows = append(out.rows, attentionRows(sc, n, env)...)
		}
	}
	return out, nil
}

func attentionRows(sc *needScope, n canvasService, env uuid.UUID) []Need {
	var out []Need
	seen := map[string]int{}
	for _, a := range n.Attention {
		rank, label := needWaiting, "Open Settings"
		if a.Idea {
			rank = needIdea
		}
		title := a.Title
		switch a.Kind {
		case "domain":
			continue // addressNeeds
		case "tables", "secret":
			continue // lossNeeds, secretNeeds
		case "open":
			label = "Open Domain"
		case "port":
			title += " of " + n.Service.Name
		case "variables":
			label = "Open Variables"
			title += " in " + n.Service.Name
			if a.Deleted != nil {
				title = n.Service.Name + " uses " + a.Deleted.Name + ", which was deleted"
			}
		case "source":
			title, label = n.Service.Name+" has nothing to run yet", "Connect"
		case "database":
			label = "Open Database"
			switch {
			case strings.HasSuffix(a.Title, "is available"):
				title, label = n.Service.Name+" can be updated", "Update"
			case strings.HasSuffix(a.Title, "no longer supported"):
				title = n.Service.Name + ": " + a.Title
			case strings.HasPrefix(a.Title, "A rebuild"):
				title = "The rebuild of " + n.Service.Name + " waits to be finished"
			default:
				title = n.Service.Name + ": " + a.Title
			}
		}
		row := sc.service("attention-"+a.Kind, rank, title, n.Service.ID, env, NeedAction{Label: label, Tab: a.Tab, Section: a.Section, Target: a.Target})
		if i := seen[a.Kind]; i > 0 {
			row.ID += fmt.Sprintf(":%d", i)
		}
		seen[a.Kind]++
		row.Detail, row.Snoozable = a.Detail, rank == needIdea
		out = append(out, row)
	}
	return out
}

// diskForecast is when a server's disk is full if it keeps filling the way it did this week.
type diskForecast struct {
	node  uuid.UUID
	name  string
	early bool     // not measured for long enough to say
	days  *float64 // nil: it does not fill up, or it is too early
}

// serverNeeds: servers that are away, full, failing or on an older version.
func (s *Server) serverNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return err
	}
	alerts := map[string]platformAlert{}
	list, err := s.store.activeAlerts(ctx)
	if err != nil {
		return err
	}
	for _, a := range list {
		alerts[a.Key] = a
	}
	if err := s.forecastDisks(ctx, nodes, sc.now); err != nil {
		return err
	}
	snap.disks, snap.disksAt = s.needs.disks, s.needs.disksAt
	apart := map[string]bool{}
	for _, n := range nodes {
		if n.Status == "pending" {
			continue
		}
		id := n.ID
		row := func(kind, rank, title, detail, label string) *Need {
			snap.rows = append(snap.rows, Need{ID: "server-" + kind + ":" + id.String(), Rank: rank, Title: title, Detail: detail, adminOnly: true,
				Action: NeedAction{Label: label, Place: "server", NodeID: &id}})
			return &snap.rows[len(snap.rows)-1]
		}
		key := "node:" + id.String() + ":"
		if a, ok := sc.awayServers[id]; ok {
			detail := "Nothing runs on it."
			if services := len(sc.unreached[id]); services > 0 {
				detail = words.Plural(services, "service", "services") + " on it cannot be reached."
			}
			row("away", needBroken, n.Name+" does not answer", detail, "Open Server").Since = a.Since
			continue // nothing else about it is known
		}
		st, known := s.hub.NodeStatus(id)
		if a, ok := alerts[key+"disk"]; ok && known {
			rank := needWaiting
			if st.Capacity.DiskFree < 1<<30 {
				rank = needBroken
			}
			row("disk", rank, "The disk of "+n.Name+" is almost full", words.Bytes(float64(st.Capacity.DiskFree))+" left. Backups, builds and databases fail when it is full.", "Free Up Space").Since = a.Since
		} else if i := slices.IndexFunc(snap.disks, func(d diskForecast) bool { return d.node == id }); i >= 0 && snap.disks[i].days != nil && *snap.disks[i].days < forecastRowUnder {
			row("disk-soon", needWaiting, fmt.Sprintf("The disk of %s is full in about %s", n.Name, words.Plural(int(math.Max(1, math.Round(*snap.disks[i].days))), "day", "days")),
				"If it keeps filling the way it did this week.", "Free Up Space").Snoozable = true
		}
		if a, ok := alerts[key+"memory"]; ok {
			row("memory", needWaiting, n.Name+" is short of memory", "Apps are stopped when it runs out.", "Open Server").Since = a.Since
		}
		if known && st.Capacity.Storage != nil {
			for _, d := range st.Capacity.Storage.Disks {
				if a, ok := alerts[key+"smart:"+d.Device]; ok {
					r := row("disk-failing", needWaiting, "A disk in "+n.Name+" shows signs of failing", asSentence(d.Device+": "+d.Problem), "Open Server")
					r.ID, r.Since = r.ID+":"+d.Device, a.Since
				}
			}
			for _, ar := range st.Capacity.Storage.Arrays {
				if a, ok := alerts[key+"raid:"+ar.Name]; ok {
					r := row("raid", needWaiting, "A mirrored disk of "+n.Name+" is missing", mirrorDetail(ar), "Open Server")
					r.ID, r.Since = r.ID+":"+ar.Name, a.Since
				}
			}
		}
		for _, other := range s.meshUnreachable(n, nodes, sc.now) {
			pair := []string{n.Name, other}
			slices.Sort(pair)
			if k := strings.Join(pair, "/"); !apart[k] {
				apart[k] = true
				r := row("mesh", needBroken, pair[0]+" and "+pair[1]+" cannot reach each other", "Services on one do not reach those on the other.", "Open Server")
				r.ID = "server-mesh:" + k
			}
		}
		if n.Version != "" && releaseCheckable(n.Version) && releaseCheckable(s.cfg.Version) && newer(s.cfg.Version, n.Version) && s.hub.Online(id) {
			r := row("version", needWaiting, n.Name+" runs an older Servera", canonicalVersion(n.Version)+", the others "+canonicalVersion(s.cfg.Version)+".", "Update")
			r.Action = NeedAction{Label: "Update", Place: "settings", Section: "updates"}
		}
	}
	return nil
}

func (s *Store) activeAlerts(ctx context.Context) ([]platformAlert, error) {
	rows, err := s.db.Query(ctx, `SELECT key, message, since FROM platform_alerts WHERE state = 'alerting'`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (platformAlert, error) {
		var a platformAlert
		err := r.Scan(&a.Key, &a.Message, &a.Since)
		return a, err
	})
}

// forecastDisks works out when each server's disk is full, from the last week. It speaks only after
// three days of measurements that lie roughly on a line: a disk that jumps up and down says nothing.
// The disk must have filled over the last day too, and the slower of the two paces counts, so that
// one busy day is not taken for how it goes on. The last day is what is free now against a day
// before, which is the same at every hour for a disk that fills at one moment of the day.
func (s *Server) forecastDisks(ctx context.Context, nodes []Node, now time.Time) error {
	if now.Sub(s.needs.disksAt) < forecastEvery {
		return nil
	}
	rows, err := s.store.db.Query(ctx, `SELECT target_id, coalesce(regr_slope(disk_free, extract(epoch FROM ts)), 0), coalesce(regr_r2(disk_free, extract(epoch FROM ts)), 0),
		extract(epoch FROM max(ts) - min(ts))::float8, (array_agg(disk_free ORDER BY ts DESC))[1],
		coalesce((array_agg(disk_free ORDER BY ts DESC) FILTER (WHERE ts <= now() - interval '1 day'))[1], 0),
		coalesce(extract(epoch FROM max(ts) - max(ts) FILTER (WHERE ts <= now() - interval '1 day')), 0)::float8
		FROM metric_samples WHERE kind = 'node' AND disk_free IS NOT NULL AND ts > now() - interval '7 days' GROUP BY target_id`)
	if err != nil {
		return err
	}
	var out []diskForecast
	var id uuid.UUID
	var slope, fit, span, since float64
	var free, before int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &slope, &fit, &span, &free, &before, &since}, func() error {
		i := slices.IndexFunc(nodes, func(n Node) bool { return n.ID == id })
		if i < 0 {
			return nil
		}
		d := diskForecast{node: id, name: nodes[i].Name, early: span < forecastAfter.Seconds()}
		if !d.early && slope < 0 && fit > 0.6 && since > 0 && free < before {
			pace := min(-slope, float64(before-free)/since) // bytes a second
			days := float64(free) / pace / (24 * 3600)
			d.days = &days
		}
		out = append(out, d)
		return nil
	}); err != nil {
		return err
	}
	s.needs.disks, s.needs.disksAt = out, now
	return nil
}

// installationNeeds: how the installation itself is kept: its version, its copies elsewhere, the
// recovery kit, and whether anybody is told when something breaks.
func (s *Server) installationNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	add := func(kind, rank, title, detail, label, section string, snooze bool) *Need {
		snap.rows = append(snap.rows, Need{ID: kind, Rank: rank, Title: title, Detail: detail, adminOnly: true, Snoozable: snooze || rank == needIdea,
			Action: NeedAction{Label: label, Place: "settings", Section: section}})
		return &snap.rows[len(snap.rows)-1]
	}
	if v := s.versionInfo(); v.UpdateAvailable && v.Latest != nil {
		id, version := "update:"+v.Latest.Version, strings.TrimPrefix(v.Latest.Version, "v")
		var plan UpgradePlan
		auto := s.autoUpgradeInfo(ctx)
		switch {
		case s.store.GetSetting(ctx, upgradePlanKey, &plan) == nil && plan.Phase == planFailed && canonicalVersion(plan.Version) == canonicalVersion(v.Latest.Version):
			n := add("upgrade-failed:"+plan.Version, needWaiting, "The update to "+version+" failed", "Servera still runs "+strings.TrimPrefix(v.Current, "v")+".", "See Why", "updates", !v.MustUpdate)
			if n.Since = plan.StartedAt; plan.FinishedAt != nil {
				n.Since = *plan.FinishedAt
			}
		case auto != nil && auto.Next == v.Latest.Version: // it takes it by itself (ADR 0104)
		case v.MustUpdate:
			detail := "Version " + version + " fixes a security issue."
			if !slices.ContainsFunc(v.Behind, func(r Release) bool { return securityHeading.MatchString(r.Notes) }) {
				detail = words.Plural(len(v.Behind), "version", "versions") + " came out since " + strings.TrimPrefix(v.Current, "v") + "."
			}
			add(id, needWaiting, "Servera needs an update", detail, "Update", "updates", false).Since = v.Latest.PublishedAt
		default:
			add(id, needIdea, "Servera "+version+" is out", "", "See What's New", "updates", true).Since = v.Latest.PublishedAt
		}
	}

	target, err := s.backupTarget(ctx)
	if err != nil {
		return err
	}
	var databases int
	for _, b := range snap.backups {
		databases += b.databases
	}
	if target == nil && databases > 0 {
		add("offsite", needWaiting, "Your backups are only on your server", "Losing the server would lose them too.", "Set Up Copies", "backups", true)
	}
	if target != nil {
		var failed int
		var since *time.Time
		if err := s.store.db.QueryRow(ctx, `SELECT count(*), min(created_at) FROM backups WHERE offsite_status = 'failed' AND created_at > now() - interval '7 days'
			AND created_at > coalesce((SELECT max(offsite_at) FROM backups WHERE offsite_status = 'uploaded'), '-infinity')`).Scan(&failed, &since); err != nil {
			return err
		}
		if failed > 0 {
			add("offsite-failed", needWaiting, "Backups do not reach your other storage", words.Plural(failed, "copy", "copies")+" failed since the last one that worked.", "Open Backups", "backups", false).Since = *since
		}
		var kit recoveryKitSaved
		if s.store.GetSetting(ctx, settingRecoveryKitSaved, &kit) != nil {
			add("recovery-kit", needWaiting, "Nobody has saved the recovery kit", "Without it, the copies of your backups cannot be opened.", "Save It", "backups", true)
		}
	}
	var own []controlPlaneBackup
	if s.store.GetSetting(ctx, settingControlPlaneBackups, &own) == nil && len(own) > 0 && own[0].Error != "" {
		title := "Servera's own backup failed"
		if own[0].Offsite == "failed" {
			title = "Servera's own backup does not reach your other storage"
		}
		add("own-backup", needWaiting, title, words.Plain(own[0].Error), "Open Backups", "backups", false).Since = own[0].CreatedAt
	}

	channels, err := s.store.ListChannels(ctx)
	if err != nil {
		return err
	}
	for _, c := range channels {
		if !c.Enabled || c.LastError == "" {
			continue
		}
		detail := ""
		if c.LastProblem != nil {
			detail = asSentence(c.LastProblem.Summary)
		}
		n := add("channel:"+c.ID.String(), needWaiting, "Messages to "+c.Name+" do not arrive", detail, "Open Notifications", "notifications", false)
		if c.LastDeliveryAt != nil {
			n.Since = *c.LastDeliveryAt
		}
	}
	if len(channels) == 0 && len(sc.projects) > 0 && !s.exists(ctx, `SELECT 1 FROM device_notifications`) {
		add("no-channel", needIdea, "Nobody is told when something breaks", "Get a message by email, Slack, Discord or Telegram, or on your phone.", "Set Up", "notifications", true)
	}
	return nil
}

// accountNeeds: a second step for the administrators who sign in with a password only. A passkey that
// works at the present address is enough (ADR 0111); one from an old address is not. On a computer
// nobody else reaches there is no one to keep out.
func (s *Server) accountNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	if s.private() || len(sc.projects) == 0 {
		return nil
	}
	hosts := s.passkeyHosts()
	rows, err := s.store.db.Query(ctx, `SELECT id FROM users u WHERE admin AND totp_enabled_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM passkeys k WHERE k.user_id=u.id AND k.host = ANY($1))`, hosts)
	if err != nil {
		return err
	}
	detail := "With it, a stolen password is not enough to sign in."
	if len(hosts) > 0 {
		detail = "With it, a stolen password is not enough to sign in. With a passkey you no longer type one."
	}
	var id uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&id}, func() error {
		user := id
		snap.rows = append(snap.rows, Need{ID: "two-step:" + user.String(), Rank: needIdea, Title: "Your account has no second step", Detail: detail,
			user: &user, Snoozable: true, Action: NeedAction{Label: "Turn On", Place: "settings", Section: "you"}})
		return nil
	})
	return err
}

// asSentence is a reason as a full sentence, short enough for a row.
func asSentence(s string) string {
	if s = sentence(s); s == "" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, "…") {
		return s
	}
	return s + "."
}
