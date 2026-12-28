package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// The cutover of one environment (ADR 0025): pause the Railway apps (optional), copy every
// database once more, point the custom domains here through Cloudflare, wait for their
// certificates, turn Cloudflare's proxy back on where it was. Domains outside a Cloudflare zone the
// token can edit are left to the person, with the record to create. Anything failing before the
// domains are Live puts back what was done: DNS as it was, the Railway apps running.

// certificateWait is how long the cutover waits for the switched domains' certificates.
var certificateWait = 10 * time.Minute

// CutoverPlan is what a cutover would do, for the confirmation.
type CutoverPlan struct {
	Environment string `json:"environment"`
	Source      string `json:"source" enum:"railway,dokploy"`
	// HasToken: the Railway token is kept; without it the request must carry one, as always for Dokploy.
	HasToken  bool                `json:"hasToken"`
	Apps      []string            `json:"apps" nullable:"false"`      // the apps the pause stops
	Databases []string            `json:"databases" nullable:"false"` // copied once more; from Dokploy, volumes too
	Domains   []CutoverPlanDomain `json:"domains" nullable:"false"`
	// Copied: each of Databases came from Dokploy before, so the last copy can be left out.
	Copied bool `json:"copied"`
	// Global are the apps that had the Swarm mode Global when they were imported.
	Global []string `json:"global,omitempty" description:"The apps that ran on every server of Dokploy's Swarm when they were imported. Dokploy cannot stop those, so a switch that pauses the apps is refused until that is changed there."`
	// Blocker says why it cannot start (already switched, a copy running).
	Blocker string `json:"blocker,omitempty"`
}

type CutoverPlanDomain struct {
	DomainID uuid.UUID `json:"domainId"`
	Hostname string    `json:"hostname"`
	Service  string    `json:"service"`
	State    string    `json:"state" enum:"unchecked,local,missing,elsewhere,proxied,ready,live,error"` // its DNS state now
	Provider string    `json:"provider,omitempty"`
	// Mode: cloudflare (Servera changes the records), manual (the person does, Records says
	// what), here (it already points here).
	Mode    string          `json:"mode" enum:"cloudflare,manual,here"`
	Plan    *CloudflarePlan `json:"plan,omitempty"`
	Records []DNSRecord     `json:"records,omitempty"`
	// Proxy: Cloudflare proxies it now; the proxy goes back on once the certificate is in place.
	Proxy bool `json:"proxy"`
	// Note says why a domain on Cloudflare is still manual (the token cannot edit its zone).
	Note string `json:"note,omitempty"`
}

func (s *Server) cutoverPlan(ctx context.Context, m *Migration, env *MigrationEnv) (*CutoverPlan, error) {
	p := &CutoverPlan{Environment: env.Name, Source: m.Source, HasToken: m.HasToken, Apps: []string{}, Databases: []string{}, Domains: []CutoverPlanDomain{}}
	names := map[uuid.UUID]string{}
	for _, ms := range env.Services {
		names[ms.ServiceID] = ms.Name
		if ms.Kind == "app" {
			p.Apps = append(p.Apps, ms.Name)
		}
		if ms.Global {
			p.Global = append(p.Global, ms.Name)
		}
		if ms.Engine != "" && m.Source != sourceDokploy {
			p.Databases = append(p.Databases, ms.Name)
		}
	}
	if m.Source == sourceDokploy {
		items, err := s.movable(ctx, m, env)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			p.Databases = append(p.Databases, it.name())
		}
		p.Copied = env.copiedAll(items)
	}
	unknown, err := s.leftUnknown(ctx, m, env)
	if err != nil {
		return nil, err
	}
	switch {
	case unknown:
		p.Blocker = "This project was imported by an earlier version of Servera, which does not know where its data is on Dokploy. Import it again to switch."
	case s.private():
		p.Blocker = upperFirst(errPrivate("domains can switch to it")) + "."
	case env.switching() && env.Cutover.State == "switched":
		p.Blocker = "This environment already moved. Move Back first to switch again."
	case env.switching():
		p.Blocker = "A switch or Move Back is running."
	}
	for _, c := range env.Copies {
		if c.State == "running" {
			p.Blocker = names[c.ServiceID] + " is being copied: switch once that is done."
		}
	}
	ds, err := s.store.EnvironmentDomains(ctx, env.EnvironmentID)
	if err != nil {
		return nil, err
	}
	ds = s.withRecords(ctx, ds)
	s.withCloudflareZones(ctx, ds)
	for _, d := range ds {
		if d.Kind != "custom" {
			continue
		}
		pd := CutoverPlanDomain{DomainID: d.ID, Hostname: d.Hostname, Service: names[d.ServiceID], State: d.DNS.State, Provider: d.DNS.Provider,
			Mode: "manual", Records: d.Records}
		if pd.Service == "" {
			if sv, err := s.store.GetService(ctx, d.ServiceID); err == nil {
				pd.Service = sv.Name
			}
		}
		if d.CloudflareZone != "" {
			x, err := s.cloudflareDomainFor(ctx, d)
			if err == nil {
				var cp CloudflarePlan
				if cp, err = x.plan(ctx); err == nil {
					pd.Mode, pd.Plan, pd.Records = "cloudflare", &cp, nil
					for _, ch := range cp.Changes {
						if ch.Before != nil && ch.Before.Proxied {
							pd.Proxy = true
						}
					}
					if cp.Done {
						pd.Mode = "here"
					}
				}
			}
			if err != nil {
				pd.Note = err.Error()
			}
		} else if d.DNS.DNSHost == "Cloudflare" {
			pd.Note = "Its DNS is on Cloudflare: connect Cloudflare in Settings and Servera switches it for you."
		}
		if pd.Mode == "manual" && (d.DNS.State == DNSLive || d.DNS.State == DNSReady) {
			pd.Mode = "here"
		}
		p.Domains = append(p.Domains, pd)
	}
	sort.SliceStable(p.Domains, func(i, j int) bool { return p.Domains[i].Hostname < p.Domains[j].Hostname })
	return p, nil
}

// leftUnknown says whether data of a service here is on Dokploy where nothing says: the project came before it
// could be copied (ADR 0123).
func (s *Server) leftUnknown(ctx context.Context, m *Migration, env *MigrationEnv) (bool, error) {
	if m.Source != sourceDokploy || !slices.ContainsFunc(env.Services, func(ms MigrationService) bool { return ms.Container == "" }) {
		return false, nil
	}
	services, err := s.store.ListServices(ctx, m.ProjectID)
	if err != nil {
		return false, err
	}
	for _, ms := range env.Services {
		if ms.Container != "" || !slices.ContainsFunc(services, func(sv Service) bool { return sv.ID == ms.ServiceID }) {
			continue
		}
		vols, err := s.store.OwnVolumes(ctx, ms.ServiceID, env.EnvironmentID)
		if err != nil || ms.Kind == "database" || len(vols) > 0 {
			return err == nil, err
		}
	}
	return false, nil
}

type cutoverRequest struct {
	projectEnvParams
	Pause bool `json:"pause,omitempty"`
	// Hashes are the Cloudflare plans the person reviewed, by domain ID: the cutover refuses if the
	// records changed since.
	Hashes map[string]string `json:"hashes,omitempty"`
	// SkipCopy leaves the last copy out; only what was copied before can be left out.
	SkipCopy bool `json:"skipCopy,omitempty"`
	// Token is the Railway token, when the move no longer keeps one, or the API key of Dokploy, which is
	// used for this switch and not kept.
	Token string `json:"token,omitempty"`
}

var errPlanChanged = errors.New("the records in Cloudflare changed since you saw them: look again before you switch")

// startCutover checks the request against a fresh plan, records the cutover and runs it in the
// background.
func (s *Server) startCutover(ctx context.Context, uid uuid.UUID, m *Migration, envID uuid.UUID, in cutoverRequest) (*Migration, error) {
	env := m.env(envID)
	if env == nil {
		return nil, ErrNotFound
	}
	plan, err := s.cutoverPlan(ctx, m, env)
	if err != nil {
		return nil, err
	}
	if plan.Blocker != "" {
		return nil, conflictError{errors.New(plan.Blocker)}
	}
	if in.SkipCopy && !plan.Copied {
		return nil, validationError{errors.New("not all of the data is here yet: switch with a copy")}
	}
	copies := len(plan.Databases) > 0 && !in.SkipCopy
	token := in.Token
	if token == "" {
		if token, err = s.store.MigrationToken(ctx, m); err != nil {
			return nil, err
		}
	}
	var d *dokployClient
	var there dkProject
	if m.Source == sourceDokploy {
		// Known before anybody runs the command: a wrong key would stop the switch halfway.
		if in.Pause && len(plan.Apps) > 0 || env.Cutover != nil && len(env.Cutover.Stopped) > 0 {
			d, err = newDokployClient(m.SourceURL, token)
			if token == "" {
				err = errDokployKey
			}
			if err == nil {
				there, err = d.checkKey(ctx, m.SourceProjectID)
			}
			if err != nil {
				return nil, err
			}
		}
	} else if token == "" && (in.Pause || copies) {
		return nil, validationError{errors.New("the Railway token is needed to pause the apps and copy the data: paste it again")}
	}
	co, err := newCutover(plan, env.Cutover, in)
	if err != nil {
		return nil, err
	}
	var first, halt []string
	if co.Pause && d != nil {
		runs, err := d.running(ctx, env, co.Stopped)
		if err != nil {
			return nil, err
		}
		first, halt = haltLines(env, runs)
		co.Others = there.others(env)
	}
	m, err = s.store.UpdateMigration(ctx, m.ProjectID, func(m *Migration) error {
		e := m.env(envID)
		if e.switching() {
			return conflictError{errors.New("a switch is already running")}
		}
		if slices.ContainsFunc(e.Copies, func(c MigrationCopy) bool { return c.State == "running" }) { // begun meanwhile
			return conflictError{errors.New("data is being copied: switch once that is done")}
		}
		e.Cutover, e.Command = co, nil
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.failReceiving(s.sends.drop(m.ProjectID, envID), "A switch took its place")
	if hasStep(co, "command") {
		s.sends.begin(envID, first, halt, s.moveBackToken(envID, co))
	}
	go s.runCutover(uid, m, envID, token)
	return m, nil
}

// newCutover is the cutover a reviewed plan becomes, its steps in order. What an earlier one that
// failed could not put back (domains still here, apps still paused) stays part of it, so that Move
// Back can still do so.
func newCutover(plan *CutoverPlan, earlier *Cutover, in cutoverRequest) (*Cutover, error) {
	co := &Cutover{State: "running", Pause: in.Pause && len(plan.Apps) > 0, StartedAt: time.Now().UTC(), Steps: []CutoverStep{},
		Domains: []CutoverDomain{}, Stopped: []string{}, Copied: plan.Copied && len(plan.Databases) > 0}
	switched := map[uuid.UUID]CutoverDomain{}
	if earlier != nil && earlier.State == "failed" {
		co.Stopped = append(co.Stopped, earlier.Stopped...)
		for _, d := range earlier.Domains {
			if d.Switched {
				switched[d.DomainID] = d
			}
		}
	}
	cloudflare, proxy := false, false
	for _, d := range plan.Domains {
		switch d.Mode {
		case "cloudflare":
			if in.Hashes[d.DomainID.String()] != d.Plan.Hash {
				return nil, conflictError{errPlanChanged}
			}
			cloudflare, proxy = true, proxy || d.Proxy
			co.Domains = append(co.Domains, CutoverDomain{DomainID: d.DomainID, Hostname: d.Hostname, Mode: "cloudflare", Proxy: d.Proxy})
		case "manual":
			co.Domains = append(co.Domains, CutoverDomain{DomainID: d.DomainID, Hostname: d.Hostname, Mode: "manual"})
		case "here":
			if before, ok := switched[d.DomainID]; ok {
				cloudflare, proxy = true, proxy || before.Proxy
				co.Domains = append(co.Domains, before)
			}
		}
	}
	step := func(id, title string) {
		co.Steps = append(co.Steps, CutoverStep{ID: id, Title: title, State: "pending"})
	}
	copies := len(plan.Databases) > 0 && !in.SkipCopy
	if copies && plan.Source == sourceDokploy {
		step("command", "Run one command on Dokploy’s server")
	}
	if co.Pause {
		step("pause", "Pause the apps on "+sourceNames[plan.Source])
	}
	if copies {
		title := "Copy the data a last time"
		if plan.Source == sourceDokploy && !plan.Copied {
			title = "Copy the data"
		}
		step("copy", title)
	}
	if cloudflare {
		step("dns", "Point the domains here")
		step("certificate", "Wait for the certificates")
	}
	if proxy {
		step("proxy", "Turn Cloudflare’s proxy back on")
	}
	return co, nil
}

// cutoverJob is one cutover or Move Back as it runs: it records each step with the move.
type cutoverJob struct {
	s         *Server
	projectID uuid.UUID
	envID     uuid.UUID
	uid       uuid.UUID
	services  []MigrationService
	c         *railwayClient
	// d and from are set for a move from Dokploy, d only with its key.
	d    *dokployClient
	from string
	sw   *moveSwitch // the one whose script copies, nil without
	left []string    // what was stopped before this began: its script does not know how that ran
	// saved is set once an app was set up from its settings on Dokploy to start it again.
	saved atomic.Bool

	// How it stands. The record is written from it, and never the other way: while the database is away
	// everything can be put back all the same.
	mu sync.Mutex
	co Cutover
}

var errDokployKey = validationError{errors.New("the API key of Dokploy is needed to stop and start its apps: paste it")}

func (s *Server) newCutoverJob(uid uuid.UUID, m *Migration, envID uuid.UUID, token string) *cutoverJob {
	env := m.env(envID)
	j := &cutoverJob{s: s, projectID: m.ProjectID, envID: envID, uid: uid, services: env.Services, from: sourceNames[m.Source], co: *env.Cutover}
	j.co.Steps, j.co.Domains, j.co.Stopped = slices.Clone(j.co.Steps), slices.Clone(j.co.Domains), slices.Clone(j.co.Stopped)
	j.left = slices.Clone(j.co.Stopped)
	if m.Source != sourceDokploy {
		j.c = newRailwayClient(token)
	} else if token != "" {
		j.d, _ = newDokployClient(m.SourceURL, token) // an address that was refused leaves it out, and start says so
	}
	return j
}

// start runs again what the pause stopped, alone or with the help of the switch's script.
func (j *cutoverJob) start(ctx context.Context, id string, alone bool) (started, error) {
	if j.c != nil {
		return asItWas, j.c.redeploy(ctx, id)
	}
	if j.d == nil {
		return asItWas, errDokployKey
	}
	// What was stopped before has no replicas for the script to write down.
	left := slices.Contains(j.left, id)
	there, not := j.s.sends.isThere(j.sw)
	how, err := j.d.start(ctx, id, !alone && !left && j.s.sends.helps(j.sw), !left && there, not)
	if how == asIsSaved && err == nil {
		j.saved.Store(true)
	}
	return how, err
}

// app names what was stopped by the services a person knows it as.
func (j *cutoverJob) app(id string) string {
	if j.c != nil {
		return "Railway deployment " + id
	}
	return dokployNames(j.services, id)
}

// dokployNames are the services that an application or a stack on Dokploy became.
func dokployNames(services []MigrationService, app string) string {
	var names []string
	for _, ms := range services {
		if ms.Kind == "app" && dokployApp(ms) == strings.Replace(app, "stack:", "compose:", 1) {
			names = append(names, ms.Name)
		}
	}
	return cmp.Or(strings.Join(names, ", "), app)
}

// update changes how it stands and writes it down. What could not be written is part of the next time.
func (j *cutoverJob) update(fn func(co *Cutover)) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	fn(&j.co)
	err := j.write()
	if err != nil {
		j.s.log.Warn("migration: record the switch", "project", j.projectID, "err", err)
	}
	return err
}

// end is an update after which nobody writes any more: it is made until the database takes it, as a switch that
// stands as running keeps every other from starting.
func (j *cutoverJob) end(fn func(co *Cutover)) {
	if j.update(fn) != nil {
		j.keep(0)
	}
}

// write needs j.mu.
func (j *cutoverJob) write() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := j.s.store.UpdateMigration(ctx, j.projectID, func(m *Migration) error {
		if e := m.env(j.envID); e != nil && e.Cutover != nil {
			if there, not := j.s.sends.isThere(j.sw); there {
				j.co.sayThere(j.services, not)
			}
			e.Cutover = &j.co
			if j.co.FinishedAt != nil {
				e.Command = nil
			}
		}
		return nil
	})
	return err
}

// keep writes down how it stands, trying until the database takes it, or for as long as limit says.
func (j *cutoverJob) keep(limit time.Duration) {
	keepTrying(limit, func() error {
		j.mu.Lock()
		defer j.mu.Unlock()
		return j.write()
	})
}

// keepTrying writes something of a move down that nothing would write again, unless the move is over or gone. A
// limit of 0 is none.
func keepTrying(limit time.Duration, write func() error) {
	for start := time.Now(); ; time.Sleep(moveSwitchLook) {
		err := write()
		if err == nil || errors.Is(err, errNoMigration) || errors.As(err, new(conflictError)) || limit > 0 && time.Since(start) > limit {
			return
		}
	}
}

func (j *cutoverJob) domains() []CutoverDomain {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.co.Domains)
}

func (j *cutoverJob) step(id, state, detail string) {
	_ = j.update(func(co *Cutover) { co.setStep(id, state, detail) })
}

func (co *Cutover) setStep(id, state, detail string) {
	for i := range co.Steps {
		if co.Steps[i].ID == id {
			co.Steps[i].State, co.Steps[i].Detail = state, detail
		}
	}
}

func (j *cutoverJob) audit(action string, data any) {
	var ws *uuid.UUID
	if p, err := j.s.store.GetProject(context.Background(), j.projectID); err == nil {
		ws = &p.WorkspaceID
	}
	j.s.store.Audit(context.Background(), ws, &j.uid, "user", action, "project", &j.projectID, data)
}

func (s *Server) runCutover(uid uuid.UUID, m *Migration, envID uuid.UUID, token string) {
	j := s.newCutoverJob(uid, m, envID, token)
	j.sw = s.sends.switchIn(envID)
	env := *m.env(envID)
	co := env.Cutover
	j.audit("migration.cutover.start", map[string]any{"environment": env.Name, "pause": co.Pause})

	// fail puts back what was done and records why it stopped.
	fail := func(stepID string, err error) {
		cancelled := errors.Is(err, errMoveCancelled)
		_ = j.update(func(co *Cutover) {
			co.Cancelled = cancelled
			co.setStep(stepID, "failed", upperFirst(err.Error())+".")
		})
		j.s.sends.tell(j.sw, appsStart, err)
		reverted, ok := j.revert()
		j.end(func(co *Cutover) {
			now := time.Now().UTC()
			co.Cancelled = cancelled && ok
			// What state things are in comes first: it is what the person needs to know.
			co.State, co.FinishedAt, co.Error = "failed", &now, reverted+" "+upperFirst(err.Error())+"."
			for i := range co.Steps {
				if co.Steps[i].State == "pending" {
					co.Steps[i].State = "skipped"
				}
			}
		})
		if !cancelled || !ok { // who cancelled it is written down already
			j.audit("migration.cutover.fail", map[string]any{"environment": env.Name, "error": err.Error()})
		}
	}

	if hasStep(co, "command") {
		j.step("command", "running", "")
		if err := j.awaitCommand(); err != nil {
			fail("command", err)
			return
		}
		j.step("command", "done", "")
	}
	limit := 3 * time.Hour
	if j.c == nil {
		limit = moveSwitchLimit
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()

	if co.Pause {
		j.step("pause", "running", "")
		pause := j.pause
		if j.c == nil {
			pause = func(ctx context.Context, env MigrationEnv) (int, error) {
				return j.pauseDokploy(ctx, env, hasStep(co, "command"))
			}
		}
		n, err := pause(ctx, env)
		if err != nil {
			fail("pause", err)
			return
		}
		j.step("pause", "done", fmt.Sprintf("Stopped %s on %s.", plural(n, "app"), j.from))
	}

	if hasStep(co, "copy") {
		j.step("copy", "running", "")
		copyAll := func() error { return j.copyAll(ctx, env) }
		if j.c == nil {
			copyAll = func() error { return j.awaitCopies(ctx) }
		}
		if err := copyAll(); err != nil {
			fail("copy", err)
			return
		}
		j.endCommand()
		j.step("copy", "done", "")
	}

	// Its own time: a copy that took long leaves none for the certificates.
	ctx, cancelDNS := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancelDNS()
	if hasStep(co, "dns") {
		j.step("dns", "running", "")
		if err := j.switchDomains(ctx); err != nil {
			fail("dns", err)
			return
		}
		j.step("dns", "done", "")
		j.step("certificate", "running", "")
		if err := j.waitLive(ctx); err != nil {
			fail("certificate", err)
			return
		}
		j.step("certificate", "done", "")
	}

	if hasStep(co, "proxy") {
		j.step("proxy", "running", "")
		if err := j.proxyOn(ctx); err != nil {
			// Not worth moving back for: the domains work, without Cloudflare's proxy.
			j.step("proxy", "failed", upperFirst(err.Error())+".")
		} else {
			j.step("proxy", "done", "")
		}
	}

	s.sends.tell(j.sw, appsDone, nil)
	j.end(func(co *Cutover) {
		now := time.Now().UTC()
		co.State, co.FinishedAt = "switched", &now
	})
	j.audit("migration.cutover.done", map[string]any{"environment": env.Name})
}

func hasStep(co *Cutover, id string) bool {
	for _, st := range co.Steps {
		if st.ID == id {
			return true
		}
	}
	return false
}

// pause stops every running deployment of the environment's apps on Railway, recording each one
// so it can be started again.
func (j *cutoverJob) pause(ctx context.Context, env MigrationEnv) (int, error) {
	n := 0
	for _, ms := range env.Services {
		if ms.Kind != "app" {
			continue
		}
		ids, err := j.c.activeDeployments(ctx, env.RailwayID, ms.RailwayID)
		if err != nil {
			return n, fmt.Errorf("could not read %s on Railway: %w", ms.Name, err)
		}
		if len(ids) > 0 {
			n++
		}
		for _, id := range ids {
			if err := j.c.stopDeployment(ctx, id); err != nil {
				return n, fmt.Errorf("could not stop %s on Railway: %w", ms.Name, err)
			}
			_ = j.update(func(co *Cutover) { co.Stopped = append(co.Stopped, id) })
		}
	}
	return n, nil
}

// copyAll copies every database of the environment again, side by side.
func (j *cutoverJob) copyAll(ctx context.Context, env MigrationEnv) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failed []string
	for _, ms := range env.Services {
		if ms.Engine == "" {
			continue
		}
		wg.Add(1)
		go func(ms MigrationService) {
			defer wg.Done()
			if err := j.s.copyService(ctx, j.c, j.projectID, env, ms); err != nil {
				mu.Lock()
				failed = append(failed, ms.Name+" ("+err.Error()+")")
				mu.Unlock()
			}
		}(ms)
	}
	wg.Wait()
	if len(failed) > 0 {
		sort.Strings(failed)
		return fmt.Errorf("could not copy %s", strings.Join(failed, "; "))
	}
	return nil
}

// switchDomains applies each Cloudflare domain's plan, as reviewed.
func (j *cutoverJob) switchDomains(ctx context.Context) error {
	for _, cd := range j.domains() {
		if cd.Mode != "cloudflare" {
			continue
		}
		d, err := j.s.store.GetDomain(ctx, cd.DomainID)
		if err != nil {
			return fmt.Errorf("could not point %s here: %w", cd.Hostname, err)
		}
		x, err := j.s.cloudflareDomainFor(ctx, d)
		if err != nil {
			return fmt.Errorf("could not point %s here: %w", cd.Hostname, err)
		}
		p, err := x.plan(ctx)
		if err != nil {
			return fmt.Errorf("could not point %s here: %w", cd.Hostname, err)
		}
		if !p.Done {
			if err := j.s.applyDomainPlan(ctx, &x, p); err != nil {
				return fmt.Errorf("could not point %s here: %w", cd.Hostname, err)
			}
			j.audit("domain.cloudflare.apply", map[string]any{"hostname": cd.Hostname, "changes": p.Changes})
		}
		j.switched(cd.DomainID, true)
	}
	return nil
}

func (j *cutoverJob) switched(domain uuid.UUID, is bool) {
	_ = j.update(func(co *Cutover) {
		for i := range co.Domains {
			if co.Domains[i].DomainID == domain {
				co.Domains[i].Switched = is
			}
		}
	})
}

// waitLive checks the switched domains until each answers with its certificate.
func (j *cutoverJob) waitLive(ctx context.Context) error {
	deadline := time.Now().Add(certificateWait)
	for {
		var waiting []string
		for _, cd := range j.domains() {
			if cd.Mode != "cloudflare" {
				continue
			}
			d, err := j.s.store.GetDomain(ctx, cd.DomainID)
			if err != nil {
				return err
			}
			// Local: a development installation serves it with its own certificate authority.
			if d, _ = j.s.checkDomain(ctx, d); d.DNS.State != DNSLive && d.DNS.State != DNSLocal {
				waiting = append(waiting, cd.Hostname)
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		j.step("certificate", "running", "Waiting for "+strings.Join(waiting, ", ")+".")
		if time.Now().After(deadline) {
			return fmt.Errorf("no certificate for %s within %s", strings.Join(waiting, ", "), plural(int(certificateWait.Minutes()), "minute"))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
}

// proxyOn turns Cloudflare's proxy back on where it was. A domain that refuses does not keep the
// others from it.
func (j *cutoverJob) proxyOn(ctx context.Context) error {
	var off []string
	var reason error
	for _, cd := range j.domains() {
		if !cd.Proxy || !cd.Switched {
			continue
		}
		if err := j.proxyDomain(ctx, cd.DomainID); err != nil {
			off, reason = append(off, cd.Hostname), err
		}
	}
	if len(off) > 0 {
		return fmt.Errorf("could not turn Cloudflare’s proxy on for %s: %w", strings.Join(off, ", "), reason)
	}
	return nil
}

func (j *cutoverJob) proxyDomain(ctx context.Context, id uuid.UUID) error {
	d, err := j.s.store.GetDomain(ctx, id)
	if err != nil {
		return err
	}
	x, err := j.s.cloudflareDomainFor(ctx, d)
	if err != nil || x.d.Cloudflare == nil {
		return err
	}
	return j.s.setDomainProxy(ctx, &x, true)
}

// revert puts DNS back for the switched domains and starts the stopped apps again. It
// says, in a sentence, how things are left, and whether everything was put back.
func (j *cutoverJob) revert() (string, bool) {
	ctx := context.Background()
	j.mu.Lock()
	did := len(j.co.Stopped) > 0 || hasSwitched(&j.co)
	j.mu.Unlock()
	// First, as nothing else may hold it up: the site is down.
	apps := j.startApps(ctx)
	j.endCommand()
	j.keep(startAgain) // DNS is put back with what the database knows of it
	var problems []string
	for _, cd := range j.domains() {
		if !cd.Switched {
			continue
		}
		d, err := j.s.store.GetDomain(ctx, cd.DomainID)
		if err == nil {
			var x cfDomainCtx
			if x, err = j.s.cloudflareDomainFor(ctx, d); err == nil {
				err = j.s.revertDomain(ctx, &x)
			}
		}
		if err != nil {
			problems = append(problems, cd.Hostname+": "+err.Error())
			continue
		}
		j.audit("domain.cloudflare.revert", map[string]any{"hostname": cd.Hostname})
		j.switched(cd.DomainID, false)
	}
	problems = append(problems, <-apps...)
	if len(problems) > 0 {
		return "Could not put everything back (" + strings.Join(problems, "; ") + ")" + lookThere + j.from + ".", false
	}
	if j.saved.Load() {
		return "Everything was put back: DNS is as it was, and the apps on " + j.from + " run again with the settings saved there.", true
	}
	if did {
		return "Everything was put back: DNS and the apps on " + j.from + " are as they were.", true
	}
	return "Nothing was switched.", true
}

// What a person is told to do goes once the command on Dokploy's server started the apps itself.
const (
	lookThere     = ": check DNS and the apps on "
	lookOrGoBack  = "Check the domains; Move Back puts DNS and the apps back."
	startedByThem = "The apps run again: the command on Dokploy's server started them. Press Move Back, so that Dokploy shows it too. "
	startedSome   = "The command on Dokploy's server started the apps again, but not "
)

// sayThere says so where a switch failed and Dokploy still has apps as stopped. Of those the command could not
// start the ones in not, which are services in Docker.
func (co *Cutover) sayThere(services []MigrationService, not []string) {
	if co.State != "failed" || len(co.Stopped) == 0 || hasStep(co, "resume") || strings.HasPrefix(co.Error, startedByThem) || strings.HasPrefix(co.Error, startedSome) {
		return
	}
	says := startedByThem
	var rest []string
	for _, ms := range services {
		if app := dokployApp(ms); ms.Kind == "app" && slices.Contains(not, strings.Replace(ms.Container, "/", "_", 1)) &&
			(slices.Contains(co.Stopped, app) || slices.Contains(co.Stopped, strings.Replace(app, "compose:", "stack:", 1))) {
			rest = append(rest, ms.Name)
		}
	}
	if len(rest) > 0 {
		says = startedSome + strings.Join(rest, ", ") + ", which did not run there. Press Move Back to start what is still stopped. "
	}
	why := strings.Replace(co.Error, lookThere+sourceNames[sourceDokploy], "", 1)
	left := ""
	if hasSwitched(co) {
		left = "Check the domains."
	}
	co.Error = says + strings.TrimSpace(strings.Replace(why, lookOrGoBack, left, 1))
}

// startAgain is how long a Dokploy that does not answer is asked to start an app again, every startPause.
var startAgain, startPause = 10 * time.Minute, 15 * time.Second

// startApps starts everything that the pause stopped, each by itself: a stack takes minutes. What could not
// be started comes at the end, once the script of the switch may know it.
func (j *cutoverJob) startApps(ctx context.Context) <-chan []string {
	j.mu.Lock()
	stopped := slices.Clone(j.co.Stopped)
	j.mu.Unlock()
	out := make(chan []string, 1)
	go func() {
		half, failed := j.startEach(ctx, stopped, false)
		end := func(good movedApps) {
			if len(failed) > 0 {
				good = appsDown
			}
			j.s.sends.tell(j.sw, good, nil)
		}
		if len(half) == 0 {
			// An application may have run with more replicas than Dokploy has saved, which only the script knows.
			// Nothing waits for it.
			if slices.ContainsFunc(stopped, func(id string) bool { return strings.HasPrefix(id, "application:") }) {
				end(appsHalf)
			} else {
				end(appsDone)
			}
		} else if end(appsHalf); j.s.sends.takes(j.sw) {
			j.runs(half...)
		} else { // it is gone
			_, more := j.startEach(ctx, half, true)
			failed = append(failed, more...)
			end(appsDone)
		}
		out <- failed
	}()
	return out
}

// startEach starts apps side by side. Half are those that need the script of the switch, and failed says why others
// could not be started.
func (j *cutoverJob) startEach(ctx context.Context, apps []string, alone bool) (half, failed []string) {
	var mu sync.Mutex
	var all sync.WaitGroup
	for _, id := range apps {
		all.Go(func() {
			how, err := j.startApp(ctx, id, alone)
			if err == nil && how != byScript {
				j.runs(id)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = append(failed, j.app(id)+": "+err.Error())
			} else {
				half = append(half, id)
			}
		})
	}
	all.Wait()
	slices.Sort(failed)
	return half, failed
}

// runs notes that apps run again. It is written down with the next change.
func (j *cutoverJob) runs(apps ...string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.co.Stopped = slices.DeleteFunc(j.co.Stopped, func(id string) bool { return slices.Contains(apps, id) })
}

// startApp starts one of them. What broke the switch may be Dokploy itself, and the key is gone afterwards:
// it is asked again for a while. One that is there and could not do it is asked startTries times: that is an
// answer, and the end of the switch waits for it.
func (j *cutoverJob) startApp(ctx context.Context, id string, alone bool) (started, error) {
	failed := 0
	for until := time.Now().Add(startAgain); ; time.Sleep(startPause) {
		how, err := j.start(ctx, id, alone)
		de := dokployError{}
		if !errors.As(err, &de) || time.Now().After(until) {
			return how, err
		}
		if de.fails() {
			failed++
		}
		if !de.passes() && !de.fails() || failed == startTries {
			return how, err
		}
	}
}

const startTries = 3

// puttingBack says whether a switch that runs has failed, and undoes what it did.
func (co *Cutover) puttingBack() bool {
	return co.State == "running" && slices.ContainsFunc(co.Steps, func(st CutoverStep) bool { return st.State == "failed" && st.ID != "proxy" })
}

func hasSwitched(co *Cutover) bool {
	for _, d := range co.Domains {
		if d.Switched {
			return true
		}
	}
	return false
}

func removeString(list []string, v string) []string {
	out := list[:0]
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

var errNothingToMoveBack = conflictError{errors.New("there is nothing to move back")}

func (co *Cutover) canMoveBack() bool {
	return co != nil && co.State != "running" && co.State != "moving-back" && (hasSwitched(co) || len(co.Stopped) > 0)
}

// startMoveBack reverses a cutover: DNS as it was, the apps running again where they were. What was
// written on Servera since stays here.
func (s *Server) startMoveBack(ctx context.Context, uid uuid.UUID, m *Migration, envID uuid.UUID, token string) (*Migration, error) {
	env := m.env(envID)
	if env == nil {
		return nil, ErrNotFound
	}
	co := env.Cutover
	if !co.canMoveBack() {
		return nil, errNothingToMoveBack
	}
	if token == "" && len(co.Stopped) > 0 {
		var err error
		if token, err = s.store.MigrationToken(ctx, m); err != nil {
			return nil, err
		}
		if token == "" {
			if m.Source == sourceDokploy {
				return nil, errDokployKey
			}
			return nil, validationError{errors.New("the Railway token is needed to start the apps on Railway again: paste it again")}
		}
	}
	if m.Source == sourceDokploy && len(co.Stopped) > 0 {
		d, err := newDokployClient(m.SourceURL, token)
		if err == nil {
			_, err = d.checkKey(ctx, m.SourceProjectID)
		}
		// Each of them, before any starts: a key may see the project and not all of its apps.
		for _, app := range co.Stopped {
			if err != nil {
				break
			}
			if err = d.one(ctx, app, new(dkService)); isGone(err) {
				err = nil
			} else if err != nil {
				err = unread(dokployNames(env.Services, app), err)
			}
		}
		if err != nil {
			return nil, err
		}
	}
	m, err := s.store.UpdateMigration(ctx, m.ProjectID, func(m *Migration) error {
		co := m.env(envID).Cutover
		if !co.canMoveBack() { // Dokploy took a while to answer, and another switch began meanwhile
			return errNothingToMoveBack
		}
		co.State, co.Error, co.FinishedAt = "moving-back", "", nil
		co.Steps = []CutoverStep{}
		if hasSwitched(co) {
			co.Steps = append(co.Steps, CutoverStep{ID: "revert", Title: "Point the domains back", State: "running"})
		}
		if len(co.Stopped) > 0 {
			co.Steps = append(co.Steps, CutoverStep{ID: "resume", Title: "Start the apps on " + sourceNames[m.Source] + " again", State: "running"})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	go func() {
		j := s.newCutoverJob(uid, m, envID, token)
		problems, ok := j.revert()
		failed := !ok
		j.end(func(co *Cutover) {
			now := time.Now().UTC()
			co.FinishedAt = &now
			for i := range co.Steps {
				co.Steps[i].State = "done"
			}
			if failed {
				co.State, co.Error = "failed", "Move Back did not finish. "+problems
				for i := range co.Steps {
					co.Steps[i].State = "failed"
				}
				return
			}
			co.State = "moved-back"
		})
		j.audit("migration.move-back", map[string]any{"environment": env.Name, "ok": !failed})
	}()
	return m, nil
}

// recoverMigrations ends what a restart interrupted: copies and cutovers say so, and Move Back
// stays available for what was switched.
func (s *Server) recoverMigrations(ctx context.Context) {
	if err := os.RemoveAll(s.moveDir()); err != nil {
		s.log.Warn("migrations: remove what had arrived", "err", err)
	}
	ids, err := s.store.UnfinishedMigrations(ctx)
	if err != nil {
		s.log.Warn("migrations: recover", "err", err)
		return
	}
	for _, id := range ids {
		_, err := s.store.UpdateMigration(ctx, id, func(m *Migration) error {
			now := time.Now().UTC()
			for i := range m.Environments {
				e := &m.Environments[i]
				e.Command = nil
				for k := range e.Copies {
					if e.Copies[k].State == "running" {
						e.Copies[k].State, e.Copies[k].FinishedAt = "failed", &now
						e.Copies[k].Error = "Interrupted by a restart of Servera"
					}
				}
				if co := e.Cutover; co != nil && (co.State == "running" || co.State == "moving-back") {
					co.State, co.FinishedAt = "failed", &now
					co.Cancelled = co.Cancelled && !hasSwitched(co) && len(co.Stopped) == 0
					co.Error = "Interrupted by a restart of Servera. "
					switch {
					case hasSwitched(co) || len(co.Stopped) > 0:
						co.Error += lookOrGoBack
					case slices.ContainsFunc(co.Steps, func(st CutoverStep) bool { return st.ID == "dns" && st.State == "running" }):
						co.Error += "Check the domains."
					default:
						co.Error += "Nothing was switched."
					}
					for k := range co.Steps {
						if co.Steps[k].State == "running" || co.Steps[k].State == "pending" {
							co.Steps[k].State = "skipped"
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			s.log.Warn("migrations: recover", "project", id, "err", err)
		}
	}
}

// ---- Railway deployments ----------------------------------------------------------------------------

// activeDeployments are the deployments of a service that run in an environment.
func (c *railwayClient) activeDeployments(ctx context.Context, envID, serviceID string) ([]string, error) {
	var out struct {
		ServiceInstance *struct {
			ActiveDeployments []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"activeDeployments"`
		} `json:"serviceInstance"`
	}
	if err := c.query(ctx, `query($e:String!,$s:String!){ serviceInstance(environmentId:$e, serviceId:$s){ activeDeployments { id status } } }`,
		map[string]any{"e": envID, "s": serviceID}, &out); err != nil {
		return nil, err
	}
	var ids []string
	if out.ServiceInstance != nil {
		for _, d := range out.ServiceInstance.ActiveDeployments {
			if d.Status == "SUCCESS" || d.Status == "SLEEPING" {
				ids = append(ids, d.ID)
			}
		}
	}
	return ids, nil
}

func (c *railwayClient) stopDeployment(ctx context.Context, id string) error {
	var out map[string]any
	return c.query(ctx, `mutation($id:String!){ deploymentStop(id:$id) }`, map[string]any{"id": id}, &out)
}

// redeploy starts a stopped deployment again from the image it ran (no new build).
func (c *railwayClient) redeploy(ctx context.Context, id string) error {
	var out map[string]any
	return c.query(ctx, `mutation($id:String!){ deploymentRedeploy(id:$id, usePreviousImageTag:true){ id } }`, map[string]any{"id": id}, &out)
}
