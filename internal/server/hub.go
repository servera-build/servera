package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/wire"
)

// Hub tracks connected node agents and routes requests and status between them and
// the rest of the control plane.
type Hub struct {
	srv *Server

	mu     sync.RWMutex
	agents map[uuid.UUID]*agentConn
	status map[uuid.UUID]protocol.NodeStatus // last status per node
	// started is when this control plane started: workload addresses are only known once each
	// node has reported since then.
	started time.Time
	// orphans are the requests in flight on a node whose connection dropped. Finite jobs keep
	// running on the agent, which sends their results when it is back; a reconnect within
	// orphanGrace adopts them, after that they fail.
	orphans map[uuid.UUID]map[string]*orphanEntry
	// disconnectedAt is when each node's agent last disconnected, and lastHeard when it last sent
	// anything (ADR 0031).
	disconnectedAt map[uuid.UUID]time.Time
	lastHeard      map[uuid.UUID]time.Time
}

// agentSilence is how long an agent may send nothing before its connection is dropped.
const agentSilence = 45 * time.Second

// nodeUnrouteAfter is how long a node can be silent (it reports every 5 seconds) or disconnected
// before its replicas stop receiving traffic, when other replicas can take it (ADR 0031): longer than
// an agent restart or an upgrade's reconnect, short enough that few requests wait on a dead server.
const nodeUnrouteAfter = 15 * time.Second

// OfflineFor is how long a node's agent has been disconnected: 0 while it is connected, and at most
// the time since this control plane started for a node that has not connected since.
func (h *Hub) OfflineFor(nodeID uuid.UUID) time.Duration {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if _, ok := h.agents[nodeID]; ok {
		return 0
	}
	since := h.started
	if t, ok := h.disconnectedAt[nodeID]; ok && t.After(since) {
		since = t
	}
	return time.Since(since)
}

// routableLocked is Routable with h.mu held.
func (h *Hub) routableLocked(nodeID uuid.UUID) bool {
	// Only what the agent sent counts: a dropped connection says nothing new about the node.
	last := h.started
	if t, ok := h.lastHeard[nodeID]; ok && t.After(last) {
		last = t
	}
	return time.Since(last) < nodeUnrouteAfter
}

// Routable reports whether traffic may go to a node's workloads: it has been heard from (or been
// gone) too recently to tell a restart from a loss.
func (h *Hub) Routable(nodeID uuid.UUID) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if _, connected := h.agents[nodeID]; connected {
		if _, heard := h.lastHeard[nodeID]; !heard {
			return true // connected, its first report on its way
		}
	}
	return h.routableLocked(nodeID)
}

// orphanEntry is one request waiting for its node to come back; the pointer tells one drop from
// the next, so the timer of an earlier drop never fails a request a later drop orphaned again.
type orphanEntry struct{ p *pendingRequest }

// orphanGrace is how long requests of a disconnected node wait for it to come back.
var orphanGrace = 2 * time.Minute

// statusGrace is how long after a start the planner waits for a node's first report before it
// treats that node's workloads as unreachable.
const statusGrace = 90 * time.Second

// errAddressesPending: a desired state would leave out a proxy only because the node running its
// target has not reported since this control plane started. Sending it would remove a working
// proxy and break private connections across nodes until the report arrives, so it is held back;
// the node's first report pushes again.
var errAddressesPending = errors.New("waiting for nodes to report their workload addresses")

// awaitingReport reports whether a node has not reported since start, within the grace period.
func (h *Hub) awaitingReport(nodeID uuid.UUID) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := h.status[nodeID]
	return !ok && time.Since(h.started) < statusGrace
}

type agentConn struct {
	nodeID    uuid.UUID
	connected time.Time
	features  []string
	conn      *wire.Conn
	mu        sync.Mutex
	pending   map[string]*pendingRequest

	// pushMu serializes DesiredState pushes on this connection so concurrent PushAll calls
	// cannot race or send stale states out of order; lastPushHash resets on reconnect.
	pushMu       sync.Mutex
	lastPushHash [32]byte
	hasPushed    bool
}

type pendingRequest struct {
	kind     string
	progress func([]protocol.LogLine)
	done     chan protocol.Result
}

func newHub(s *Server) *Hub {
	return &Hub{srv: s, agents: map[uuid.UUID]*agentConn{}, status: map[uuid.UUID]protocol.NodeStatus{}, started: time.Now(),
		orphans: map[uuid.UUID]map[string]*orphanEntry{}, disconnectedAt: map[uuid.UUID]time.Time{}, lastHeard: map[uuid.UUID]time.Time{}}
}

// Disconnect closes a node's agent connection, if any. Used when its token is rotated or the
// node is removed, so a stolen or old token does not keep a live session.
func (h *Hub) Disconnect(nodeID uuid.UUID, reason string) {
	h.mu.Lock()
	ac, ok := h.agents[nodeID]
	if ok {
		delete(h.agents, nodeID)
	}
	h.mu.Unlock()
	if ok {
		_ = ac.conn.Close(reason)
	}
}

// adoptLocked hands the requests that were in flight when a node's last connection dropped to its
// new connection, which receives their results. h.mu must be held.
func (h *Hub) adoptLocked(nodeID uuid.UUID, ac *agentConn) {
	ac.mu.Lock()
	for id, o := range h.orphans[nodeID] {
		ac.pending[id] = o.p
	}
	ac.mu.Unlock()
	delete(h.orphans, nodeID)
}

// orphan keeps the requests of a dropped connection for orphanGrace, so a quick reconnect picks
// them up; whatever is still unanswered then fails.
func (h *Hub) orphan(nodeID uuid.UUID, ac *agentConn) {
	ac.mu.Lock()
	pending := map[string]*pendingRequest{}
	for id, p := range ac.pending {
		if protocol.Durable(p.kind) {
			pending[id] = p
			delete(ac.pending, id)
		}
	}
	ac.mu.Unlock()
	ac.failAll("agent disconnected") // streams and interactive sessions end with the connection
	if len(pending) == 0 {
		return
	}
	h.mu.Lock()
	// The node may already be back on a new connection (the old one is often noticed dead only when
	// the new one replaces it): the jobs are answered there.
	if cur, ok := h.agents[nodeID]; ok && cur != ac {
		cur.mu.Lock()
		for id, p := range pending {
			cur.pending[id] = p
		}
		cur.mu.Unlock()
		h.mu.Unlock()
		return
	}
	if h.orphans[nodeID] == nil {
		h.orphans[nodeID] = map[string]*orphanEntry{}
	}
	mine := map[string]*orphanEntry{}
	for id, p := range pending {
		o := &orphanEntry{p: p}
		h.orphans[nodeID][id] = o
		mine[id] = o
	}
	h.mu.Unlock()
	time.AfterFunc(orphanGrace, func() {
		h.mu.Lock()
		var expired []*pendingRequest
		for id, o := range mine {
			if h.orphans[nodeID][id] == o { // still this drop's, not adopted or orphaned again
				expired = append(expired, o.p)
				delete(h.orphans[nodeID], id)
			}
		}
		h.mu.Unlock()
		for _, p := range expired {
			select {
			case p.done <- protocol.Result{Error: "agent disconnected"}:
			default:
			}
		}
	})
}

// hasFeature reports whether a node's connected agent supports a feature (protocol.Feature*).
func (h *Hub) hasFeature(nodeID uuid.UUID, feature string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	ac, ok := h.agents[nodeID]
	return ok && slices.Contains(ac.features, feature)
}

// ErrNodeOffline is returned when a request targets a node without a live agent.
var ErrNodeOffline = errors.New("node is offline")

// handleConnect upgrades an agent connection.
func (h *Hub) handleConnect(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	node, err := h.srv.store.NodeByToken(r.Context(), hashToken(tok))
	if err != nil || tok == "" {
		http.Error(w, "invalid node token", http.StatusUnauthorized)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn := wire.New(ws)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	env, err := conn.Recv(ctx)
	if err != nil || env.Type != protocol.TypeHello {
		_ = conn.Close("expected hello")
		return
	}
	var hello protocol.Hello
	if err := json.Unmarshal(env.Data, &hello); err != nil || strings.Split(hello.ProtocolVersion, ".")[0] != protocol.Version {
		_ = conn.Close("unsupported protocol version")
		return
	}
	capRaw, _ := json.Marshal(hello.Capacity)
	addr, _, _ := net.SplitHostPort(r.RemoteAddr)
	if err := h.srv.store.NodeSeen(ctx, node.ID, "online", hello.AgentVersion, addr, capRaw); err != nil {
		h.srv.log.Error("node seen", "err", err)
	}
	// A witness votes and takes no work (ADR 0033): it has too little memory for any, by design.
	if hello.Witness && node.Schedulable {
		if err := h.srv.store.SetNodeSchedulable(ctx, node.ID, false); err != nil {
			h.srv.log.Error("witness: take no work", "err", err)
		} else {
			h.srv.log.Info("a witness joined: it takes no work", "node", node.Name)
		}
	}
	// A server behind a router (ADR 0085). The control plane's own server is always public: the
	// others reach it.
	private := hello.NoPublicAddress && !h.srv.isControlPlaneNode(ctx, node.ID)
	if public := !private; public != node.Public {
		if err := h.srv.store.SetNodePublic(ctx, node.ID, public); err != nil {
			h.srv.log.Error("node public address", "err", err)
		} else {
			h.srv.log.Info("server public address", "node", node.Name, "public", public)
		}
	}
	if private {
		hello.MeshEndpoint = ""
	}
	meshIndex := 0
	if hello.WGPublicKey != "" && !validMeshKey(hello.WGPublicKey, hello.MeshEndpoint) {
		h.srv.log.Error("node mesh: refused a key or endpoint that is not one", "node", node.Name)
	} else if hello.WGPublicKey != "" {
		if meshIndex, err = h.srv.store.SetNodeMesh(ctx, node.ID, hello.WGPublicKey, hello.MeshEndpoint); err != nil {
			h.srv.log.Error("node mesh", "err", err)
		}
	}
	if err := conn.Send(ctx, protocol.TypeWelcome, "", protocol.Welcome{NodeID: node.ID.String(), EdgeBaseDomain: h.srv.cfg.BaseDomain, MeshIndex: meshIndex}); err != nil {
		return
	}

	ac := &agentConn{nodeID: node.ID, connected: time.Now(), features: hello.Features, conn: conn, pending: map[string]*pendingRequest{}}
	h.mu.Lock()
	if old, ok := h.agents[node.ID]; ok {
		_ = old.conn.Close("replaced by a new connection")
	}
	h.agents[node.ID] = ac
	h.adoptLocked(node.ID, ac)
	h.mu.Unlock()
	h.srv.log.Info("agent connected", "node", node.Name, "version", hello.AgentVersion)

	defer func() {
		h.mu.Lock()
		current := h.agents[node.ID] == ac
		if current {
			delete(h.agents, node.ID)
			h.disconnectedAt[node.ID] = time.Now()
		}
		h.mu.Unlock()
		h.orphan(node.ID, ac)
		if !current {
			// Replaced by the agent's new connection: the node is still connected, through it.
			return
		}
		_ = h.srv.store.NodeSeen(context.Background(), node.ID, "offline", "", "", nil)
		h.srv.log.Warn("agent disconnected", "node", node.Name)
		// Servers behind routers reach each other through the hub, the online public server with
		// the lowest mesh index (ADR 0085): when it goes, they are told the next one.
		if node.Public && h.srv.anyPrivateNode(context.Background()) {
			go h.PushAll(context.Background())
		}
	}()

	// A new or reconnected node changes every node's mesh peers.
	h.PushAll(ctx)

	for {
		// An agent reports its status every 5 seconds. One silent for agentSilence is gone, even if
		// its TCP connection is not: a server that lost power never closes it, and the kernel would
		// take minutes to give up on it (ADR 0031). A live agent reconnects at once.
		rctx, rcancel := context.WithTimeout(ctx, agentSilence)
		env, err := conn.Recv(rctx)
		silent := errors.Is(rctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		rcancel()
		if err == nil {
			h.mu.Lock()
			wasQuiet := !h.routableLocked(node.ID)
			h.lastHeard[node.ID] = time.Now()
			h.mu.Unlock()
			if wasQuiet {
				h.PushAll(ctx) // its replicas take traffic again
			}
		}
		if err != nil {
			if silent {
				h.srv.log.Warn("agent silent; dropping its connection", "node", node.Name, "after", agentSilence)
			}
			return
		}
		switch env.Type {
		case protocol.TypeNodeStatus:
			var st protocol.NodeStatus
			if json.Unmarshal(env.Data, &st) != nil {
				continue
			}
			// Routes are built from these addresses: only ones of the node's own range count. Which
			// deployments a report may change the state of is decided below, from their placement.
			ownAddresses(st.Workloads, meshIndex)
			before := h.reported(node.ID)
			h.mu.Lock()
			prev := addressSignature(h.status[node.ID])
			h.status[node.ID] = st
			h.mu.Unlock()
			// Replica addresses feed other nodes' proxies and edge routes.
			if addressSignature(st) != prev {
				go h.PushAll(context.Background())
			}
			capRaw, _ := json.Marshal(st.Capacity)
			_ = h.srv.store.NodeSeen(ctx, node.ID, "online", "", "", capRaw)
			mine := st
			mine.Workloads = h.srv.ownWorkloads(ctx, node.ID, st.Workloads, before)
			h.srv.onNodeStatus(node.ID, mine)
		case protocol.TypeProgress:
			var lines []protocol.LogLine
			if json.Unmarshal(env.Data, &lines) != nil {
				continue
			}
			if p := ac.get(env.ID); p != nil && p.progress != nil {
				p.progress(lines)
			}
		case protocol.TypeResult:
			var res protocol.Result
			if json.Unmarshal(env.Data, &res) != nil {
				continue
			}
			if p := ac.take(env.ID); p != nil {
				p.done <- res
			}
		case protocol.TypeLogs:
			var lines []protocol.ShippedLog
			if json.Unmarshal(env.Data, &lines) == nil {
				if lines = h.srv.ownLogs(ctx, node.ID, lines, h.reported(node.ID)); len(lines) > 0 {
					h.srv.ingestLogs(lines)
				}
			}
		case protocol.TypeEvent:
			var ev protocol.Event
			if json.Unmarshal(env.Data, &ev) == nil {
				if ev.Kind == protocol.EventWake {
					go h.srv.onWakeEvent(ev.Name) // a request waits for a service that sleeps (ADR 0066)
					continue
				}
				h.srv.log.Info("node event", "node", node.Name, "kind", ev.Kind, "name", ev.Name, "detail", ev.Detail)
			}
		}
	}
}

func (a *agentConn) get(id string) *pendingRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pending[id]
}

func (a *agentConn) take(id string) *pendingRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.pending[id]
	delete(a.pending, id)
	return p
}

func (a *agentConn) failAll(reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, p := range a.pending {
		p.done <- protocol.Result{Error: reason}
		delete(a.pending, id)
	}
}

// Online reports whether a node has a live agent connection.
func (h *Hub) Online(nodeID uuid.UUID) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := h.agents[nodeID]
	return ok
}

// OnlineNodes returns the ids of nodes with a live agent.
func (h *Hub) OnlineNodes() []uuid.UUID {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]uuid.UUID, 0, len(h.agents))
	for id := range h.agents {
		out = append(out, id)
	}
	return out
}

// NodeStatus returns the last reported status of a node.
// ConnectedFor is how long a node's agent has been connected; 0 when it is not.
func (h *Hub) ConnectedFor(nodeID uuid.UUID) time.Duration {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if ac, ok := h.agents[nodeID]; ok {
		return time.Since(ac.connected)
	}
	return 0
}

func (h *Hub) NodeStatus(nodeID uuid.UUID) (protocol.NodeStatus, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	st, ok := h.status[nodeID]
	return st, ok
}

// WorkloadStatuses returns the last known status of every workload of a deployment.
func (h *Hub) WorkloadStatuses(deploymentID uuid.UUID) []protocol.WorkloadStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []protocol.WorkloadStatus
	id := deploymentID.String()
	for _, st := range h.status {
		for _, w := range st.Workloads {
			if w.DeploymentID == id {
				out = append(out, w)
			}
		}
	}
	return out
}

// WorkloadStatusesBy returns a deployment's workloads as reported by the nodes for which pick
// returns true (ADR 0031: replicas of one deployment can run on several nodes).
//
// pick runs after the hub's lock is released: it may call the hub (Routable does). Taking the read
// lock again while holding it deadlocks the control plane as soon as an agent connecting waits for
// the write lock in between, which Go's RWMutex lets in before the second reader.
func (h *Hub) WorkloadStatusesBy(deploymentID uuid.UUID, pick func(node uuid.UUID) bool) []protocol.WorkloadStatus {
	type found struct {
		node uuid.UUID
		w    protocol.WorkloadStatus
	}
	var all []found
	id := deploymentID.String()
	h.mu.RLock()
	for node, st := range h.status {
		for _, w := range st.Workloads {
			if w.DeploymentID == id {
				all = append(all, found{node, w})
			}
		}
	}
	h.mu.RUnlock()
	var out []protocol.WorkloadStatus
	for _, f := range all {
		if pick(f.node) {
			out = append(out, f.w)
		}
	}
	return out
}

// Request sends a request to a node and waits for its result. progress receives log
// lines while the request runs. Cancelling ctx cancels the request on the agent.
func (h *Hub) Request(ctx context.Context, nodeID uuid.UUID, kind string, payload any, progress func([]protocol.LogLine)) (protocol.Result, error) {
	h.mu.RLock()
	ac, ok := h.agents[nodeID]
	h.mu.RUnlock()
	if !ok {
		return protocol.Result{}, ErrNodeOffline
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return protocol.Result{}, err
	}
	id := ids.New().String()
	p := &pendingRequest{kind: kind, progress: progress, done: make(chan protocol.Result, 1)}
	ac.mu.Lock()
	ac.pending[id] = p
	ac.mu.Unlock()
	if err := ac.conn.Send(ctx, protocol.TypeRequest, id, protocol.Request{Kind: kind, Payload: raw}); err != nil {
		ac.take(id)
		return protocol.Result{}, err
	}
	select {
	case res := <-p.done:
		return res, nil
	case <-ctx.Done():
		ac.take(id)
		_ = ac.conn.Send(context.Background(), protocol.TypeCancel, id, nil)
		return protocol.Result{}, ctx.Err()
	}
}

// Interactive starts a request whose input is streamed with the returned send function
// (ssh, database shells). wait returns the final result.
func (h *Hub) Interactive(ctx context.Context, nodeID uuid.UUID, kind string, payload any, output func([]protocol.LogLine)) (send func(protocol.Input) error, wait func() (protocol.Result, error), err error) {
	h.mu.RLock()
	ac, ok := h.agents[nodeID]
	h.mu.RUnlock()
	if !ok {
		return nil, nil, ErrNodeOffline
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	id := ids.New().String()
	p := &pendingRequest{kind: kind, progress: output, done: make(chan protocol.Result, 1)}
	ac.mu.Lock()
	ac.pending[id] = p
	ac.mu.Unlock()
	if err := ac.conn.Send(ctx, protocol.TypeRequest, id, protocol.Request{Kind: kind, Payload: raw}); err != nil {
		ac.take(id)
		return nil, nil, err
	}
	send = func(in protocol.Input) error { return ac.conn.Send(ctx, protocol.TypeInput, id, in) }
	wait = func() (protocol.Result, error) {
		select {
		case res := <-p.done:
			return res, nil
		case <-ctx.Done():
			ac.take(id)
			_ = ac.conn.Send(context.Background(), protocol.TypeCancel, id, nil)
			return protocol.Result{}, ctx.Err()
		}
	}
	return send, wait, nil
}

// RequestOK is Request that turns an unsuccessful result into an error.
func (h *Hub) RequestOK(ctx context.Context, nodeID uuid.UUID, kind string, payload any, progress func([]protocol.LogLine), out any) error {
	res, err := h.Request(ctx, nodeID, kind, payload, progress)
	if err != nil {
		return err
	}
	if !res.OK {
		return errors.New(res.Error)
	}
	if out != nil && len(res.Data) > 0 {
		return json.Unmarshal(res.Data, out)
	}
	return nil
}

// Push computes and sends the desired state of one node.
func (h *Hub) Push(ctx context.Context, nodeID uuid.UUID) {
	h.pushWithSnapshot(ctx, nodeID, nil)
}

const pushConcurrency = 8

func (h *Hub) pushWithSnapshot(ctx context.Context, nodeID uuid.UUID, snap *clusterSnapshot) {
	h.mu.RLock()
	ac, ok := h.agents[nodeID]
	h.mu.RUnlock()
	if !ok {
		return
	}
	var ds protocol.DesiredState
	var err error
	if snap != nil {
		ds, err = h.srv.desiredStateWithSnapshot(ctx, nodeID, snap)
	} else {
		ds, err = h.srv.desiredState(ctx, nodeID)
	}
	if errors.Is(err, errAddressesPending) {
		h.srv.log.Info("desired state held back", "node", nodeID, "reason", err)
		return
	}
	if err != nil {
		h.srv.log.Error("compute desired state", "node", nodeID, "err", err)
		return
	}
	hash, hashErr := hashDesiredState(ds)
	ac.pushMu.Lock()
	defer ac.pushMu.Unlock()
	if hashErr == nil && ac.hasPushed && ac.lastPushHash == hash {
		return
	}
	if err := ac.conn.Send(ctx, protocol.TypeDesiredState, "", ds); err != nil {
		h.srv.log.Warn("push desired state", "node", nodeID, "err", err)
		return
	}
	if hashErr == nil {
		ac.lastPushHash = hash
		ac.hasPushed = true
	}
}

// PushAll sends the desired state to every connected node in parallel (bounded), loading the
// shared cluster snapshot once.
func (h *Hub) PushAll(ctx context.Context) {
	h.srv.kickTunnel() // a domain may have come or gone (ADR 0086)
	nodes := h.OnlineNodes()
	if len(nodes) == 0 {
		return
	}
	snap, err := h.srv.loadClusterSnapshot(ctx)
	if err != nil {
		h.srv.log.Error("load cluster snapshot", "err", err)
		return
	}
	sem := make(chan struct{}, pushConcurrency)
	var wg sync.WaitGroup
	for _, id := range nodes {
		sem <- struct{}{}
		wg.Add(1)
		go func(nodeID uuid.UUID) {
			defer wg.Done()
			defer func() { <-sem }()
			h.pushWithSnapshot(ctx, nodeID, snap)
		}(id)
	}
	wg.Wait()
}

func (h *Hub) String() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return fmt.Sprintf("hub(%d agents)", len(h.agents))
}

var _ = time.Second

func addressSignature(st protocol.NodeStatus) string {
	parts := make([]string, 0, len(st.Workloads))
	for _, w := range st.Workloads {
		parts = append(parts, w.Name+"="+w.IP+"/"+w.State)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// ---- what a node may report -----------------------------------------------------------------------

// A node reports on the deployments placed on it, and only those (ADR 0072): one whose token was
// stolen must not mark another node's deployments crashed, give their replicas its own addresses
// (where other nodes would send their traffic), or write logs in other projects.

type placement struct {
	service, environment uuid.UUID
	here                 bool // placed on the node asking
}

// reported is the deployments the node's last accepted report had. A replica moved to another
// node keeps running, and serving, where it was until its replacement is up: the node goes on
// reporting it, and must be heard, or its address leaves the routes too early. What a node may
// report is what is placed on it now, or what it already ran.
func (h *Hub) reported(node uuid.UUID) map[string]bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := map[string]bool{}
	for _, w := range h.status[node].Workloads {
		out[w.DeploymentID] = true
	}
	return out
}

// placedOn returns the deployments named that exist, with their service and environment, and
// whether each is placed on the node.
func (s *Store) placedOn(ctx context.Context, node uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]placement, error) {
	out := map[uuid.UUID]placement{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT id, service_id, environment_id, (node_id = $2 OR $2 = ANY(coalesce(replica_nodes,'{}')))
		FROM deployments WHERE id = ANY($1)`, ids, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var p placement
		if err := rows.Scan(&id, &p.service, &p.environment, &p.here); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}

// reportedPlacements looks up the deployments a report names; nil when the lookup failed, and the
// report is then taken as it is rather than dropped, so a database hiccup does not blind the
// control plane to its workloads.
func (s *Server) reportedPlacements(ctx context.Context, node uuid.UUID, deps []string) map[uuid.UUID]placement {
	var ids []uuid.UUID
	seen := map[string]bool{}
	for _, d := range deps {
		if seen[d] {
			continue
		}
		seen[d] = true
		if id, err := uuid.Parse(d); err == nil {
			ids = append(ids, id)
		}
	}
	placed, err := s.store.placedOn(ctx, node, ids)
	if err != nil {
		s.log.Warn("check a node's report", "node", node, "err", err)
		return nil
	}
	return placed
}

// ownWorkloads keeps the workloads of deployments placed on the node.
func (s *Server) ownWorkloads(ctx context.Context, node uuid.UUID, ws []protocol.WorkloadStatus, before map[string]bool) []protocol.WorkloadStatus {
	if s.store == nil || len(ws) == 0 {
		return ws
	}
	deps := make([]string, 0, len(ws))
	for _, w := range ws {
		deps = append(deps, w.DeploymentID)
	}
	placed := s.reportedPlacements(ctx, node, deps)
	if placed == nil {
		return ws
	}
	out := ws[:0:0]
	for _, w := range ws {
		if id, err := uuid.Parse(w.DeploymentID); err == nil {
			if p, ok := placed[id]; ok && (p.here || before[w.DeploymentID]) {
				out = append(out, w)
				continue
			}
		}
		s.log.Debug("dropped a workload the node does not run", "node", node, "deployment", w.DeploymentID)
	}
	return out
}

// ownLogs keeps the lines of deployments placed on the node, labelled with their own service and
// environment whatever the line says.
func (s *Server) ownLogs(ctx context.Context, node uuid.UUID, lines []protocol.ShippedLog, before map[string]bool) []protocol.ShippedLog {
	if s.store == nil || len(lines) == 0 {
		return lines
	}
	deps := make([]string, 0, len(lines))
	for _, l := range lines {
		deps = append(deps, l.DeploymentID)
	}
	placed := s.reportedPlacements(ctx, node, deps)
	if placed == nil {
		return nil // logs can wait for the next batch less than they can land in another project
	}
	out := lines[:0:0]
	for _, l := range lines {
		id, err := uuid.Parse(l.DeploymentID)
		if err != nil {
			continue
		}
		p, ok := placed[id]
		if !ok || (!p.here && !before[l.DeploymentID]) {
			continue
		}
		l.ServiceID, l.EnvironmentID = p.service.String(), p.environment.String()
		out = append(out, l)
	}
	return out
}

// validMeshKey reports whether a node's mesh key is a WireGuard public key (32 bytes, base64) and
// its endpoint, when it gives one, a host and port: both go into every other node's peer list.
func validMeshKey(key, endpoint string) bool {
	if b, err := base64.StdEncoding.DecodeString(key); err != nil || len(b) != 32 {
		return false
	}
	if endpoint == "" {
		return true
	}
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil || host == "" || strings.ContainsAny(host, " \t\r\n/") {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n < 65536
}

// ownAddresses clears the address of a workload that lies in another node's range of environment
// subnets (10.<128+its mesh index>.0.0/16): other nodes send traffic to these addresses, and a node
// must not be able to name another node's replicas' (ADR 0072). Addresses outside every node's
// range (an environment whose network predates the mesh, in Docker's own pool) stay: no other node
// routes to them.
func ownAddresses(ws []protocol.WorkloadStatus, meshIndex int) {
	if meshIndex <= 0 {
		return
	}
	for i := range ws {
		if ws[i].IP == "" {
			continue
		}
		a, err := netip.ParseAddr(ws[i].IP)
		if err != nil || !a.Is4() {
			ws[i].IP = ""
			continue
		}
		b := a.As4()
		if j := int(b[1]) - 128; b[0] == 10 && j >= 1 && j <= 126 && j != 72 && j != meshIndex {
			ws[i].IP = ""
		}
	}
}
