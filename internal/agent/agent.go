// Package agent implements the Servera node agent: it keeps one connection to the control
// plane, converges the node's containers to the desired state and runs builds, backups and
// log streams on request.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/moby/moby/client"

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
	wakes      wakeLimiter
	cfg        Config
	log        *slog.Logger
	docker     *client.Client
	runtime    *Runtime
	shipper    *logShipper
	edge       *Edge
	builder    *Builder
	access     *AccessLog

	desiredMu sync.Mutex
	desired   *protocol.DesiredState
	applied   int64
	applyErr  string
	kick      chan struct{}

	reqMu    sync.Mutex
	requests map[string]context.CancelFunc

	// The control-plane connection of the current session, if any. Finite jobs (builds, backups,
	// one-off commands) outlive a dropped connection: they report progress and their result over
	// whichever connection is current, and a result that cannot be sent waits in unsent until the
	// next session delivers it.
	connMu sync.Mutex
	conn   *wire.Conn
	unsent map[string]unsentResult
	runCtx context.Context

	hostUsage               hostUsage
	meshPrivate, meshPublic string
	inputs                  map[string]chan protocol.Input
	takeover                *takeoverSvc
}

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
	priv, pub, err := meshKeys(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("mesh keys: %w", err)
	}
	rt := NewRuntime(docker, log, cfg.SystemContainers)
	rt.SetAgentImage(cfg.AgentImage)
	rt.bundleDir = cfg.DataDir + "/functions"
	rt.downloadBundle = bundleDownloader(serverHTTP(cfg.ServerURL), cfg.Token)
	rt.networkGrace = cfg.NetworkGrace
	a := &Agent{
		meshPrivate: priv,
		meshPublic:  pub,
		cfg:         cfg,
		log:         log,
		docker:      docker,
		runtime:     rt,
		shipper:     newLogShipper(docker, cfg.DataDir, log),
		edge:        NewEdge(cfg.EdgeAdmin, cfg.ACMEEmail, cfg.AskURL),
		access:      NewAccessLog("", log),
		builder: &Builder{BuildKitAddr: cfg.BuildKitAddr, WorkDir: cfg.DataDir + "/builds", Docker: docker,
			ServerHTTP: serverHTTP(cfg.ServerURL), NodeToken: cfg.Token},
		kick:     make(chan struct{}, 1),
		requests: map[string]context.CancelFunc{},
		unsent:   map[string]unsentResult{},
	}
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
	go a.serveAsk(ctx)
	go a.runtime.gw.idle(ctx)
	if sock := a.edge.AccessSocket; sock != "" {
		go func() {
			if err := a.access.Listen(ctx, sock); err != nil {
				a.log.Error("edge access log", "err", err)
			}
		}()
	}
	go a.reconcileLoop(ctx)
	go a.watchSystemRestarts(ctx)
	go a.syncGuardLoop(ctx)
	go a.takeover.Start(ctx)
	go a.runtime.RunVolumeMeter(ctx)
	go a.shipper.Run(ctx)
	backoff := time.Second
	for {
		started := time.Now()
		err := a.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		a.log.Warn("disconnected from control plane", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (a *Agent) session(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, a.cfg.ServerURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + a.cfg.Token}},
	})
	if err != nil {
		return err
	}
	conn := wire.New(ws)
	defer conn.Close("bye")

	if err := conn.Send(ctx, protocol.TypeHello, "", protocol.Hello{
		ProtocolVersion: protocol.Version,
		AgentVersion:    a.cfg.Version,
		Hostname:        hostname(),
		Capacity:        a.capacity(ctx),
		WGPublicKey:     a.meshPublic,
		MeshEndpoint:    a.meshEndpoint(),
		Witness:         a.cfg.Witness,
		NoPublicAddress: a.cfg.NoPublicAddress,
		Features:        []string{protocol.FeatureAddresses, protocol.FeatureUpgrader, protocol.FeatureImageCopy, protocol.FeatureImageGC, protocol.FeatureVolumeGC, protocol.FeatureSupervised, protocol.FeatureNetworkPrune, protocol.FeatureTakeover, protocol.FeatureStaticBuild, protocol.FeatureEdgeAuth, protocol.FeaturePooler, protocol.FeatureSleep, protocol.FeatureFunctions, protocol.FeatureGateway, protocol.FeatureUnavailable, protocol.FeatureTunnel},
	}); err != nil {
		return err
	}
	env, err := conn.Recv(ctx)
	if err != nil {
		return err
	}
	if env.Type != protocol.TypeWelcome {
		return fmt.Errorf("expected welcome, got %q", env.Type)
	}
	a.log.Info("connected to control plane")
	a.setConn(conn)
	defer a.dropConn(conn)
	a.flushUnsent(ctx, conn)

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
			a.setDesired(&ds)
		case protocol.TypeRequest:
			var req protocol.Request
			if err := json.Unmarshal(env.Data, &req); err != nil {
				_ = conn.Send(ctx, protocol.TypeResult, env.ID, protocol.Result{Error: "bad request"})
				continue
			}
			// Finite jobs run on the agent's lifetime, not the connection's: a dropped connection
			// must not cancel a build or a backup half-way.
			parent := ctx
			if protocol.Durable(req.Kind) && a.runCtx != nil {
				parent = a.runCtx
			}
			go a.handleRequest(parent, conn, env.ID, req)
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
		actx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		err := a.runtime.Apply(actx, *ds)
		if ds.Mesh != nil {
			if merr := a.runtime.applyMesh(actx, a.cfg.AgentImage, a.meshPrivate, *ds.Mesh, ds.Networks); merr != nil {
				err = errors.Join(err, fmt.Errorf("mesh: %w", merr))
			}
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
		a.access.SetRoutes(ds.Routes)
		certs := tcpCertHosts(ds.Proxies)
		if eerr := a.edge.Apply(actx, ds.Routes, certs...); eerr != nil {
			err = errors.Join(err, eerr)
		} else {
			a.edgeRoutes.Store(&ds.Routes) // what the edge serves now: a waking request waits for it (ADR 0066)
		}
		if cerr := a.runtime.syncTCPCerts(actx, a.cfg.DataDir, certs); cerr != nil {
			err = errors.Join(err, fmt.Errorf("tcp proxy certificates: %w", cerr))
		}
		cancel()
		a.desiredMu.Lock()
		a.applied = ds.Revision
		a.applyErr = ""
		if err != nil {
			a.applyErr = err.Error()
			a.log.Error("apply desired state", "revision", ds.Revision, "err", err)
		}
		a.desiredMu.Unlock()
	}
}

func (a *Agent) statusLoop(ctx context.Context, conn *wire.Conn) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		ws, err := a.runtime.Status(ctx)
		if err == nil {
			a.desiredMu.Lock()
			st := protocol.NodeStatus{Revision: a.applied, Error: a.applyErr, Workloads: ws, Capacity: a.capacity(ctx), VolumeSize: a.runtime.VolumeSizes(), EnvNetworks: a.runtime.EnvNetworks(), Takeover: a.takeover.Status(),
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

func (a *Agent) handleRequest(ctx context.Context, conn *wire.Conn, id string, req protocol.Request) {
	ctx, cancel := context.WithCancel(ctx)
	a.reqMu.Lock()
	a.requests[id] = cancel
	a.reqMu.Unlock()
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
			var code int
			code, err = a.runtime.Exec(ctx, p, send)
			data = protocol.ExecResult{ExitCode: code}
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
	case protocol.RequestImportDB:
		var p protocol.ImportDBRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.ImportDB(ctx, p)
		}
	case protocol.RequestStartUpgrade:
		var p protocol.StartUpgradeRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			err = a.runtime.StartUpgrade(ctx, p)
		}
	case protocol.RequestUpgradeStatus:
		data, err = a.runtime.UpgradeStatus(ctx)
	case protocol.RequestInspectImage:
		var p protocol.InspectImageRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.InspectImage(ctx, p.Image, p.Pull, p.PullAuth, logf)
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
			err = a.runtime.VolumeRestore(ctx, a.cfg.DataDir+"/backups", a.cfg.AgentImage, p)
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
	case protocol.RequestVolumeSend:
		var p protocol.VolumeSendRequest
		if err = json.Unmarshal(req.Payload, &p); err == nil {
			data, err = a.runtime.VolumeSend(ctx, a.cfg.AgentImage, p)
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
		if !fromEdge(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		host := strings.ToLower(r.URL.Query().Get("domain"))
		a.desiredMu.Lock()
		ds := a.desired
		a.desiredMu.Unlock()
		if ds != nil {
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

// fromEdge reports whether a request comes from this node's edge proxy (or loopback).
func fromEdge(r *http.Request) bool {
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
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", edgeContainer)
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if a.Unmap() == ip {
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
	c.Storage = storageHealth("/proc/mdstat", filepath.Join(a.cfg.DataDir, "host-health", "smart"))
	return c
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

// batcher groups log lines into Progress frames (up to 200 lines or 250ms).
type batcher struct {
	ctx    context.Context
	conn   *wire.Conn
	id     string
	mu     sync.Mutex
	buf    []protocol.LogLine
	done   chan struct{}
	closed sync.Once
	wg     sync.WaitGroup
	// current, when set, picks the connection to send through at each flush (finite jobs that
	// outlive a session).
	current func() *wire.Conn
}

type unsentResult struct {
	res protocol.Result
	at  time.Time
}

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

// sendResult delivers a finite job's result, now or after the next reconnect.
func (a *Agent) sendResult(id string, res protocol.Result) {
	if c := a.currentConn(); c != nil {
		if err := c.Send(context.Background(), protocol.TypeResult, id, res); err == nil {
			return
		}
	}
	a.connMu.Lock()
	a.unsent[id] = unsentResult{res: res, at: time.Now()}
	a.connMu.Unlock()
	a.log.Warn("result held until the control plane is back", "request", id)
}

// flushUnsent sends the results held while the control plane was unreachable. The control plane
// waits a few minutes for them; older ones are dropped.
func (a *Agent) flushUnsent(ctx context.Context, c *wire.Conn) {
	a.connMu.Lock()
	held := a.unsent
	a.unsent = map[string]unsentResult{}
	a.connMu.Unlock()
	for id, u := range held {
		if time.Since(u.at) > 10*time.Minute {
			continue
		}
		if err := c.Send(ctx, protocol.TypeResult, id, u.res); err != nil {
			a.connMu.Lock()
			a.unsent[id] = u
			a.connMu.Unlock()
		}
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
	full := len(b.buf) >= 200
	b.mu.Unlock()
	if full {
		b.flush()
	}
}

func (b *batcher) flush() {
	b.mu.Lock()
	lines := b.buf
	b.buf = nil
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
