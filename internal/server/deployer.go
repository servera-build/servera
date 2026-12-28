package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// The deployer runs the deployment pipeline:
//
//	queued → building (clone + build, or use the given image) → [pre-deploy command]
//	       → deploying (containers start next to the current ones, health checks run)
//	       → active (traffic switches; the previous deployment drains and is removed)
//
// A failure at any step leaves the previous deployment serving traffic. State lives in
// the database, so a control-plane restart requeues interrupted builds and resumes
// watching deployments that were starting.

// maxConcurrentBuilds is how many deployments build at once. Only what builds takes a slot, and only
// until its image is there. An image, a database or something put back takes none, and nobody waits
// while another's containers start, which for a broken app takes minutes. Nor does a build on a build
// server (ADR 0120), which has places of its own.
const maxConcurrentBuilds = 2

type deployer struct {
	srv    *Server
	wake   chan struct{}
	builds chan struct{} // one in it per build under way

	mu      sync.Mutex
	running map[uuid.UUID]context.CancelFunc
	waiting map[uuid.UUID]bool // held up by others of its environment (waitForOthers)
	// switching are the deployments that visitors are being sent to: the servers serve them as live, and
	// they are called that once the servers do.
	switching map[uuid.UUID]bool
	// again are the deployments the restart of their server's agent broke off: true until they are back in
	// the queue, false while they have their second try.
	again map[uuid.UUID]bool
	ctx   context.Context // ends when Servera stops; nil before run
}

func newDeployer(s *Server) *deployer {
	return &deployer{srv: s, wake: make(chan struct{}, 1), builds: make(chan struct{}, maxConcurrentBuilds), running: map[uuid.UUID]context.CancelFunc{}, waiting: map[uuid.UUID]bool{}, switching: map[uuid.UUID]bool{}, again: map[uuid.UUID]bool{}}
}

// buildSlot is a deployment's place among the builds under way. Taking a held one and giving back a
// free one do nothing.
type buildSlot struct {
	d    *deployer
	held bool
}

// take waits for a place; false when ctx ends first.
func (b *buildSlot) take(ctx context.Context) bool {
	if b.held {
		return true
	}
	select {
	case b.d.builds <- struct{}{}:
		b.held = true
	case <-ctx.Done():
	}
	return b.held
}

// tryTake takes a place if one is free.
func (b *buildSlot) tryTake() {
	select {
	case b.d.builds <- struct{}{}:
		b.held = true
	default:
	}
}

func (b *buildSlot) release() {
	if b.held {
		b.held = false
		<-b.d.builds
		b.d.kick() // the next build
	}
}

func (d *deployer) kick() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// waitingFor begins a status detail that names what a deployment waits for; the dashboard and the apps
// read the names after it.
const (
	waitingFor              = "Waiting for "
	waitingForServer        = waitingFor + "a server to come online"
	waitingForBuildServer   = waitingFor + "a build server"    // its places are taken (ADR 0120)
	waitingForBuildServerOf = waitingForBuildServer + " from " // and the extension that may add one (ADR 0133)
)

// waitsForServers is what a deployment says while it is in the middle of nothing: a restart of Servera
// breaks nothing off.
var waitsForServers = []string{waitingForServer, waitingForBuildServer + "%"} // patterns of LIKE: it may name whose

// sayWhyQueued tells what queued deployments wait for: the builds under way, when there are as many as
// may be. One that builds nothing waits for none of them, and with room for one more nothing has to be said.
func (d *deployer) sayWhyQueued(deps ...*Deployment) {
	if d == nil || len(d.builds) < cap(d.builds) {
		return
	}
	for _, dep := range deps {
		if dep != nil && dep.Status == StatusQueued && dep.builds() {
			dep.StatusDetail = fmt.Sprintf("%s%d other builds", waitingFor, cap(d.builds))
		}
	}
}

func (d *deployer) cancel(id uuid.UUID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c, ok := d.running[id]; ok {
		c()
	}
}

func (d *deployer) run(ctx context.Context) {
	d.mu.Lock()
	d.ctx = ctx
	d.mu.Unlock()
	if n, err := d.srv.store.RequeueInterrupted(ctx); err == nil && n > 0 {
		d.srv.log.Info("requeued interrupted builds", "count", n)
	}
	// Resume watching deployments that were starting when we stopped.
	if deps, err := d.srv.store.DeploymentsByStatus(ctx, "deploying"); err == nil {
		for _, dep := range deps {
			go d.watch(ctx, dep)
		}
	}
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		for d.startNext(ctx) {
		}
		select {
		case <-ctx.Done():
			return
		case <-d.wake:
		case <-t.C:
		}
	}
}

// startNext takes the oldest deployment off the queue that can go on now: any while fewer builds are
// under way than may be, otherwise one that builds nothing. False when there is none.
func (d *deployer) startNext(ctx context.Context) bool {
	if d.srv.held() {
		return false // the home is about to move: what waits in the queue moves with it
	}
	slot := &buildSlot{d: d}
	slot.tryTake()
	dep, err := d.srv.store.ClaimQueuedDeployment(ctx, slot.held)
	if err != nil {
		if slot.held {
			<-d.builds // without a kick: nothing waits for it
		}
		if !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
			d.srv.log.Error("claim deployment", "err", err)
		}
		return false
	}
	if !dep.builds() {
		slot.release()
	}
	go func() {
		defer slot.release()
		d.process(ctx, dep, slot)
	}()
	return true
}

func (d *deployer) logf(dep uuid.UUID, stream, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	_ = d.srv.store.AppendLogs(context.Background(), dep, stream, []LogLine{{TS: time.Now(), Stream: stream, Line: line}})
}

// envSubnet is the routable subnet of an environment's network on a node ("" on single-node
// installs without a mesh).
func (s *Server) envSubnet(ctx context.Context, nodeID, envID uuid.UUID) string {
	n, err := s.store.GetNode(ctx, nodeID)
	if err != nil || n.MeshIndex == nil {
		return ""
	}
	sn, _ := s.store.EnsureNodeNetwork(ctx, nodeID, *n.MeshIndex, envID, s.envNetworksOn(nodeID))
	return sn
}

// envNetworksOn returns the environments whose network a node last reported, or nil when it
// cannot tell: an agent before network cleanup, or one that has not reported since this
// control plane started.
func (s *Server) envNetworksOn(nodeID uuid.UUID) []uuid.UUID {
	if !s.hub.hasFeature(nodeID, protocol.FeatureNetworkPrune) {
		return nil
	}
	st, ok := s.hub.NodeStatus(nodeID)
	if !ok || st.EnvNetworks == nil {
		return nil
	}
	return envIDsOfNetworks(st.EnvNetworks)
}

// envIDsOfNetworks maps network names (see networkName) to their environments, never nil.
func envIDsOfNetworks(names []string) []uuid.UUID {
	out := []uuid.UUID{}
	for _, n := range names {
		id, ok := strings.CutPrefix(n, "servera-env-")
		if !ok {
			continue
		}
		if u, err := uuid.Parse(id); err == nil {
			out = append(out, u)
		}
	}
	return out
}

// uploadName says what a version that was sent without a word brings.
func (d *deployer) uploadName(ctx context.Context, dep Deployment) string {
	ctx, cancel := context.WithTimeout(ctx, nameLimit)
	defer cancel()
	last, err := d.srv.store.UploadBefore(ctx, dep.ServiceID, dep.EnvironmentID, &dep.CreatedAt)
	if err != nil {
		return ""
	}
	return d.srv.uploadChange(ctx, last, filepath.Join(d.srv.uploadDir(), dep.Source.Upload+".tar.gz"))
}

// applyCodeConfig merges the deploy settings of the source's railway.json/railway.toml into
// the deployment (they win over the service settings, as on Railway) and stores them, so
// the planner runs the containers with them.
func (d *deployer) applyCodeConfig(ctx context.Context, dep *Deployment, cfg *model.ServiceConfig, cc *model.CodeConfig) bool {
	if cc == nil {
		return true
	}
	merged := dep.Config
	changed := cc.ApplyDeploy(&merged.Deploy)
	if len(changed) == 0 {
		return true
	}
	if err := merged.Validate(); err != nil {
		d.fail(*dep, fmt.Errorf("%s: %w", cc.File, err))
		return false
	}
	if err := d.srv.store.SetDeploymentConfig(ctx, dep.ID, merged); err != nil {
		d.fail(*dep, err)
		return false
	}
	dep.Config, *cfg = merged, merged.Defaults()
	d.logf(dep.ID, "build", "%s sets %s", cc.File, strings.Join(changed, ", "))
	return true
}

// takeRelease keeps the release: line of the Procfile a version was built from, to run before it starts.
// It counts where web: counts. A service with a start command of its own is often the worker beside the
// site, from the same source: both would migrate the same database at the same time.
func (d *deployer) takeRelease(dep *Deployment, cfg model.ServiceConfig, built protocol.BuildResult) {
	dep.Source.Release = ""
	switch {
	case built.Release == "":
	case !built.OwnStart:
		dep.Source.Release = built.Release
	case cfg.Deploy.PreDeployCommand == "":
		d.logf(dep.ID, "build", "The release: line of the Procfile is not run, as this service has a start command of its own. To run it here, set it as the pre-deploy command")
	}
}

// beforeStart is what runs before a deployment starts: the service's own command, or else the release: line
// of the Procfile it was built from.
func beforeStart(dep Deployment, cfg model.ServiceConfig) (command string, ofProcfile bool) {
	if cfg.Deploy.PreDeployCommand != "" || dep.Source.Release == "" {
		return cfg.Deploy.PreDeployCommand, false
	}
	return dep.Source.Release, true
}

// placeWaiting picks the node for a deployment. When no node can take it because the servers are
// offline (an agent reconnecting, a server rebooting), it waits for one to come back instead of
// failing at once: a few seconds without a connection should not fail a deploy. Others build
// meanwhile.
func (d *deployer) placeWaiting(ctx context.Context, dep Deployment, slot *buildSlot) (uuid.UUID, error) {
	deadline := time.Now().Add(placementWait)
	logged := false
	for {
		node, err := d.srv.placeService(ctx, dep.ServiceID, dep.EnvironmentID, dep.CreatedAt)
		if err == nil || !errors.Is(err, errNoNodeOnline) || time.Now().After(deadline) && !bringsBack(dep) {
			if logged {
				_, _ = d.srv.store.SetProgressDetail(ctx, dep.ID, StatusBuilding, "")
			}
			return node, err
		}
		if !logged {
			d.logf(dep.ID, "deploy", "Waiting for a server to come online (%s)", err)
			_, _ = d.srv.store.SetProgressDetail(ctx, dep.ID, StatusBuilding, waitingForServer)
			logged = true
			slot.release()
		}
		select {
		case <-ctx.Done():
			return uuid.Nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
		// Deleting its service ends it without a word to whoever waits here.
		if cur, err := d.srv.store.GetDeployment(ctx, dep.ID); errors.Is(err, ErrNotFound) || err == nil && cur.Status != StatusBuilding {
			return uuid.Nil, errOver
		}
	}
}

// placementWait is how long a deployment waits for an offline server before it fails.
var placementWait = 5 * time.Minute

// bringsBack says whether Servera itself starts a service it had stopped with this deployment. Nothing
// else would start it once its server is back, so it waits for as long as that takes.
func bringsBack(dep Deployment) bool {
	if dep.Trigger == "rollback" {
		return dep.Source.PutBack == "" // the old data of a rebuild, not an old version a person chose
	}
	return slices.Contains([]string{"restore", "move-rollback", "rebuild", "failover"}, dep.Trigger)
}

// databaseWait is how long an app's deployment waits for the databases it references to go live.
const databaseWait = 10 * time.Minute

// waitForReferences holds an app's deployment while a service it references is itself on its way
// in the same environment:
//   - a database, always: a template, an import or "deploy all" starts an app and its database at
//     once, and an app that cannot reach its database on its first start crashes until its
//     deployment fails;
//   - another app deployed in the same change set (ADR 0056): web waits for the api whose address
//     it uses, so the two go live in that order. Apps that reference each other, directly or not,
//     do not wait for one another.
//
// A service that is live, failed or stopped is not waited for, and none longer than databaseWait.
func (d *deployer) waitForReferences(ctx context.Context, dep Deployment, sv Service) {
	if sv.Kind != "app" {
		return
	}
	vars, err := d.srv.store.ListVariables(ctx, dep.EnvironmentID, nil, true)
	if err != nil {
		return
	}
	others, err := d.srv.store.ListServices(ctx, sv.ProjectID)
	if err != nil {
		return
	}
	refs := serviceReferences(vars, others)
	inflight, err := d.srv.store.InFlightDeployments(ctx, dep.EnvironmentID)
	if err != nil {
		return
	}
	byID := map[uuid.UUID]Service{}
	for _, o := range others {
		byID[o.ID] = o
	}
	waitFor := map[uuid.UUID]string{}
	for id := range refs[sv.ID] {
		o, ok := byID[id]
		if !ok || id == sv.ID {
			continue
		}
		switch {
		case o.Kind == "database":
			waitFor[id] = o.Name
		case o.Kind == "app" && dep.ChangeSetID != nil:
			f, ok := inflight[id]
			if ok && f.ChangeSetID != nil && *f.ChangeSetID == *dep.ChangeSetID && !reaches(refs, id, sv.ID) {
				waitFor[id] = o.Name
			}
		}
	}
	if len(waitFor) == 0 {
		return
	}
	deadline := time.Now().Add(databaseWait)
	logged := false
	defer func() {
		if logged {
			_, _ = d.srv.store.SetProgressDetail(context.WithoutCancel(ctx), dep.ID, StatusBuilding, "")
		}
	}()
	for {
		inflight, err := d.srv.store.InFlightDeployments(ctx, dep.EnvironmentID)
		if err != nil {
			return
		}
		var pending []string
		for id, name := range waitFor {
			if f, ok := inflight[id]; ok && f.CreatedAt.Before(dep.CreatedAt.Add(time.Minute)) {
				pending = append(pending, name)
			}
		}
		if len(pending) == 0 {
			if logged {
				d.logf(dep.ID, "deploy", "%s is live", strings.Join(slices.Sorted(maps.Values(waitFor)), ", "))
			}
			return
		}
		if time.Now().After(deadline) {
			d.logf(dep.ID, "deploy", "Still waiting for %s after %s; starting anyway", strings.Join(pending, ", "), databaseWait)
			return
		}
		if !logged {
			sort.Strings(pending)
			d.logf(dep.ID, "deploy", "Waiting for %s to go live", strings.Join(pending, ", "))
			_, _ = d.srv.store.SetProgressDetail(ctx, dep.ID, StatusBuilding, waitingFor+strings.Join(pending, ", "))
			logged = true
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// serviceReferences maps each service to the services its own variables reference, by slug or name.
func serviceReferences(vars []Variable, svcs []Service) map[uuid.UUID]map[uuid.UUID]bool {
	byScope := servicesByScope(svcs)
	out := map[uuid.UUID]map[uuid.UUID]bool{}
	for _, v := range vars {
		if v.ServiceID == nil {
			continue
		}
		for _, m := range refRe.FindAllStringSubmatch(v.Value, -1) {
			if o, ok := byScope[strings.ToLower(refScope(m[1]))]; ok {
				if out[*v.ServiceID] == nil {
					out[*v.ServiceID] = map[uuid.UUID]bool{}
				}
				out[*v.ServiceID][o.ID] = true
			}
		}
	}
	return out
}

// reaches says whether from references to, directly or through other services.
func reaches(refs map[uuid.UUID]map[uuid.UUID]bool, from, to uuid.UUID) bool {
	seen := map[uuid.UUID]bool{}
	var walk func(uuid.UUID) bool
	walk = func(id uuid.UUID) bool {
		if id == to {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		for next := range refs[id] {
			if walk(next) {
				return true
			}
		}
		return false
	}
	return walk(from)
}

// fail ends a deployment that cannot go live, and tells about it. One that was cancelled or overtaken
// meanwhile did not fail: what broke off is its own end. Nor did one that breaks off because Servera
// stops: it keeps its status and goes on after the start. One whose server's agent restarted, as in an
// upgrade, starts over, once: its own build may be what brings the agent down.
func (d *deployer) fail(dep Deployment, err error) {
	d.mu.Lock()
	stops := d.ctx != nil && d.ctx.Err() != nil
	over := false
	if _, tried := d.again[dep.ID]; !stops && !tried && dep.Status == StatusBuilding && (errors.Is(err, errAgentRestarted) || errors.Is(err, ErrNodeOffline)) {
		d.again[dep.ID], over = true, true // process puts it back when it has let go of it
	}
	d.mu.Unlock()
	if stops || over {
		return
	}
	if noRoom(err) {
		// Whose write it was, and where, is for the log.
		d.logf(dep.ID, "deploy", "%s", err)
		d.srv.log.Warn("deployment found no room", "deployment", dep.ID, "err", err)
		err = errDiskFull
	}
	switch failed, dbErr := d.srv.store.FailDeployment(context.Background(), dep.ID, err.Error()); {
	case dbErr != nil:
		d.srv.log.Error("record a failed deployment", "deployment", dep.ID, "err", dbErr)
	case !failed:
		return
	}
	d.srv.reportStatus(dep, "failure", err.Error())
	d.srv.emitDeployment(dep, EventDeploymentFailed, err.Error())
	d.srv.log.Warn("deployment failed", "deployment", dep.ID, "err", err)
	d.logf(dep.ID, "deploy", "✖ %s", err)
	d.srv.hub.PushAll(context.Background())
}

// startOver puts a deployment back in the queue, unless it was cancelled or overtaken meanwhile.
func (d *deployer) startOver(dep Deployment) {
	queued, err := d.srv.store.Requeue(context.Background(), dep.ID)
	if err != nil {
		d.srv.log.Error("start a deployment over", "deployment", dep.ID, "err", err)
	} else if queued {
		d.logf(dep.ID, "deploy", "The server's agent restarted: starting over")
		d.kick()
	}
}

// errDiskFull is why a build, a pull or a start failed, whichever tool ran out of room. internal/words and
// the dashboard know the sentence.
var errDiskFull = errors.New("the server's disk is full. Make room on it, then deploy again")

// noRoom reports whether a deployment failed because its server's disk is full. What an app said of it
// itself stays its own words.
func noRoom(err error) bool {
	said, _, _ := strings.Cut(err.Error(), lastPrinted)
	return strings.Contains(strings.ToLower(said), "no space left on device")
}

const tooLong = "it was not ready to start within an hour"

// brokeOff says whether a deployment's time is over. A cancelled or overtaken one has its end already;
// one whose hour ran out has none yet, and fails with late: it would be building for ever.
func (d *deployer) brokeOff(ctx context.Context, dep Deployment, stream, late string) bool {
	switch {
	case ctx.Err() == nil:
		return false
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		d.fail(dep, errors.New(late))
	default:
		d.logf(dep.ID, stream, "Cancelled")
	}
	return true
}

// process takes a deployment from the queue to live or failed. slot is its place among the builds,
// which it gives back once its image is there.
func (d *deployer) process(parent context.Context, dep Deployment, slot *buildSlot) {
	ctx, cancel := context.WithCancel(parent)
	d.mu.Lock()
	d.running[dep.ID] = cancel
	d.mu.Unlock()
	defer func() {
		cancel()
		d.mu.Lock()
		delete(d.running, dep.ID)
		over := d.again[dep.ID]
		if over {
			d.again[dep.ID] = false
		} else {
			delete(d.again, dep.ID)
		}
		d.mu.Unlock()
		if over {
			d.startOver(dep)
		}
	}()

	if ids, err := d.srv.store.SupersedeQueued(ctx, dep); err == nil {
		for _, id := range ids {
			d.cancel(id)
			if old, err := d.srv.store.GetDeployment(ctx, id); err == nil {
				d.srv.reportStatus(old, "cancelled", "Superseded by a newer deployment")
			}
		}
	}
	sv, err := d.srv.store.GetService(ctx, dep.ServiceID)
	if err != nil {
		d.fail(dep, fmt.Errorf("service not found"))
		return
	}
	if sv.Kind == "bucket" {
		ctx, late := context.WithTimeout(ctx, 60*time.Minute)
		defer late()
		d.deployBucket(ctx, dep, sv)
		return
	}
	cfg := dep.Config.Defaults()

	nodeID, err := d.placeWaiting(ctx, dep, slot)
	if err != nil {
		d.fail(dep, err)
		return
	}
	dep.NodeID = &nodeID
	_ = d.srv.store.SetDeploymentNode(ctx, dep.ID, nodeID)
	// It waits for a place on a build server before its hour begins, before anybody hears that it is
	// built, and before its variables and its token are read: they are those of when the build begins.
	var builder *Node
	takeBuilder := func() bool {
		n, err := d.buildServer(ctx, dep, sv.ProjectID, nodeID)
		if err != nil {
			if !d.brokeOff(ctx, dep, "build", tooLong) {
				d.fail(dep, err)
			}
			return false
		}
		builder = &n
		return true
	}
	defer func() {
		if builder != nil {
			d.srv.leaveBuilder(*builder, dep.ID)
		}
	}()
	if dep.buildsElsewhere() && dep.Source.ReuseOf == "" && !takeBuilder() {
		return
	}
	whole := ctx
	var late context.CancelFunc
	anHour := func() { ctx, late = context.WithTimeout(whole, 60*time.Minute) }
	anHour()
	defer func() { late() }()
	d.srv.reportStatus(dep, "pending", "Building")
	d.srv.emitDeployment(dep, EventDeploymentStarted, "")

	env, warnings, err := d.srv.ResolvedEnv(ctx, sv.ProjectID, dep.EnvironmentID, dep.ServiceID, &dep.ID)
	if err != nil {
		d.fail(dep, fmt.Errorf("resolve variables: %w", err))
		return
	}
	if err := d.srv.recordVariables(ctx, dep); err != nil {
		d.logf(dep.ID, "build", "warning: could not record the variables this deployment uses: %v", err)
	}
	for _, w := range warnings {
		d.logf(dep.ID, "build", "warning: %s", w)
	}
	// Where the agent is older, the buckets' private name leads nowhere (ADR 0127).
	if usesStorageName(env) && !d.srv.hub.hasFeature(nodeID, protocol.FeatureStorageName) {
		d.fail(dep, errors.New("this server's agent is older than the buckets' private address (PRIVATE_ENDPOINT): update Servera on it (Settings → Updates → Update Servers), then deploy again"))
		return
	}
	own, err := d.srv.store.ownExtension(ctx, dep.ServiceID)
	if err != nil {
		d.fail(dep, err)
		return
	}
	if own != nil && !d.srv.hub.hasFeature(nodeID, protocol.FeatureExtensionName) {
		d.fail(dep, errOldForExtensions)
		return
	}
	portDefaulted := false
	if cfg.Networking.Port == 0 && sv.Kind == "app" {
		if _, ok := env["PORT"]; !ok {
			env["PORT"], portDefaulted = "8080", true
		}
	}

	// Build or resolve the image.
	sourceType := cfg.Source.Type
	if dep.Source.Upload != "" {
		sourceType = "upload"
	}
	if dep.Source.ReuseOf != "" {
		// A move runs the image of the deployment it moves, copied to this node (ADR 0031). When no
		// node can give the image, it is built again from that deployment's exact source.
		if d.reuseImage(ctx, &dep, nodeID) {
			sourceType = "reuse"
		} else if dep.buildsElsewhere() {
			late()
			ctx = whole // its hour begins again when it has a place
			if !takeBuilder() {
				return
			}
			anHour()
		}
	}
	// An agent from before the static builder would build the service as a Railpack app and
	// serve whatever it detects, not the chosen folder (ADR 0048). One on a build server is asked before it
	// gets the build (buildServersFor).
	if sourceType != "reuse" && cfg.Build.Builder == model.BuilderStatic && (builder == nil || builder.ID == nodeID) && !d.srv.hub.hasFeature(nodeID, protocol.FeatureStaticBuild) {
		d.fail(dep, errors.New("this server's agent is older than the static builder: update Servera on it (Settings → Updates → Update Servers), then deploy again"))
		return
	}
	// Not held any more after waiting for a server, and not yet by an image that has to be built again.
	if slices.Contains(buildingSources, sourceType) && builder == nil && !slot.take(ctx) {
		d.brokeOff(ctx, dep, "build", "no build place became free within an hour")
		return
	}
	switch sourceType {
	case "reuse":
		// The image is on this node; nothing to build.
	case "upload":
		image := fmt.Sprintf("servera/%s:%s", dep.ServiceID, dep.ID)
		req := protocol.BuildRequest{
			DeploymentID: dep.ID.String(), ArchiveID: dep.Source.Upload, ArchiveSHA256: dep.Source.UploadSHA256,
			// A workspace uploaded whole builds its app from the app's directory (ADR 0083).
			RootDir: cfg.Source.RootDir, Builder: cfg.Build.Builder, DockerfilePath: cfg.Build.DockerfilePath,
			BuildCommand: cfg.Build.BuildCommand, StartCommand: startText(cfg.Deploy), Env: env, Image: image,
			StaticDir: cfg.Build.StaticDir, SPAFallback: cfg.Build.SPAFallback,
			CacheID: dep.ServiceID.String(),
		}
		res, err := d.build(ctx, dep, nodeID, builder, req)
		if err != nil {
			if d.brokeOff(ctx, dep, "build", "the build did not finish within an hour") {
				return
			}
			d.fail(dep, err)
			return
		}
		dep.Image = res.Image
		if dep.Source.Message == "" {
			dep.Source.Message = firstNonEmpty(d.uploadName(ctx, dep), "Uploaded with servera up")
		}
		if !d.applyCodeConfig(ctx, &dep, &cfg, res.CodeConfig) {
			return
		}
		d.takeRelease(&dep, cfg, res)
	case model.SourceRepo:
		repoURL, _ := model.NormalizeRepoURL(cfg.Source.Repo)
		image := fmt.Sprintf("servera/%s:%s", dep.ServiceID, dep.ID)
		// GitHub's App or token, or a GitLab, Gitea or Forgejo connection's (ADR 0044).
		cred := d.srv.fetchCredential(ctx, d.srv.workspaceOfService(ctx, dep.ServiceID), cfg.Source.Repo)
		// Plain HTTP reaches the installation's own network: only through a Git server an
		// administrator connected and gave this workspace, never to an address a member typed.
		if strings.HasPrefix(repoURL, "http://") && cred.conn == nil {
			d.fail(dep, fmt.Errorf("cannot build %s: a plain http:// repository builds only from a Git server connected in Settings → Sources and given to this workspace", repoURL))
			return
		}
		req := protocol.BuildRequest{
			DeploymentID: dep.ID.String(), RepoURL: repoURL, Branch: cfg.Source.Branch, Commit: dep.Source.Commit,
			RootDir: cfg.Source.RootDir, Builder: cfg.Build.Builder, DockerfilePath: cfg.Build.DockerfilePath,
			BuildCommand: cfg.Build.BuildCommand, StartCommand: startText(cfg.Deploy), Env: env, Image: image,
			StaticDir: cfg.Build.StaticDir, SPAFallback: cfg.Build.SPAFallback,
			GitToken: cred.token, GitUser: cred.user,
			CacheID: dep.ServiceID.String(),
		}
		res, err := d.build(ctx, dep, nodeID, builder, req)
		if err != nil {
			if d.brokeOff(ctx, dep, "build", "the build did not finish within an hour") {
				return
			}
			d.fail(dep, err)
			return
		}
		dep.Image = res.Image
		login := dep.Source.AuthorLogin // from the push, when one started it
		if login == "" || dep.Source.Commit != res.Commit {
			login = githubLogin(res.AuthorEmail)
		}
		if login == "" {
			// A deploy by hand, or a commit from an address GitHub does not show: GitHub knows
			// whose account the commit's address belongs to.
			login = d.srv.commitAuthorLogin(ctx, d.srv.workspaceOfService(ctx, dep.ServiceID), cfg.Source.Repo, res.Commit)
		}
		dep.Source = DeploymentSource{Repo: cfg.Source.Repo, Branch: cfg.Source.Branch, Commit: res.Commit, Message: res.Message,
			AuthorName: res.AuthorName, AuthorLogin: login}
		if !d.applyCodeConfig(ctx, &dep, &cfg, res.CodeConfig) {
			return
		}
		d.takeRelease(&dep, cfg, res)
	case model.SourceImage, model.SourceHTTP:
		image := cfg.Source.Image
		if sourceType == model.SourceHTTP {
			image = requestImage
			if _, err := requestCommand(cfg.Source.Request, env); err != nil {
				d.fail(dep, err)
				return
			}
		}
		// Whatever wrote the config (the API, an import, servera.ts), another service's build never
		// runs here (ADR 0042).
		if err := mayRunImage(image, dep.ServiceID); err != nil {
			d.fail(dep, err)
			return
		}
		ref, pull := d.imageToRun(ctx, dep, sv, image)
		ref = model.NamedImage(ref) // agents before v0.1.0-rc.46 hand it to Docker as it is
		auth, cred := d.srv.pullAuthFor(ctx, d.srv.workspaceOfService(ctx, dep.ServiceID), ref)
		if cred != nil {
			d.logf(dep.ID, "build", "Signing in to %s as %s", cred.Registry, cred.Username)
		}
		var copies *protocol.ImageCopies
		if pull || strings.Contains(ref, "@") { // otherwise what the service runs already, or Servera's own
			if copies, err = d.srv.imageCopies(ctx, dep.ServiceID, dep.TriggeredBy, ref); err != nil {
				d.fail(dep, err)
				return
			}
		}
		var insp protocol.InspectImageResult
		if err := d.srv.hub.RequestOK(ctx, nodeID, protocol.RequestInspectImage, protocol.InspectImageRequest{Image: ref, ServiceID: dep.ServiceID.String(), Pull: pull, PullAuth: auth, Copies: copies},
			func(lines []protocol.LogLine) {
				for _, l := range lines {
					d.logf(dep.ID, "build", "%s", l.Line)
				}
			}, &insp); err != nil {
			if d.brokeOff(ctx, dep, "build", "the image could not be pulled within an hour") {
				return // superseded or cancelled: not the image's fault
			}
			d.fail(dep, fmt.Errorf("pull image: %w", err))
			return
		}
		// One exact image for every node, restart and move of this deployment (ADR 0029).
		dep.Image = pinImage(image, insp.Digest)
		if insp.Digest == "" || d.srv.localImage(ref) || builtImage(ref) {
			dep.Image = ref
		}
		_, digest := splitImage(dep.Image)
		dep.Source = DeploymentSource{Image: image, Digest: digest}
		switch {
		case digest == "":
			d.logf(dep.ID, "build", "Using image %s", image)
		case pull:
			d.logf(dep.ID, "build", "Using image %s, now %s", image, shortDigest(digest))
		default:
			d.logf(dep.ID, "build", "Using image %s at %s, as before", image, shortDigest(digest))
		}
		// Without a configured port or PORT variable, use the port the image exposes.
		if portDefaulted && len(insp.ExposedPorts) > 0 {
			env["PORT"] = strconv.Itoa(insp.ExposedPorts[0])
			d.logf(dep.ID, "build", "Image exposes port %d; routing traffic there (set a port in settings to override)", insp.ExposedPorts[0])
		}
		if err := d.keepImageData(ctx, dep, sv, cfg, nodeID, insp.Volumes); err != nil {
			d.fail(dep, fmt.Errorf("make a volume for the image's data: %w", err))
			return
		}
	case model.SourceCode:
		if !d.deployFunction(ctx, &dep, cfg, sv, nodeID) {
			return
		}
	default:
		d.fail(dep, errors.New("the service has no source; connect a repository or an image"))
		return
	}
	slot.release()
	// The image must open the database's data (ADR 0027). A deployment cancelled or superseded
	// meanwhile keeps that status: the check failing for it is not the image's fault.
	for _, check := range []func() error{
		// The settings are checked where they are saved; a railway.json or an older version brings its own.
		func() error { return d.srv.store.staysShared(ctx, sv, dep.EnvironmentID, cfg) },
		func() error { return d.checkPostgresImage(ctx, &dep, &cfg, sv, env, nodeID) },
		func() error { return d.checkRedisImage(ctx, &dep, &cfg, sv, nodeID) },
		func() error { return d.checkMySQLImage(ctx, &dep, &cfg, sv, nodeID) },
		func() error { return d.checkMongoImage(ctx, &dep, sv, nodeID) },
	} {
		if err := check(); err != nil {
			if d.brokeOff(ctx, dep, "build", tooLong) {
				return
			}
			d.fail(dep, err)
			return
		}
	}
	if err := d.srv.store.SetDeploymentBuilt(ctx, dep.ID, dep.Image, dep.Source); err != nil {
		d.fail(dep, err)
		return
	}
	if builtImage(dep.Image) {
		// The node that built (or received) the image holds it; a second node keeps a copy so it
		// survives the loss of this one (ADR 0031).
		if err := d.srv.store.RecordImage(ctx, dep.ID, nodeID, 0); err != nil {
			d.logf(dep.ID, "build", "warning: could not record where the image is: %v", err)
		}
		go d.srv.keepSpareImage(dep)
	}
	if own != nil {
		if err := d.srv.store.introduceExtension(ctx, own.ID, dep.ID, env); err != nil {
			d.fail(dep, err)
			return
		}
	}
	// Its arguments may name what an extension was just given.
	_, wrong := dep.startArgs(env)
	if wrong != nil {
		d.keepStartVariables(ctx, dep, env)
		_, wrong = dep.startArgs(env)
	}
	if wrong != nil {
		d.fail(dep, wrong)
		return
	}
	if err := d.srv.store.SetDeploymentEnv(ctx, dep.ID, env); err != nil {
		d.fail(dep, err)
		return
	}

	// Replicas of a stateless service go to different nodes when there are several (ADR 0031).
	if err := d.spreadReplicas(ctx, &dep, cfg, sv, nodeID, usesStorageName(env), own != nil); err != nil {
		if d.brokeOff(ctx, dep, "deploy", tooLong) {
			return
		}
		d.logf(dep.ID, "deploy", "warning: replicas stay on this server: %v", err)
	}

	// An app whose databases are being deployed with it waits for them: its first start (and its
	// pre-deploy command) needs them.
	d.waitForReferences(ctx, dep, sv)

	// Check the deployment was not superseded or cancelled while building or waiting.
	if cur, err := d.srv.store.GetDeployment(ctx, dep.ID); err != nil || cur.Status != StatusBuilding {
		return
	}

	if command, ofProcfile := beforeStart(dep, cfg); command != "" {
		if ofProcfile {
			d.logf(dep.ID, "deploy", "Running pre-deploy command from the Procfile: %s", command)
		} else {
			d.logf(dep.ID, "deploy", "Running pre-deploy command: %s", command)
		}
		var res protocol.ExecResult
		printed := newTailBuffer(cronOutputMax)
		defer d.srv.bringEnvironment(ctx, nodeID, dep.EnvironmentID)() // until its own containers are there
		auth, _ := d.srv.pullAuthFor(ctx, d.srv.workspaceOfService(ctx, dep.ServiceID), dep.Image)
		err := d.srv.hub.RequestOK(ctx, nodeID, protocol.RequestExec, protocol.ExecRequest{
			Name: d.srv.oneOffName("srv-predeploy-", nodeID, dep), Image: dep.Image, ServiceID: dep.ServiceID.String(), PullAuth: auth, Command: []string{command},
			Env: env, Network: networkName(dep.EnvironmentID), Subnet: d.srv.envSubnet(ctx, nodeID, dep.EnvironmentID), Timeout: 1800, MemoryMB: cfg.Deploy.Resources.MemoryMB, CPUs: cfg.Deploy.Resources.CPUs,
			User: cfg.Deploy.User, WorkingDir: cfg.Deploy.WorkingDir, ShmSizeMB: cfg.Deploy.ShmSizeMB,
		}, func(lines []protocol.LogLine) {
			out := make([]LogLine, len(lines))
			for i, l := range lines {
				out[i] = LogLine{TS: l.TS, Stream: "deploy", Line: l.Line}
				printed.WriteLine(l.Line)
			}
			_ = d.srv.store.AppendLogs(context.Background(), dep.ID, "deploy", out)
		}, &res)
		if err == nil && res.ExitCode != 0 {
			err = errors.New("pre-deploy command " + commandFailure(res.ExitCode, printed))
		}
		if err != nil {
			d.fail(dep, err)
			return
		}
	}

	if cfg.Deploy.CronSchedule != "" {
		// Cron services have no long-running container: the image is ready for the scheduler.
		if err := d.srv.store.ActivateDeployment(ctx, dep); err != nil {
			if !errors.Is(err, errOver) && !errors.Is(err, errSuperseded) {
				d.fail(dep, err)
			}
			return // cancelled or overtaken: its schedule is not active
		}
		d.srv.announceEnvironment(ctx, nodeID, dep.EnvironmentID)
		if byHand, err := d.srv.store.RunsOnlyByHand(ctx, dep.ID); err == nil && byHand {
			d.logf(dep.ID, "deploy", "In a preview the request is not sent on its schedule, only with Run Now")
		} else {
			d.logf(dep.ID, "deploy", "Cron schedule %q is active", cfg.Deploy.CronSchedule)
		}
		d.srv.reportStatus(dep, "success", "Deployed")
		d.srv.emitDeployment(dep, EventDeploymentSucceeded, "")
		return
	}

	// A database's standby moves to a new image or settings before the database (ADR 0032).
	if err := d.standbyFirst(ctx, dep, sv, nodeID); err != nil {
		if d.brokeOff(ctx, dep, "deploy", tooLong) {
			return
		}
		d.fail(dep, err)
		return
	}
	if cur, err := d.srv.store.GetDeployment(ctx, dep.ID); err != nil || cur.Status != StatusBuilding {
		return // superseded or cancelled while the standby moved
	}

	// An older deployment still starting its containers gives way: the newest request wins, and
	// two deployments never start at once.
	overtaken, _ := d.srv.store.SupersedeDeploying(ctx, dep)
	for _, id := range overtaken {
		d.logf(id, "deploy", "Superseded by a newer deployment")
	}
	// The old deployment of a service with a volume must stop before the new one starts: two
	// database processes must never open the same data directory. The new deployment is not
	// "deploying" (and so not in any node's desired state) until the old one is gone.
	vols, err := d.srv.store.ServiceVolumes(ctx, dep.ServiceID, dep.EnvironmentID)
	if err != nil {
		d.fail(dep, err)
		return
	}
	// One that was shared with the service in the moment this deployment was placed: without its folder it would
	// run and write beside it.
	if i := slices.IndexFunc(vols, func(v Volume) bool { return !v.mountedBy(dep) && !v.since.After(dep.CreatedAt) }); i >= 0 {
		d.fail(dep, fmt.Errorf("the volume %s was added while this deployment began, and is on another server: deploy again", vols[i].Name))
		return
	}
	if len(mounted(vols, dep)) > 0 {
		if err := d.stopPrevious(ctx, dep, overtaken); err != nil {
			d.fail(dep, err)
			return
		}
	}
	if err := d.srv.store.SetDeploymentStatus(ctx, dep.ID, StatusDeploying, "starting containers"); err != nil {
		d.fail(dep, err)
		return
	}
	d.logf(dep.ID, "deploy", "Starting %s", plural(max(cfg.Deploy.Replicas, 1), "container"))
	if len(dep.ReplicaNodes) > 0 {
		d.srv.hub.PushAll(ctx) // replicas on several nodes, whose address holders all change
	} else {
		d.srv.hub.Push(ctx, nodeID)
	}
	dep.Status = StatusDeploying
	d.watch(parent, dep)
}

// restorePrevious runs the last deployment that was live again when a deployment of a service with
// a volume fails: that deployment stopped the previous one before it started (two processes must
// never open one data directory), so without this the database would stay down until someone
// acts. The restore is a new deployment of the previous one's image and settings, with trigger
// "restore"; the data was never touched. A failed restore is not restored again, a rebuild's
// switch restores itself, and a newer deployment the person started takes precedence.
func (d *deployer) restorePrevious(ctx context.Context, failed Deployment) {
	if failed.Trigger == "restore" || failed.Trigger == "rebuild" {
		return
	}
	if vols, _ := d.srv.store.MountedVolumes(ctx, failed); len(vols) == 0 {
		return // without a volume the previous deployment kept running
	}
	prev, err := d.srv.store.RestorableDeployment(ctx, failed)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			d.logf(failed.ID, "deploy", "warning: could not look for the previous deployment to restore: %v", err)
		}
		return
	}
	r := Deployment{ServiceID: prev.ServiceID, EnvironmentID: prev.EnvironmentID, Trigger: "restore", Config: prev.Config,
		Source: sameImageSource(prev), // its own image: building it again would keep the service down meanwhile
		NodeID: prev.NodeID}
	if err := d.srv.store.CreateDeployment(ctx, &r); err != nil {
		d.logf(failed.ID, "deploy", "warning: could not restore the previous deployment: %v", err)
		return
	}
	_ = d.srv.store.SetDeploymentSettings(ctx, r.ID, prev.Settings)
	d.logf(failed.ID, "deploy", "Restoring the previous deployment (%s), unchanged, so the service keeps running", compactID(prev.ID)[:8])
	d.logf(r.ID, "build", "Restoring %s after %s failed", compactID(prev.ID)[:8], compactID(failed.ID)[:8])
	d.srv.emitDeployment(failed, EventDeploymentRestored, "the previous deployment is being restored")
	d.kick()
}

// appendContainerLogs copies the last lines of a failed deployment's containers into its
// deploy log, so the reason is visible after the containers are removed.
func (d *deployer) appendContainerLogs(ctx context.Context, dep Deployment) []string {
	if dep.NodeID == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var lines []LogLine
	var raw []string
	for _, node := range dep.Nodes() { // replicas may run on several nodes (ADR 0031)
		_, _ = d.srv.hub.Request(ctx, node, protocol.RequestLogs, protocol.LogsRequest{DeploymentID: dep.ID.String(), Tail: 40},
			func(ls []protocol.LogLine) {
				for _, l := range ls {
					lines = append(lines, LogLine{TS: l.TS, Stream: "deploy", Line: "  │ " + l.Line})
					raw = append(raw, l.Line)
				}
			})
	}
	if len(lines) > 0 {
		d.logf(dep.ID, "deploy", "Last output of the container:")
		_ = d.srv.store.AppendLogs(context.Background(), dep.ID, "deploy", lines)
	}
	return raw
}

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	// errorWordRe: words a line that says why a program stopped usually has.
	// ModuleNotFoundError and NullPointerException count, as words of their own do.
	errorWordRe = regexp.MustCompile(`(?i)(errors?|exception)\b|\b(err|panic|panicked|fatal|refused|denied|not found|no such|does not exist|cannot|can't|could not|failed|missing|invalid|unable|undefined|timed? ?out|eaddrinuse|econn\w*)\b`)
	// aroundErrorRe: lines that have such a word and do not say why: the code that throws, the steps
	// of a trace, and what the tool that started the program adds.
	aroundErrorRe = regexp.MustCompile("(?i)^(throw |raise |at |file \"|note: |goroutine |make(\\[\\d+\\])?: \\*\\*\\*|(elifecycle\\s+|error:? |lifecycle )*(command|script) .*(failed|exited))")
	// propertyRe: a property Node prints under an error ("input: 'undefined'", "errno: -111,"), which
	// can hold such a word and never says why. One that names an error itself is kept.
	propertyRe   = regexp.MustCompile(`^\[?[A-Za-z_$][\w$]*\]?: ('.*'|".*"|` + "`.*`" + `|-?\d+|undefined|null|true|false|\[.*|\{.*)[,\s}\]]*$`)
	tellingKeyRe = regexp.MustCompile(`(?i)^\[?(\w*error|err|message|msg|reason|cause|detail|fatal|panic)\]?:`)
	npmPrefixRe  = regexp.MustCompile(`(?i)^npm (err!|error)\s*`)
	lineTimeRe   = regexp.MustCompile(`^\[?\d{4}[-/]\d\d[-/]\d\d[T ]\d\d:\d\d(:\d\d)?[\d.,]*( ?(Z|[+-]\d\d:?\d\d))?\]?\s+`)
)

// tellingLine is the line of a program's last output that most likely says why it stopped: the
// last one with an error word, else the last one with any words. Its time and colours are removed, a
// structured one gives its message, and it is cut to a line's worth, so it can stand in the
// failure's message.
func tellingLine(lines []string) string {
	pick, rest, last := "", "", ""
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(strings.ReplaceAll(ansiRe.ReplaceAllString(lines[i], ""), "\t", " "))
		l = lineTimeRe.ReplaceAllString(l, "")
		l, wrong := structuredMessage(npmPrefixRe.ReplaceAllString(l, ""))
		if !strings.ContainsFunc(l, unicode.IsLetter) || propertyRe.MatchString(l) && !tellingKeyRe.MatchString(l) {
			continue
		}
		if (wrong || errorWordRe.MatchString(l)) && !aroundErrorRe.MatchString(l) {
			pick = strings.TrimPrefix(l, "[cause]: ")
			// "panicked at src/main.rs:2:5:" says what in its next line.
			if strings.HasSuffix(pick, ":") && rest != "" {
				pick += " " + rest
			}
			break
		}
		rest = l
		if last == "" {
			last = l
		}
	}
	pick = firstNonEmpty(pick, last)
	if r := []rune(pick); len(r) > 200 {
		pick = string(r[:199]) + "…"
	}
	return pick
}

// lastPrinted stands before a program's own words in what is said of its end; the dashboard and the
// apps read them out of it.
const lastPrinted = "; it last printed: "

// commandFailure says how a command ended and, when its output tells, why.
func commandFailure(code int, out *tailBuffer) string {
	how := fmt.Sprintf("exited with code %d", code)
	if why := tellingLine(out.last(40)); why != "" {
		how += lastPrinted + why
	}
	return how
}

// structuredMessage is what a line of a JSON log says, and whether it is an error's; another line is
// itself.
func structuredMessage(line string) (message string, wrong bool) {
	var o struct{ Level, Msg, Message, Error, Err any }
	if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &o) != nil {
		return line, false
	}
	text := func(vs ...any) string {
		for _, v := range vs {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	say, why := text(o.Msg, o.Message), text(o.Error, o.Err)
	if say != "" && why != "" && !strings.Contains(say, why) {
		say += ": " + why
	}
	if say = firstNonEmpty(say, why); say == "" {
		return line, false
	}
	return say, slices.Contains([]string{"error", "fatal", "panic", "critical"}, strings.ToLower(text(o.Level)))
}

// stopPrevious marks the currently active deployment removed and waits until its
// containers, and those of the overtaken deployments that were still starting, are gone from
// the node.
func (d *deployer) stopPrevious(ctx context.Context, dep Deployment, overtaken []uuid.UUID) error {
	wait := slices.Clone(overtaken)
	prev, err := d.srv.store.ActiveDeployment(ctx, dep.ServiceID, dep.EnvironmentID)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return err
	default:
		d.logf(dep.ID, "deploy", "Stopping the previous deployment (the service has a volume)")
		if err := d.srv.store.SetDeploymentStatus(ctx, prev.ID, StatusRemoved, "replaced by a newer deployment"); err != nil {
			return err
		}
		// Remove the drain window for this deployment: it must stop now.
		_, _ = d.srv.store.db.Exec(ctx, `UPDATE deployments SET finished_at=now() - interval '1 hour' WHERE id=$1`, prev.ID)
		wait = append(wait, prev.ID)
	}
	if len(wait) == 0 {
		return nil
	}
	d.srv.hub.PushAll(ctx)
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		running := false
		for _, id := range wait {
			if len(d.srv.hub.WorkloadStatuses(id)) > 0 {
				running = true
			}
		}
		if !running {
			return nil
		}
		time.Sleep(time.Second)
	}
	return errors.New("the previous deployment did not stop within 2 minutes")
}

// checkLine says in the deployment's log what its running containers are waited for. The dashboard
// tells the time they took to start from the time they took to be ready by this line.
func checkLine(cfg model.DeployConfig) string {
	switch {
	case cfg.HealthcheckPath != "":
		return "Checking " + cfg.HealthcheckPath
	case cfg.HealthcheckCommand != "":
		return "Checking with the health command"
	}
	return "Checking that it is ready"
}

// runningSince says whether all the containers a deployment wants run, and when the last of them
// started. That time is the node's, whose clock may be off, so it is kept between the deployment's
// start and now.
func runningSince(statuses []protocol.WorkloadStatus, want int, begun *time.Time) (at time.Time, all bool) {
	n := 0
	for _, w := range statuses {
		if w.StartedAt.IsZero() || w.State == protocol.StateFailed || w.State == protocol.StateExited {
			continue
		}
		n++
		if w.StartedAt.After(at) {
			at = w.StartedAt
		}
	}
	if begun != nil && at.Before(*begun) {
		at = *begun
	}
	if now := time.Now(); at.After(now) {
		at = now
	}
	return at, n >= want
}

// watch waits for a deploying deployment's containers to become healthy, then switches
// traffic. It returns when the deployment is active, failed or superseded.
func (d *deployer) watch(ctx context.Context, dep Deployment) {
	cfg := dep.Config.Defaults()
	// The node gives its check this long and then says what it found; the minute on top is for one that
	// says nothing. It counts from when the containers run, as the node's does.
	timeout := time.Duration(cfg.Deploy.HealthcheckTimeout+60) * time.Second
	deadline := time.Now().Add(timeout)
	want := max(cfg.Deploy.Replicas, 1)
	if vols, _ := d.srv.store.MountedVolumes(ctx, dep); len(vols) > 0 {
		want = 1
	}
	lastDetail, checking := "", false
	var first firstVisit
	if whom, ok := strings.CutPrefix(dep.StatusDetail, waitingFor); ok {
		first.waits = whom // said before Servera restarted
	}
	for {
		cur, err := d.srv.store.GetDeployment(ctx, dep.ID)
		if err != nil && !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
			time.Sleep(time.Second) // the database is away: nobody else would bring this one to its end
			continue
		}
		if err != nil || cur.Status != StatusDeploying {
			return
		}
		statuses := d.srv.hub.WorkloadStatuses(dep.ID)
		if at, all := runningSince(statuses, want, cur.StartedAt); all && !checking {
			checking = true
			deadline = at.Add(timeout)
			_ = d.srv.store.AppendLogs(ctx, dep.ID, "deploy", []LogLine{{TS: at, Stream: "deploy", Line: checkLine(cfg.Deploy)}})
		}
		healthy, failed, detail := 0, false, ""
		for _, w := range statuses {
			switch w.State {
			case protocol.StateHealthy, protocol.StateIdle: // idle: a serverless instance that answered, then paused
				healthy++
			case protocol.StateStarting:
				// A container that keeps crashing while it starts will not become healthy.
				if w.Restarts >= 3 && w.ExitCode == 0 && !w.OOMKilled {
					failed, detail = true, "container exited with code 0" // it did what it does, and ended
				} else if w.Restarts >= 3 {
					failed = true
					detail = fmt.Sprintf("the container crashed %d times while starting; check the deploy logs", w.Restarts)
				} else {
					detail = w.Detail
				}
			case protocol.StateFailed, protocol.StateExited:
				failed = true
				detail = firstNonEmpty(w.Detail, fmt.Sprintf("container exited with code %d", w.ExitCode))
				if w.OOMKilled {
					detail = "container was killed: out of memory"
				}
			default:
				detail = w.Detail
			}
		}
		if detail != "" && detail != lastDetail && detail != "starting" {
			d.logf(dep.ID, "deploy", "%s", detail)
			lastDetail = detail
			if !failed {
				_, _ = d.srv.store.SetProgressDetail(ctx, dep.ID, StatusDeploying, detail)
			}
		}
		switch {
		case failed:
			// The failure says why in the app's own words when its output does: the line people
			// otherwise dig out of the logs (a refused connection, a missing variable).
			if why := tellingLine(d.appendContainerLogs(ctx, cur)); why != "" && !strings.Contains(detail, why) {
				detail = strings.TrimSuffix(detail, "; check the deploy logs") + lastPrinted + why
			}
			d.fail(cur, fmt.Errorf("deployment failed: %s", detail))
			d.restorePrevious(ctx, cur)
			return
		case healthy >= want && !first.over:
			// The pages people open, before anybody is sent there (ADR 0105). Then everything again: it
			// took a moment.
			if !d.visit(ctx, cur, &first) {
				return
			}
			deadline = time.Now().Add(timeout)
			continue
		case healthy >= want:
			defer d.sendVisitors(ctx, cur)()
			if err := d.srv.store.ActivateDeployment(ctx, cur); err != nil {
				if errors.Is(err, errSuperseded) {
					d.logf(dep.ID, "deploy", "Superseded by a newer deployment")
					d.srv.reportStatus(cur, "cancelled", "Superseded by a newer deployment")
					d.srv.hub.PushAll(ctx)
					return
				}
				if errors.Is(err, errOver) {
					return
				}
				d.fail(cur, err)
				return
			}
			d.logf(dep.ID, "deploy", "✔ Deployment is live")
			go d.srv.ensureExtensions(cur) // a Postgres database's declared extensions (ADR 0027)
			go func() {
				ctx := context.WithoutCancel(ctx)
				d.srv.autoDomain(ctx, cur)
				d.lookForSecrets(ctx, cur.ID)
			}()
			d.srv.reportStatus(cur, "success", "Deployed")
			d.srv.emitDeployment(cur, EventDeploymentSucceeded, "")
			d.srv.hub.PushAll(ctx)
			go func() {
				// Stop the previous deployment once its overlap is over (ADR 0060).
				time.Sleep(time.Duration(cfg.Deploy.Overlap()+2) * time.Second)
				d.srv.hub.PushAll(context.Background())
			}()
			return
		case time.Now().After(deadline):
			why := "deployment did not become healthy in time"
			if lastDetail != "" {
				why = "deployment failed: not healthy before timeout: " + lastDetail
			}
			d.fail(cur, errors.New(why))
			d.restorePrevious(ctx, cur)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// switchLimit is how long a deployment waits to be called live for the servers to say that they serve it. One
// that is busy starting something else says so late, and holds nobody up.
const switchLimit = 10 * time.Second

// sendVisitors gives a deployment that passed its checks the service's addresses and waits until the
// servers that hold them have taken it: "Live" beside an Open that still shows the version before looks
// like a deploy that did not work. What it returns ends the switch, whichever way it went.
func (d *deployer) sendVisitors(ctx context.Context, dep Deployment) (end func()) {
	d.mu.Lock()
	d.switching[dep.ID] = true
	d.mu.Unlock()
	d.srv.hub.PushAll(ctx)
	for until := time.Now().Add(switchLimit); time.Now().Before(until) && ctx.Err() == nil && !d.srv.hub.serves(dep.ServiceID, dep.EnvironmentID); {
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return func() {
		d.mu.Lock()
		delete(d.switching, dep.ID)
		d.mu.Unlock()
	}
}

// asServed is how the servers treat the deployments: one that visitors are being sent to is live, and what it
// takes over from is not any more. One that got its end meanwhile (cancelled, overtaken) has no visitors.
func (d *deployer) asServed(deps []Deployment) []Deployment {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range deps {
		if !d.switching[deps[i].ID] || deps[i].Status != StatusDeploying {
			continue
		}
		for j := range deps {
			if deps[j].ServiceID == deps[i].ServiceID && deps[j].EnvironmentID == deps[i].EnvironmentID && slices.Contains(currentStatuses(), deps[j].Status) {
				deps[j].Status = StatusRemoved
			}
		}
		deps[i].Status = StatusActive
	}
	return deps
}

// onNodeStatus reacts to a node's reported workload states: an active deployment whose
// containers stopped is marked crashed (and back to active when it recovers).
func (s *Server) onNodeStatus(nodeID uuid.UUID, st protocol.NodeStatus) {
	ctx := context.Background()
	s.lastReqs.note(st.LastRequests)
	byDep := map[string][]protocol.WorkloadStatus{}
	for _, w := range st.Workloads {
		byDep[w.DeploymentID] = append(byDep[w.DeploymentID], w)
	}
	for depID, ws := range byDep {
		id, err := uuid.Parse(depID)
		if err != nil {
			continue
		}
		crashed := true
		for _, w := range ws {
			// A serverless function's paused instance is idle, not down (ADR 0067).
			if w.State == protocol.StateHealthy || w.State == protocol.StateStarting || w.State == protocol.StateIdle {
				crashed = false
			}
		}
		rows, err := s.store.db.Query(ctx, `UPDATE deployments SET status=CASE WHEN $2 THEN 'crashed' ELSE 'active' END,
			status_detail=CASE WHEN $2 THEN $3 ELSE '' END, updated_at=now()
			WHERE id=$1 AND ((status='active' AND $2) OR (status='crashed' AND NOT $2)) RETURNING `+deploymentCols, id, crashed, storable(crashDetail(ws)))
		if err != nil {
			s.log.Error("update deployment health", "err", err)
			continue
		}
		changed, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Deployment, error) { return scanDeployment(r) })
		if err != nil {
			s.log.Error("update deployment health", "err", err)
			continue
		}
		for _, d := range changed {
			if crashed {
				s.emitDeployment(d, EventDeploymentCrashed, crashDetail(ws))
				if slices.ContainsFunc(ws, func(w protocol.WorkloadStatus) bool { return w.OOMKilled }) {
					s.emitDeployment(d, EventDeploymentOOMKilled, crashDetail(ws))
				}
			} else {
				s.emitDeployment(d, EventDeploymentRecovered, "")
			}
		}
	}
}

func crashDetail(ws []protocol.WorkloadStatus) string {
	for _, w := range ws {
		if w.OOMKilled {
			return "out of memory"
		}
		if w.State == protocol.StateExited || w.State == protocol.StateFailed {
			return firstNonEmpty(w.Detail, fmt.Sprintf("exited with code %d", w.ExitCode))
		}
		if w.State == protocol.StateUnresponsive {
			return firstNonEmpty(w.Detail, "not responding to its health check")
		}
	}
	return ""
}

// errNoNodeOnline: placement failed only because the servers that could run the service are
// offline right now.
var errNoNodeOnline = errors.New("server offline")

// placeService returns the node a service instance runs on. Stateful services stay on
// the node that holds their volume; others keep their node, or go to the least-loaded
// online node. Services that share a volume all go to its node, from the first deployment that mounts it on:
// made is when the one to place was made.
func (s *Server) placeService(ctx context.Context, serviceID, envID uuid.UUID, made time.Time) (uuid.UUID, error) {
	inst, err := s.store.GetInstance(ctx, serviceID, envID)
	if err != nil {
		return uuid.Nil, err
	}
	vols, err := s.store.ServiceVolumes(ctx, serviceID, envID)
	if err != nil {
		return uuid.Nil, err
	}
	vols = slices.DeleteFunc(vols, func(v Volume) bool { return v.since.After(made) })
	claim := func(node uuid.UUID) (uuid.UUID, error) {
		node, err := s.store.claimVolumes(ctx, serviceID, envID, node, made, s.hub.OnlineNodes())
		if err == nil && !s.hub.Online(node) {
			err = fmt.Errorf("%w: the server holding this service's volume is offline", errNoNodeOnline)
		}
		if err != nil {
			return uuid.Nil, err
		}
		return node, nil
	}
	for _, v := range vols {
		if v.NodeID != nil {
			return claim(*v.NodeID)
		}
	}
	// A function runs only where the agent knows functions (ADR 0067); other servers are its last
	// resort, where its deployment says to upgrade them.
	need := ""
	if inst.Config.Source.Type == model.SourceCode {
		need = protocol.FeatureFunctions
	} else if e, err := s.store.ownExtension(ctx, serviceID); err != nil {
		return uuid.Nil, err
	} else if e != nil {
		need = protocol.FeatureExtensionName // where it reaches Servera (ADR 0129)
	}
	var node uuid.UUID
	// A service moved to a server behind a router stays there (ADR 0085): it was put there for that
	// machine, and the public servers may not have the room. While it is away, its deployment waits.
	if inst.NodeID != nil {
		if home, err := s.store.GetNode(ctx, *inst.NodeID); err == nil && !home.Public {
			if !s.hub.Online(home.ID) {
				return uuid.Nil, fmt.Errorf("%w: %s, the server this service runs on, is offline (it has no public address, so the service does not move)", errNoNodeOnline, home.Name)
			}
			node = home.ID
		}
	}
	if node != uuid.Nil {
		// placed above
	} else if inst.NodeID != nil && s.hub.Online(*inst.NodeID) && (need == "" || s.hub.hasFeature(*inst.NodeID, need)) {
		node = *inst.NodeID // stays where it is, even on a cordoned node
	} else {
		var err error
		if node, err = s.pickNodeWith(ctx, need); err != nil {
			return uuid.Nil, fmt.Errorf("%w: no server that takes new services is online to run this deployment", errNoNodeOnline)
		}
	}
	if len(vols) > 0 {
		return claim(node)
	}
	if err := s.store.SetInstanceNode(ctx, serviceID, envID, node); err != nil {
		return uuid.Nil, err
	}
	return node, nil
}

func (s *Server) leastLoaded(nodes []uuid.UUID) uuid.UUID {
	best, bestFree := nodes[0], -1.0
	for _, n := range nodes {
		st, ok := s.hub.NodeStatus(n)
		if !ok {
			continue
		}
		var used uint64
		for _, w := range st.Workloads {
			used += w.MemoryBytes
		}
		free := float64(st.Capacity.MemoryBytes) - float64(used)
		if free > bestFree {
			best, bestFree = n, free
		}
	}
	return best
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// ---- scheduler: cron services and backups ------------------------------------------------

// cameDue says a schedule came due after one time and by another. One that matches no date, such as
// 30 February, never does: the parser answers the zero time for it, which is before every time.
func cameDue(sch cron.Schedule, after, by time.Time) bool {
	next := sch.Next(after)
	return !next.IsZero() && !next.After(by)
}

func (s *Server) runScheduler(ctx context.Context) {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	// Schedules are in UTC, as on Railway, whatever the server's time zone.
	var last time.Time
	if s.waitFor(ctx, func(ctx context.Context) (ok bool) {
		var err error
		if last, err = s.schedule.from(ctx, s.store, time.Now().UTC().Truncate(time.Minute)); err != nil {
			s.log.Warn("scheduler: read where it was; trying again", "err", err)
		}
		return err == nil
	}) != nil {
		return
	}
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now().UTC().Truncate(time.Minute)
		if !now.After(last) || s.held() {
			continue // what comes due while the home moves runs right after, here or there
		}
		if err := s.schedule.goOn(ctx, s.store, now); err != nil {
			s.log.Error("scheduler", "err", err)
			continue
		}
		prev := last
		last = now
		go s.tendHomeMove(ctx)
		insts, err := s.store.ScheduledInstances(ctx)
		if err != nil {
			s.log.Error("scheduler", "err", err)
			continue
		}
		due := func(expr string) bool {
			sch, err := parser.Parse(expr)
			return err == nil && cameDue(sch, prev, now)
		}
		for _, si := range insts {
			if si.Config.Backup.Schedule != "" && due(si.Config.Backup.Schedule) {
				go s.scheduledBackup(context.Background(), si)
			}
		}
		crons, err := s.store.ActiveCrons(ctx)
		if err != nil {
			s.log.Error("scheduler", "err", err)
		}
		for _, d := range crons {
			if due(d.Config.Deploy.CronSchedule) {
				go s.runCron(context.Background(), d.ServiceID, d.EnvironmentID, cronBySchedule, nil)
			}
		}
		go s.pruneBackups(context.Background())
		go s.durabilityTick(context.Background())
		go s.censusTick(context.Background())
		go s.prunePlans(context.Background())
		if now.Minute() == 23 {
			go s.pruneUploads(context.Background())
		}
		if now.Minute() == 47 {
			go s.scheduleDrills(context.Background())
		}
	}
}

// oneOffName is what the container of a pre-deploy command or a cron run is called: the same for every
// deployment of a service in an environment, so that the agent sees one that an earlier deployment left
// running. An older agent ends what has the name, so there it is the deployment's own.
func (s *Server) oneOffName(prefix string, nodeID uuid.UUID, dep Deployment) string {
	if s.hub.hasFeature(nodeID, protocol.FeatureExecWaits) {
		return prefix + compactID(dep.ServiceID) + "-" + compactID(dep.EnvironmentID)
	}
	return prefix + compactID(dep.ID)
}

// runCron runs a cron service's container once, as Railway does: its start command, or the
// image's own command when there is none; with the service's volumes; and never twice at once (a
// run that comes due while the last one still runs is skipped, not started over it). Each run is
// recorded with how it ended and the end of its output (ADR 0055); a failed one is an alert.
func (s *Server) runCron(ctx context.Context, serviceID, envID uuid.UUID, trigger string, by *uuid.UUID) {
	key := cronKey(serviceID, envID)
	dep, err := s.store.ActiveDeployment(ctx, serviceID, envID)
	if err != nil || dep.NodeID == nil {
		return
	}
	out := newTailBuffer(cronOutputMax)
	job, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	if _, busy := s.cronRunning.LoadOrStore(key, &cronJob{out: out, stop: stop}); busy {
		_ = s.store.AppendLogs(ctx, dep.ID, "deploy", []LogLine{{TS: time.Now(), Stream: "deploy", Line: "Cron run skipped: the previous run is still running"}})
		_, _ = s.store.StartCronRun(ctx, CronRun{ServiceID: serviceID, EnvironmentID: envID, DeploymentID: &dep.ID,
			Trigger: trigger, TriggeredBy: by, Status: cronSkipped, Detail: "the previous run was still running"})
		return
	}
	defer s.cronRunning.Delete(key)
	run, err := s.store.StartCronRun(ctx, CronRun{ServiceID: serviceID, EnvironmentID: envID, DeploymentID: &dep.ID,
		Trigger: trigger, TriggeredBy: by, Status: cronRunning})
	if err != nil {
		s.log.Error("record cron run", "err", err)
	}
	finish := func(status string, code *int, detail string) {
		if run.ID == uuid.Nil {
			return
		}
		run.Status, run.ExitCode, run.Detail, run.Output = status, code, detail, out.String()
		if err := s.store.FinishCronRun(context.Background(), run); err != nil {
			s.log.Error("record cron run", "err", err)
		}
		if status == cronFailed {
			s.emitCronFailed(run)
		}
	}
	env, err := s.store.DeploymentEnv(ctx, dep.ID)
	if err != nil {
		finish(cronFailed, nil, "its variables could not be read: "+err.Error())
		return
	}
	cfg := dep.Config.Defaults()
	var cmd []string // empty: the image's entrypoint and command
	if cfg.Deploy.StartCommand != "" {
		cmd = []string{cfg.Deploy.StartCommand}
	}
	args, _ := dep.startArgs(env) // checked when it was deployed
	cmd, args = argsFor(cmd, args, s.hub.hasFeature(*dep.NodeID, protocol.FeatureStartArgs))
	var answer *answerLog // nil: the log has all that the run prints
	if dep.sendsRequest() {
		answer = &answerLog{left: cronOutputMax}
		send, err := requestCommand(cfg.Source.Request, env)
		if err != nil {
			finish(cronFailed, nil, err.Error())
			return
		}
		cmd = []string{send}
	}
	var mounts []protocol.Mount
	if vols, err := s.store.MountedVolumes(ctx, dep); err == nil {
		for _, v := range vols {
			mounts = append(mounts, protocol.Mount{Volume: v.DockerName(), Path: v.MountPath})
		}
	}
	s.store.AppendLogs(ctx, dep.ID, "deploy", []LogLine{{TS: time.Now(), Stream: "deploy", Line: "Cron run started"}}) //nolint:errcheck
	var res protocol.ExecResult
	auth, _ := s.pullAuthFor(ctx, s.workspaceOfService(ctx, dep.ServiceID), dep.Image)
	req := protocol.ExecRequest{
		Name: s.oneOffName("srv-cron-", *dep.NodeID, dep), SkipIfRunning: true, Image: dep.Image, ServiceID: dep.ServiceID.String(), PullAuth: auth, Command: cmd, Args: args, Mounts: mounts,
		Env: env, Network: networkName(dep.EnvironmentID), Subnet: s.envSubnet(ctx, *dep.NodeID, dep.EnvironmentID), Timeout: 24 * 3600, MemoryMB: cfg.Deploy.Resources.MemoryMB, CPUs: cfg.Deploy.Resources.CPUs,
		User: cfg.Deploy.User, WorkingDir: cfg.Deploy.WorkingDir, ShmSizeMB: cfg.Deploy.ShmSizeMB,
	}
	if dep.Source.Bundle != "" {
		// A function's run: scheduled(), or its top level, on its prepared files (ADR 0067).
		if sv, err := s.store.GetService(ctx, dep.ServiceID); err == nil {
			spec := s.functionSpec(sv, cfg, dep.Source.Bundle)
			spec.Mode = protocol.FunctionRun
			req.Function, req.Command = &spec, nil
			req.User, req.WorkingDir = "", "" // the launcher's own
		}
	}
	err = s.hub.RequestOK(job, *dep.NodeID, protocol.RequestExec, req, func(lines []protocol.LogLine) {
		ls := make([]LogLine, len(lines))
		for i, l := range lines {
			ls[i] = LogLine{TS: l.TS, Stream: "deploy", Line: l.Line}
			out.WriteLine(l.Line)
		}
		if answer != nil {
			ls = answer.keep(ls)
		}
		_ = s.store.AppendLogs(context.Background(), dep.ID, "deploy", ls)
	}, &res)
	if answer != nil {
		_ = s.store.AppendLogs(ctx, dep.ID, "deploy", answer.end())
	}
	msg := fmt.Sprintf("Cron run finished with exit code %d", res.ExitCode)
	switch {
	case err != nil && errors.Is(context.Cause(job), errCronStopped):
		msg = "Cron run stopped"
		finish(cronStopped, nil, "")
	case err == nil && res.StillRunning: // one that this process did not start, or gave up on
		msg = "Cron run skipped: the previous run is still running"
		finish(cronSkipped, nil, "the previous run was still running")
	case err != nil:
		msg = "Cron run failed: " + err.Error()
		finish(cronFailed, nil, err.Error())
	case res.ExitCode != 0:
		code := res.ExitCode
		finish(cronFailed, &code, commandFailure(code, out))
	default:
		code := 0
		finish(cronSucceeded, &code, "")
	}
	_ = s.store.AppendLogs(ctx, dep.ID, "deploy", []LogLine{{TS: time.Now(), Stream: "deploy", Line: msg}})
}
