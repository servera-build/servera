package server

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/internal/model"
	"github.com/tayfunerbilen/servera/internal/protocol"
)

// Node management: joining nodes, cordoning, draining, and moving services between nodes.

var nodeNameRe = model.Slugify

func (s *Server) createNode(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	var in struct {
		Name string `json:"name"`
	}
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
	n, err := s.store.CreateNode(r.Context(), name, hash)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "node.create", "node", &n.ID, map[string]string{"name": name})
	url := s.publicURL()
	cmd := fmt.Sprintf("curl -fsSL %s/install.sh -o install.sh && sudo bash install.sh --join %s --node-token %s", url, url, tok)
	writeJSON(w, http.StatusCreated, map[string]any{"node": n, "token": tok, "joinCommand": cmd})
}

// rotateNodeToken issues a new token for an existing node (e.g. after reinstalling the
// server). The old token stops working immediately.
func (s *Server) rotateNodeToken(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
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
	url := s.publicURL()
	writeJSON(w, http.StatusOK, map[string]any{"node": n, "token": tok,
		"joinCommand": fmt.Sprintf("curl -fsSL %s/install.sh -o install.sh && sudo bash install.sh --join %s --node-token %s", url, url, tok)})
}

func (s *Server) nodeFromURL(r *http.Request) (Node, error) {
	id, err := uuidParam(r, "nodeID")
	if err != nil {
		return Node{}, err
	}
	return s.store.GetNode(r.Context(), id)
}

func (s *Server) updateNode(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in struct {
		Schedulable *bool `json:"schedulable"`
	}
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
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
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
	s.audit(r, nil, "node.drain", "node", &n.ID, map[string]any{"moved": moved, "stateful": stateful})
	writeJSON(w, http.StatusOK, map[string]any{"moved": moved, "needsVolumeMove": stateful})
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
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
		if n, err := s.store.GetNode(ctx, id); err == nil && n.Schedulable {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return uuid.Nil, errors.New("no other schedulable node is online")
	}
	return s.leastLoaded(candidates), nil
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
