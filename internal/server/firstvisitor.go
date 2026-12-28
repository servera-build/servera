package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/pagecheck"
	"github.com/servera-build/servera/internal/protocol"
)

// The first visitor of every deploy is Servera (ADR 0105). Between "healthy" and "live" it opens the
// pages people open, on the new version and on the one that serves, and compares. When a page that
// worked is broken, or a secret can be read by everybody, the deployment is not switched: it ends as
// failed, and visitors keep the version they had. A check that cannot be made never holds a deploy.
//
// A deployment that went live without that, because nothing served before it, is still looked at for
// secrets.

// How a check ended.
const (
	checkPassed  = "passed"
	checkHeld    = "held"
	checkBroken  = "broken" // what would be held, in a pull request's preview
	checkSkipped = "skipped"
)

// DeploymentCheck is what the first visit saw, saved with the deployment as it is sent.
type DeploymentCheck struct {
	Result string        `json:"result" enum:"passed,held,broken,skipped" description:"held: something is broken, and the deployment was not switched. broken: the same in a pull request's preview, which goes live all the same. skipped: it could not be checked, or was deployed without the check."`
	Why    string        `json:"why,omitempty" description:"Why it was skipped, in one sentence."`
	Pages  []CheckedPage `json:"pages" nullable:"false"`
	Leaks  []CheckedLeak `json:"leaks,omitempty" description:"Secrets that everybody could read."`
	At     time.Time     `json:"at"`
}

// CheckedPage is one page on both versions.
type CheckedPage struct {
	Host   string   `json:"host,omitempty" description:"Set when the page is not at the service's busiest address."`
	Path   string   `json:"path"`
	Before int      `json:"before" description:"What the version before answered: an HTTP status, 0 for no answer."`
	After  int      `json:"after" description:"What the new version answered: an HTTP status, 0 for no answer."`
	MS     int64    `json:"ms" description:"How long the new version took, in milliseconds."`
	Broken bool     `json:"broken,omitempty" description:"The version before answers it and the new one does not, however often it was opened."`
	Note   string   `json:"note,omitempty" description:"What differs, or why it could not be compared, in one sentence."`
	Lines  []string `json:"lines,omitempty" description:"What the new version printed while a broken page was opened. The values of its secrets are replaced by their names."`
}

// CheckedLeak is a secret that could be read, by name.
type CheckedLeak struct {
	Name   string `json:"name" description:"The variable that holds it, or .git when the source code can be read. The value is never sent or saved."`
	Path   string `json:"path" description:"Where it can be read."`
	Before bool   `json:"before,omitempty" description:"The version before shows the same value too: it held nothing back."`
}

// ---- in words ---------------------------------------------------------------------------

// name is the page as a person would say it.
func (p CheckedPage) name() string { return shortPath(p.Host + p.Path) }

func shortPath(p string) string {
	if r := []rune(p); len(r) > 60 {
		return string(r[:40]) + "…" + string(r[len(r)-16:])
	}
	return p
}

// answered is a status in a sentence.
func answered(status int) string {
	if status == 0 {
		return "nothing"
	}
	return strconv.Itoa(status)
}

func (c DeploymentCheck) brokenPages() (out []CheckedPage) {
	for _, p := range c.Pages {
		if p.Broken {
			out = append(out, p)
		}
	}
	return out
}

// newLeaks are the secrets the version before did not show.
func (c DeploymentCheck) newLeaks() (out []CheckedLeak) {
	for _, l := range c.Leaks {
		if !l.Before {
			out = append(out, l)
		}
	}
	return out
}

// finding is what is wrong, without a full stop: "/checkout answers 500 on the new version". Empty when
// nothing holds the deployment back.
func (c DeploymentCheck) finding() string {
	var out []string
	if b := c.brokenPages(); len(b) > 0 {
		text := fmt.Sprintf("%s answers %s on the new version", b[0].name(), answered(b[0].After))
		if len(b) == 2 {
			text += fmt.Sprintf(", and %s answers %s", b[1].name(), answered(b[1].After))
		} else if len(b) > 2 {
			text += fmt.Sprintf(", and %d other pages are broken too", len(b)-1)
		}
		out = append(out, text)
	}
	var secrets []CheckedLeak
	code := false
	for _, l := range c.newLeaks() {
		if l.Name == pagecheck.GitName {
			code = true
		} else {
			secrets = append(secrets, l)
		}
	}
	if n := len(secrets); n > 0 {
		text := fmt.Sprintf("%s can be read in %s", secrets[0].Name, shortPath(secrets[0].Path))
		switch {
		case n == 2 && secrets[1].Path == secrets[0].Path:
			text = fmt.Sprintf("%s and %s can be read in %s", secrets[0].Name, secrets[1].Name, shortPath(secrets[0].Path))
		case n == 2:
			text += fmt.Sprintf(", and %s in %s", secrets[1].Name, shortPath(secrets[1].Path))
		case n > 2:
			text += fmt.Sprintf(", and %d other secrets can be read too", n-1)
		}
		out = append(out, text)
	}
	if code {
		out = append(out, "the source code can be read in /.git")
	}
	return strings.Join(out, "; ")
}

// heldDetail is the sentence of a deployment that was held back.
func (c DeploymentCheck) heldDetail() string {
	return notSwitched + c.finding() + ". " + stillServed(true)
}

// publicDetail is the same for a place anybody may read, such as a pull request: it does not say which
// secret stands where.
func (c DeploymentCheck) publicDetail() string {
	const secret = "a secret can be read by everybody"
	switch pages := (DeploymentCheck{Pages: c.Pages}).finding(); {
	case len(c.newLeaks()) == 0:
		return notSwitched + pages
	case pages == "":
		return notSwitched + secret
	default:
		return notSwitched + pages + "; " + secret
	}
}

const notSwitched = "Not switched: "

const (
	// uncheckedWhy marks a deployment that somebody wanted without the check.
	uncheckedWhy = "Deployed without the check."
	// putBackWhy marks a rollback to a version that was live: whoever wants it back may be in a hurry, and
	// that it differs from the one that serves is the point.
	putBackWhy = "It was live before."
)

// withoutVisit is the check of a deployment that repeats old and is not looked at again. What everybody
// could read then, they can read now.
func withoutVisit(old Deployment, why string) *DeploymentCheck {
	c := &DeploymentCheck{Result: checkSkipped, Why: why, Pages: []CheckedPage{}, At: time.Now().UTC()}
	if old.Check != nil {
		c.Leaks = old.Check.Leaks
	}
	return c
}

// summary is the check's line in the deployment's log.
func (c DeploymentCheck) summary() string {
	switch {
	case c.Why == uncheckedWhy:
		return c.Why
	case c.Result == checkSkipped:
		return "Pages not checked. " + c.Why
	}
	var differ []string
	left := 0
	for _, p := range c.Pages {
		switch {
		case p.Broken:
			differ = append(differ, fmt.Sprintf("%s answers %s, %s before", p.name(), answered(p.After), answered(p.Before)))
		case strings.HasPrefix(p.Note, "Not compared"):
			left++
		case p.Note != "":
			note := strings.TrimSuffix(p.Note, ".")
			differ = append(differ, p.name()+" "+strings.ToLower(note[:1])+note[1:])
		}
	}
	if left > 0 && left == len(c.Pages) { // held back for a secret all the same
		return "Pages not compared for want of time."
	}
	what := fmt.Sprintf("Opened %d pages on both versions", len(c.Pages)-left)
	if len(c.Pages)-left == 1 {
		what = "Opened 1 page on both versions"
	}
	if len(c.Pages) == 1 {
		what = "Opened " + c.Pages[0].name() + " on both versions"
	}
	const most = 4
	switch {
	case len(differ) == 0 && len(c.newLeaks()) == 0:
		what += ": the same"
	case len(differ) > most:
		what += fmt.Sprintf(": %s; %d more differ", strings.Join(differ[:most], "; "), len(differ)-most)
	case len(differ) > 0:
		what += ": " + strings.Join(differ, "; ")
	}
	if left > 0 {
		what += fmt.Sprintf(". Not compared for want of time: %d", left)
	}
	return what
}

// ---- the step ---------------------------------------------------------------------------

// visitLimit is how long one visit may take. The agent ends it a little earlier by itself, with what it
// knows by then.
const visitLimit = 30 * time.Second

// visitPatience is how long a visit that is cut off, or cannot begin yet, is tried again: long enough for
// what a rebooted server starts. The time in which the server is away does not count: a version nobody has
// looked at must not take over there meanwhile.
const visitPatience = 5 * time.Minute

// visitCuts is how often it may be cut off, however long the server was away in between: the visit itself
// may be what takes the server down.
const visitCuts = 8

// firstVisit is what watch remembers of the visit between two looks at a deployment that starts.
type firstVisit struct {
	over   bool          // it was here, or there is nothing to compare
	cuts   int           // how often an agent went away in the middle of it
	lost   time.Duration // how long nobody could look although the server was there
	said   []string      // what its log says of that
	waits  string        // what the deployment's detail says it waits for
	waited bool          // for the environment's other deployments
	// seen is what was broken before it waited for them: it counts when nobody can look again.
	seen *DeploymentCheck
}

// visit opens the pages people open on dep and on the version before it, once. It returns false when
// that ended the deployment; otherwise watch looks at everything again, and switches once v is over.
func (d *deployer) visit(ctx context.Context, dep Deployment, v *firstVisit) bool {
	if dep.Check != nil { // Deploy Anyway, or it was here before Servera restarted
		v.over = true
		if dep.Check.Why == uncheckedWhy {
			d.logf(dep.ID, "deploy", "%s", uncheckedWhy)
		}
		return true
	}
	start := time.Now()
	plan, why, err := d.srv.planVisit(ctx, dep)
	if (v.lost >= visitPatience || v.cuts >= visitCuts) && (plan != nil || errors.Is(err, errVisitCutOff)) && d.srv.hub.holds(dep.ID) {
		why, err = "The server did not stay connected.", nil
	}
	if !errors.Is(err, errVisitCutOff) {
		d.visitWaits(ctx, dep, v, "", "")
	}
	visiting := err == nil && why == ""
	if visiting {
		if plan == nil { // nothing to compare: nothing to say, unless it was announced
			v.over = true
			if len(v.said) > 0 {
				d.logf(dep.ID, "deploy", "Pages not checked. The version before did not answer.")
			}
			return true
		}
		var res protocol.CheckPagesResult
		var wanted bool
		if res, wanted, err = d.askVisit(ctx, dep, plan); !wanted {
			return true // cancelled, or overtaken by a newer deployment
		}
		if err == nil {
			d.srv.log.Info("first visit", "deployment", dep.ID, "pages", len(res.Pages), "took", time.Since(start).Round(time.Millisecond).String())
			return d.settleVisit(ctx, dep, v, plan, plan.check(res))
		}
	}
	if ctx.Err() != nil {
		return true // Servera is stopping: the next one starts over
	}
	if err != nil && !d.srv.hub.holds(dep.ID) {
		err = errVisitCutOff // an error of ours is no reason to go live where nobody is
	}
	if errors.Is(err, errVisitCutOff) { // the server's agent restarted, or lost its connection
		pause := time.Second
		if visiting { // longer each time: together they are the patience
			pause <<= v.cuts
			v.cuts++
		} else if !d.srv.hub.holds(dep.ID) {
			pause *= 3 // it may be away for days
		}
		if errors.Is(err, errVisitEarly) {
			d.visitWaits(ctx, dep, v, "the version before", "Waiting for the version before to be ready, then comparing the pages with it")
		} else if visiting || !d.srv.hub.holds(dep.ID) {
			d.visitWaits(ctx, dep, v, "its server", "Lost the connection to its server. Waiting for it, then opening the pages")
		}
		select {
		case <-ctx.Done():
			return true
		case <-time.After(pause):
		}
		if d.srv.hub.holds(dep.ID) {
			v.lost += time.Since(start)
		}
		return true
	}
	if why == "" {
		d.srv.log.Warn("the first visit of a deployment failed", "deployment", dep.ID, "err", err)
		why = "Servera could not open them."
		if errors.Is(err, context.DeadlineExceeded) {
			why = "It took longer than 30 seconds."
		}
	}
	if v.seen != nil {
		d.logf(dep.ID, "deploy", "Pages not checked again. %s", why)
		v.seen.Result = checkHeld
		d.hold(dep, *v.seen)
		return false
	}
	d.passVisit(dep, v, DeploymentCheck{Result: checkSkipped, Why: why, Pages: []CheckedPage{}})
	return true
}

// visitWaits says what a visit waits for: once in the log, and beside the deployment until it waits for
// nobody ("") any more.
func (d *deployer) visitWaits(ctx context.Context, dep Deployment, v *firstVisit, whom, line string) {
	if v.waits == whom {
		return
	}
	v.waits = whom
	if whom != "" {
		whom = waitingFor + whom
	}
	_, _ = d.srv.store.SetProgressDetail(ctx, dep.ID, StatusDeploying, whom)
	if line != "" && !slices.Contains(v.said, line) {
		v.said = append(v.said, line)
		d.logf(dep.ID, "deploy", "%s", line)
	}
}

// settleVisit decides what a visit means for the deployment. A preview is there to be looked at, broken
// or not; a secret is held back there too, for a preview's address is as public as any.
func (d *deployer) settleVisit(ctx context.Context, dep Deployment, v *firstVisit, plan *visitPlan, c DeploymentCheck) bool {
	switch {
	case len(c.newLeaks()) == 0 && c.finding() != "" && !plan.preview && !v.waited && d.waitForOthers(ctx, dep, c):
		*v = firstVisit{waited: true, seen: &c} // the second look has its own patience
		return true
	case len(c.newLeaks()) > 0, c.finding() != "" && !plan.preview:
		c.Result = checkHeld
		d.hold(dep, c)
		return false
	case c.finding() != "":
		c.Result = checkBroken
	case !slices.ContainsFunc(c.Pages, func(p CheckedPage) bool { return p.Before != 0 }):
		c.Result, c.Why = checkSkipped, "The version before did not answer."
	}
	d.passVisit(dep, v, c)
	return true
}

// errVisitCutOff: nobody can say what the visit saw, and it is worth asking again.
var errVisitCutOff = errors.New("the server's agent went away")

// errVisitEarly is that for the version before: whether it serves is not known yet.
var errVisitEarly = fmt.Errorf("the version before: %w", errVisitCutOff)

// askVisit has the agent open the pages. wanted is false when the deployment came to another end
// meanwhile.
func (d *deployer) askVisit(ctx context.Context, dep Deployment, plan *visitPlan) (res protocol.CheckPagesResult, wanted bool, err error) {
	limited, cancel := context.WithTimeout(ctx, visitLimit)
	defer cancel()
	type outcome struct {
		protocol.Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		r, err := d.srv.hub.Request(limited, plan.server, protocol.RequestCheckPages, plan.request, nil)
		done <- outcome{r, err}
	}()
	look := time.NewTicker(500 * time.Millisecond)
	defer look.Stop()
	for {
		select {
		case o := <-done:
			switch {
			case errors.Is(o.err, context.DeadlineExceeded):
				err = o.err
			case o.err != nil, o.Error == protocol.AgentGone, o.Error == protocol.AgentRestarted: // or it could not be sent
				return res, true, errVisitCutOff
			case !o.OK:
				err = errors.New(o.Error)
			default:
				err = json.Unmarshal(o.Data, &res)
			}
			// That nothing could be compared counts only when the servers are still there: one that goes down
			// ends the containers too, and its agent may still say that they do not run.
			if (err != nil || !slices.ContainsFunc(res.Pages, func(p protocol.CheckedPage) bool { return p.Before != 0 })) &&
				!d.srv.hub.speaks(ctx, plan.server, plan.before) {
				return res, true, errVisitCutOff
			}
			return res, true, err
		case <-look.C:
			if cur, err := d.srv.store.GetDeployment(ctx, dep.ID); err == nil && cur.Status != StatusDeploying {
				return res, false, nil
			}
		}
	}
}

// passVisit writes down a visit that holds nothing back.
func (d *deployer) passVisit(dep Deployment, v *firstVisit, c DeploymentCheck) {
	v.over = true
	c.At = time.Now().UTC()
	if err := d.srv.store.SetDeploymentCheck(context.Background(), dep.ID, c); err != nil {
		d.srv.log.Warn("save what the first visit saw", "deployment", dep.ID, "err", err)
	}
	d.logf(dep.ID, "deploy", "%s", c.summary())
	if c.Result == checkBroken {
		d.logf(dep.ID, "deploy", "%s. A preview goes live all the same.", upperFirst(c.finding()))
	}
	d.warnOfLeaks(dep, c)
}

// warnOfLeaks says in the log of a deployment that goes live what everybody can read of it.
func (d *deployer) warnOfLeaks(dep Deployment, c DeploymentCheck) {
	for _, l := range c.Leaks {
		too := ""
		if l.Before {
			too = ", on the version before too"
		}
		if l.Name == pagecheck.GitName {
			d.logf(dep.ID, "deploy", "warning: the source code can be read in /.git%s", too)
		} else {
			d.logf(dep.ID, "deploy", "warning: %s can be read in %s%s. Replace it with a new one, and keep that out of what the app sends.", l.Name, l.Path, too)
		}
	}
}

// waitForOthers lets a version with broken pages wait while other services of its environment are being
// deployed: what it needs may be among them, as an API pushed together with its site. It returns true
// once they have ended, to look again; false when there was nobody to wait for. Of several that wait for
// each other the last one does not.
func (d *deployer) waitForOthers(ctx context.Context, dep Deployment, c DeploymentCheck) bool {
	d.mu.Lock()
	d.waiting[dep.ID] = true
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.waiting, dep.ID)
		d.mu.Unlock()
	}()
	others := map[uuid.UUID]bool{} // on their way now; not what is deployed later
	onTheirWay := func() (names []string) {
		first := len(others) == 0
		inflight, err := d.srv.store.InFlightDeployments(ctx, dep.EnvironmentID)
		if err != nil {
			return nil
		}
		d.mu.Lock()
		waiting := maps.Clone(d.waiting)
		d.mu.Unlock()
		for _, o := range inflight {
			if o.ServiceID == dep.ServiceID || o.Status == StatusWaiting || o.Status == StatusMoving || waiting[o.ID] || !first && !others[o.ID] {
				continue
			}
			others[o.ID] = true
			if sv, err := d.srv.store.GetService(ctx, o.ServiceID); err == nil {
				names = append(names, sv.Name)
			}
		}
		slices.Sort(names)
		return names
	}
	names := onTheirWay()
	if len(names) == 0 {
		return false
	}
	d.logf(dep.ID, "deploy", "%s. Waiting for %s, then looking again", upperFirst(c.finding()), strings.Join(names, ", "))
	_, _ = d.srv.store.SetProgressDetail(ctx, dep.ID, StatusDeploying, waitingFor+strings.Join(names, ", "))
	defer func() {
		_, _ = d.srv.store.SetProgressDetail(context.WithoutCancel(ctx), dep.ID, StatusDeploying, "")
	}()
	for end := time.Now().Add(databaseWait); len(names) > 0 && time.Now().Before(end); names = onTheirWay() {
		select {
		case <-ctx.Done():
			return true
		case <-time.After(time.Second):
		}
		if cur, err := d.srv.store.GetDeployment(ctx, dep.ID); err != nil || cur.Status != StatusDeploying {
			return true // it came to another end: watch sees that
		}
	}
	return true
}

// lookForSecrets looks at a deployment that went live without a visit, because nothing served before it
// that it could be compared with. Without this nobody would hear of a secret that was always there.
func (d *deployer) lookForSecrets(ctx context.Context, id uuid.UUID) {
	dep, err := d.srv.store.GetDeployment(ctx, id)
	if err != nil || dep.Status != StatusActive || dep.Check != nil {
		return
	}
	plan, why, err := d.srv.planVisit(ctx, dep)
	if err != nil || why != "" || plan == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, visitLimit)
	defer cancel()
	var res protocol.CheckPagesResult
	if err := d.srv.hub.RequestOK(ctx, plan.server, protocol.RequestCheckPages, plan.request, nil, &res); err != nil {
		d.srv.log.Warn("look for secrets", "deployment", dep.ID, "err", err)
		return
	}
	c := plan.check(res)
	if len(c.Leaks) == 0 {
		return
	}
	c.Pages, c.At = []CheckedPage{}, time.Now().UTC()
	if err := d.srv.store.SetDeploymentCheck(ctx, dep.ID, c); err != nil {
		d.srv.log.Warn("save what the first visit saw", "deployment", dep.ID, "err", err)
	}
	d.warnOfLeaks(dep, c)
}

// hold ends a deployment that will not be switched, unless it came to another end meanwhile.
func (d *deployer) hold(dep Deployment, c DeploymentCheck) {
	c.At = time.Now().UTC()
	detail := c.heldDetail()
	// What was seen first: whoever follows the log until the deployment has ended gets all of it.
	d.logf(dep.ID, "deploy", "%s", c.summary())
	for _, p := range c.brokenPages() {
		if len(p.Lines) == 0 {
			continue
		}
		d.logf(dep.ID, "deploy", "The app printed, while %s was opened:", p.name())
		lines := make([]LogLine, len(p.Lines))
		for i, l := range p.Lines {
			lines[i] = LogLine{TS: time.Now(), Stream: "deploy", Line: "  │ " + l}
		}
		_ = d.srv.store.AppendLogs(context.Background(), dep.ID, "deploy", lines)
	}
	if leaks := c.newLeaks(); len(leaks) > 2 { // the sentence counts them: here is each
		for _, l := range leaks {
			if l.Name != pagecheck.GitName {
				d.logf(dep.ID, "deploy", "%s can be read in %s", l.Name, l.Path)
			}
		}
	}
	held, err := d.srv.store.HoldDeployment(context.Background(), dep.ID, detail, c)
	for tries := 0; err != nil && tries < 5; tries++ {
		d.srv.log.Error("hold a deployment back", "deployment", dep.ID, "err", err)
		time.Sleep(time.Duration(tries) * time.Second)
		for i := range c.Pages { // the only part of it that Servera did not write itself
			c.Pages[i].Lines = nil
		}
		held, err = d.srv.store.HoldDeployment(context.Background(), dep.ID, detail, c)
	}
	if err != nil {
		d.fail(dep, errors.New(detail))
		return
	}
	if !held {
		return
	}
	d.logf(dep.ID, "deploy", "✖ %s", detail)
	d.srv.log.Warn("deployment held back", "deployment", dep.ID, "why", c.finding())
	d.srv.reportStatus(dep, "failure", c.publicDetail())
	d.srv.emitDeployment(dep, EventDeploymentFailed, detail)
	d.srv.hub.PushAll(context.Background()) // its containers go
}

// ---- what to open, and where ------------------------------------------------------------

// visitPlan is one visit: the server whose agent makes it, and what it opens.
type visitPlan struct {
	server  uuid.UUID
	before  uuid.UUID // where the version before runs
	request protocol.CheckPagesRequest
	main    string // the host whose pages are named without it
	preview bool
}

// check puts the agent's answer beside what was asked.
func (p *visitPlan) check(res protocol.CheckPagesResult) DeploymentCheck {
	c := DeploymentCheck{Result: checkPassed, Pages: []CheckedPage{}}
	for i, a := range res.Pages {
		page := CheckedPage{Path: a.Path, Before: a.Before, After: a.After, MS: a.MS, Broken: a.Broken, Note: a.Note, Lines: a.Lines}
		if i < len(p.request.Pages) && p.request.Pages[i].Host != p.main {
			page.Host = p.request.Pages[i].Host
		}
		c.Pages = append(c.Pages, page)
	}
	for _, l := range res.Leaks {
		c.Leaks = append(c.Leaks, CheckedLeak{Name: l.Name, Path: l.Path, Before: l.Before})
	}
	return c
}

// planVisit decides whether there is anything to compare. No plan and no reason: there is not, and
// nobody needs to hear of it. A reason: there is, and it cannot be done. For a deployment that serves
// already the plan is to look at it alone.
func (s *Server) planVisit(ctx context.Context, dep Deployment) (plan *visitPlan, why string, err error) {
	cfg := dep.Config
	if !cfg.Deploy.ChecksPages() || cfg.Deploy.CronSchedule != "" || cfg.Source.Type == model.SourceCode {
		return nil, "", nil
	}
	sv, err := s.store.GetService(ctx, dep.ServiceID)
	if err != nil || sv.Kind != "app" {
		return nil, "", err
	}
	prev, err := s.store.ActiveDeployment(ctx, dep.ServiceID, dep.EnvironmentID)
	if errors.Is(err, ErrNotFound) {
		return nil, "", nil // the first deployment
	}
	if err != nil {
		return nil, "", err
	}
	alone := prev.ID == dep.ID
	if vols, err := s.store.MountedVolumes(ctx, dep); err != nil || len(vols) > 0 && !alone {
		return nil, "", err // its old containers are gone already: two versions never share a volume
	}
	domains, err := s.store.ListDomains(ctx, dep.ServiceID, dep.EnvironmentID)
	if err != nil || len(domains) == 0 {
		return nil, "", err
	}
	now := s.hub.healthyContainers(dep.ID)
	if len(now) == 0 {
		return nil, "", errVisitCutOff // its server went away: the version before may have gone with it
	}
	before := s.hub.healthyContainers(prev.ID)
	if len(before) == 0 {
		if s.hub.unsettled(prev) {
			return nil, "", errVisitEarly // it may well serve: nobody can say yet
		}
		return nil, "", nil // nothing serves
	}

	// Beside a new container, on a server that has one of the version before too if there is one.
	var at, old uuid.UUID
	for n := range now {
		_, both := before[n]
		if s.hub.hasFeature(n, protocol.FeaturePageCheck) && (at == uuid.Nil || both) {
			at = n
		} else {
			old = n
		}
	}
	if at == uuid.Nil {
		name := ""
		if n, err := s.store.GetNode(ctx, old); err == nil {
			name = " " + n.Name
		}
		return nil, "The server" + name + " runs an older Servera: upgrade it to have deploys checked there.", nil
	}
	plan = &visitPlan{server: at, before: at}
	plan.request.ServiceID, plan.request.EnvironmentID = sv.ID.String(), dep.EnvironmentID.String()
	plan.request.New = protocol.CheckVersion{Container: now[at].Name, Network: networkName(dep.EnvironmentID)}
	if w, ok := before[at]; ok && !alone {
		plan.request.Old = &protocol.CheckVersion{Container: w.Name, Network: networkName(dep.EnvironmentID)}
	} else if !alone {
		for n, w := range before { // over the servers' own network, as the edge reaches it
			if w.IP != "" {
				plan.before = n
				plan.request.Old = &protocol.CheckVersion{Address: w.IP}
			}
		}
		if plan.request.Old == nil {
			return nil, "", errors.New("the version before has no address on another server")
		}
	}

	newEnv, err := s.store.DeploymentEnv(ctx, dep.ID)
	if err != nil {
		return nil, "", err
	}
	oldEnv, err := s.store.DeploymentEnv(ctx, prev.ID)
	if err != nil {
		return nil, "", err
	}
	opened, err := s.pagesOpened(ctx, dep.ServiceID, dep.EnvironmentID)
	if err != nil {
		return nil, "", err
	}
	hosts := s.visitHosts(domains, servicePort(prev.Config.Networking.Port, oldEnv), servicePort(cfg.Networking.Port, newEnv))
	if plan.request.Pages, plan.main = choosePages(hosts, opened, time.Now()); len(plan.request.Pages) == 0 {
		return nil, "", nil // only a wildcard, and nobody came yet: no address to open
	}
	if plan.request.SecretNames, err = s.secretNames(ctx, sv, dep.EnvironmentID, newEnv); err != nil {
		return nil, "", err
	}
	if plan.request.PublicNames, err = s.store.PublicVariables(ctx, sv.ID); err != nil {
		return nil, "", err
	}
	err = s.store.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM previews WHERE environment_id=$1)`, dep.EnvironmentID).Scan(&plan.preview)
	return plan, "", err
}

// presentLocked reports whether a server is there now: connected, and not silent, as one that lost its
// power is before its connection is dropped. h.mu must be held.
func (h *Hub) presentLocked(node uuid.UUID) bool {
	if h.agents[node] == nil {
		return false
	}
	_, heard := h.lastHeard[node]
	return !heard || h.routableLocked(node) // connected, its first report on its way
}

// speaks waits for the next word of each of these servers: one that is there reports every 5 seconds. False
// when one is gone, or was gone and is back.
func (h *Hub) speaks(ctx context.Context, nodes ...uuid.UUID) bool {
	asked, conns := time.Now(), map[uuid.UUID]*agentConn{}
	h.mu.RLock()
	for _, n := range nodes {
		conns[n] = h.agents[n]
	}
	h.mu.RUnlock()
	for {
		heard := true
		h.mu.RLock()
		for n, conn := range conns {
			if !h.presentLocked(n) || h.agents[n] != conn {
				h.mu.RUnlock()
				return false
			}
			heard = heard && h.lastHeard[n].After(asked)
		}
		h.mu.RUnlock()
		if heard {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// healthyContainers is one healthy container of a deployment on each server that is there and has one.
func (h *Hub) healthyContainers(deployment uuid.UUID) map[uuid.UUID]protocol.WorkloadStatus {
	out := map[uuid.UUID]protocol.WorkloadStatus{}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for node, st := range h.status {
		if !h.presentLocked(node) {
			continue
		}
		for _, w := range st.Workloads {
			if w.DeploymentID == deployment.String() && w.State == protocol.StateHealthy {
				out[node] = w
				break
			}
		}
	}
	return out
}

// holds reports whether a server that is there has containers of a deployment, healthy or not.
func (h *Hub) holds(deployment uuid.UUID) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for node, st := range h.status {
		if h.presentLocked(node) && slices.ContainsFunc(st.Workloads, func(w protocol.WorkloadStatus) bool { return w.DeploymentID == deployment.String() }) {
			return true
		}
	}
	return false
}

// unsettled says that a deployment without a healthy container may have one all the same: the agent that
// knows was started, or went away, a moment ago. One that starts reports every container as starting
// until it has seen each of them answer, and the new version's can be the first, by minutes when the
// server was rebooted and starts everything at once.
func (h *Hub) unsettled(d Deployment) bool {
	const moment = time.Minute
	h.mu.RLock()
	defer h.mu.RUnlock()
	servers := map[uuid.UUID]bool{} // where it runs, and whether it is starting there
	if d.NodeID != nil {
		servers[*d.NodeID] = false
	}
	for node, st := range h.status {
		for _, w := range st.Workloads {
			if w.DeploymentID == d.ID.String() {
				servers[node] = servers[node] || w.State == protocol.StateStarting
			}
		}
	}
	for node, starting := range servers {
		agent := h.agents[node]
		if agent == nil {
			if time.Since(h.disconnectedAt[node]) < moment || time.Since(h.started) < moment {
				return true
			}
			continue
		}
		if _, reported := h.status[node]; !reported || !h.presentLocked(node) || starting && time.Since(agent.connected) < visitPatience {
			return true
		}
	}
	return false
}

// secretNames are the variables of a deployment that are secret whatever they look like: those that
// hold a sealed value, and those that hold the password of a database of its environment.
func (s *Server) secretNames(ctx context.Context, sv Service, envID uuid.UUID, env map[string]string) ([]string, error) {
	secrets, err := s.environmentSecrets(ctx, sv.ProjectID, envID)
	if err != nil {
		return nil, err
	}
	return secrets.names(sv.ID, env), nil
}

// environmentSecrets is what secretNames reads, once for all services of an environment.
type environmentSecrets struct {
	resolve   func(serviceID uuid.UUID, deploymentID *uuid.UUID) (map[string]string, []string, map[string]bool)
	services  map[uuid.UUID]bool
	passwords []string
	added     map[uuid.UUID][]extensionVariable
}

func (s *Server) environmentSecrets(ctx context.Context, projectID, envID uuid.UUID) (*environmentSecrets, error) {
	resolve, err := s.envResolverSealed(ctx, projectID, envID)
	if err != nil {
		return nil, err
	}
	services, err := s.store.ListServices(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := &environmentSecrets{resolve: resolve, services: map[uuid.UUID]bool{}}
	for _, db := range services {
		out.services[db.ID] = true
		if v := passwordVariable(engineOf(db.Template)); db.Kind == "database" && v != "" {
			vars, _, _ := resolve(db.ID, nil)
			if p := vars[v]; len(p) >= 8 {
				out.passwords = append(out.passwords, p)
			}
		}
	}
	// What an extension added is hidden wherever values are shown, but is no secret by that alone: the
	// address errors are sent to belongs into a page.
	out.added, err = s.store.extensionVariables(ctx, envID)
	return out, err
}

func (x *environmentSecrets) names(service uuid.UUID, env map[string]string) []string {
	_, _, sealed := x.resolve(service, nil)
	for _, v := range x.added[service] {
		delete(sealed, v.Key)
	}
	out := []string{}
	for name, value := range env {
		if sealed[name] || name == extensionTokenVariable || slices.ContainsFunc(x.passwords, func(p string) bool { return strings.Contains(value, p) }) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// visitHost is a name people reach the service by, and the port behind it in each version.
type visitHost struct {
	name     string // may be *.example.com
	scheme   string
	old, new int
}

func (s *Server) visitHosts(domains []Domain, oldPort, newPort int) []visitHost {
	var out []visitHost
	for _, d := range domains {
		h := visitHost{name: d.Hostname, scheme: "https", old: oldPort, new: newPort}
		if s.routeTLS(d.Hostname) == "none" && !s.tunnelEnabled() {
			h.scheme = "http"
		}
		if d.TargetPort != nil {
			h.old, h.new = *d.TargetPort, *d.TargetPort
		}
		if s.private() {
			h.name = s.names().localHost(d.Hostname)
		}
		out = append(out, h)
		if d.PreviousHostname != "" {
			h.name = d.PreviousHostname
			out = append(out, h)
		}
	}
	return out
}

// hostOf finds the domain a host belongs to: its own, or a wildcard's.
func hostOf(hosts []visitHost, name string) (visitHost, bool) {
	_, parent, _ := strings.Cut(name, ".")
	at := slices.IndexFunc(hosts, func(h visitHost) bool { return strings.EqualFold(h.name, name) })
	if at < 0 {
		at = slices.IndexFunc(hosts, func(h visitHost) bool { return strings.EqualFold(h.name, "*."+parent) })
	}
	if at < 0 {
		return visitHost{}, false
	}
	return hosts[at], true
}

// choosePages picks what is opened: the front page of the busiest address (main), then the pages opened
// most in the last day, then those opened before.
func choosePages(hosts []visitHost, opened []protocol.PageCount, now time.Time) (pages []protocol.CheckPage, main string) {
	opened = slices.DeleteFunc(slices.Clone(opened), func(c protocol.PageCount) bool {
		_, ours := hostOf(hosts, c.Host)
		return !ours || pagecheck.Path(c.Path) != c.Path
	})
	today := func(c protocol.PageCount) int {
		if now.Sub(c.SeenAt) < 24*time.Hour {
			return 1
		}
		return 0
	}
	slices.SortFunc(opened, func(a, b protocol.PageCount) int {
		return cmp.Or(cmp.Compare(today(b), today(a)), cmp.Compare(b.Opened, a.Opened), cmp.Compare(a.Host, b.Host), cmp.Compare(a.Path, b.Path))
	})

	// The busiest address, today's visits before last week's; without visits the first that is a name.
	visits := map[string][2]int{}
	for _, c := range opened {
		v := visits[c.Host]
		v[1-today(c)] += c.Opened
		visits[c.Host] = v
	}
	for _, c := range opened {
		if a, b := visits[c.Host], visits[main]; main == "" || cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1])) > 0 {
			main = c.Host
		}
	}
	for _, h := range hosts {
		if main == "" && !strings.HasPrefix(h.name, "*.") {
			main = h.name
		}
	}
	if main == "" {
		return nil, ""
	}

	type page struct {
		path     string
		old, new int
	}
	seen := map[page]bool{}
	add := func(host, path string) {
		h, _ := hostOf(hosts, host)
		if p := (page{path, h.old, h.new}); !seen[p] && len(pages) < pagecheck.MaxPages {
			seen[p] = true
			pages = append(pages, protocol.CheckPage{Scheme: h.scheme, Host: host, Path: path, OldPort: h.old, NewPort: h.new})
		}
	}
	add(main, "/")
	for _, c := range opened {
		add(c.Host, c.Path)
	}
	return pages, main
}
