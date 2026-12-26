// Package agent implements the Servera node agent: it keeps one connection to the control
// plane, converges the node's containers to the desired state and runs builds, backups and
// log streams on request.
package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/home"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/takeover"
	"github.com/servera-build/servera/internal/wire"
)

// Config configures an agent.
type Config struct {
	ServerURL    string // ws(s)://host/api/agent/connect
	Token        string // node token issued by the control plane
	Version      string
	BuildKitAddr string
	EdgeAdmin    string // Caddy admin API, e.g. http://servera-edge:2019
	ACMEEmail    string
	AskListen    string // address for the on-demand TLS permission endpoint, e.g. :9090
	AskURL       string // how Caddy reaches it, e.g. http://servera-agent:9090/ask
	DataDir      string // /var/lib/servera
	// SystemContainers are joined to every environment network (the edge proxy and the agent).
	SystemContainers []string
	// AgentImage is this agent's own image; it also runs the mesh helper, proxies and
	// volume transfers.
	AgentImage string
	// UpgradeRegistry is an image prefix that upgrades asked for by the control plane may come from,
	// besides this agent's own and Servera's (ADR 0117).
	UpgradeRegistry string
	// MeshEndpoint is how other nodes reach this node's WireGuard port (host:port).
	MeshEndpoint string
	// Witness: installed to vote on automatic takeover only (ADR 0033): it takes no work.
	Witness bool
	// NoPublicAddress: the server is behind a router (ADR 0085): it has no mesh endpoint, and
	// the others learn its address from its packets.
	NoPublicAddress bool
	// NetworkGrace is how old a network of a gone environment must be before it is removed
	// (DefaultNetworkGrace if zero).
	NetworkGrace time.Duration
}

type Agent struct {
	// edgeRoutes are the routes the edge last took (ADR 0066).
	edgeRoutes atomic.Pointer[[]protocol.Route]
	// challenges limits how many certificate checks other servers are asked about at once.
	challenges turnstile
	wakes      wakeLimiter
	cfg        Config
	log        *slog.Logger
	docker     *client.Client
	runtime    *Runtime
	shipper    *logShipper
	edge       *Edge
	edgeKept   string // the start of the edge's container that keepEdgeConnections has seen
	edge6      edge6Tried
	builder    *Builder
	access     *AccessLog

	desiredMu sync.Mutex
	desired   *protocol.DesiredState
	applied   int64
	applyErr  string
	envsReady map[string]bool // the environment networks the last pass put in place, with their addresses
	kick      chan struct{}

	reqMu    sync.Mutex
	requests map[string]context.CancelFunc

	// The control-plane connection of the current session, if any. Finite jobs (builds, backups,
	// one-off commands, copies) outlive a dropped connection: they report progress and their result
	// over whichever connection is current, and the result is kept in finished for the next session
	// to hear it again.
	connMu   sync.Mutex
	conn     *wire.Conn
	finished map[string]keptResult
	runCtx   context.Context

	hostUsage               hostUsage
	meshPrivate, meshPublic string
	inputs                  map[string]chan protocol.Input
	takeover                *takeoverSvc
	urls                    *serverURLs // the control plane's address, which can move (ADR 0095)
	cp                      *controlPlane
	sessionCancel           context.CancelFunc
	meshKept                []byte // the mesh as last written to disk (ADR 0115)
}

// cancelSession ends the current session; the agent reconnects (at the address it now follows).
func (a *Agent) cancelSession() {
	a.connMu.Lock()
	c := a.sessionCancel
	a.connMu.Unlock()
	if c != nil {
		c()
	}
}

// bootID tells this process from the one before it (protocol.Hello.Boot).
var bootID = rand.Text()

func New(cfg Config, log *slog.Logger) (*Agent, error) {
	docker, err := client.New(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("docker client: %w", err)
	}
	for _, d := range []string{"builds", "backups"} {
		if err := os.MkdirAll(cfg.DataDir+"/"+d, 0o700); err != nil {
			return nil, err
		}
	}
	dropMoved(cfg.DataDir)
	priv, pub, err := meshKeys(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("mesh keys: %w", err)
	}
	rt := NewRuntime(docker, log, cfg.SystemContainers)
	rt.SetAgentImage(cfg.AgentImage)
	rt.upgradeRegistry = cfg.UpgradeRegistry
	rt.bundleDir = cfg.DataDir + "/functions"
	urls := loadServerURLs(cfg.DataDir, cfg.ServerURL)
	cp := newControlPlane(docker, cfg.DataDir, cfg.Token, log)
	rt.downloadBundle = bundleDownloader(urls.http, cp)
	rt.networkGrace = cfg.NetworkGrace
	a := &Agent{
		meshPrivate: priv,
		meshPublic:  pub,
		cfg:         cfg,
		log:         log,
		docker:      docker,
		runtime:     rt,
		shipper:     newLogShipper(docker, rt.containers, cfg.DataDir, log),
		edge:        NewEdge(cfg.EdgeAdmin, cfg.ACMEEmail, cfg.AskURL),
		challenges:  make(turnstile, challengesAtOnce),
		access:      NewAccessLog("", log),
		builder: &Builder{BuildKitAddr: cfg.BuildKitAddr, WorkDir: cfg.DataDir + "/builds", Docker: docker,
			ServerURL: urls.http, Client: cp.http, Bearer: cp.bearer},
		kick:     make(chan struct{}, 1),
		requests: map[string]context.CancelFunc{},
		finished: map[string]keptResult{},
		urls:     urls,
		cp:       cp,
	}
	a.access.keepCounts(cfg.DataDir + "/requests.json.gz")
	tk, err := newTakeoverSvc(a)
	if err != nil {
		return nil, fmt.Errorf("takeover: %w", err)
	}
	a.takeover = tk
	rt.hold = tk.Hold
	return a, nil
}

// Run connects to the control plane and reconnects with backoff until ctx is done.
// Workloads keep running while the control plane is unreachable.
func (a *Agent) Run(ctx context.Context) error {
	a.runCtx = ctx
	defer a.access.saveCounts()
	go a.serveAsk(ctx)
	go a.runtime.gw.idle(ctx)
	if sock := a.edge.AccessSocket; sock != "" {
		go func() {
			if err := a.access.Listen(ctx, sock); err != nil {
				a.log.Error("edge access log", "err", err)
			}
		}()
	}
	a.restoreMesh(ctx)
	go a.reconcileLoop(ctx)
	go a.watchSystemRestarts(ctx)
	go a.syncGuardLoop(ctx)
	go a.takeover.Start(ctx)
	go a.runtime.containers.watch(ctx)
	go a.runtime.RunVolumeMeter(ctx)
	go a.runtime.RunContainerMeter(ctx)
	go a.shipper.Run(ctx)
	backoff := time.Second
	for {
		started := time.Now()
		err := a.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) > time.Minute || cleanClose(err) {
			// A session that ran a while, or one the other side closed on purpose (an edge reloading
			// its routes closes every WebSocket through it): back at once, not after a backoff that
			// a few reloads in a row would have grown to half a minute.
			backoff = time.Second
		}
		if a.urls.takeRedial() {
			// It left to follow the dashboard's new address: dial it now, whatever the backoff.
			backoff = time.Second
			continue
		}
		a.log.Warn("disconnected from control plane", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, longestWait(a.urls.dialTarget()))
	}
}

// cleanClose says whether a session ended with the peer's close frame saying it is going away, as
// a proxy does on reload or a server on shutdown, rather than a failure to reach it.
func cleanClose(err error) bool {
	s := websocket.CloseStatus(err)
	return s == websocket.StatusGoingAway || s == websocket.StatusServiceRestart
}

func (a *Agent) session(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.connMu.Lock()
	a.sessionCancel = cancel
	a.connMu.Unlock()
	url := a.urls.dialTarget()
	conn, err := a.cp.connect(ctx, url, a.urls.better())
	if err != nil {
		a.urls.failed()
		return err
	}
	defer conn.Close("bye")
	token := ""
	if conn.Sealed() {
		token = a.cfg.Token
	}

	known, err := readHomeTerm(a.cfg.DataDir)
	if err != nil {
		return err
	}
	if err := conn.Send(ctx, protocol.TypeHello, "", protocol.Hello{
		Token:           token,
		HomeTerm:        known.Term,
		HomeProof:       known.Proof,
		ProtocolVersion: protocol.Version,
		AgentVersion:    a.cfg.Version,
		Hostname:        hostname(),
		Capacity:        a.capacity(ctx),
		WGPublicKey:     a.meshPublic,
		MeshEndpoint:    a.meshEndpoint(),
		Boot:            bootID,
		Jobs:            a.knownJobs(),
		Witness:         a.cfg.Witness,
		NoPublicAddress: a.cfg.NoPublicAddress,
		Features:        []string{protocol.FeatureAddresses, protocol.FeatureUpgrader, protocol.FeatureImageCopy, protocol.FeatureImageNames, protocol.FeatureImageGC, protocol.FeatureVolumeGC, protocol.FeatureSupervised, protocol.FeatureNetworkPrune, protocol.FeatureTakeover, protocol.FeatureStaticBuild, protocol.FeatureEdgeAuth, protocol.FeaturePooler, protocol.FeatureSleep, protocol.FeatureFunctions, protocol.FeatureGateway, protocol.FeatureUnavailable, protocol.FeatureTunnel, protocol.FeatureServerURL, protocol.FeatureWildcardCert, protocol.FeaturePageCheck, protocol.FeatureJobs, protocol.FeatureExecWaits, protocol.FeatureHome, protocol.FeatureUploads, protocol.FeatureStorageName, protocol.FeatureExtensionName, protocol.FeatureStartArgs},
	}); err != nil {
		return err
	}
	env, err := conn.Recv(ctx)
	if err != nil {
		return err
	}
	if env.Type != protocol.TypeWelcome {
		a.urls.failed()
		return fmt.Errorf("expected welcome, got %q", env.Type)
	}
	var welcome protocol.Welcome
	_ = json.Unmarshal(env.Data, &welcome)
	if err := a.acceptHome(welcome.HomeTerm, welcome.HomeProof); err != nil {
		a.urls.failed()
		return err
	}
	a.cp.sealed.Store(conn.Sealed())
	a.urls.connected(url, welcome.NodeID)
	a.log.Info("connected to control plane", "url", url, "proven", conn.Sealed())
	a.setConn(conn)
	defer a.dropConn(conn)
	a.reportFinished(ctx, conn)
	sure := a.cp.certain(conn.Sealed(), url)

	go a.statusLoop(ctx, conn)
	go a.shipper.Send(ctx, func(lines []protocol.ShippedLog) error {
		return conn.Send(ctx, protocol.TypeLogs, "", lines)
	})
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := conn.Ping(ctx); err != nil {
					cancel()
					return
				}
			}
		}
	}()

	for {
		env, err := conn.Recv(ctx)
		if err != nil {
			return err
		}
		switch env.Type {
		case protocol.TypeDesiredState:
			var ds protocol.DesiredState
			if err := json.Unmarshal(env.Data, &ds); err != nil {
				a.log.Error("bad desired state", "err", err)
				continue
			}
			if err := checkDesired(&ds); err != nil {
				a.log.Error("refused the desired state", "revision", ds.Revision, "err", err)
				a.desiredMu.Lock()
				a.applyErr = err.Error()
				a.desiredMu.Unlock()
				continue
			}
			if to := ds.ControlPlane; to != nil && !sure {
				// The address it names would say who answers there, on the word of nobody.
				if !sameURL(to.URL, url) {
					a.log.Warn("not following the dashboard to its new address: this control plane has not proven itself", "url", to.URL)
				}
				ds.ControlPlane = nil
			}
			a.setDesired(&ds)
			if ds.ControlPlane != nil {
				go a.followControlPlane(ctx, ds.ControlPlane, ds.Revision, a.cancelSession)
			}
		case protocol.TypeRequest:
			var req protocol.Request
			if err := json.Unmarshal(env.Data, &req); err != nil {
				_ = conn.Send(ctx, protocol.TypeResult, env.ID, protocol.Result{Error: "bad request"})
				continue
			}
			if err := mayAsk(req, sure); err != nil {
				a.log.Warn("refused a request", "kind", req.Kind, "err", err)
				_ = conn.Send(ctx, protocol.TypeResult, env.ID, protocol.Result{Error: err.Error()})
				continue
			}
			// Finite jobs run on the agent's lifetime, not the connection's: a dropped connection
			// must not cancel a build or a backup half-way.
			parent := ctx
			if protocol.Durable(req.Kind) && a.runCtx != nil {
				parent = a.runCtx
			}
			rctx, cancel := a.begin(parent, env.ID)
			go a.handleRequest(rctx, cancel, conn, env.ID, req)
		case protocol.TypeInput:
			if in, err := decodeInput(env.Data); err == nil {
				select {
				case a.inputChannel(env.ID) <- in:
				default: // the command is not reading its input fast enough; drop
				}
			}
		case protocol.TypeCancel:
			a.reqMu.Lock()
			if c, ok := a.requests[env.ID]; ok {
				c()
			}
			a.reqMu.Unlock()
		}
	}
}

func (a *Agent) setDesired(ds *protocol.DesiredState) {
	a.desiredMu.Lock()
	if a.desired == nil || ds.Revision >= a.desired.Revision {
		a.desired = ds
	}
	a.desiredMu.Unlock()
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

func (a *Agent) setEnvsReady(networks []protocol.Network) {
	ready := make(map[string]bool, len(networks))
	for _, n := range networks {
		ready[n.Name] = true
	}
	a.desiredMu.Lock()
	a.envsReady = ready
	a.desiredMu.Unlock()
}

// envWait is how long a one-off command waits for its environment. A pass that pulls a large image for
// something else can take longer, and the command may not need what is still missing.
const envWait = 30 * time.Second

// waitForEnv waits until an environment that was just brought to this node is in place: the addresses of
// its services, and the way to the ones on other nodes. The control plane says so before it asks for a
// command there; one that says nothing of the network is not waited for.
func (a *Agent) waitForEnv(ctx context.Context, network string) {
	for deadline := time.Now().Add(envWait); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(50 * time.Millisecond) {
		a.desiredMu.Lock()
		coming := a.desired != nil && !a.envsReady[network] &&
			slices.ContainsFunc(a.desired.Networks, func(n protocol.Network) bool { return n.Name == network })
		a.desiredMu.Unlock()
		if !coming {
			return
		}
	}
}

// kickReconcile applies the desired state again now.
func (a *Agent) kickReconcile() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

// reconcileLoop applies the latest desired state on every change and every 30s, so
// manual changes on the host (a removed container, a stopped proxy) are repaired.
func (a *Agent) reconcileLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		// Before the first pass too: nothing may start on a volume whose restore was cut half-way.
		if err := a.runtime.resumeVolumeWork(ctx, ""); err != nil {
			a.log.Error("resume volume work", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-a.kick:
		case <-t.C:
		}
		a.desiredMu.Lock()
		ds := a.desired
		a.desiredMu.Unlock()
		if ds == nil {
			continue
		}
		// The same desired state is not sent twice: a new address that did not answer is checked
		// again from here (at most once a minute).
		if ds.ControlPlane != nil {
			go a.followControlPlane(ctx, ds.ControlPlane, ds.Revision, a.cancelSession)
		}
		actx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		if eerr := a.edge.Ahead(actx, ds.Routes); eerr != nil {
			a.log.Warn("lead to Servera before an extension starts", "err", eerr)
		}
		err := a.runtime.Apply(actx, *ds)
		if ds.Mesh != nil {
			if merr := a.runtime.applyMesh(actx, a.cfg.AgentImage, a.meshPrivate, *ds.Mesh, ds.Networks); merr != nil {
				err = errors.Join(err, fmt.Errorf("mesh: %w", merr))
			} else {
				a.keepMesh(*ds.Mesh, ds.Networks)
			}
		}
		a.setEnvsReady(ds.Networks)
		if derr := a.runtime.applyFormerDoor(actx, a.cfg.AgentImage, ds.HomeDoor, ds.Mesh); derr != nil {
			err = errors.Join(err, fmt.Errorf("pass connections on to the home: %w", derr))
		}
		if perr := a.runtime.applyProxies(actx, a.cfg.AgentImage, a.cfg.DataDir, ds.Proxies); perr != nil {
			err = errors.Join(err, perr)
		}
		if perr := a.runtime.applyPoolers(actx, ds.Poolers); perr != nil {
			err = errors.Join(err, fmt.Errorf("poolers: %w", perr))
		}
		if terr := a.takeover.Apply(actx, ds.Takeover); terr != nil {
			err = errors.Join(err, terr)
		}
		if terr := a.runtime.applyTunnel(actx, ds.Tunnel); terr != nil {
			err = errors.Join(err, fmt.Errorf("cloudflare tunnel: %w", terr))
		}
		// Behind a tunnel (ADR 0086) the connector on servera-system is a proxy the edge believes.
		a.edge.TunnelSubnet = ""
		if ds.BehindTunnel {
			a.edge.TunnelSubnet = a.runtime.systemSubnet(actx)
		}
		a.edge.Mark, a.edge.Inside = ds.EdgeMark, nil
		a.edge.ChallengesTo, a.edge.SharesNames = ds.ChallengesTo, len(ds.EdgePeers) > 0
		for _, n := range ds.Networks {
			if _, err := netip.ParsePrefix(n.Subnet); err == nil {
				a.edge.Inside = append(a.edge.Inside, n.Subnet)
			}
		}
		a.edge.Wildcard = ds.Wildcard // the free name's certificate, on the edge it points at (ADR 0094)
		a.access.SetRoutes(ds.Routes)
		certs := tcpCertHosts(ds.Proxies)
		if kerr := a.keepEdgeConnections(actx); kerr != nil {
			a.log.Warn("keep the edge's waiting connections across a reload", "err", kerr)
		}
		if eerr := a.edge.Apply(actx, ds.Routes, certs...); eerr != nil {
			err = errors.Join(err, eerr)
		} else {
			a.edgeRoutes.Store(&ds.Routes) // what the edge serves now: a waking request waits for it (ADR 0066)
		}
		if cerr := a.runtime.syncTCPCerts(actx, a.cfg.DataDir, certs); cerr != nil {
			err = errors.Join(err, fmt.Errorf("tcp proxy certificates: %w", cerr))
		}
		if eerr := a.ensureEdge6(actx); eerr != nil {
			a.log.Warn("tell visitors over IPv6 apart", "err", eerr)
		}
		cancel()
		a.desiredMu.Lock()
		news := a.applied != ds.Revision
		a.applied = ds.Revision
		a.applyErr = ""
		if err != nil {
			a.applyErr = err.Error()
			a.log.Error("apply desired state", "revision", ds.Revision, "err", err)
		}
		a.desiredMu.Unlock()
		if news {
			a.runtime.kickStatus() // a deployment waits to be called live until its address leads to it
		}
	}
}

func (a *Agent) statusLoop(ctx context.Context, conn *wire.Conn) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		ws, err := a.runtime.Status(ctx)
		if err == nil {
			a.desiredMu.Lock()
			st := protocol.NodeStatus{Revision: a.applied, Error: a.applyErr, Workloads: ws, Capacity: a.capacity(ctx), VolumeSize: a.runtime.VolumeSizes(), Others: a.runtime.OtherContainers(), Disk: a.runtime.DiskUse(), EnvNetworks: a.runtime.EnvNetworks(), Takeover: a.takeover.Status(),
				LastRequests: a.access.LastRequests(), NetworkAddrs: a.runtime.selfAddrs(ctx), Functions: a.runtime.gw.statuses(),
				MeshHandshakes: a.runtime.meshHandshakes(ctx)}
			a.desiredMu.Unlock()
			if err := conn.Send(ctx, protocol.TypeNodeStatus, "", st); err != nil {
				return
			}
			if a.runtime.SupervisedDown(ws) {
				select { // start it now rather than at the next reconcile
				case a.kick <- struct{}{}:
				default:
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.runtime.statusKick:
		}
	}
}

// begin takes note of a request before it runs, so a Hello right after it knows it.
func (a *Agent) begin(parent context.Context, id string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	a.reqMu.Lock()
	a.requests[id] = cancel
	a.reqMu.Unlock()
	return ctx, cancel
}

func (a *Agent) handleRequest(ctx context.Context, cancel context.CancelFunc, conn *wire.Conn, id string, req protocol.Request) {
	defer func() {
		cancel()
		a.reqMu.Lock()
		delete(a.requests, id)
		a.reqMu.Unlock()
	}()

	// Log lines are batched to keep frame count low during verbose builds.
	batcher := newBatcher(ctx, conn, id)
	if protocol.Durable(req.Kind) {
		batcher.current = a.currentConn
	}
	defer batcher.close()
	send := func(l protocol.LogLine) { batcher.add(l) }
	logf := func(stream, line string) { send(protocol.LogLine{TS: time.Now(), Stream: stream, Line: line}) }

	var data any
	var err error
	switch req.Kind {
	case protocol.RequestFetchFiles:
		var p protocol.FetchFilesRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.builder.FetchFiles(ctx, p, logf)
		}
	case protocol.RequestBuild:
		var p protocol.BuildRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.builder.Build(ctx, p, logf)
		}
	case protocol.RequestHTTPLogs:
		var p protocol.HTTPLogsRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data = a.access.Logs(p)
		}
	case protocol.RequestHTTPMetrics:
		var p protocol.HTTPMetricsRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data = a.access.Metrics(p)
		}
	case protocol.RequestHTTPSummary:
		var p protocol.HTTPSummaryRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data = a.access.Summary(p)
		}
	case protocol.RequestPages:
		var p protocol.PagesRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data = a.access.Pages(p)
		}
	case protocol.RequestCheckPages:
		var p protocol.CheckPagesRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.CheckPages(ctx, p, a.access)
		}
	case protocol.RequestLogs:
		var p protocol.LogsRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.runtime.StreamLogs(ctx, p, send)
		}
	case protocol.RequestInvoke:
		var p protocol.InvokeRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.Invoke(ctx, p)
		}
	case protocol.RequestPrepareFunction:
		var p protocol.PrepareFunctionRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			var res protocol.PrepareFunctionResult
			res.Volume, res.Prepared, err = a.runtime.PrepareFunction(ctx, p.Image, p.PullAuth, p.Function, send)
			data = res
		}
	case protocol.RequestExec:
		var p protocol.ExecRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			a.waitForEnv(ctx, p.Network)
			var res protocol.ExecResult
			res.ExitCode, err = a.runtime.Exec(ctx, p, send)
			if errors.Is(err, errStillRunning) {
				res.StillRunning, err = true, nil
			}
			data = res
		}
	case protocol.RequestBackup:
		var p protocol.BackupRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.Backup(ctx, a.cfg.DataDir+"/backups", p)
		}
	case protocol.RequestRestoreDrill:
		var p protocol.RestoreDrillRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.RestoreDrill(ctx, a.cfg.DataDir+"/backups", p, logf)
		}
	case protocol.RequestRestore:
		var p protocol.RestoreRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.runtime.Restore(ctx, a.cfg.DataDir+"/backups", p)
		}
	case protocol.RequestExecCapture:
		var p protocol.ExecCaptureRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.ExecCapture(ctx, p)
		}
	case protocol.RequestPGRebuild:
		var p protocol.PGRebuildRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.PGRebuild(ctx, p, logf)
		}
	case protocol.RequestPGProbe:
		var p protocol.PGProbeRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.PGProbe(ctx, p, logf)
		}
	case protocol.RequestRedisProbe:
		var p protocol.RedisProbeRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.RedisProbe(ctx, p)
		}
	case protocol.RequestMySQLProbe:
		var p protocol.MySQLProbeRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.MySQLProbe(ctx, p)
		}
	case protocol.RequestMongoProbe:
		var p protocol.MongoProbeRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.MongoProbe(ctx, p)
		}
	case protocol.RequestImportDB:
		var p protocol.ImportDBRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			if p.Upload == nil {
				data, err = a.runtime.ImportDB(ctx, p)
				break
			}
			var file string
			if file, err = a.fetchMoved(ctx, p.Upload); err == nil {
				data, err = a.runtime.LoadDump(ctx, file, p)
				_ = os.Remove(file)
			}
			err = ofACopy(err)
		}
	case protocol.RequestStartUpgrade:
		var p protocol.StartUpgradeRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.runtime.StartUpgrade(ctx, p)
		}
	case protocol.RequestStartHomeMove:
		var p protocol.StartHomeMoveRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.runtime.StartHomeMove(ctx, p)
		}
	case protocol.RequestStartHomeReceiver:
		var p protocol.StartHomeReceiverRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.runtime.StartHomeReceiver(ctx, p)
		}
	case protocol.RequestHomeCopy:
		var p protocol.HomeCopyRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.HomeCopy(ctx, p)
		}
	case protocol.RequestCheckEdge:
		var p protocol.CheckEdgeRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = home.CheckEdge(ctx, p)
		}
	case protocol.RequestUpgradeStatus:
		data, err = a.runtime.UpgradeStatus(ctx)
	case protocol.RequestInspectImage:
		var p protocol.InspectImageRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.InspectImage(ctx, p, logf)
		}
	case protocol.RequestExecTTY:
		var p protocol.ExecTTYRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.execTTY(ctx, conn, id, p)
		}
	case protocol.RequestTakeoverVote:
		var m takeover.Msg
		if err = json.Unmarshal(req.Payload, &m); err == nil {
			data, err = a.takeover.Vote(m)
		}
	case protocol.RequestTakeoverLease:
		var p protocol.TakeoverLeaseRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data = a.takeover.Lease(p)
		}
	case protocol.RequestTakeoverPromote:
		var p protocol.TakeoverPromoteRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.takeover.Promote(ctx, p)
		}
	case protocol.RequestTakeoverForget:
		var p protocol.TakeoverForgetRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.takeover.Forget(p.Key)
		}
	case protocol.RequestRestart:
		var p protocol.RestartRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.runtime.RestartDeployment(ctx, p.DeploymentID)
		}
	case protocol.RequestVolumeReceive:
		var p protocol.VolumeReceiveRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.VolumeReceive(ctx, a.cfg.AgentImage, p)
		}
	case protocol.RequestVolumeBackup:
		var p protocol.VolumeBackupRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.VolumeBackup(ctx, a.cfg.DataDir+"/backups", a.cfg.AgentImage, p)
		}
	case protocol.RequestVolumeRestore:
		var p protocol.VolumeRestoreRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			if p.Upload != nil {
				var file string
				if file, err = a.fetchMoved(ctx, p.Upload); err != nil {
					err = ofACopy(err)
					break
				}
				defer os.Remove(file)
				p.Location, p.SHA256 = filepath.Base(file), p.Upload.SHA256
			}
			err = a.runtime.VolumeRestore(ctx, a.cfg.DataDir+"/backups", a.cfg.AgentImage, p)
			if p.Upload != nil {
				err = ofACopy(err)
			}
		}
	case protocol.RequestBinlogShip:
		var p protocol.BinlogShipRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.ShipBinlogs(ctx, a.cfg.DataDir+"/backups", p)
		}
	case protocol.RequestBinlogReplay:
		var p protocol.BinlogReplayRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.ReplayBinlogs(ctx, a.cfg.DataDir+"/backups", p)
		}
	case protocol.RequestBinlogSearch:
		var p protocol.BinlogSearchRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = searchBinlogs(ctx, a.cfg.DataDir+"/backups", p)
		}
	case protocol.RequestVolumeSend:
		var p protocol.VolumeSendRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.VolumeSend(ctx, a.cfg.AgentImage, p, logf)
		}
	case protocol.RequestImageReceive:
		var p protocol.ImageReceiveRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.ImageReceive(ctx, a.cfg.AgentImage, p)
		}
	case protocol.RequestImageGC:
		var p protocol.ImageGCRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.ImageGC(ctx, p)
		}
	case protocol.RequestVolumeGC:
		var p protocol.VolumeGCRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.VolumeGC(ctx, p)
		}
	case protocol.RequestImageSend:
		var p protocol.ImageSendRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.ImageSend(ctx, a.cfg.AgentImage, p)
		}
	case protocol.RequestDeleteBackup:
		var p protocol.DeleteBackupRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.runtime.DeleteBackup(ctx, a.cfg.DataDir+"/backups", p)
		}
	case protocol.RequestReadBackup:
		var p protocol.ReadBackupRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = readBackup(a.cfg.DataDir+"/backups", p)
		}
	case protocol.RequestOffsiteUpload:
		var p protocol.OffsiteUploadRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = uploadBackupFile(ctx, a.cfg.DataDir+"/backups", p.Location, p.Key, p.Target)
		}
	case protocol.RequestShipWAL:
		var p protocol.ShipWALRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.ShipWAL(ctx, p)
		}
	case protocol.RequestPITR:
		var p protocol.PITRRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.PreparePITR(ctx, a.cfg.DataDir+"/backups", p, logf)
		}
	default:
		err = fmt.Errorf("unknown request kind %q", req.Kind)
	}
	batcher.close()

	res := protocol.Result{OK: err == nil}
	if err != nil {
		res.Error = err.Error()
		// It is being stopped, or its connection is over, and what that broke off says nothing about the
		// work itself. When it was the control plane that called it off, nobody waits for an answer.
		if a.runCtx != nil && a.runCtx.Err() != nil {
			res.Error = protocol.AgentRestarted
		} else if ctx.Err() != nil && !protocol.Durable(req.Kind) {
			res.Error = protocol.AgentGone
		}
	}
	if data != nil {
		res.Data, _ = json.Marshal(data)
	}
	if protocol.Durable(req.Kind) {
		a.sendResult(id, res)
		return
	}
	if serr := conn.Send(context.WithoutCancel(ctx), protocol.TypeResult, id, res); serr != nil {
		a.log.Warn("could not send result", "request", id, "err", serr)
	}
}

// hostMatches says whether a route's host covers a name: the same name, or for a wildcard
// (*.example.com, ADR 0061) a name of exactly one more label, as Caddy's host matcher does. Each
// such name gets a certificate of its own.
func hostMatches(route, host string) bool {
	route, host = strings.ToLower(route), strings.ToLower(host)
	if rest, ok := strings.CutPrefix(route, "*."); ok {
		label, parent, found := strings.Cut(host, ".")
		return found && label != "" && parent == rest
	}
	return route == host
}

// askPatience is how long a visitor's first connection waits for an agent that has just started: less
// than the ten seconds Caddy waits for the answer.
const askPatience = 8 * time.Second

// firstDesired is the desired state, waited for while there is none yet. An edge that restarted with
// the agent, as in an upgrade, asks about every name again: "unknown host" would refuse visitors of
// addresses that have worked for months.
func (a *Agent) firstDesired(ctx context.Context, patience time.Duration) *protocol.DesiredState {
	deadline := time.NewTimer(patience)
	defer deadline.Stop()
	again := time.NewTicker(50 * time.Millisecond)
	defer again.Stop()
	for {
		a.desiredMu.Lock()
		ds := a.desired
		a.desiredMu.Unlock()
		if ds != nil {
			return ds
		}
		select {
		case <-ctx.Done():
			return nil
		case <-deadline.C:
			return nil
		case <-again.C:
		}
	}
}

// serveAsk answers Caddy's on-demand TLS question "may I get a certificate for this
// host?" from the locally cached desired state, so it keeps working without the
// control plane.
func (a *Agent) serveAsk(ctx context.Context) {
	if a.cfg.AskListen == "" {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ask", func(w http.ResponseWriter, r *http.Request) {
		// The agent joins every environment network; only the edge may ask.
		if !a.fromEdge(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		host := strings.ToLower(r.URL.Query().Get("domain"))
		if ds := a.firstDesired(r.Context(), askPatience); ds != nil {
			for _, rt := range ds.Routes {
				if rt.TLS == "acme" && hostMatches(rt.Host, host) {
					w.WriteHeader(http.StatusOK)
					return
				}
			}
		}
		http.Error(w, "unknown host", http.StatusNotFound)
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc(challengePath, a.serveChallenge)
	// A request for a service that sleeps comes from the edge with its target (ADR 0066), at any path.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(wakeHeader) != "" {
			a.serveWake(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
	srv := &http.Server{Addr: a.cfg.AskListen, Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		a.log.Error("ask endpoint", "err", err)
	}
}

// fromEdge reports whether a request comes from this node's edge proxy (or loopback). Docker says which
// addresses are the edge's: its name could be answered by a service in a network they share.
func (a *Agent) fromEdge(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	insp, err := a.docker.ContainerInspect(ctx, edgeContainer, client.ContainerInspectOptions{})
	if err != nil || insp.Container.NetworkSettings == nil {
		return false
	}
	for _, n := range insp.Container.NetworkSettings.Networks {
		if n != nil && (n.IPAddress == ip || n.GlobalIPv6Address == ip) {
			return true
		}
	}
	return false
}

func (a *Agent) capacity(ctx context.Context) protocol.Capacity {
	c := protocol.Capacity{Arch: runtime.GOARCH}
	if info, err := a.docker.Info(ctx, client.InfoOptions{}); err == nil {
		c.CPUs = info.Info.NCPU
		c.MemoryBytes = uint64(info.Info.MemTotal)
		c.OS = info.Info.OperatingSystem
		c.Docker = info.Info.ServerVersion
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(a.cfg.DataDir, &fs); err == nil {
		c.DiskBytes = fs.Blocks * uint64(fs.Bsize)
		c.DiskFree = fs.Bavail * uint64(fs.Bsize)
	}
	c.MemoryUsed, c.CPUPercent, c.Load1 = a.hostUsage.sample()
	limitMemory(&c, hostCgroups, containersCgroup())
	c.Storage = storageHealth("/proc/mdstat", filepath.Join(a.cfg.DataDir, "host-health", "smart"))
	return c
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

// batchBytes is how much text one frame of log lines takes: what a frame may be (wire.MaxMessageBytes) has
// room for it when every byte is escaped, and for one more line of logLineMax.
const batchBytes = 2 << 20

// batcher groups log lines into Progress frames (up to 200 lines, batchBytes or 250ms).
type batcher struct {
	ctx    context.Context
	conn   *wire.Conn
	id     string
	mu     sync.Mutex
	buf    []protocol.LogLine
	size   int // bytes of text in buf
	done   chan struct{}
	closed sync.Once
	wg     sync.WaitGroup
	// current, when set, picks the connection to send through at each flush (finite jobs that
	// outlive a session).
	current func() *wire.Conn
}

// keptResult is the result of a finite job, kept for a while after it was sent.
type keptResult struct {
	res  protocol.Result
	at   time.Time
	sent bool
}

const (
	// keepResults is how long the control plane may still ask, by reconnecting, for a job's result.
	keepResults = 10 * time.Minute
	// keptResultSize bounds what is kept of a result that was sent; an unsent one is always kept.
	keptResultSize = 1 << 20
)

func (a *Agent) setConn(c *wire.Conn) {
	a.connMu.Lock()
	a.conn = c
	a.connMu.Unlock()
}

func (a *Agent) dropConn(c *wire.Conn) {
	a.connMu.Lock()
	if a.conn == c {
		a.conn = nil
	}
	a.connMu.Unlock()
}

func (a *Agent) currentConn() *wire.Conn {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	return a.conn
}

// sendResult reports a finite job's result on the current connection and keeps it: a write to a
// connection whose line is already cut succeeds and reaches nobody, so the next connection hears it
// again (reportFinished). The control plane ignores a result it already has.
func (a *Agent) sendResult(id string, res protocol.Result) {
	sent := false
	if c := a.currentConn(); c != nil {
		sent = c.Send(context.Background(), protocol.TypeResult, id, res) == nil
	}
	a.connMu.Lock()
	for old, f := range a.finished {
		if time.Since(f.at) > keepResults {
			delete(a.finished, old)
		}
	}
	if sent && len(res.Data) > keptResultSize {
		// Too large to keep. Should it have reached nobody, that is said instead of the job being
		// waited for, or run a second time.
		res = protocol.Result{Error: "the answer was lost with the connection to the server"}
	}
	a.finished[id] = keptResult{res: res, at: time.Now(), sent: sent}
	a.connMu.Unlock()
	if !sent {
		a.log.Warn("result held until the control plane is back", "request", id)
	}
}

// knownJobs are the requests that run and those that finished lately (protocol.Hello.Jobs).
func (a *Agent) knownJobs() []string {
	// Running first: a job that ends between the two is then named twice, never missing.
	a.reqMu.Lock()
	jobs := slices.Collect(maps.Keys(a.requests))
	a.reqMu.Unlock()
	a.connMu.Lock()
	defer a.connMu.Unlock()
	return slices.AppendSeq(jobs, maps.Keys(a.finished))
}

// reportFinished tells a new connection the results of the jobs that finished lately, whether or
// not an earlier connection took them.
func (a *Agent) reportFinished(ctx context.Context, c *wire.Conn) {
	a.connMu.Lock()
	held := maps.Clone(a.finished)
	a.connMu.Unlock()
	for id, f := range held {
		if time.Since(f.at) > keepResults || c.Send(ctx, protocol.TypeResult, id, f.res) != nil {
			continue
		}
		a.connMu.Lock()
		if cur, ok := a.finished[id]; ok {
			cur.sent = true
			a.finished[id] = cur
		}
		a.connMu.Unlock()
	}
}

func newBatcher(ctx context.Context, conn *wire.Conn, id string) *batcher {
	b := &batcher{ctx: ctx, conn: conn, id: id, done: make(chan struct{})}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-b.done:
				b.flush()
				return
			case <-t.C:
				b.flush()
			}
		}
	}()
	return b
}

func (b *batcher) add(l protocol.LogLine) {
	b.mu.Lock()
	b.buf = append(b.buf, l)
	b.size += len(l.Line)
	full := len(b.buf) >= 200 || b.size >= batchBytes
	b.mu.Unlock()
	if full {
		b.flush()
	}
}

func (b *batcher) flush() {
	b.mu.Lock()
	lines := b.buf
	b.buf, b.size = nil, 0
	b.mu.Unlock()
	if len(lines) > 0 {
		c := b.conn
		if b.current != nil {
			if c = b.current(); c == nil {
				return // between sessions: these lines are lost, the job goes on
			}
		}
		_ = c.Send(context.WithoutCancel(b.ctx), protocol.TypeProgress, b.id, lines)
	}
}

func (b *batcher) close() {
	b.closed.Do(func() { close(b.done) })
	b.wg.Wait()
}

// serverHTTP turns the agent's WebSocket URL into the control plane's HTTP base URL.
func serverHTTP(wsURL string) string {
	u := strings.TrimSuffix(wsURL, "/api/agent/connect")
	u = strings.Replace(u, "wss://", "https://", 1)
	return strings.Replace(u, "ws://", "http://", 1)
}

// edgeContainer is the edge proxy's container name on the system network.
const edgeContainer = "servera-edge"

// meshEndpoint is how the other servers reach this one's WireGuard port: none for a server
// behind a router (ADR 0085), whatever the configuration says.
func (a *Agent) meshEndpoint() string {
	if a.cfg.NoPublicAddress {
		return ""
	}
	return a.cfg.MeshEndpoint
}
