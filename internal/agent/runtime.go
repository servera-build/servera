package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/distribution/reference"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/words"
)

// Labels put on every object Servera manages. Objects without the managed label are
// never touched, so Servera can share a Docker host with other software.
const (
	LabelManaged     = "dev.servera.managed"
	LabelKind        = "dev.servera.kind" // workload, exec, system
	LabelDeployment  = "dev.servera.deployment"
	LabelService     = "dev.servera.service"
	LabelEnvironment = "dev.servera.environment"
	LabelConfigHash  = "dev.servera.config-hash"
	LabelReplica     = "dev.servera.replica"
)

// Runtime converges Docker to a DesiredState and reports what is running.
type Runtime struct {
	docker *client.Client
	log    *slog.Logger
	// containers is what those read who look every few seconds.
	containers *containerList
	// systemContainers are joined to every environment network (edge proxy, agent itself)
	// so they can route to and health-check workloads.
	systemContainers []string

	mu     sync.Mutex
	health map[string]*healthState // container name → health tracking
	// addrs are the addresses of removed workloads with a volume, by service, environment and
	// replica: the next container of the same replica gets the address back (keepAddr).
	addrs map[string]keptAddr
	// rules are the targets each address holder forwards to (ADR 0028), as last applied.
	rules map[string]appliedRules
	// agentImage runs the address holders.
	agentImage string
	// upgradeRegistry is Config.UpgradeRegistry.
	upgradeRegistry string
	// supervised are the workloads Docker must not restart on its own (ADR 0032): the agent starts
	// them while the desired state has them, and never after a reboot before it says so.
	supervised map[string]bool
	// envNets are the environment networks the node has (EnvNetworks); stuckNets the ones Docker
	// refused to remove, reported once each.
	envNets   []string
	stuckNets map[string]bool
	// networkGrace is how old a network nothing wants must be before it is removed.
	networkGrace time.Duration
	// hold says a workload must not run on this node now (a database fenced by its guard, or one
	// deployed for an older takeover epoch, ADR 0033): it is stopped, not started, and kept.
	hold func(protocol.Workload) bool
	// restoring are volumes whose contents are exchanged (ADR 0035): reconciliation starts nothing
	// on them, and the status of what mounts them says why.
	restoring   sync.Map
	volumeLocks sync.Map // see volumeLock
	// execNames has a lock for each one-off command's name, held from the look at who has it until the
	// command runs.
	execNames sync.Map
	// Functions (ADR 0067): prepared volumes, the server's copies of functions' files, and how
	// to fetch files it does not have.
	fn fnState
	gw *gateway
	// statusKick asks for a status report now: a workload became healthy or failed.
	statusKick chan struct{}
	// measureKick asks for the disk to be measured now (measureSoon).
	measureKick chan struct{}
	// others is what the containers that are no workload used last (OtherContainers).
	others atomic.Pointer[[]protocol.OtherContainer]
	// meshHS caches the peers' last handshakes (ADR 0085).
	meshHS         meshHandshakeCache
	bundleDir      string
	downloadBundle func(ctx context.Context, hash string) ([]byte, error)
}

type keptAddr struct {
	network string
	ip      netip.Addr
}

type healthState struct {
	port portState // whether its port takes requests, once it is healthy (port.go)
	w    protocol.Workload

	hash      string
	started   time.Time
	healthy   bool
	failed    bool
	detail    string
	cancel    context.CancelFunc
	lastCheck time.Time
	// refused is the deployment of a workload that has no container, since it could not be made or
	// started: nothing else would carry why (Status).
	refused string

	// Liveness (ADR 0052): the watcher of a healthy workload, what it checks, and what it found.
	liveCancel   context.CancelFunc
	liveSpec     string // the check the watcher runs; another one restarts the watcher
	unresponsive bool
	liveRestarts int // restarts the watcher made; Docker does not count them
}

// SetAgentImage is the image address holders run.
func (r *Runtime) SetAgentImage(image string) { r.agentImage = image }

func NewRuntime(docker *client.Client, log *slog.Logger, systemContainers []string) *Runtime {
	r := &Runtime{docker: docker, log: log, containers: newContainerList(docker, log), systemContainers: systemContainers, health: map[string]*healthState{}, addrs: map[string]keptAddr{}, rules: map[string]appliedRules{}}
	r.gw = newGateway(r, log)
	r.statusKick = make(chan struct{}, 1)
	r.measureKick = make(chan struct{}, 1)
	return r
}

// kickStatus asks the agent to report its status now rather than at the next tick.
func (r *Runtime) kickStatus() {
	r.containers.changed() // it is about something that has just happened
	select {
	case r.statusKick <- struct{}{}:
	default:
	}
}

// Apply converges the node to the desired state. It is idempotent and safe to call
// repeatedly; every step checks current state first.
func (r *Runtime) Apply(ctx context.Context, ds protocol.DesiredState) error {
	var errs []error
	// Networks of environments that left this node go first: their subnet may be handed to a
	// new environment below. One still in use waits for its containers to go (a later pass).
	desiredNets := make([]string, 0, len(ds.Networks))
	for _, n := range ds.Networks {
		desiredNets = append(desiredNets, n.Name)
	}
	if err := r.pruneNetworks(ctx, desiredNets); err != nil {
		errs = append(errs, err)
	}
	for _, n := range ds.Networks {
		if err := r.ensureNetwork(ctx, n.Name, n.Subnet); err != nil {
			errs = append(errs, fmt.Errorf("network %s: %w", n.Name, err))
		}
	}
	for _, v := range ds.Volumes {
		if err := r.ensureVolume(ctx, v.Name); err != nil {
			errs = append(errs, fmt.Errorf("volume %s: %w", v.Name, err))
		}
	}

	existing, err := r.listWorkloads(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, c := range existing {
		r.keepAddr(c) // also after the agent restarted, before anything is removed
	}
	// System containers reach every environment network, the agent itself among them. An agent that
	// has just started then answers for its functions, before anything that can take minutes: an image
	// pulled for another service would leave them without an answer.
	if err := r.joinSystem(ctx, ds, r.systemContainers); err != nil {
		errs = append(errs, err)
	}
	r.gw.resume(ctx, ds, existing)
	want := map[string]protocol.Workload{}
	for _, w := range ds.Workloads {
		want[w.Name] = w
	}
	// Addresses first point away from containers about to be removed or replaced, so a client
	// is refused at once rather than sent to a container that is stopping (ADR 0028).
	keep := map[string]bool{}
	for name, cur := range existing {
		if w, ok := want[name]; ok && cur.Labels[LabelConfigHash] == w.ConfigHash {
			keep[name] = true
		}
	}
	if err := r.applyAddresses(ctx, ds.Addresses, keep); err != nil {
		errs = append(errs, err)
	}

	// Create or replace.
	supervised := map[string]bool{}
	for _, w := range ds.Workloads {
		if w.Restart == "supervised" {
			supervised[w.Name] = true
		}
	}
	r.mu.Lock()
	r.supervised = supervised
	r.mu.Unlock()
	// Functions first: their image is here already, and a request may be waiting for one that slept.
	order := slices.Clone(ds.Workloads)
	slices.SortStableFunc(order, func(a, b protocol.Workload) int {
		switch {
		case a.Function != nil && b.Function == nil:
			return -1
		case a.Function == nil && b.Function != nil:
			return 1
		}
		return 0
	})
	for _, w := range order {
		cur, ok := existing[w.Name]
		if slices.ContainsFunc(w.Mounts, func(m protocol.Mount) bool { return r.restores(m.Volume) }) {
			continue
		}
		if r.hold != nil && r.hold(w) {
			if ok && (cur.State == container.StateRunning || cur.State == container.StateRestarting) {
				r.log.Warn("stopping a database held by automatic takeover", "name", w.Name)
				timeout := stopTimeout(cur)
				if _, err := r.docker.ContainerStop(ctx, cur.ID, client.ContainerStopOptions{Timeout: &timeout}); err != nil {
					errs = append(errs, fmt.Errorf("stop %s: %w", w.Name, err))
				}
			}
			r.dropRefused(func(name string) bool { return name == w.Name })
			continue
		}
		if !ok && r.gw.leavesStopped(w.Name) {
			continue // a serverless function's idle instance: its gateway starts it on demand
		}
		if ok && cur.Labels[LabelConfigHash] == w.ConfigHash {
			// The restart policy changes in place: turning a database's standby on or off must not
			// restart it (the hash leaves "supervised" and "on-failure" alike for this reason).
			if err := r.syncRestartPolicy(ctx, cur.ID, w); err != nil {
				errs = append(errs, fmt.Errorf("restart policy of %s: %w", w.Name, err))
			}
			// (A paused one is a function's idle instance, which its gateway wakes, or is being backed up.)
			if cur.State != container.StateRunning && cur.State != container.StateRestarting && cur.State != container.StatePaused && (w.Restart == "always" || w.Restart == "supervised") {
				if err := r.startStopped(ctx, cur.ID, w); err != nil {
					errs = append(errs, fmt.Errorf("start %s: %w", w.Name, err))
				}
			} else if cur.State == container.StateExited && w.Restart != "never" {
				// Docker leaves one that ended cleanly when the server went down where it is.
				insp, err := r.docker.ContainerInspect(ctx, cur.ID, client.ContainerInspectOptions{})
				if err == nil && r.endedWithServer(ctx, insp.Container.State) {
					r.log.Info("starting a workload that stopped with the server", "name", w.Name)
					if err := r.startStopped(ctx, cur.ID, w); err != nil {
						errs = append(errs, fmt.Errorf("start %s: %w", w.Name, err))
					}
				}
			}
			continue
		}
		if ok {
			r.log.Info("replacing workload, config changed", "name", w.Name)
			r.keepAddr(cur)
			if err := r.removeContainer(ctx, cur.ID, 10); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		// A container that is no longer desired and mounts one of this workload's volumes stops
		// first: two database processes must never open the same data directory.
		for name, other := range existing {
			if _, ok := want[name]; ok || !sharesVolume(other, w) {
				continue
			}
			r.log.Info("removing workload before its volume is reused", "name", name, "for", w.Name)
			if err := r.removeContainer(ctx, other.ID, stopTimeout(other)); err != nil {
				errs = append(errs, err)
				continue
			}
			delete(existing, name)
			r.dropHealth(name)
		}
		if err := r.createWorkload(ctx, w); errors.Is(err, errVolumeRestoring) {
			continue // made by the first pass after the restore
		} else if err != nil {
			errs = append(errs, fmt.Errorf("create %s: %w", w.Name, err))
			r.refuse(w, err)
		}
	}
	r.dropRefused(func(name string) bool { _, ok := want[name]; return !ok })

	// Remove workloads that are no longer desired.
	for name, cur := range existing {
		if _, ok := want[name]; ok || r.gw.owns(name) {
			continue // desired, or an instance a function's gateway added
		}
		r.log.Info("removing workload", "name", name)
		r.keepAddr(cur)
		if err := r.removeContainer(ctx, cur.ID, stopTimeout(cur)); err != nil {
			errs = append(errs, err)
		}
		r.dropHealth(name)
	}

	// Then to what runs now, the new containers included.
	keep = map[string]bool{}
	for name := range want {
		keep[name] = true
	}
	if err := r.applyAddresses(ctx, ds.Addresses, keep); err != nil {
		errs = append(errs, err)
	}

	// Start health checks for workloads that need one.
	for _, w := range ds.Workloads {
		r.ensureHealthCheck(ctx, w)
	}
	// Serverless functions' gateways go over to the deployments that have just been created (ADR 0067).
	r.gw.sync(ctx, ds)
	return errors.Join(errs...)
}

// ensureNetwork creates an environment network with the given subnet (mesh-routable when
// set). A network that exists with a different subnet is recreated in place: its containers
// are disconnected and reconnected with the same aliases.
func (r *Runtime) ensureNetwork(ctx context.Context, name, subnet string) error {
	insp, err := r.docker.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err == nil {
		if subnet == "" || networkHasSubnet(insp.Network, subnet) {
			return nil
		}
		return r.recreateNetwork(ctx, name, subnet, insp.Network)
	}
	return r.createNetwork(ctx, name, subnet)
}

func networkHasSubnet(n network.Inspect, subnet string) bool {
	for _, c := range n.IPAM.Config {
		if c.Subnet.String() == subnet {
			return true
		}
	}
	return false
}

func (r *Runtime) createNetwork(ctx context.Context, name, subnet string) error {
	opts := client.NetworkCreateOptions{Driver: "bridge", Labels: map[string]string{LabelManaged: "true"}}
	if subnet != "" {
		prefix, err := netip.ParsePrefix(subnet)
		if err != nil {
			return err
		}
		opts.IPAM = &network.IPAM{Config: []network.IPAMConfig{{Subnet: prefix, Gateway: prefix.Addr().Next()}}}
		// Containers must be reachable from the mesh; the SERVERA-MESH firewall chain decides
		// who may reach them (see ADR 0011).
		opts.Options = map[string]string{"com.docker.network.bridge.gateway_mode_ipv4": "nat-unprotected"}
	}
	_, err := r.docker.NetworkCreate(ctx, name, opts)
	if err != nil && strings.Contains(err.Error(), "already exists") {
		return nil
	}
	return err
}

func (r *Runtime) recreateNetwork(ctx context.Context, name, subnet string, cur network.Inspect) error {
	r.log.Warn("recreating network with its mesh subnet", "network", name, "subnet", subnet)
	type member struct {
		id      string
		aliases []string
	}
	var members []member
	for id := range cur.Containers {
		ci, err := r.docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			continue
		}
		var aliases []string
		if ci.Container.NetworkSettings != nil {
			if ep, ok := ci.Container.NetworkSettings.Networks[name]; ok && ep != nil {
				aliases = ep.Aliases
			}
		}
		members = append(members, member{id: id, aliases: aliases})
		if _, err := r.docker.NetworkDisconnect(ctx, name, client.NetworkDisconnectOptions{Container: id, Force: true}); err != nil {
			return fmt.Errorf("disconnect %s: %w", id[:12], err)
		}
	}
	if _, err := r.docker.NetworkRemove(ctx, cur.ID, client.NetworkRemoveOptions{}); err != nil {
		return err
	}
	if err := r.createNetwork(ctx, name, subnet); err != nil {
		return err
	}
	var errs []error
	for _, m := range members {
		if err := r.connect(ctx, name, m.id, m.aliases, netip.Addr{}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *Runtime) ensureVolume(ctx context.Context, name string) error {
	if _, err := r.docker.VolumeInspect(ctx, name, client.VolumeInspectOptions{}); err == nil {
		return nil
	}
	_, err := r.docker.VolumeCreate(ctx, client.VolumeCreateOptions{
		Name:   name,
		Labels: map[string]string{LabelManaged: "true"},
	})
	return err
}

// joinSystem joins system containers (the edge, the agent) to every environment network, the edge
// under the names it also answers to there.
func (r *Runtime) joinSystem(ctx context.Context, ds protocol.DesiredState, containers []string) error {
	var errs []error
	for _, sc := range containers {
		var joined map[string]*network.EndpointSettings
		if sc == edgeContainer {
			if res, err := r.docker.ContainerInspect(ctx, sc, client.ContainerInspectOptions{}); err == nil && res.Container.NetworkSettings != nil {
				joined = res.Container.NetworkSettings.Networks
			}
		}
		for _, n := range ds.Networks {
			var aliases []string
			if sc == edgeContainer {
				aliases = slices.Concat(ds.EdgeAliases, n.EdgeAliases)
			}
			// Docker keeps the names a container joined with, so the edge joins again when they are others:
			// a private installation's buckets are at it, a published one's at Cloudflare (ADR 0113).
			// It keeps its address there: an app may hold on to the one it looked up (nginx, the JVM, Bun).
			var addr netip.Addr
			if ep := joined[n.Name]; ep != nil && !sameNames(ep.Aliases, aliases) {
				if _, err := r.docker.NetworkDisconnect(ctx, n.Name, client.NetworkDisconnectOptions{Container: sc}); err != nil {
					errs = append(errs, fmt.Errorf("give %s its names in %s: %w", sc, n.Name, err))
					continue
				}
				addr = ep.IPAddress
			}
			err := r.connect(ctx, n.Name, sc, aliases, addr)
			if err != nil && addr.IsValid() {
				r.log.Warn("could not keep an address; joining with a new one", "container", sc, "network", n.Name, "address", addr, "err", err)
				err = r.connect(ctx, n.Name, sc, aliases, netip.Addr{})
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("connect %s to %s: %w", sc, n.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// sameNames says whether a container joined a network with the names wanted. Older Dockers list its short
// id among them.
func sameNames(have, want []string) bool {
	have = slices.DeleteFunc(slices.Clone(have), func(n string) bool { return shortID.MatchString(n) })
	have, want = slices.Sorted(slices.Values(have)), slices.Sorted(slices.Values(want))
	return slices.Equal(have, want)
}

var shortID = regexp.MustCompile(`^[0-9a-f]{12}$`)

// connect joins a container to a network, at addr when one is given.
func (r *Runtime) connect(ctx context.Context, networkName, containerName string, aliases []string, addr netip.Addr) error {
	ep := &network.EndpointSettings{Aliases: aliases}
	if addr.IsValid() {
		ep.IPAMConfig = &network.EndpointIPAMConfig{IPv4Address: addr}
	}
	for _, sc := range r.systemContainers {
		if sc == containerName {
			// System containers keep their default route on their own network; environment
			// networks are only for reaching workloads.
			ep.GwPriority = -1
		}
	}
	_, err := r.docker.NetworkConnect(ctx, networkName, client.NetworkConnectOptions{
		Container:      containerName,
		EndpointConfig: ep,
	})
	if err != nil && (strings.Contains(err.Error(), "already exists") || strings.Contains(err.Error(), "already attached")) {
		return nil
	}
	return err
}

// listWorkloads returns managed workload containers by name.
func (r *Runtime) listWorkloads(ctx context.Context) (map[string]container.Summary, error) {
	res, err := r.docker.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: client.Filters{}.Add("label", LabelManaged+"=true").Add("label", LabelKind+"=workload"),
	})
	if err != nil {
		return nil, err
	}
	out := map[string]container.Summary{}
	for _, c := range res.Items {
		if len(c.Names) > 0 {
			out[strings.TrimPrefix(c.Names[0], "/")] = c
		}
	}
	return out, nil
}

// errVolumeRestoring: a workload was not started, as what its volume holds is being exchanged.
var errVolumeRestoring = errors.New("a volume of it is being restored")

func (r *Runtime) createWorkload(ctx context.Context, w protocol.Workload) error {
	image, err := r.serviceImage(ctx, w.Image, w.PullAuth, w.ServiceID)
	if err != nil {
		return err
	}
	env := make([]string, 0, len(w.Env))
	for k, v := range w.Env {
		env = append(env, k+"="+v)
	}
	cfg := &container.Config{
		Env: env,
		Labels: map[string]string{
			LabelManaged:               "true",
			LabelKind:                  "workload",
			LabelDeployment:            w.DeploymentID,
			LabelService:               w.ServiceID,
			LabelEnvironment:           w.EnvironmentID,
			LabelConfigHash:            w.ConfigHash,
			LabelReplica:               strconv.Itoa(w.Replica),
			"dev.servera.stop-timeout": strconv.Itoa(max(w.StopTimeout, 1)),
		},
	}
	if w.Function == nil {
		startWith(cfg, w.Command, w.Args)
	}
	cfg.User, cfg.WorkingDir = w.User, w.WorkingDir
	if w.StopTimeout > 0 {
		t := w.StopTimeout
		cfg.StopTimeout = &t
	}
	host := &container.HostConfig{
		RestartPolicy: restartPolicy(w.Restart, w.MaxRestarts),
		LogConfig: container.LogConfig{
			Type:   "json-file",
			Config: map[string]string{"max-size": "20m", "max-file": "5"},
		},
		Init: boolPtr(!r.imageIsInit(ctx, image, w.Command, w.Args)),
		// Hardening defaults: no new privileges, no raw sockets (packet spoofing and sniffing on
		// the environment network), and a process limit so a fork bomb cannot exhaust the node.
		SecurityOpt: []string{"no-new-privileges:true"},
		CapDrop:     []string{"NET_RAW"},
	}
	host.Resources.PidsLimit = int64Ptr(defaultPidsLimit)
	if w.ShmSizeMB > 0 {
		host.ShmSize = int64(w.ShmSizeMB) << 20
	}
	if w.MemoryMB > 0 {
		host.Resources.Memory = int64(w.MemoryMB) << 20
	}
	if w.CPUs > 0 {
		host.Resources.NanoCPUs = int64(w.CPUs * 1e9)
	}
	for _, m := range w.Mounts {
		host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeVolume, Source: m.Volume, Target: m.Path})
	}
	if w.Function != nil {
		// Prepared ahead by the deployment on its first server; another server (a replica, a move)
		// prepares here, once.
		vol, _, err := r.PrepareFunction(ctx, w.Image, w.PullAuth, *w.Function, func(l protocol.LogLine) {
			r.log.Info("prepare function", "workload", w.Name, "line", l.Line)
		})
		if err != nil {
			return fmt.Errorf("prepare the function: %w", err)
		}
		functionContainer(cfg, host, vol, w.Function.Mode)
	}
	start := func(ep *network.EndpointSettings) error {
		netCfg := &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{w.Network: ep}}
		created, err := r.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
			Name: w.Name, Config: cfg, HostConfig: host, NetworkingConfig: netCfg, Image: image,
		})
		if err != nil {
			return err
		}
		// A restore may have begun since Apply looked: an image can take minutes to come.
		if slices.ContainsFunc(w.Mounts, func(m protocol.Mount) bool { return r.restores(m.Volume) }) {
			_, _ = r.docker.ContainerRemove(context.WithoutCancel(ctx), created.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
			return errVolumeRestoring
		}
		// One that was refused before is called failed until it runs: told in between that it starts, the
		// control plane would announce a recovery and a crash with every new try.
		again := r.isRefused(w.Name)
		if !again {
			r.setHealth(w.Name, w.ConfigHash, false, false, "starting")
		}
		if _, err := r.docker.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
			_, _ = r.docker.ContainerRemove(context.WithoutCancel(ctx), created.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
			return err
		}
		if again {
			r.setHealth(w.Name, w.ConfigHash, false, false, "starting")
		}
		return nil
	}
	// Docker may refuse for a moment (a name or an address about to be free). What it refuses twice is
	// the deployment's end, so its reason has to be a lasting one.
	insist := func(ep *network.EndpointSettings) error {
		err := start(ep)
		if err == nil || ctx.Err() != nil || errors.Is(err, errVolumeRestoring) {
			return err
		}
		time.Sleep(startAgain)
		if err = start(ep); errors.Is(err, errVolumeRestoring) {
			return err
		} else if err != nil {
			return fmt.Errorf("the container could not start: %s", dockerSaid(err))
		}
		return nil
	}
	ep := &network.EndpointSettings{Aliases: w.Aliases}
	if ip, ok := r.keptAddr(w); ok {
		// A database keeps its address across deployments: clients that cache the name's address
		// (Bun, the JVM, nginx) would otherwise keep connecting to the old container's address.
		pinned := *ep
		pinned.IPAMConfig = &network.EndpointIPAMConfig{IPv4Address: ip}
		err := start(&pinned)
		if err == nil || errors.Is(err, errVolumeRestoring) {
			return err
		}
		r.log.Warn("could not keep the workload's address; starting with a new one", "name", w.Name, "address", ip, "err", err)
	}
	return insist(ep)
}

// dockerSaid is what Docker says went wrong, without the parts of Docker it passed through.
func dockerSaid(err error) string {
	said := strings.TrimPrefix(err.Error(), "Error response from daemon: ")
	for _, before := range []string{"unable to start container process: ", "error during container init: "} {
		if _, after, ok := strings.Cut(said, before); ok {
			said = after
		}
	}
	return strings.TrimSuffix(said, ": unknown")
}

// startAgain is how long a container that Docker refused waits for its second try.
const startAgain = 2 * time.Second

// startStopped starts a workload's container again. One with a volume may have a pinned address
// (keptAddr), and Docker does not keep it free while the container is stopped: when the server
// starts, another container may get it first, and Docker then refuses this one for good. It gets
// any free address instead; the service's own address (ADR 0028) points at the new one.
func (r *Runtime) startStopped(ctx context.Context, id string, w protocol.Workload) error {
	_, err := r.docker.ContainerStart(ctx, id, client.ContainerStartOptions{})
	if err == nil || !addressTaken(err) {
		return err
	}
	r.log.Warn("the workload's address is taken; starting with a new one", "name", w.Name, "err", err)
	if _, derr := r.docker.NetworkDisconnect(ctx, w.Network, client.NetworkDisconnectOptions{Container: id, Force: true}); derr != nil {
		return errors.Join(err, derr)
	}
	if _, cerr := r.docker.NetworkConnect(ctx, w.Network, client.NetworkConnectOptions{
		Container: id, EndpointConfig: &network.EndpointSettings{Aliases: w.Aliases},
	}); cerr != nil {
		return errors.Join(err, cerr)
	}
	_, err = r.docker.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return err
}

// addressTaken reports whether Docker refused to start a container because another one has its
// address.
func addressTaken(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "address already in use")
}

// stopTimeout is the seconds a workload gets to stop.
func stopTimeout(c container.Summary) int {
	if t, err := strconv.Atoi(c.Labels["dev.servera.stop-timeout"]); err == nil {
		return t
	}
	return 10
}

// sharesVolume reports whether a container mounts a volume the workload mounts.
func sharesVolume(c container.Summary, w protocol.Workload) bool {
	for _, m := range c.Mounts {
		for _, wm := range w.Mounts {
			if m.Type == mount.TypeVolume && m.Name == wm.Volume {
				return true
			}
		}
	}
	return false
}

func addrKey(service, env, replica string) string { return service + "/" + env + "/" + replica }

// keepAddr remembers the address of a workload with a volume that is being removed. Such a
// workload stops before its next deployment starts, so the address is free to hand over.
func (r *Runtime) keepAddr(c container.Summary) {
	if len(c.Mounts) == 0 || c.NetworkSettings == nil {
		return
	}
	for name, ep := range c.NetworkSettings.Networks {
		if strings.HasPrefix(name, "servera-env-") && ep != nil && ep.IPAddress.IsValid() {
			r.mu.Lock()
			r.addrs[addrKey(c.Labels[LabelService], c.Labels[LabelEnvironment], c.Labels[LabelReplica])] = keptAddr{network: name, ip: ep.IPAddress}
			r.mu.Unlock()
		}
	}
}

// keptAddr is the address the workload's previous container had, for a workload with a volume.
func (r *Runtime) keptAddr(w protocol.Workload) (netip.Addr, bool) {
	if len(w.Mounts) == 0 {
		return netip.Addr{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k, ok := r.addrs[addrKey(w.ServiceID, w.EnvironmentID, strconv.Itoa(w.Replica))]
	return k.ip, ok && k.network == w.Network
}

func restartPolicy(policy string, maxRetries int) container.RestartPolicy {
	switch policy {
	case "always":
		return container.RestartPolicy{Name: container.RestartPolicyAlways}
	case "never", "supervised":
		return container.RestartPolicy{Name: container.RestartPolicyDisabled}
	default:
		return container.RestartPolicy{Name: container.RestartPolicyOnFailure, MaximumRetryCount: maxRetries}
	}
}

func boolPtr(b bool) *bool { return &b }

// startWith sets what a container runs in place of the image's own: a start command in a shell, or
// arguments as they are.
func startWith(cfg *container.Config, command, args []string) {
	switch {
	case len(args) > 0:
		cfg.Entrypoint, cfg.Cmd = args, []string{}
	case len(command) > 0:
		cfg.Entrypoint, cfg.Cmd = []string{"/bin/sh", "-c"}, []string{strings.Join(command, " ")}
	}
}

// imageIsInit reports whether the image's own entrypoint is an init that must run as PID 1:
// s6-overlay's /init (Paperless-ngx, the linuxserver.io images) refuses to start under Docker's
// init. Every other workload gets Docker's init, which reaps zombies and forwards signals.
func (r *Runtime) imageIsInit(ctx context.Context, image string, command, args []string) bool {
	if len(args) > 0 {
		return startsInit(nil, args[:1], args[1:])
	}
	if len(command) > 0 {
		return false // the start command replaces the entrypoint
	}
	insp, err := r.docker.ImageInspect(ctx, image)
	if err != nil || insp.Config == nil {
		return false
	}
	return startsInit(command, insp.Config.Entrypoint, insp.Config.Cmd)
}

// startsInit reports whether a container started from an image with this entrypoint and command,
// and the service's own start command, runs s6-overlay's /init as PID 1. Either /init is the
// entrypoint (Paperless-ngx, the linuxserver.io images), or the entrypoint is a script that
// prepares the container and execs its command, which is exactly ["/init"] (serversideup's PHP
// images, Firefly III). A start command of the service's own replaces both, so it keeps Docker's
// init.
func startsInit(command, entrypoint, cmd []string) bool {
	if len(command) > 0 {
		return false
	}
	if len(entrypoint) > 0 && entrypoint[0] == "/init" {
		return true
	}
	return len(cmd) == 1 && cmd[0] == "/init"
}

// ensureImage pulls an image unless it is already present. Images built by Servera are
// always present locally (they are loaded right after the build).
func (r *Runtime) ensureImage(ctx context.Context, ref string) error {
	return r.ensureImageAuth(ctx, ref, "")
}

// ensureImageAuth is ensureImage with the credentials of a private registry (ADR 0050).
func (r *Runtime) ensureImageAuth(ctx context.Context, ref, auth string) error {
	if _, err := r.docker.ImageInspect(ctx, ref); err == nil {
		return nil
	}
	if localOnly(ref) {
		return fmt.Errorf("%s is not on this server: Servera's own images are built or copied here, never pulled "+
			"(on an installation built from source, build this server from the control plane's commit)", ref)
	}
	r.log.Info("pulling image", "image", ref, "private", auth != "")
	if err := r.pullImage(ctx, ref, auth, nil); err != nil {
		return pullError(ref, auth != "", err)
	}
	return nil
}

// pullBackoff is how long a pull waits before each new try after a registry's passing refusal:
// about a minute and a half in all, then the pull fails as it would have.
var pullBackoff = []time.Duration{3 * time.Second, 7 * time.Second, 15 * time.Second, 30 * time.Second, 30 * time.Second}

// pullImage pulls ref, trying again when the registry refuses for a moment (a rate limit, a 5xx,
// a dropped connection): registries limit pulls per minute, and a deploy that pulls several images
// at once, or a CI run, meets that limit for a second. An image or tag that does not exist, or a
// refused login, fails at once. note, when set, tells the deploy log about each wait.
func (r *Runtime) pullImage(ctx context.Context, ref, auth string, note func(string)) error {
	return r.pullImageRetrying(ctx, ref, auth, note, transientPullError)
}

// pullOwnImage pulls one of Servera's release images (the upgrader's), which exist: a name that
// does not resolve then means this server's network or DNS is not working for the moment (a laptop
// just woken or on another Wi-Fi), so it is tried again as long as a refusal would be.
func (r *Runtime) pullOwnImage(ctx context.Context, ref string) error {
	r.log.Info("pulling image", "image", ref)
	err := r.pullImageRetrying(ctx, ref, "", nil, func(err error) bool { return transientPullError(err) || lookupFailed(err) })
	if err != nil {
		return pullError(ref, false, err)
	}
	return nil
}

func (r *Runtime) pullImageRetrying(ctx context.Context, ref, auth string, note func(string), transient func(error) bool) error {
	for attempt := 0; ; attempt++ {
		resp, err := r.docker.ImagePull(ctx, ref, client.ImagePullOptions{RegistryAuth: auth})
		if err == nil {
			err = resp.Wait(ctx)
		}
		if err == nil || ctx.Err() != nil || !transient(err) || attempt >= len(pullBackoff) {
			return err
		}
		wait := pullBackoff[attempt]
		r.log.Warn("pull refused for now, trying again", "image", ref, "in", wait, "err", err)
		if note != nil {
			why := words.Why(err.Error()).String()
			if limitedPull(err.Error()) {
				why = registryName(ref) + " limits how often images can be pulled"
			}
			note(fmt.Sprintf("%s. Trying again in %s", strings.TrimSuffix(why, "."), words.Duration(wait)))
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

// transientPullError says a failed pull may work on another try: the registry limited the rate,
// failed on its side, or the connection broke. Not for a missing image or tag, or a refused login.
func transientPullError(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, s := range []string{"toomanyrequests", "too many requests", "rate limit", "retry-after", " 429",
		" 500 ", " 502", " 503", " 504", "bad gateway", "service unavailable", "gateway timeout",
		"tls handshake timeout", "i/o timeout", "connection reset", "connection refused", "unexpected eof",
		"server misbehaving", "temporary failure in name resolution"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// pullError explains a failed pull. A registry without a build for this node's processor answers
// with a platform string ("no matching manifest for linux/arm64/v8"); say it in words, with what to do.
// A refused pull says whether credentials were sent: without them the image is private or missing,
// with them the registry did not take them (ADR 0050).
func pullError(ref string, private bool, err error) error {
	msg := err.Error()
	switch {
	case lookupFailed(err):
		return fmt.Errorf("this server could not look up %s: the name does not exist, or the server's network or DNS "+
			"is not working right now (a laptop that has just woken or changed networks); try again once it is online (%w)",
			registryHost(ref), err)
	case strings.Contains(msg, "no matching manifest"):
		return fmt.Errorf("%s has no build for this server's processor (%s): run it on a server with one it has, "+
			"or pick a tag or image built for %s", ref, goruntime.GOARCH, goruntime.GOARCH)
	case limitedPull(msg):
		// What the registry answered is a page of advice about its own accounts: the agent's log has it.
		return fmt.Errorf("%s limits how often images can be pulled: try again later, or add an account there under "+
			"Settings → Sources", registryName(ref))
	case missingImage(msg):
		return fmt.Errorf("there is no image %s (%w)", ref, err)
	case refusedPull(msg) && private:
		return fmt.Errorf("the registry refused the saved credentials for %s, or they cannot read it: check them under "+
			"Settings → Sources (%w)", ref, err)
	case refusedPull(msg):
		return fmt.Errorf("%s is private or does not exist: if it is private, add the registry's credentials under "+
			"Settings → Sources (%w)", ref, err)
	}
	return fmt.Errorf("pull %s: %w", ref, err)
}

// limitedPull says a registry turned the pull down for having had too many: Docker Hub counts them by
// address, for everyone who has not signed in.
func limitedPull(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "toomanyrequests") || strings.Contains(m, "too many requests") || strings.Contains(m, "rate limit")
}

// missingImage says the registry knows the repository, but not this tag or digest.
func missingImage(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "manifest unknown") || strings.Contains(m, "manifest_unknown") ||
		strings.Contains(m, "manifest for") && strings.Contains(m, "not found") ||
		strings.HasSuffix(m, ": not found")
}

// lookupFailed says a pull could not resolve the registry's name.
func lookupFailed(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such host") || strings.Contains(msg, "temporary failure in name resolution")
}

// registryName is what people call the registry a reference pulls from.
func registryName(ref string) string {
	if host := registryHost(ref); host != "docker.io" {
		return host
	}
	return "Docker Hub"
}

// registryHost is the registry a reference pulls from: docker.io when it names none.
func registryHost(ref string) string {
	if named, err := reference.ParseNormalizedNamed(ref); err == nil {
		return reference.Domain(named)
	}
	return ref
}

// refusedPull says a registry would not hand the image over: unauthorized, denied, or (as Docker Hub
// says it for a private repository) not found behind a login.
func refusedPull(msg string) bool {
	m := strings.ToLower(msg)
	for _, s := range []string{"unauthorized", "denied", "authentication required", "may require 'docker login'", "no basic auth credentials"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// localOnly reports whether ref names one of Servera's own images: an app's build
// ("servera/<service>:<deployment>"), the stack built from source ("servera/agent:…") or the Postgres
// images every server builds ("servera/postgres:…"). Those exist only where they were built or
// copied. They are never pulled: the name is Docker Hub's "servera" namespace, where anyone holding
// that account could publish an image of the same name.
func localOnly(ref string) bool {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return false
	}
	return reference.Domain(named) == "docker.io" && strings.HasPrefix(reference.Path(named), "servera/")
}

func (r *Runtime) removeContainer(ctx context.Context, id string, timeout int) error {
	_, _ = r.docker.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &timeout})
	_, err := r.docker.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	if err != nil && !strings.Contains(err.Error(), "No such container") {
		return err
	}
	return nil
}

// ---- health checks -------------------------------------------------------------------

func (r *Runtime) setHealth(name, hash string, healthy, failed bool, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setHealthLocked(name, hash, healthy, failed, detail)
}

func (r *Runtime) setHealthLocked(name, hash string, healthy, failed bool, detail string) *healthState {
	h, ok := r.health[name]
	if !ok || h.hash != hash {
		if ok && h.cancel != nil {
			h.cancel()
		}
		h = &healthState{hash: hash, started: time.Now()}
		r.health[name] = h
	}
	h.healthy, h.failed, h.detail, h.refused = healthy, failed, detail, ""
	return h
}

// refuse keeps why a workload has no container, so that the control plane hears it at once and not when
// the deployment's time is up. The next reconcile tries again.
func (r *Runtime) refuse(w protocol.Workload, err error) {
	r.mu.Lock()
	r.setHealthLocked(w.Name, w.ConfigHash, false, true, err.Error()).refused = w.DeploymentID
	r.mu.Unlock()
	r.kickStatus()
}

func (r *Runtime) isRefused(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.health[name]
	return ok && h.refused != ""
}

// dropRefused forgets the workloads without a container that are not tried any more.
func (r *Runtime) dropRefused(gone func(name string) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, h := range r.health {
		if h.refused != "" && gone(name) {
			delete(r.health, name)
		}
	}
}

// refusedStatuses are the workloads that could not be made or started, but for those in existing.
func (r *Runtime) refusedStatuses(existing map[string]container.Summary) []protocol.WorkloadStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []protocol.WorkloadStatus
	for name, h := range r.health {
		if _, ok := existing[name]; h.refused != "" && !ok {
			out = append(out, protocol.WorkloadStatus{Name: name, DeploymentID: h.refused, State: protocol.StateFailed, Detail: h.detail})
		}
	}
	return out
}

func (r *Runtime) dropHealth(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h, ok := r.health[name]; ok {
		if h.cancel != nil {
			h.cancel()
		}
		if h.liveCancel != nil {
			h.liveCancel()
		}
	}
	delete(r.health, name)
}

// ensureHealthCheck starts one checker goroutine per workload revision. A workload is
// healthy when its HTTP health path returns 2xx, or (without a path) when its port accepts
// TCP connections, or (without a port) when it has been running for 3 seconds.
func (r *Runtime) ensureHealthCheck(parent context.Context, w protocol.Workload) {
	r.mu.Lock()
	h, ok := r.health[w.Name]
	if !ok || h.hash != w.ConfigHash {
		if ok && h.liveCancel != nil {
			h.liveCancel()
		}
		h = &healthState{hash: w.ConfigHash, started: time.Now(), detail: "starting"}
		r.health[w.Name] = h
	}
	h.port.set(w)
	h.w = w
	if h.healthy || h.unresponsive {
		// The health check settings are not in the hash: turning liveness on or off, or changing
		// what it checks, takes effect on the running workload.
		r.syncLivenessLocked(h, w)
	}
	if h.cancel != nil || h.healthy || h.failed || h.unresponsive {
		r.mu.Unlock()
		return
	}
	timeout := 300 * time.Second
	if w.Healthcheck != nil && w.Healthcheck.Timeout > 0 {
		timeout = time.Duration(w.Healthcheck.Timeout) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	h.cancel = cancel
	r.mu.Unlock()

	// What it still waits for is said while it waits, not only once the time is up.
	note := func(why string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if cur, ok := r.health[w.Name]; ok && cur.hash == w.ConfigHash && cur.detail != why {
			cur.detail = why
			r.kickStatus()
		}
	}
	go func() {
		defer cancel()
		err := r.waitHealthy(ctx, w, note)
		r.mu.Lock()
		defer r.mu.Unlock()
		cur, ok := r.health[w.Name]
		if !ok || cur.hash != w.ConfigHash {
			return
		}
		cur.cancel = nil
		if err != nil {
			cur.failed, cur.detail = true, err.Error()
			r.log.Warn("health check failed", "name", w.Name, "err", err)
		} else {
			cur.healthy, cur.detail = true, ""
			r.syncLivenessLocked(cur, w)
		}
		r.kickStatus() // the control plane hears it now, not at the next report
	}()
}

// defaultPidsLimit caps processes per container: far above what apps and databases use, low
// enough that a runaway fork loop stays inside its container.
const defaultPidsLimit = 4096

func int64Ptr(v int64) *int64 { return &v }

// quietStart is how long a workload that nothing can be asked of keeps running to count as healthy.
const quietStart = 5 * time.Second

// finishedJob says a container that exited did its work: it exited cleanly, nothing waits for its
// port, and it either is not restarted or ran long enough to have counted as healthy. A port alone
// does not make it a server: a service with no published port takes the one its image exposes, so a
// one-shot job that runs the app's own image (a template's admin setup) has one, and it would
// otherwise fail when it finishes within the seconds a running container needs to count as healthy.
func finishedJob(w protocol.Workload, exitCode int, ran time.Duration) bool {
	return exitCode == 0 && !w.WaitForPort && (w.Restart == "never" || w.Healthcheck == nil && ran > quietStart)
}

// ranFor is how long a container that exited had run.
func ranFor(st *container.State) time.Duration {
	started, err := time.Parse(time.RFC3339Nano, st.StartedAt)
	ended, eerr := time.Parse(time.RFC3339Nano, st.FinishedAt)
	if err != nil || eerr != nil {
		return 0
	}
	return ended.Sub(started)
}

// endedWithServer says a container ended cleanly because its server, or Docker there, was stopped. Docker
// starts such a one again only with the policy "always": for "on-failure" it looks at the exit code, and an
// app that closes well when it is told to stop has 0. What tells the two apart is that every container
// stops then: the edge and the agent, which Docker started again, ended at the same time as it did.
func (r *Runtime) endedWithServer(ctx context.Context, st *container.State) bool {
	if st == nil || st.Status != container.StateExited || st.ExitCode != 0 || len(r.systemContainers) < 2 {
		return false
	}
	ended, err := time.Parse(time.RFC3339Nano, st.FinishedAt)
	if err != nil {
		return false
	}
	const together = 30 * time.Second // what Docker gives containers to stop, twice
	var first, last time.Time
	for _, name := range r.systemContainers {
		insp, err := r.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if err != nil || insp.Container.State == nil {
			return false
		}
		// A container that runs keeps the time it ended before that.
		down, err := time.Parse(time.RFC3339Nano, insp.Container.State.FinishedAt)
		if err != nil || down.Year() < 2000 {
			return false
		}
		up, err := time.Parse(time.RFC3339Nano, insp.Container.State.StartedAt)
		if err != nil || !ended.Before(up) {
			return false
		}
		if first.IsZero() || down.Before(first) {
			first = down
		}
		if down.After(last) {
			last = down
		}
	}
	return last.Sub(first) < together && ended.After(first.Add(-together))
}

// healthClient asks a workload's health path. Redirects are not followed: the agent must not fetch
// whatever URL an app points it to (cloud metadata, the node's own services). A redirect counts as
// healthy, like Kubernetes.
var healthClient = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// probe runs a workload's check once: its health path, its health command, or a connection to its
// port. checked is false when it has none of them (a worker without a port or command).
func (r *Runtime) probe(ctx context.Context, w protocol.Workload, tcp bool) (checked bool, err error) {
	hc := w.Healthcheck
	switch {
	case hc != nil && hc.Path != "" && w.Port > 0:
		url := fmt.Sprintf("http://%s:%d%s", w.Name, w.Port, hc.Path)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return true, err
		}
		resp, err := healthClient.Do(req)
		if err != nil {
			return true, fmt.Errorf("health check %s: %w", hc.Path, err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return true, nil
		}
		return true, fmt.Errorf("health check %s returned %d", hc.Path, resp.StatusCode)
	case hc != nil && hc.Command != "":
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var out bytes.Buffer
		code, err := r.execIn(cctx, w.Name, []string{"sh", "-c", hc.Command}, nil, &limitedWriter{w: &out, n: 512}, &limitedWriter{w: &out, n: 512})
		switch {
		case cctx.Err() != nil && ctx.Err() == nil:
			return true, errors.New("health command did not finish within 10 seconds")
		case err != nil:
			return true, fmt.Errorf("health command: %w", err)
		case code != 0:
			msg := strings.TrimSpace(out.String())
			if msg != "" {
				return true, fmt.Errorf("health command exited with code %d: %s", code, firstLine(msg))
			}
			return true, fmt.Errorf("health command exited with code %d", code)
		}
		return true, nil
	case w.Port > 0 && tcp:
		var d net.Dialer
		dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		conn, err := d.DialContext(dctx, "tcp", net.JoinHostPort(w.Name, strconv.Itoa(w.Port)))
		if err != nil {
			return true, fmt.Errorf("port %d %w", w.Port, errSilent)
		}
		conn.Close()
		return true, nil
	}
	return false, nil
}

// limitedWriter keeps the first n bytes of a health command's output, for its error.
type limitedWriter struct {
	w *bytes.Buffer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if room := l.n - l.w.Len(); room > 0 {
		l.w.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return words.Cut(line, 200)
}

// slowStart is how long a container may take to answer before what its check finds is worth telling:
// most apps refuse connections for a moment while they come up.
const slowStart = 10 * time.Second

func (r *Runtime) waitHealthy(ctx context.Context, w protocol.Workload, note func(string)) error {
	var lastErr error
	begun := time.Now()
	for {
		insp, err := r.docker.ContainerInspect(ctx, w.Name, client.ContainerInspectOptions{})
		if err == nil && insp.Container.State != nil {
			st := insp.Container.State
			if st.Status == container.StateExited || st.Status == container.StateDead {
				if finishedJob(w, st.ExitCode, ranFor(st)) {
					return nil // a job that finished successfully
				}
				lastErr = fmt.Errorf("container exited with code %d", st.ExitCode)
				if st.OOMKilled {
					lastErr = errors.New("container was killed: out of memory")
				}
			} else if st.Running {
				checked, err := r.probe(ctx, w, w.WaitForPort)
				switch {
				case checked && err == nil:
					return nil
				case checked:
					lastErr = err
					if time.Since(begun) >= slowStart && ctx.Err() == nil {
						lastErr = r.elsewhere(ctx, w, err)
						note(lastErr.Error())
					}
				default:
					// No traffic to wait for: healthy once it keeps running for a few seconds.
					if started, err := time.Parse(time.RFC3339Nano, st.StartedAt); err == nil && time.Since(started) > quietStart {
						return nil
					}
				}
			}
		} else if err != nil {
			lastErr = err
		}
		// Often at first, when most apps come up, then every 2 s: a deploy goes live as soon as it
		// answers.
		wait := 2 * time.Second
		if time.Since(begun) < slowStart {
			wait = 100 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			if lastErr == nil {
				lastErr = errors.New("timed out")
			}
			return fmt.Errorf("not healthy before timeout: %w", lastErr)
		case <-time.After(wait):
		}
	}
}

const statusConcurrency = 16

// Status reports every managed workload with its health and resource usage.
func (r *Runtime) Status(ctx context.Context) ([]protocol.WorkloadStatus, error) {
	all, err := r.containers.all(ctx)
	if err != nil {
		return nil, err
	}
	existing := map[string]container.Summary{}
	for _, c := range all {
		if isWorkload(c) && len(c.Names) > 0 {
			existing[strings.TrimPrefix(c.Names[0], "/")] = c
		}
	}
	type item struct {
		name string
		c    container.Summary
	}
	items := make([]item, 0, len(existing))
	for name, c := range existing {
		items = append(items, item{name: name, c: c})
	}

	out := make([]protocol.WorkloadStatus, len(items))
	sem := make(chan struct{}, statusConcurrency)
	var wg sync.WaitGroup
	for i, it := range items {
		sem <- struct{}{}
		wg.Add(1)
		go func(idx int, name string, c container.Summary) {
			defer wg.Done()
			defer func() { <-sem }()

			ws := protocol.WorkloadStatus{Name: name, DeploymentID: c.Labels[LabelDeployment]}
			var ended *container.State
			insp, err := r.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
			if err == nil {
				if ns := insp.Container.NetworkSettings; ns != nil {
					for netName, ep := range ns.Networks {
						if strings.HasPrefix(netName, "servera-env-") && ep != nil && ep.IPAddress.IsValid() {
							ws.IP = ep.IPAddress.String()
						}
					}
				}
				st := insp.Container.State
				ws.Restarts = insp.Container.RestartCount
				r.mu.Lock()
				if h := r.health[name]; h != nil {
					ws.Restarts += h.liveRestarts
				}
				r.mu.Unlock()
				if st != nil {
					ended = st
					ws.ExitCode = st.ExitCode
					ws.OOMKilled = st.OOMKilled
					ws.StartedAt, _ = time.Parse(time.RFC3339Nano, st.StartedAt)
				}
			}
			r.mu.Lock()
			h := r.health[name]
			r.mu.Unlock()
			restoring := slices.ContainsFunc(c.Mounts, func(m container.MountPoint) bool { return r.restores(m.Name) })
			gwState := r.gw.state(name)
			switch {
			case gwState == instancePaused || c.State == container.StatePaused && gwState != "":
				ws.State = protocol.StateIdle
			case gwState == instanceRunning && c.State == container.StateRunning:
				ws.State = protocol.StateHealthy
			case restoring:
				ws.State, ws.Detail = protocol.StateStarting, "restoring a volume backup"
			case c.State == container.StateExited || c.State == container.StateDead:
				ws.State = protocol.StateExited
				switch {
				case ended == nil || ended.ExitCode != 0:
				case h == nil:
					return // this agent has just started: whether it is a job is not known before the first reconcile
				case finishedJob(h.w, 0, ranFor(ended)), h.healthy && h.w.Restart == "supervised": // the agent starts that one
					ws.State = protocol.StateHealthy
				case r.endedWithServer(ctx, ended):
					ws.State, ws.Detail = protocol.StateStarting, "starting after its server"
				}
			case c.State == container.StateRestarting:
				ws.State, ws.Detail = protocol.StateStarting, "restarting after a crash"
			case h != nil && h.failed:
				ws.State, ws.Detail = protocol.StateFailed, h.detail
			case h != nil && h.unresponsive:
				ws.State, ws.Detail = protocol.StateUnresponsive, h.detail
			case h != nil && h.healthy:
				ws.State = protocol.StateHealthy
			default:
				ws.State = protocol.StateStarting
				if h != nil {
					ws.Detail = h.detail
				}
			}
			if c.State == container.StateRunning {
				if ws.State == protocol.StateHealthy && gwState == "" {
					ws.SilentPort, ws.Listening = r.silentPort(ctx, name)
				}
				u, _ := r.usage(ctx, c.ID)
				ws.CPUPercent, ws.MemoryBytes, ws.NetRxBytes, ws.NetTxBytes = u.cpu, u.mem, u.rx, u.tx
			}
			out[idx] = ws
		}(i, it.name, it.c)
	}
	wg.Wait()
	out = slices.DeleteFunc(out, func(ws protocol.WorkloadStatus) bool { return ws.Name == "" })
	return append(out, r.refusedStatuses(existing)...), nil
}

// syncRestartPolicy gives a container the restart policy its workload wants, without recreating it.
func (r *Runtime) syncRestartPolicy(ctx context.Context, id string, w protocol.Workload) error {
	want := restartPolicy(w.Restart, w.MaxRestarts)
	insp, err := r.docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	if insp.Container.HostConfig == nil {
		return nil
	}
	have := insp.Container.HostConfig.RestartPolicy
	if have.Name == want.Name && (want.Name != container.RestartPolicyOnFailure || have.MaximumRetryCount == want.MaximumRetryCount) {
		return nil
	}
	r.log.Info("restart policy changed", "name", w.Name, "from", have.Name, "to", want.Name)
	_, err = r.docker.ContainerUpdate(ctx, id, client.ContainerUpdateOptions{RestartPolicy: &want})
	return err
}

// SupervisedDown reports whether a workload the agent restarts itself has stopped, so the agent
// can start it without waiting for its next reconcile.
func (r *Runtime) SupervisedDown(ws []protocol.WorkloadStatus) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range ws {
		if r.supervised[w.Name] && (w.State == protocol.StateExited || w.State == protocol.StateFailed) {
			return true
		}
	}
	return false
}
