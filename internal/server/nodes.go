package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// Node management: joining nodes, cordoning, draining, and moving services between nodes.

var nodeNameRe = model.Slugify

type nodeParams struct {
	NodeID uuid.UUID `path:"nodeID" json:"-"`
}

type createNodeRequest struct {
	Name string `json:"name"`
	// NoPublicAddress: the machine is behind a router (ADR 0085). Its join command carries
	// --no-public-address; the agent's own hello decides once it connects.
	NoPublicAddress bool `json:"noPublicAddress,omitempty"`
}

type updateNodeRequest struct {
	nodeParams
	Schedulable *bool `json:"schedulable,omitempty"`
}

type nodeJoin struct {
	Node        Node   `json:"node"`
	Token       string `json:"token"`
	JoinCommand string `json:"joinCommand"`
}

type drainNodeResponse struct {
	Moved           []string `json:"moved" nullable:"false"`
	NeedsVolumeMove []string `json:"needsVolumeMove" nullable:"false"`
}

type nodeSummary struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Online      bool      `json:"online"`
	Schedulable bool      `json:"schedulable"`
	Public      bool      `json:"public"`
}

type clusterNode struct {
	Node
	Online    bool `json:"online"`
	Workloads int  `json:"workloads"` // containers
	// Services is how many services (by environment) have containers on the server; Volumes how
	// many volumes are kept on it. ControlPlane: the server Servera itself runs on.
	Services     int  `json:"services"`
	Volumes      int  `json:"volumes"`
	ControlPlane bool `json:"controlPlane"`
	// Tunnel: the server is reached through a Cloudflare Tunnel, not a public address (ADR 0086);
	// the installation takes no other server for now.
	Tunnel bool `json:"tunnel,omitempty"`
	// MeshUnreachable are the servers this one has had no private network with for a while,
	// both being online (ADR 0085): a server behind a router joined as public, or blocked UDP.
	MeshUnreachable []string `json:"meshUnreachable,omitempty"`
}

type listNodesResponse struct{}

// nodeCapacity preserves the agent's report, including fields from other agent versions.
type nodeCapacity struct{ json.RawMessage }

// nodeCapacitySchema describes the known parts of the stored report. A node that has
// yet to join has an empty report; older agents may omit fields.
type nodeCapacitySchema struct {
	CPUs        int                     `json:"cpus,omitempty"`
	MemoryBytes uint64                  `json:"memoryBytes,omitempty"`
	DiskBytes   uint64                  `json:"diskBytes,omitempty"`
	DiskFree    uint64                  `json:"diskFree,omitempty"`
	Arch        string                  `json:"arch,omitempty"`
	OS          string                  `json:"os,omitempty"`
	Docker      string                  `json:"docker,omitempty"`
	MemoryUsed  uint64                  `json:"memoryUsed,omitempty"`
	CPUPercent  float64                 `json:"cpuPercent,omitempty"`
	Load1       float64                 `json:"load1,omitempty"`
	Storage     *protocol.StorageHealth `json:"storage,omitempty"`
}

func (s *Server) createNode(w http.ResponseWriter, r *http.Request) {
	if s.tunnelEnabled() {
		writeError(w, http.StatusConflict, "an installation reached through a Cloudflare tunnel runs on one server for now")
		return
	}
	var in createNodeRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	name := nodeNameRe(in.Name)
	if strings.TrimSpace(in.Name) == "" {
		writeError(w, http.StatusUnprocessableEntity, "name is required")
		return
	}
	tok, hash := newToken("srvnode_")
	n, err := s.store.CreateNode(r.Context(), name, hash, !in.NoPublicAddress)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "node.create", "node", &n.ID, map[string]string{"name": name})
	writeJSON(w, http.StatusCreated, nodeJoin{Node: n, Token: tok, JoinCommand: s.joinCommand(n, tok)})
}

// joinCommand is what joins a machine as n: with --no-public-address for one behind a router
// (ADR 0085), as it was added or last connected.
func (s *Server) joinCommand(n Node, token string) string {
	url := s.publicURL()
	cmd := fmt.Sprintf("curl -fsSL %s/install.sh -o install.sh && sudo bash install.sh --join %s --node-token %s", url, url, token)
	// The installer pulls `latest` unless told a version, and `latest` names only a stable release:
	// a server joins with the installation's own version.
	if releaseCheckable(s.cfg.Version) {
		cmd += " --version v" + strings.TrimPrefix(s.cfg.Version, "v")
	}
	if !n.Public {
		cmd += " --no-public-address"
	}
	return cmd
}

// rotateNodeToken issues a new token for an existing node (e.g. after reinstalling the
// server). The old token stops working immediately.
func (s *Server) rotateNodeToken(w http.ResponseWriter, r *http.Request) {
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n.Name == s.cfg.BootstrapNodeName {
		// Its token comes from SERVERA_NODE_TOKEN and is applied again at every start.
		writeError(w, http.StatusConflict, "the control plane's node takes its token from SERVERA_NODE_TOKEN in /opt/servera/.env: change it there and re-run the installer")
		return
	}
	tok, hash := newToken("srvnode_")
	if err := s.store.SetNodeToken(r.Context(), n.ID, hash); err != nil {
		s.fail(w, err)
		return
	}
	s.hub.Disconnect(n.ID, "node token rotated")
	s.audit(r, nil, "node.token.rotate", "node", &n.ID, nil)
	writeJSON(w, http.StatusOK, nodeJoin{Node: n, Token: tok, JoinCommand: s.joinCommand(n, tok)})
}

func (s *Server) nodeFromURL(r *http.Request) (Node, error) {
	id, err := uuidParam(r, "nodeID")
	if err != nil {
		return Node{}, err
	}
	return s.store.GetNode(r.Context(), id)
}

func (s *Server) updateNode(w http.ResponseWriter, r *http.Request) {
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in updateNodeRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Schedulable != nil {
		if err := s.store.SetNodeSchedulable(r.Context(), n.ID, *in.Schedulable); err != nil {
			s.fail(w, err)
			return
		}
		s.audit(r, nil, "node.update", "node", &n.ID, in)
	}
	n, _ = s.store.GetNode(r.Context(), n.ID)
	writeJSON(w, http.StatusOK, n)
}

// drainNode cordons a node and moves its stateless services to other nodes. Services with
// a volume are reported; moving them copies data and is an explicit action per service.
func (s *Server) drainNode(w http.ResponseWriter, r *http.Request) {
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.SetNodeSchedulable(r.Context(), n.ID, false); err != nil {
		s.fail(w, err)
		return
	}
	deps, err := s.store.DeploymentsByStatus(r.Context(), "active", "crashed", "deploying")
	if err != nil {
		s.fail(w, err)
		return
	}
	moved, stateful := []string{}, []string{}
	uid := principal(r.Context()).UserID
	seen := map[[2]uuid.UUID]bool{} // a service live and deploying at once moves once
	for _, d := range deps {
		if d.NodeID == nil || seen[[2]uuid.UUID{d.ServiceID, d.EnvironmentID}] || !slices.Contains(d.Nodes(), n.ID) {
			continue
		}
		seen[[2]uuid.UUID{d.ServiceID, d.EnvironmentID}] = true
		if *d.NodeID != n.ID {
			// Only some of its replicas run on this node: deploy it again where it is, and the
			// replicas are placed on the nodes that still take work (ADR 0031).
			if err := s.moveStateless(r.Context(), d.ServiceID, d.EnvironmentID, *d.NodeID, &uid); err != nil {
				s.log.Warn("drain: re-place replicas", "deployment", d.ID, "err", err)
			}
			continue
		}
		sv, err := s.store.GetService(r.Context(), d.ServiceID)
		if err != nil {
			continue
		}
		if vols, _ := s.store.ServiceVolumes(r.Context(), d.ServiceID, d.EnvironmentID); len(vols) > 0 {
			stateful = append(stateful, sv.Name)
			continue
		}
		target, err := s.pickNode(r.Context(), n.ID)
		if err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if err := s.moveStateless(r.Context(), d.ServiceID, d.EnvironmentID, target, &uid); err != nil {
			s.log.Warn("drain: move", "service", sv.Name, "err", err)
			continue
		}
		moved = append(moved, sv.Name)
	}
	s.audit(r, nil, "node.drain", "node", &n.ID, map[string][]string{"moved": moved, "stateful": stateful})
	writeJSON(w, http.StatusOK, drainNodeResponse{Moved: moved, NeedsVolumeMove: stateful})
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var busy int
	_ = s.store.db.QueryRow(r.Context(), `SELECT (SELECT count(*) FROM deployments WHERE (node_id=$1 OR $1 = ANY(replica_nodes)) AND status = ANY($2))
		+ (SELECT count(*) FROM volumes WHERE node_id=$1 AND deleted_at IS NULL)`, n.ID, inUseStatuses()).Scan(&busy)
	if busy > 0 {
		writeError(w, http.StatusConflict, "the node still runs services or holds volumes; drain it and move its databases first")
		return
	}
	if n.Name == s.cfg.BootstrapNodeName {
		writeError(w, http.StatusConflict, "the node running the control plane cannot be removed")
		return
	}
	if err := s.store.DeleteNode(r.Context(), n.ID); err != nil {
		s.fail(w, err)
		return
	}
	// Its alerts (offline, lost, disks, memory) end with it: a removed server is no problem to
	// report, and they would otherwise stay open under Settings → Notifications for good.
	_, _ = s.store.db.Exec(r.Context(), `DELETE FROM platform_alerts WHERE key LIKE $1`, "node:"+n.ID.String()+":%")
	s.hub.Disconnect(n.ID, "node removed")
	s.audit(r, nil, "node.delete", "node", &n.ID, map[string]string{"name": n.Name})
	s.hub.PushAll(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// pickNode chooses a schedulable online node other than except, with the most free memory.
func (s *Server) pickNode(ctx context.Context, except uuid.UUID) (uuid.UUID, error) {
	var candidates []uuid.UUID
	for _, id := range s.hub.OnlineNodes() {
		if id == except {
			continue
		}
		if n, err := s.store.GetNode(ctx, id); err == nil && n.takesWork() {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return uuid.Nil, errors.New("no other schedulable node is online")
	}
	return s.leastLoaded(candidates), nil
}

// pickNodeWith chooses a schedulable online node whose agent has the feature, with the most free
// memory; without one, any schedulable online node.
func (s *Server) pickNodeWith(ctx context.Context, feature string) (uuid.UUID, error) {
	if feature != "" {
		var candidates []uuid.UUID
		for _, id := range s.hub.OnlineNodes() {
			if n, err := s.store.GetNode(ctx, id); err == nil && n.takesWork() && s.hub.hasFeature(id, feature) {
				candidates = append(candidates, id)
			}
		}
		if len(candidates) > 0 {
			return s.leastLoaded(candidates), nil
		}
	}
	return s.pickNode(ctx, uuid.Nil)
}

// ---- moving a service ----------------------------------------------------------------------

type moveServiceRequest struct {
	serviceEnvParams
	NodeID uuid.UUID `json:"nodeId"`
}

type moveServiceResponse struct {
	Status string `json:"status" enum:"moving"`
	Node   string `json:"node"`
}

// moveService moves a service instance to another node. Stateless services are simply
// redeployed there. Services with a volume are stopped, their volume is copied directly
// between the nodes over the mesh (verified by checksum) and they are deployed on the
// target. The source volume stays on the old node until it is deleted explicitly.
func (s *Server) moveService(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in moveServiceRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	target, err := s.store.GetNode(r.Context(), in.NodeID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !s.hub.Online(target.ID) {
		writeError(w, http.StatusConflict, "the target node is offline")
		return
	}
	// A server the administrator took out of placement (drained, maintenance) stays out of it for
	// everyone else (ADR 0042).
	if !target.Schedulable && !s.isInstanceAdmin(r) {
		writeError(w, http.StatusConflict, target.Name+" takes no new services right now; pick another server")
		return
	}
	if !target.Public {
		if msg := s.cannotRunWithoutPublicAddress(r.Context(), sv, env.ID); msg != "" {
			writeError(w, http.StatusConflict, msg+"; "+target.Name+" has no public address")
			return
		}
	}
	uid := principal(r.Context()).UserID
	s.audit(r, &sv.ProjectID, "service.move", "service", &sv.ID, map[string]string{"node": target.Name})
	if err := s.doMoveService(r.Context(), sv, env.ID, target, &uid); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, moveServiceResponse{Status: "moving", Node: target.Name})
}

func (s *Server) doMoveService(ctx context.Context, sv Service, envID uuid.UUID, target Node, by *uuid.UUID) error {
	// The register of automatic takeover names the database's server and its voters (ADR 0033):
	// a database moved, or its standby moved off them, would be stopped as replaced.
	db := sv.ID
	if sv.StandbyOf != nil {
		db = *sv.StandbyOf
	}
	if _, err := s.store.ActiveTakeover(ctx, db, envID); err == nil {
		return errors.New("this database has automatic takeover: turn it off (Settings → Database → High availability) to move it or its standby, then on again")
	}
	inst, err := s.store.GetInstance(ctx, sv.ID, envID)
	if err != nil {
		return err
	}
	vols, err := s.store.ServiceVolumes(ctx, sv.ID, envID)
	if err != nil {
		return err
	}
	if len(vols) == 0 {
		return s.moveStateless(ctx, sv.ID, envID, target.ID, by)
	}
	if len(vols) > 1 {
		return errors.New("services with more than one volume cannot be moved yet")
	}
	vol := vols[0]
	if vol.NodeID == nil {
		// Never deployed: nothing to copy.
		if err := s.store.SetInstanceNode(ctx, sv.ID, envID, target.ID); err != nil {
			return err
		}
		_, err := s.store.db.Exec(ctx, `UPDATE volumes SET node_id=$2 WHERE id=$1`, vol.ID, target.ID)
		return err
	}
	source := *vol.NodeID
	if source == target.ID {
		return errors.New("the service is already on that node")
	}
	if !s.hub.Online(source) {
		return errors.New("the node holding the volume is offline; restore from a backup on the target instead")
	}
	if target.MeshIndex == nil {
		return errors.New("the target node has not joined the mesh yet")
	}

	// A final backup before anything stops.
	if engineOf(sv.Template) != "" {
		if _, err := s.runBackup(ctx, sv.ID, envID, "pre-move"); err != nil {
			return fmt.Errorf("backup before the move failed, nothing was changed: %w", err)
		}
	}

	// 1. Stop the service on the source node.
	if dep, err := s.store.ActiveDeployment(ctx, sv.ID, envID); err == nil {
		_ = s.store.SetDeploymentStatus(ctx, dep.ID, StatusRemoved, "moving to "+target.Name)
		_, _ = s.store.db.Exec(ctx, `UPDATE deployments SET finished_at=now() - interval '1 hour' WHERE id=$1`, dep.ID)
		s.hub.Push(ctx, source)
		deadline := time.Now().Add(2 * time.Minute)
		for len(s.hub.WorkloadStatuses(dep.ID)) > 0 {
			if time.Now().After(deadline) {
				return errors.New("the service did not stop within 2 minutes")
			}
			time.Sleep(time.Second)
		}
	}

	// 2. Copy the volume directly between the nodes.
	token := hex.EncodeToString(randomBytes(24))
	listen := fmt.Sprintf("10.127.0.%d:%d", *target.MeshIndex, 51900+int(randomBytes(1)[0]))
	recvDone := make(chan error, 1)
	var recvRes protocol.VolumeTransferResult
	cctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	go func() {
		recvDone <- s.hub.RequestOK(cctx, target.ID, protocol.RequestVolumeReceive,
			protocol.VolumeReceiveRequest{Volume: vol.DockerName(), Listen: listen, Token: token,
				// The target may still hold the copy this volume left there when it moved away.
				Replace: vol.MovedFromNode != nil && *vol.MovedFromNode == target.ID}, nil, &recvRes)
	}()
	var sendRes protocol.VolumeTransferResult
	sendErr := s.hub.RequestOK(cctx, source, protocol.RequestVolumeSend,
		protocol.VolumeSendRequest{Volume: vol.DockerName(), Target: listen, Token: token}, nil, &sendRes)
	recvErr := <-recvDone
	if sendErr != nil || recvErr != nil || sendRes.SHA256 != recvRes.SHA256 {
		// Roll back: the service runs again on the source with its untouched volume.
		_, _ = s.enqueueDeployment(ctx, sv.ID, envID, "move-rollback", by)
		return fmt.Errorf("volume copy failed, the service was restarted on its old node: send=%v receive=%v", sendErr, recvErr)
	}
	s.log.Info("volume moved", "service", sv.Name, "bytes", sendRes.Bytes, "sha256", sendRes.SHA256)

	// 3. Point the volume and the service at the target and deploy there.
	if _, err := s.store.db.Exec(ctx, `UPDATE volumes SET node_id=$2, moved_from_node=$3, moved_at=now() WHERE id=$1`, vol.ID, target.ID, source); err != nil {
		return err
	}
	if err := s.store.SetInstanceNode(ctx, sv.ID, envID, target.ID); err != nil {
		return err
	}
	_ = inst
	_, err = s.enqueueDeployment(ctx, sv.ID, envID, "move", by)
	return err
}

// takesWork reports whether a server is picked for work on its own: new services, replicas,
// standbys, image copies, the services of a lost server. One behind a router (ADR 0085) runs only
// what is moved to it.
func (n Node) takesWork() bool { return n.Schedulable && n.Public }

// cannotRunWithoutPublicAddress says why a service cannot be moved to a server behind a router
// (ADR 0085), or "" when it can: a standby belongs on a server that is always there, and a TCP proxy
// is published on the server its service runs on.
func (s *Server) cannotRunWithoutPublicAddress(ctx context.Context, sv Service, envID uuid.UUID) string {
	if sv.StandbyOf != nil {
		return "a standby runs only on a server with a public address"
	}
	proxies, err := s.store.EnvironmentTCPProxies(ctx, envID)
	if err != nil {
		return err.Error()
	}
	for _, p := range proxies {
		if p.ServiceID == sv.ID {
			return sv.Name + " has a TCP proxy, which needs a server the internet reaches: remove it first"
		}
	}
	return ""
}

// meshStale is how long two connected servers may go without a WireGuard handshake before the
// dashboard says their private network does not connect. A peer that is reached renews its
// handshake every two minutes (the keepalive keeps traffic flowing).
const meshStale = 5 * time.Minute

// meshUnreachable names the servers n has had no handshake with for meshStale while both were
// connected (ADR 0085). Two servers behind routers are not peers (the hub carries their traffic)
// and are not compared; an agent that does not report handshakes reports nothing.
func (s *Server) meshUnreachable(n Node, nodes []Node, now time.Time) []string {
	st, ok := s.hub.NodeStatus(n.ID)
	if !ok || st.MeshHandshakes == nil || s.hub.ConnectedFor(n.ID) < meshStale {
		return nil
	}
	var out []string
	for _, p := range nodes {
		if p.ID == n.ID || p.MeshIndex == nil || p.WGPublicKey == "" || p.Status == "disabled" || (!n.Public && !p.Public) {
			continue
		}
		if s.hub.ConnectedFor(p.ID) < meshStale {
			continue
		}
		hs, known := st.MeshHandshakes[p.WGPublicKey]
		if !known {
			continue // not in its peer list yet: the next desired state brings it
		}
		if hs == 0 || now.Sub(time.Unix(hs, 0)) > meshStale {
			out = append(out, p.Name)
		}
	}
	return out
}
