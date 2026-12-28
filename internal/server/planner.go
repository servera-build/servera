package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

const meshListenPort = 51820

// networkName is the private network of an environment on a node.
func networkName(envID uuid.UUID) string { return "servera-env-" + compactID(envID) }

// compactID is the full id without dashes. Never shorten ids into names: the first
// characters of a UUIDv7 are a timestamp, so prefixes collide between objects created
// close together.
func compactID(id uuid.UUID) string { return strings.ReplaceAll(id.String(), "-", "") }

// workloadName is the container name of one replica of a deployment.
func workloadName(slug string, deploymentID uuid.UUID, replica int) string {
	if len(slug) > 24 {
		slug = slug[:24]
	}
	return fmt.Sprintf("srv-%s-%s-%d", strings.Trim(slug, "-"), compactID(deploymentID), replica)
}

// addressName is the container that holds a service's address on a node (ADR 0028). A name that would be
// cut gets a mark of its own, or two that begin alike ("postgres-restored-2026-12-22-…", twice) would take
// the address from each other. Services from before that keep the plain one (own is false): a client may hold
// on to the address for days.
func addressName(slug string, own bool, envID uuid.UUID) string {
	if own && len(slug) >= 19 { // also one that is what is left of a longer one
		sum := sha256.Sum256([]byte(slug))
		slug = slug[:11] + "-" + hex.EncodeToString(sum[:4])
	}
	if len(slug) > 20 {
		slug = slug[:20]
	}
	return fmt.Sprintf("srv-addr-%s-%s", strings.Trim(slug, "-"), compactID(envID))
}

// planProxies gives a node whose agent predates address holders the services of its environments
// that run on other nodes, through proxies holding their names.
func (s *Server) planProxies(ctx context.Context, ds *protocol.DesiredState, nodeID uuid.UUID, plan []planDeployment, railway map[uuid.UUID]bool,
	localEnvs map[uuid.UUID]bool, localServices map[string]bool, replicaIPs func(uuid.UUID) []string) error {
	for _, d := range plan {
		if *d.NodeID == nodeID || !localEnvs[d.EnvironmentID] || localServices[d.ServiceID.String()+"/"+d.EnvironmentID.String()] {
			continue
		}
		if !slices.Contains(currentStatuses(), d.Status) {
			continue
		}
		ips := replicaIPs(d.ID)
		if len(ips) == 0 {
			if s.hub.awaitingReport(*d.NodeID) {
				return errAddressesPending
			}
			continue
		}
		slug := d.service.Slug
		if len(slug) > 20 {
			slug = slug[:20]
		}
		ds.Proxies = append(ds.Proxies, protocol.Proxy{
			Name:    fmt.Sprintf("srv-proxy-%s-%s", strings.Trim(slug, "-"), compactID(d.EnvironmentID)),
			Network: networkName(d.EnvironmentID),
			Aliases: serviceAliases(d.service.Slug, d.Config.Networking.Aliases, railway[d.service.ProjectID]),
			Port:    d.port,
			Target:  ips[0] + ":" + strconv.Itoa(d.port),
		})
	}
	return nil
}

// serviceAliases are the private hostnames of a service: its slug and any extra aliases (such as
// its Railway private name), each bare and under .servera.internal, and with Railway
// compatibility (ADR 0068) under .railway.internal too. A name of Servera's own, from before those
// were refused, is left out in its bare form: the edge and the agent would find the service under it
// (ADR 0117). Nothing of Servera's is asked for by the long forms.
func serviceAliases(slug string, extra []string, railway bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range append([]string{slug}, extra...) {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if !model.ReservedName(name) {
			out = append(out, name)
		}
		out = append(out, name+".servera.internal")
		if railway {
			out = append(out, name+".railway.internal")
		}
	}
	return out
}

// privateName is the name a container beside a service finds it by. One of Servera's own is not given
// in its bare form.
func privateName(slug string) string {
	if model.ReservedName(slug) {
		return slug + ".servera.internal"
	}
	return slug
}

// planDeployment is a running deployment with everything the planner needs.
type planDeployment struct {
	Deployment
	service  Service
	env      map[string]string
	port     int
	pullAuth string // credentials for a private registry's image (ADR 0050)
}

// clusterSnapshot holds the read-only cluster-wide state loaded once per PushAll and shared
// across every node's desiredState computation. Node-specific lookups and side effects
// (GetNode, EnsureNodeNetwork, hasFeature, awaitingReport) stay per-node.
type clusterSnapshot struct {
	at    time.Time // when reading it began: everything changed before is in it
	plan  []planDeployment
	crons []Deployment
	// oneOffs are the environments of the one-off commands about to run on each node.
	oneOffs      map[uuid.UUID][]uuid.UUID
	domainsByEnv map[uuid.UUID][]Domain
	withDomain   map[string]bool
	// volumesBySvc is what each service has; volumesOf is what a deployment mounts of it.
	volumesBySvc map[[2]uuid.UUID][]Volume
	// pooled are the Postgres databases with a connection pooler on, as saved (ADR 0062).
	pooled map[[2]uuid.UUID]*model.DatabaseConfig
	// asleep are the services that sleep (ADR 0066): no containers, and their domains wake them.
	asleep      map[[2]uuid.UUID]time.Time
	haPrimaries map[[2]uuid.UUID]bool
	takeovers   *takeoverPlan
	// railway are the projects with Railway compatibility on (ADR 0068).
	railway map[uuid.UUID]bool
	// extensions are the environments that hold an extension (ADR 0129).
	extensions map[uuid.UUID]bool
}

// volumesOf are the volumes a deployment mounts.
func (snap *clusterSnapshot) volumesOf(d Deployment) []Volume {
	return mounted(snap.volumesBySvc[[2]uuid.UUID{d.ServiceID, d.EnvironmentID}], d)
}

func (s *Server) loadClusterSnapshot(ctx context.Context) (*clusterSnapshot, error) {
	began := time.Now()
	deps, err := s.store.RunningDeployments(ctx)
	if err != nil {
		return nil, err
	}
	if s.deployer != nil {
		deps = s.deployer.asServed(deps)
	}
	svcIDSet := map[uuid.UUID]struct{}{}
	envIDSet := map[uuid.UUID]struct{}{}
	var crons []Deployment
	var nonCron []Deployment
	for _, d := range deps {
		if d.NodeID == nil || d.Image == "" {
			continue
		}
		envIDSet[d.EnvironmentID] = struct{}{}
		if d.Config.Defaults().Deploy.CronSchedule != "" {
			crons = append(crons, d)
			continue
		}
		svcIDSet[d.ServiceID] = struct{}{}
		nonCron = append(nonCron, d)
	}
	svcIDs := make([]uuid.UUID, 0, len(svcIDSet))
	for id := range svcIDSet {
		svcIDs = append(svcIDs, id)
	}
	envIDs := make([]uuid.UUID, 0, len(envIDSet))
	for id := range envIDSet {
		envIDs = append(envIDs, id)
	}
	services, err := s.store.ServicesByID(ctx, svcIDs)
	if err != nil {
		return nil, err
	}
	pullAuth, err := s.pullAuths(ctx, nonCron, services)
	if err != nil {
		return nil, err
	}
	plan := make([]planDeployment, 0, len(nonCron))
	for _, d := range nonCron {
		sv, ok := services[d.ServiceID]
		if !ok {
			continue // deleted
		}
		env, err := s.store.DeploymentEnv(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		cfg := d.Config.Defaults()
		pd := planDeployment{Deployment: d, service: sv, env: env, port: servicePort(cfg.Networking.Port, env), pullAuth: pullAuth[d.ID]}
		if _, ok := env["PORT"]; !ok && sv.Kind == "app" {
			env["PORT"] = strconv.Itoa(pd.port)
		}
		plan = append(plan, pd)
	}
	domainsByEnv, err := s.store.EnvironmentsDomains(ctx, envIDs)
	if err != nil {
		return nil, err
	}
	withDomain := map[string]bool{}
	for _, doms := range domainsByEnv {
		for _, dom := range doms {
			withDomain[dom.ServiceID.String()+"/"+dom.EnvironmentID.String()] = true
		}
	}
	volumesBySvc, err := s.store.EnvironmentsVolumes(ctx, envIDs)
	if err != nil {
		return nil, err
	}
	haPrimaries, err := s.store.StandbyPrimaries(ctx)
	if err != nil {
		return nil, err
	}
	takeovers, err := s.loadTakeoverPlan(ctx)
	if err != nil {
		return nil, err
	}
	pooled, err := s.store.PooledInstances(ctx)
	if err != nil {
		return nil, err
	}
	asleep, err := s.store.AsleepInstances(ctx)
	if err != nil {
		return nil, err
	}
	railway, err := s.store.RailwayCompatProjects(ctx)
	if err != nil {
		return nil, err
	}
	extensions, err := s.store.extensionEnvironments(ctx)
	if err != nil {
		return nil, err
	}
	if takeovers != nil {
		for k := range takeovers.byDB {
			haPrimaries[k] = true
		}
	}
	return &clusterSnapshot{
		at:           began,
		plan:         plan,
		crons:        crons,
		oneOffs:      s.oneOffs.byNode(),
		domainsByEnv: domainsByEnv,
		withDomain:   withDomain,
		volumesBySvc: volumesBySvc,
		haPrimaries:  haPrimaries,
		takeovers:    takeovers,
		pooled:       pooled,
		asleep:       asleep,
		railway:      railway,
		extensions:   extensions,
	}, nil
}

// pullAuths are the registry credentials each deployment's image is pulled with, by deployment:
// none for an image from a public registry or one Servera built (ADR 0050).
func (s *Server) pullAuths(ctx context.Context, deps []Deployment, services map[uuid.UUID]Service) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	creds, err := s.store.AllRegistryCredentials(ctx)
	if err != nil || len(creds) == 0 {
		return out, err
	}
	projects := make([]uuid.UUID, 0, len(services))
	for _, sv := range services {
		projects = append(projects, sv.ProjectID)
	}
	workspaces, err := s.store.ProjectWorkspaces(ctx, projects)
	if err != nil {
		return out, err
	}
	for _, d := range deps {
		sv, ok := services[d.ServiceID]
		if !ok || s.localImage(d.Image) {
			continue
		}
		if c := credentialFor(creds[workspaces[sv.ProjectID]], d.Image); c != nil {
			out[d.ID] = c.dockerAuth()
		}
	}
	return out, nil
}

// desiredState computes everything that must run on a node, from the database and the
// workload addresses nodes report:
//   - workloads, networks and volumes of the deployments placed on this node
//   - the WireGuard mesh (peers, routes, firewall rules)
//   - proxies for services of local environments that run on other nodes
//   - edge routes for every domain: local workloads by name, remote ones by mesh address
func (s *Server) desiredState(ctx context.Context, nodeID uuid.UUID) (protocol.DesiredState, error) {
	snap, err := s.loadClusterSnapshot(ctx)
	if err != nil {
		return protocol.DesiredState{Revision: time.Now().UnixNano()}, err
	}
	return s.desiredStateWithSnapshot(ctx, nodeID, snap)
}

func (s *Server) desiredStateWithSnapshot(ctx context.Context, nodeID uuid.UUID, snap *clusterSnapshot) (protocol.DesiredState, error) {
	ds := protocol.DesiredState{Revision: snap.at.UnixNano()}
	names := s.names() // one snapshot for the whole plan (ADR 0095)
	self, err := s.store.GetNode(ctx, nodeID)
	if err != nil {
		return ds, err
	}

	// After the home moved, every server passes the dashboard and the buckets on to it, and is told
	// where on the mesh it is: names may lead to any of them, and the old one may be switched off
	// (ADR 0115).
	isHome := s.isControlPlaneNode(ctx, nodeID)
	homeDoor := ""
	if !isHome && self.MeshIndex != nil && s.home().Term > 0 {
		homeDoor = s.homeDoor(ctx)
	}
	ds.ControlPlane = s.controlPlaneOf(ctx, self, names, isHome, homeDoor)

	// A build server of an extension (ADR 0133) gets the way to Servera, the private network and nothing else:
	// no routes, whose certificates it would order, and nothing of anybody's services.
	if self.Extension != nil {
		if self.MeshIndex != nil {
			ds.Mesh, err = s.meshOf(ctx, self)
		}
		return ds, err
	}
	if slices.Contains(s.home().Former, nodeID) {
		ds.HomeDoor = homeDoor
		if here, err := s.homeNode(ctx); err == nil && !isHome && s.door() == doorAddress && serverAddress(here) != "" {
			ds.ChallengesTo = net.JoinHostPort(serverAddress(here), "80")
		}
	}
	served, routeTLS := s.edgeServes(ctx, nodeID)
	if served && s.door() == doorAddress {
		if ds.EdgePeers, err = s.edgePeers(ctx, nodeID); err != nil {
			return ds, err
		}
	}

	plan := snap.plan
	// Serverless functions run behind their home server's gateway (ADR 0067).
	serverless := s.planServerless(plan, snap)
	domainsByEnv := snap.domainsByEnv
	withDomain := snap.withDomain
	haPrimaries := snap.haPrimaries
	takeovers := snap.takeovers

	networks := map[string]protocol.Network{}
	volumes := map[string]bool{}
	for _, d := range snap.crons {
		if *d.NodeID != nodeID {
			continue
		}
		for _, v := range snap.volumesOf(d) {
			volumes[v.DockerName()] = true
		}
	}
	localEnvs := map[uuid.UUID]bool{}
	envNet := func(envID uuid.UUID) (protocol.Network, error) {
		name := networkName(envID)
		if n, ok := networks[name]; ok {
			return n, nil
		}
		n := protocol.Network{Name: name}
		if self.MeshIndex != nil {
			sn, err := s.store.EnsureNodeNetwork(ctx, nodeID, *self.MeshIndex, envID, s.envNetworksOn(nodeID))
			if err != nil {
				return n, err
			}
			n.Subnet = sn
		}
		networks[name] = n
		return n, nil
	}

	// A node whose agent predates address holders keeps the names on its containers and reaches
	// other nodes' services through proxies, as before (ADR 0028).
	holders := s.hub.hasFeature(nodeID, protocol.FeatureAddresses)

	var guarded map[[2]uuid.UUID]string // database → its primary container on this node
	if takeovers != nil {
		guarded = map[[2]uuid.UUID]string{}
	}

	// A cron job has no container between its runs, and a pre-deploy command comes before its
	// deployment's. Where nothing else of their environment runs, they would find no other service of
	// it by name, a database on another node among them.
	visited := slices.Clone(snap.oneOffs[nodeID])
	for _, d := range snap.crons {
		if *d.NodeID == nodeID {
			visited = append(visited, d.EnvironmentID)
		}
	}
	for _, envID := range visited {
		if _, err := envNet(envID); err != nil {
			return ds, err
		}
		localEnvs[envID] = true
	}

	// Workloads on this node.
	localServices := map[string]bool{} // serviceID/envID with a local deployment
	// The pooler of each pooled database lives beside its newest deployment's container here: during
	// a deploy the new one is the one that runs (ADR 0062).
	type poolTarget struct {
		d    planDeployment
		name string
	}
	poolTargets := map[[2]uuid.UUID]poolTarget{}
	for _, d := range plan {
		if *d.NodeID != nodeID && len(d.ReplicaNodes) == 0 {
			continue
		}
		if _, ok := snap.asleep[[2]uuid.UUID{d.ServiceID, d.EnvironmentID}]; ok {
			continue // its containers go while it sleeps (ADR 0066)
		}
		cfg := d.Config.Defaults()
		vols := snap.volumesOf(d.Deployment)
		replicas := cfg.Deploy.Replicas
		if len(vols) > 0 {
			replicas = 1 // a volume can be mounted by one container of a service at a time
		}
		sp := serverless[d.ID]
		if sp != nil {
			replicas = 1 // the template of its instances; the gateway starts the others
		}
		// The replicas this node runs: all of them, unless they are spread across nodes (ADR 0031).
		var mine []int
		for i := 0; i < replicas; i++ {
			if d.NodeOf(i) == nodeID {
				mine = append(mine, i)
			}
		}
		if len(mine) == 0 {
			continue
		}
		var mounts []protocol.Mount
		for _, v := range vols {
			mounts = append(mounts, protocol.Mount{Volume: v.DockerName(), Path: v.MountPath})
			volumes[v.DockerName()] = true
		}
		net, err := envNet(d.EnvironmentID)
		if err != nil {
			return ds, err
		}
		localEnvs[d.EnvironmentID] = true
		localServices[d.ServiceID.String()+"/"+d.EnvironmentID.String()] = true

		for _, i := range mine {
			w := protocol.Workload{
				Name:          workloadName(d.service.Slug, d.ID, i),
				DeploymentID:  d.ID.String(),
				ServiceID:     d.ServiceID.String(),
				EnvironmentID: d.EnvironmentID.String(),
				Replica:       i,
				Image:         d.Image,
				PullAuth:      d.pullAuth,
				Env:           d.env,
				Network:       net.Name,
				Aliases:       serviceAliases(d.service.Slug, cfg.Networking.Aliases, snap.railway[d.service.ProjectID]),
				Mounts:        mounts,
				Port:          d.port,
				Restart:       cfg.Deploy.RestartPolicy,
				MaxRestarts:   cfg.Deploy.MaxRestarts,
				CPUs:          cfg.Deploy.Resources.CPUs,
				MemoryMB:      cfg.Deploy.Resources.MemoryMB,
				StopTimeout:   max(cfg.Deploy.DrainSeconds, 10),
			}
			if cfg.Deploy.StartCommand != "" {
				w.Command = []string{cfg.Deploy.StartCommand}
			}
			w.Args, _ = d.startArgs(d.env) // checked when it was deployed
			w.User, w.WorkingDir, w.ShmSizeMB = cfg.Deploy.User, cfg.Deploy.WorkingDir, cfg.Deploy.ShmSizeMB
			if d.Source.Bundle != "" {
				// A function (ADR 0067): the runtime's launcher on the prepared files.
				spec := protocol.Function{Bundle: d.Source.Bundle, Runtime: d.Source.Runtime,
					Project: d.service.ProjectID.String(), Mode: functionMode(cfg)}
				if sp != nil {
					sl := sp.spec
					spec.Serverless = &sl
					// Its gateway starts an instance again when one is needed; Docker restarting a
					// crashing one would only hide the crash from it.
					w.Restart, w.MaxRestarts = model.RestartNever, 0
				}
				w.Function, w.Command = &spec, nil
				w.User, w.WorkingDir = "", "" // the launcher's own
			}
			w.WaitForPort = d.service.Kind == "database" || withDomain[d.ServiceID.String()+"/"+d.EnvironmentID.String()] ||
				d.Source.Bundle != "" && functionMode(cfg) == protocol.FunctionServe // a function that serves answers once up
			if cfg.Deploy.HealthcheckPath != "" || cfg.Deploy.HealthcheckCommand != "" || d.service.Kind == "app" {
				w.Healthcheck = &protocol.Healthcheck{Path: cfg.Deploy.HealthcheckPath, Command: cfg.Deploy.HealthcheckCommand,
					Timeout: cfg.Deploy.HealthcheckTimeout, Liveness: cfg.Deploy.Liveness && sp == nil} // a paused instance answers nothing
			}
			// The names belong to the service's address holder (ADR 0028), not its containers.
			// The hash still covers them, so containers made before holders existed are not
			// replaced for it: they keep their names until their next deploy, and meanwhile a
			// name resolves to both, which reach the same container.
			w.ConfigHash = hashWorkload(w)
			// After the hash: an agent that learns to run them as they are replaces nothing for it.
			w.Command, w.Args = argsFor(w.Command, w.Args, s.hub.hasFeature(nodeID, protocol.FeatureStartArgs))
			// The hash is of the service's own policy: supervision (ADR 0032) is applied in place by
			// the agent, so a database gaining or losing its standby keeps running.
			w.Restart = restartFor(w.Restart, d.service, d.EnvironmentID, haPrimaries)
			dbKey := [2]uuid.UUID{d.ServiceID, d.EnvironmentID}
			if r, ok := takeovers.register(dbKey); ok {
				// Its register's guard keeps its waiting for the standby (ADR 0033), and the agent does
				// not start it for an older epoch than it knows.
				w.TakeoverKey, w.TakeoverEpoch = r.Key(), r.Epoch
				guarded[dbKey] = w.Name
			} else if haPrimaries[dbKey] {
				w.SyncStandby = standbySlot
			}
			if holders {
				w.Aliases = nil
			}
			if db := snap.pooled[dbKey]; db.PoolOn() && i == 0 && engineOf(d.service.Template) == "postgres" {
				if cur, ok := poolTargets[dbKey]; !ok || d.CreatedAt.After(cur.d.CreatedAt) {
					poolTargets[dbKey] = poolTarget{d: d, name: w.Name}
				}
			}
			ds.Workloads = append(ds.Workloads, w)
		}
	}

	// Addresses of running replicas, reported by their nodes.
	// A node gone for longer than an agent restart takes no traffic (ADR 0031).
	// When none of a deployment's replicas is on a routable node, the others stay: a wrong guess
	// must never leave a service without a target, and there is nothing better to send traffic to.
	statusIPs := func(sts []protocol.WorkloadStatus) []string {
		var ips []string
		for _, ws := range sts {
			if ws.IP != "" && (ws.State == protocol.StateHealthy || ws.State == protocol.StateStarting) {
				ips = append(ips, ws.IP)
			}
		}
		sort.Strings(ips)
		return ips
	}
	replicaIPs := func(depID uuid.UUID) []string {
		if ips := statusIPs(s.hub.WorkloadStatusesBy(depID, s.hub.Routable)); len(ips) > 0 {
			return ips
		}
		return statusIPs(s.hub.WorkloadStatuses(depID))
	}

	// For replicas spread across nodes (ADR 0031): the addresses of a deployment's replicas on this
	// node, and on the others.
	ipsBy := func(depID uuid.UUID, local bool) []string {
		side := func(n uuid.UUID) bool { return (n == nodeID) == local }
		if local {
			return statusIPs(s.hub.WorkloadStatusesBy(depID, side)) // this node is the one asking
		}
		// Other nodes' replicas: those on silent nodes only when no replica anywhere else answers.
		if len(statusIPs(s.hub.WorkloadStatusesBy(depID, s.hub.Routable))) > 0 {
			return statusIPs(s.hub.WorkloadStatusesBy(depID, func(n uuid.UUID) bool { return side(n) && s.hub.Routable(n) }))
		}
		return statusIPs(s.hub.WorkloadStatusesBy(depID, side))
	}
	// replicasOf is how many replicas a deployment runs (one for a service with a volume).
	replicasOf := func(d planDeployment) int {
		n := max(d.Config.Defaults().Deploy.Replicas, 1)
		if len(snap.volumesOf(d.Deployment)) > 0 {
			n = 1
		}
		return n
	}
	// remoteReport is whether a spread deployment waits for another node's first report.
	remotePending := func(d planDeployment) bool {
		for _, n := range d.Nodes() {
			if n != nodeID && s.hub.awaitingReport(n) {
				return true
			}
		}
		return false
	}

	// Addresses (ADR 0028): every service of a local environment has one on this node, whether it
	// runs here, on another node, or nowhere right now. It forwards to the replicas that serve:
	// the live deployment's, or a deploying one's when nothing is live (a service with a volume
	// stops its previous deployment before the next one starts).
	if !holders {
		if err := s.planProxies(ctx, &ds, nodeID, plan, snap.railway, localEnvs, localServices, replicaIPs); err != nil {
			return ds, err
		}
	}
	envIDs := make([]uuid.UUID, 0, len(localEnvs))
	for id := range localEnvs {
		envIDs = append(envIDs, id)
	}
	if !holders {
		envIDs = nil
	}
	addressed, err := s.store.AddressedServices(ctx, envIDs)
	if err != nil {
		return ds, err
	}
	serving := map[string][]planDeployment{}
	for _, d := range plan {
		key := d.ServiceID.String() + "/" + d.EnvironmentID.String()
		if slices.Contains(runningStatuses(), d.Status) {
			serving[key] = append(serving[key], d)
		}
	}
	if holders {
		ds.Addresses = []protocol.Address{}
	}
	for _, a := range addressed {
		key := a.ID.String() + "/" + a.EnvironmentID.String()
		deps := serving[key]
		if slices.ContainsFunc(deps, func(d planDeployment) bool { return d.Status != StatusDeploying }) {
			deps = slices.DeleteFunc(slices.Clone(deps), func(d planDeployment) bool { return d.Status == StatusDeploying })
		}
		addr := protocol.Address{
			Name:      addressName(a.Slug, a.ownAddress, a.EnvironmentID),
			Network:   networkName(a.EnvironmentID),
			ServiceID: a.ID.String(),
			Aliases:   serviceAliases(a.Slug, a.Aliases, snap.railway[a.ProjectID]),
			Local:     []string{},
			Remote:    []string{},
		}
		for _, d := range deps {
			if len(d.ReplicaNodes) > 0 {
				n := replicasOf(d)
				for i := 0; i < n; i++ {
					if d.NodeOf(i) == nodeID {
						addr.Local = append(addr.Local, workloadName(d.service.Slug, d.ID, i))
					}
				}
				remote := ipsBy(d.ID, false)
				if len(remote) == 0 && remotePending(d) {
					return ds, errAddressesPending
				}
				addr.Remote = append(addr.Remote, remote...)
				continue
			}
			if *d.NodeID == nodeID {
				n := d.Config.Defaults().Deploy.Replicas
				if len(snap.volumesOf(d.Deployment)) > 0 {
					n = 1
				}
				for i := 0; i < max(n, 1); i++ {
					addr.Local = append(addr.Local, workloadName(d.service.Slug, d.ID, i))
				}
				continue
			}
			ips := replicaIPs(d.ID)
			if len(ips) == 0 && s.hub.awaitingReport(*d.NodeID) {
				return ds, errAddressesPending
			}
			addr.Remote = append(addr.Remote, ips...)
		}
		for _, d := range deps {
			if sp := serverless[d.ID]; sp != nil && sp.gwAddr != "" {
				addr.Forward = sp.gwAddr // its gateway runs it on demand (ADR 0067)
			}
		}
		if _, err := envNet(a.EnvironmentID); err != nil {
			return ds, err
		}
		ds.Addresses = append(ds.Addresses, addr)
	}

	upstreams := map[string][]string{}
	publicTargets := map[string]bool{}
	// reachable: a service has a replica on a server that is connected, or was until a minute ago.
	// A route whose replicas are all on servers gone longer answers at once that the server is
	// offline, instead of trying them for seconds and failing blank. A shorter absence (an agent
	// restarting) keeps its upstreams: its containers may well be serving.
	reachable, deployed := map[string]bool{}, map[string]bool{}
	for _, d := range plan {
		if !slices.Contains(currentStatuses(), d.Status) {
			continue
		}
		key := d.ServiceID.String() + "/" + d.EnvironmentID.String()
		deployed[key] = true
		for _, n := range d.Nodes() {
			if s.hub.OfflineFor(n) < routeOfflineAfter {
				reachable[key] = true
			}
		}
		if sp := serverless[d.ID]; sp != nil && sp.gwAddr != "" {
			reachable[key] = true // its gateway answers, waking it where it can
		}
	}
	for _, d := range plan {
		if !slices.Contains(currentStatuses(), d.Status) {
			continue
		}
		key := d.ServiceID.String() + "/" + d.EnvironmentID.String()
		if sp := serverless[d.ID]; sp != nil && sp.gwAddr != "" {
			// Through its home server's gateway, from every edge (ADR 0067).
			upstreams[key] = append(upstreams[key], sp.gwAddr)
			if sp.home == nodeID && withDomain[key] {
				publicTargets[sp.gwAddr] = true
			}
			continue
		}
		if len(d.ReplicaNodes) > 0 {
			n := replicasOf(d)
			for i := 0; i < n; i++ {
				if d.NodeOf(i) == nodeID {
					upstreams[key] = append(upstreams[key], workloadName(d.service.Slug, d.ID, i)+":"+strconv.Itoa(d.port))
				}
			}
			remote := ipsBy(d.ID, false)
			if len(remote) == 0 && remotePending(d) {
				return ds, errAddressesPending
			}
			for _, ip := range remote {
				upstreams[key] = append(upstreams[key], ip+":"+strconv.Itoa(d.port))
			}
			continue
		}
		if *d.NodeID == nodeID {
			n := d.Config.Defaults().Deploy.Replicas
			if len(snap.volumesOf(d.Deployment)) > 0 {
				n = 1
			}
			for i := 0; i < n; i++ {
				upstreams[key] = append(upstreams[key], workloadName(d.service.Slug, d.ID, i)+":"+strconv.Itoa(d.port))
			}
			if withDomain[key] && len(replicaIPs(d.ID)) == 0 && s.hub.awaitingReport(nodeID) {
				return ds, errAddressesPending
			}
		} else {
			ips := replicaIPs(d.ID)
			if len(ips) == 0 && s.hub.awaitingReport(*d.NodeID) {
				return ds, errAddressesPending
			}
			for _, ip := range ips {
				upstreams[key] = append(upstreams[key], ip+":"+strconv.Itoa(d.port))
			}
		}
	}
	// Other nodes' edges reach this node's replicas of a service with a domain: those of every
	// deployment that runs here, not only the live one's. A replaced deployment serves out its
	// overlap, and an edge that has not switched yet still sends it requests; a deploying one's
	// are open before any edge is sent to them. Closing the door when the routes change, before
	// every edge has changed its own, dropped requests during a rollout (#149).
	targetPorts := map[string][]int{}
	for _, domains := range domainsByEnv {
		for _, dom := range domains {
			if dom.TargetPort != nil {
				key := dom.ServiceID.String() + "/" + dom.EnvironmentID.String()
				targetPorts[key] = append(targetPorts[key], *dom.TargetPort)
			}
		}
	}
	for _, d := range plan {
		key := d.ServiceID.String() + "/" + d.EnvironmentID.String()
		if sp := serverless[d.ID]; !withDomain[key] || sp != nil && sp.gwAddr != "" {
			continue
		}
		for _, ip := range ipsBy(d.ID, true) {
			for _, port := range append([]int{d.port}, targetPorts[key]...) {
				publicTargets[ip+":"+strconv.Itoa(port)] = true
			}
		}
	}

	for _, domains := range domainsByEnv {
		if !served {
			break // a rented server publishes nothing of a private installation
		}
		for _, dom := range domains {
			ups := append([]string(nil), upstreams[dom.ServiceID.String()+"/"+dom.EnvironmentID.String()]...)
			if dom.TargetPort != nil {
				for i, u := range ups {
					ups[i] = u[:strings.LastIndexByte(u, ':')+1] + strconv.Itoa(*dom.TargetPort)
				}
			}
			_, asleep := snap.asleep[[2]uuid.UUID{dom.ServiceID, dom.EnvironmentID}]
			if asleep {
				ups = nil // the agent wakes it (ADR 0066)
			}
			// Its replicas' addresses leave with their server's reports, so the upstreams may be
			// empty already: a deployed service still gets a route that says why it does not answer.
			key := dom.ServiceID.String() + "/" + dom.EnvironmentID.String()
			unavailable := false
			if deployed[key] && !reachable[key] && !asleep && s.hub.hasFeature(nodeID, protocol.FeatureUnavailable) {
				ups, unavailable = nil, true
			}
			if len(ups) == 0 && !asleep && !unavailable {
				continue
			}
			if names.own(dom.Hostname) || (s.storageEnabled() && names.reserved(dom.Hostname)) {
				continue // Servera's own hosts never go to a service (the API refuses them too)
			}
			if s.localToo() && strings.HasSuffix(dom.Hostname, ".localhost") {
				continue // an imported one: those names are the twins of the others (withLocalRoutes)
			}
			route := protocol.Route{Host: dom.Hostname, Upstreams: ups, TLS: routeTLS(dom.Hostname),
				ServiceID: dom.ServiceID.String(), EnvironmentID: dom.EnvironmentID.String(), RateLimit: dom.RateLimit, Asleep: asleep, Unavailable: unavailable}
			if dom.Protected {
				// An edge that cannot ask would serve it to anyone: it gets no route at all (ADR 0058).
				route.AuthURL = s.edgeAuthURL(ctx, nodeID)
				if route.AuthURL == "" || !s.hub.hasFeature(nodeID, protocol.FeatureEdgeAuth) {
					continue
				}
			}
			ds.Routes = append(ds.Routes, route)
			// After the apps domain moved, the old name answers too, until it is retired (ADR 0095).
			if dom.PreviousHostname != "" && !names.own(dom.PreviousHostname) && !(s.storageEnabled() && names.reserved(dom.PreviousHostname)) {
				twin := route
				twin.Host, twin.TLS = dom.PreviousHostname, routeTLS(dom.PreviousHostname)
				ds.Routes = append(ds.Routes, twin)
			}
		}
	}
	panelUp, storageUp := "", ""
	switch {
	case s.cfg.PanelUpstream != "" && isHome:
		panelUp, storageUp = s.cfg.PanelUpstream, s.cfg.StorageGatewayUpstream
	case homeDoor != "":
		panelUp, storageUp = homeDoor, homeDoor
	}
	if names.Panel != "" && panelUp != "" {
		// The dashboard, and while a move is proven or its old names still served, those names too.
		for _, h := range []string{names.Panel, names.StagedPanel, names.CheckHost, names.PrevPanel} {
			if h != "" && served {
				ds.Routes = append(ds.Routes, protocol.Route{Host: h, Upstreams: []string{panelUp}, TLS: routeTLS(h)})
			}
		}
		// The apps on every server reach the buckets through their own edge while no name leads to
		// them from outside (storageInside), so this one is served also where nothing else is.
		for _, b := range []string{names.Base, names.PrevBase} {
			if b == "" || !s.storageEnabled() {
				continue
			}
			r := protocol.Route{Host: "s3." + b, Upstreams: []string{storageUp}, TLS: routeTLS("s3." + b)}
			if served {
				ds.Routes = append(ds.Routes, r)
			}
			// The apps ask over plain HTTP, also at an edge that serves visitors over HTTPS by now.
			if s.storageInside() && (!served || r.TLS != "none") {
				r.TLS, r.Inside = "none", true
				ds.Routes = append(ds.Routes, r)
			}
		}
	}
	if s.localToo() && s.isLocalNode(ctx, nodeID) {
		ds.Routes = withLocalRoutes(ds.Routes, names)
		if p := s.privateNames(); p != nil {
			ds.Routes = withLocalRoutes(ds.Routes, domainNames{Panel: p.Panel, Base: p.Base})
		}
		for _, h := range s.localPanels() {
			if panelUp != "" && !slices.ContainsFunc(ds.Routes, func(r protocol.Route) bool { return r.Host == h }) {
				ds.Routes = append(ds.Routes, protocol.Route{Host: h, Upstreams: []string{panelUp}, TLS: "none"})
			}
		}
	}
	// The buckets' private name, the same on every server whatever the installation's names are; another
	// server's edge passes it on to the home over the mesh (ADR 0127).
	if s.storageEnabled() && s.hub.hasFeature(nodeID, protocol.FeatureStorageName) {
		up := s.cfg.StorageGatewayUpstream
		if !isHome {
			up = ""
			// A plan without the name takes the edge out of every network once: not for a question that failed.
			switch here, err := s.homeNode(ctx); {
			case err == nil && self.MeshIndex != nil:
				up = homeDoorAddr(here)
			case err != nil && !errors.Is(err, ErrNotFound):
				return ds, err
			}
		}
		if up != "" {
			ds.EdgeAliases = []string{protocol.StoragePrivateHost}
			ds.Routes = append(ds.Routes, protocol.Route{Host: protocol.StoragePrivateHost, Upstreams: []string{up}, TLS: "none", Inside: true})
		}
	}
	if s.storageEnabled() && s.storageInside() {
		ds.EdgeAliases = append(ds.EdgeAliases, s.storageHost())
	}
	if s.hub.hasFeature(nodeID, protocol.FeatureExtensionName) {
		route, err := s.routeExtensions(ctx, self, isHome, networks, snap.extensions)
		if err != nil {
			return ds, err
		}
		if route != nil {
			ds.Routes = append(ds.Routes, *route)
		}
	}

	// Mesh.
	if self.MeshIndex != nil {
		mesh, err := s.meshOf(ctx, self)
		if err != nil {
			return ds, err
		}
		for envID := range localEnvs {
			subnets, err := s.store.EnvironmentSubnets(ctx, envID)
			if err != nil {
				return ds, err
			}
			rule := protocol.MeshEnvRule{LocalSubnet: subnets[nodeID]}
			for id, sn := range subnets {
				if id != nodeID {
					rule.PeerSubnets = append(rule.PeerSubnets, sn)
				}
			}
			sort.Strings(rule.PeerSubnets)
			if rule.LocalSubnet != "" && len(rule.PeerSubnets) > 0 {
				mesh.EnvRules = append(mesh.EnvRules, rule)
			}
		}
		for t := range publicTargets {
			mesh.PublicTargets = append(mesh.PublicTargets, t)
		}
		sort.Slice(mesh.EnvRules, func(i, j int) bool { return mesh.EnvRules[i].LocalSubnet < mesh.EnvRules[j].LocalSubnet })
		sort.Strings(mesh.PublicTargets)
		ds.Mesh = mesh
	}
	// An installation with no public server (ADR 0086): its server runs the tunnel's connector.
	ds.Tunnel = s.tunnelDesired(ctx, nodeID)
	ds.Wildcard = s.wildcardDesired(ctx, nodeID)
	ds.EdgeMark = edgeMark(nodeID)
	ds.BehindTunnel = s.tunnelEnabled() && s.isDoorNode(ctx, nodeID)

	for _, n := range networks {
		ds.Networks = append(ds.Networks, n)
	}
	for v := range volumes {
		ds.Volumes = append(ds.Volumes, protocol.Volume{Name: v})
	}
	sort.Slice(ds.Networks, func(i, j int) bool { return ds.Networks[i].Name < ds.Networks[j].Name })
	sort.Slice(ds.Volumes, func(i, j int) bool { return ds.Volumes[i].Name < ds.Volumes[j].Name })
	sort.Slice(ds.Workloads, func(i, j int) bool { return ds.Workloads[i].Name < ds.Workloads[j].Name })
	sort.Slice(ds.Routes, func(i, j int) bool {
		if ds.Routes[i].Host != ds.Routes[j].Host {
			return ds.Routes[i].Host < ds.Routes[j].Host
		}
		return !ds.Routes[i].Inside && ds.Routes[j].Inside
	})
	tcp, err := s.planTCPProxies(ctx, plan, nodeID)
	if err != nil {
		return ds, err
	}
	ds.Proxies = append(ds.Proxies, tcp...)
	sort.Slice(ds.Proxies, func(i, j int) bool { return ds.Proxies[i].Name < ds.Proxies[j].Name })
	if s.hub.hasFeature(nodeID, protocol.FeaturePooler) {
		for key, t := range poolTargets {
			if p, ok := s.poolerFor(t.name, t.d.service.Slug, key[1], t.d.env, snap.pooled[key]); ok {
				ds.Poolers = append(ds.Poolers, p)
			}
		}
		sort.Slice(ds.Poolers, func(i, j int) bool { return ds.Poolers[i].Name < ds.Poolers[j].Name })
	}
	ds.Takeover = takeovers.forNode(nodeID, guarded)
	return ds, nil
}

// controlPlaneOf is the address a server that connects through a dashboard name is told: after a move the new
// one, the old as its fallback; once the old names are retired, the new one alone, so it stops dialling a name
// given up (ADR 0095). Nil where it goes on as it does.
func (s *Server) controlPlaneOf(ctx context.Context, self Node, names domainNames, isHome bool, homeDoor string) *protocol.ControlPlaneURL {
	if isHome || !s.hub.hasFeature(self.ID, protocol.FeatureServerURL) {
		return nil
	}
	if homeDoor != "" || self.ConnectHost != "" && meshHost(self.ConnectHost) {
		door := s.homeDoor(ctx)
		if door == "" {
			return nil
		}
		cp := &protocol.ControlPlaneURL{URL: "ws://" + door + agentConnectPath}
		if names.Panel != "" && s.door() == doorAddress {
			cp.Fallback = agentURLOf(names.Panel, s.outsideTLS)
		}
		return cp
	}
	if !names.Moved || names.Panel == "" || self.ConnectHost == "" || self.ConnectHost != names.Panel && self.ConnectHost != names.PrevPanel {
		return nil
	}
	cp := &protocol.ControlPlaneURL{URL: agentURLOf(names.Panel, s.outsideTLS)}
	if names.PrevPanel != "" {
		cp.Fallback = agentURLOf(names.PrevPanel, s.outsideTLS)
	} else {
		cp.Only = true
	}
	return cp
}

// meshOf is the private network as a server on it sees it: itself and its peers.
func (s *Server) meshOf(ctx context.Context, self Node) (*protocol.Mesh, error) {
	mesh := &protocol.Mesh{
		Index:      *self.MeshIndex,
		Address:    fmt.Sprintf("10.127.0.%d/16", *self.MeshIndex),
		ListenPort: meshListenPort,
	}
	nodes, err := s.store.ListMeshNodes(ctx)
	if err != nil {
		return nil, err
	}
	// A server behind a router (ADR 0085) listens on any port (nobody dials it), reaches the
	// public servers directly, and the others behind routers through the hub.
	var hub *Node
	var relayed []string
	if !self.Public {
		mesh.ListenPort = 0
		hub = s.meshHub(nodes)
	}
	for _, n := range nodes {
		if n.ID == self.ID || n.MeshIndex == nil || n.WGPublicKey == "" || n.Status == "disabled" {
			continue
		}
		if n.Extension != nil {
			if self.Extension != nil {
				continue // they have nothing to say to each other
			}
			mesh.Ordered = append(mesh.Ordered, *n.MeshIndex)
		}
		ranges := []string{fmt.Sprintf("10.127.0.%d/32", *n.MeshIndex), fmt.Sprintf("10.%d.0.0/16", 128+*n.MeshIndex)}
		if !self.Public && !n.Public {
			relayed = append(relayed, ranges...)
			continue
		}
		endpoint := n.MeshEndpoint
		if !n.Public {
			endpoint = "" // learned from its packets, never pinned
		}
		mesh.Peers = append(mesh.Peers, protocol.MeshPeer{Index: *n.MeshIndex, PublicKey: n.WGPublicKey, Endpoint: endpoint, AllowedIPs: ranges})
	}
	if hub != nil {
		for i := range mesh.Peers {
			if mesh.Peers[i].Index == *hub.MeshIndex {
				mesh.Peers[i].AllowedIPs = append(mesh.Peers[i].AllowedIPs, relayed...)
			}
		}
	}
	slices.Sort(mesh.Ordered)
	sort.Slice(mesh.Peers, func(i, j int) bool { return mesh.Peers[i].Index < mesh.Peers[j].Index })
	return mesh, nil
}

// isControlPlaneNode: the dashboard route is served by the node that runs the control
// plane (the bootstrap node), whose edge can reach servera-server by name.
// routeOfflineAfter is how long the servers running all of a service's replicas must have been
// disconnected before its domains answer at once that the server is offline. An agent restarts in
// seconds, its containers serving meanwhile; a server that lost power is disconnected after 45
// seconds of silence, so its domains answer this way about a minute and a half after it went.
const routeOfflineAfter = 45 * time.Second

// meshHub is the public server that carries traffic between servers behind routers (ADR 0085):
// the online one with the lowest mesh index, else the lowest of all; nil without public servers.
func (s *Server) meshHub(nodes []Node) *Node {
	var best *Node
	bestOnline := false
	for i := range nodes {
		n := &nodes[i]
		if !n.Public || n.Extension != nil || n.MeshIndex == nil || n.WGPublicKey == "" || n.Status == "disabled" {
			continue
		}
		online := s.hub.Online(n.ID)
		if best == nil || (online && !bestOnline) || (online == bestOnline && *n.MeshIndex < *best.MeshIndex) {
			best, bestOnline = n, online
		}
	}
	return best
}

func (s *Server) isControlPlaneNode(ctx context.Context, nodeID uuid.UUID) bool {
	if s.cfg.BootstrapNodeName == "" {
		return true
	}
	n, err := s.store.NodeByName(ctx, s.cfg.BootstrapNodeName)
	return err == nil && n.ID == nodeID
}

// outsideTLS is how a hostname is reached from outside: tlsMode, but behind a Cloudflare Tunnel, whose
// edge serves plain HTTP, the visitor's connection to Cloudflare is HTTPS all the same.
func (s *Server) outsideTLS(host string) string {
	if s.tunnelEnabled() && host != "localhost" && !strings.HasSuffix(host, ".localhost") {
		return "acme"
	}
	return s.tlsMode(host)
}

// tlsMode decides how a hostname gets its certificate. *.localhost is plain HTTP for
// local development; everything else uses ACME (Let's Encrypt) unless TLS is disabled.
func (s *Server) tlsMode(host string) string {
	if s.tunnelEnabled() {
		return "none" // Cloudflare holds the certificates (ADR 0086)
	}
	return s.directTLS(host)
}

// directTLS is tlsMode for visitors who reach a server at its own address.
func (s *Server) directTLS(host string) string {
	if s.cfg.DisableTLS || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "none"
	}
	switch s.cfg.TLSMode {
	case "internal", "none":
		return s.cfg.TLSMode // private networks: Caddy's own CA, or plain HTTP
	}
	return "acme"
}

// hashWorkload covers only what requires recreating the container. Health-check
// settings are applied by the agent and must not restart running containers.
func hashWorkload(w protocol.Workload) string {
	w.ConfigHash = ""
	w.PullAuth = "" // a new token pulls the next image; the running one stays
	w.SyncStandby = ""
	w.Healthcheck = nil
	w.WaitForPort = false

	raw, _ := json.Marshal(w) // map keys are sorted by encoding/json, so this is stable
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("%x", sum[:12])
}

// restartFor is the restart policy of a workload: "supervised" for a database that has a standby
// and for a standby (ADR 0032), so Docker never starts either on its own after a power cut.
func restartFor(policy string, sv Service, envID uuid.UUID, haPrimaries map[[2]uuid.UUID]bool) string {
	if sv.StandbyOf != nil || haPrimaries[[2]uuid.UUID{sv.ID, envID}] {
		return "supervised"
	}
	return policy
}

// anyPrivateNode reports whether a server behind a router (ADR 0085) is part of the installation.
func (s *Server) anyPrivateNode(ctx context.Context) bool {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return false
	}
	for _, n := range nodes {
		if !n.Public && n.Status != "disabled" {
			return true
		}
	}
	return false
}
