package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/words"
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
	// Address is the server's public IPv4 address. It is asked for where this installation has none of
	// its own (it is private, or behind a tunnel): Servera then connects to the server.
	Address string `json:"address,omitempty"`
}

type updateNodeRequest struct {
	nodeParams
	Schedulable *bool `json:"schedulable,omitempty" description:"Whether it takes new services. A build server that takes them is an ordinary server again."`
	BuildServer *bool `json:"buildServer,omitempty" description:"Make it a build server: services that ask for one are built on it, and it takes no new ones. What runs on it stays. false makes it an ordinary server again."`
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
	BuildServer bool      `json:"buildServer"`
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
	// CanBuild: it can be made a build server, and builds for the others where it is one: it is neither the
	// home nor a witness, and another server has its processor (ADR 0120).
	CanBuild bool `json:"canBuild"`
	// Tunnel: the server is reached through a Cloudflare Tunnel, not a public address (ADR 0086).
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
	endpoint := ""
	if s.joinsByCode() {
		var err error
		if endpoint, err = s.joinEndpoint(r.Context(), in.Address, in.NoPublicAddress); err != nil {
			s.failJoin(w, err)
			return
		}
	}
	tok, hash := newToken("srvnode_")
	n, err := s.store.CreateNode(r.Context(), name, hash, !in.NoPublicAddress)
	if err != nil {
		s.fail(w, err)
		return
	}
	n.MeshEndpoint = endpoint
	cmd, err := s.joinCommandFor(r.Context(), n, tok)
	if err != nil { // without its command the server could never join
		_ = s.store.DeleteNode(context.WithoutCancel(r.Context()), n.ID)
		s.failJoin(w, err)
		return
	}
	s.audit(r, nil, "node.create", "node", &n.ID, map[string]string{"name": name})
	writeJSON(w, http.StatusCreated, nodeJoin{Node: n, Token: tok, JoinCommand: cmd})
}

// failJoin answers why a server cannot be added as asked. A conflict is a name that is taken.
func (s *Server) failJoin(w http.ResponseWriter, err error) {
	var p errPublish
	if errors.As(err, &p) {
		writeError(w, http.StatusUnprocessableEntity, p.msg)
		return
	}
	s.fail(w, err)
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
	cmd += s.registryFlag()
	if !n.Public {
		cmd += " --no-public-address"
	}
	return cmd
}

var ownServerImage = regexp.MustCompile(`^([a-z0-9.-]+(?::[0-9]+)?(?:/[a-z0-9_.-]+)*/servera)-server$`)

// registryFlag has a new server install from the mirror this installation runs from: an agent takes
// upgrades from where its image came from (ADR 0117).
func (s *Server) registryFlag() string {
	m := ownServerImage.FindStringSubmatch(imageRepo(s.cfg.Image))
	if m == nil || m[1] == "ghcr.io/servera-build/servera" || strings.HasPrefix(m[1], "localhost:") {
		return "" // Servera's own, or one only this server reaches
	}
	return " --registry " + m[1]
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
		writeError(w, http.StatusConflict, "the control plane's server takes its token from SERVERA_NODE_TOKEN in /opt/servera/.env: sudo /opt/servera/rotate-secrets.sh there replaces it")
		return
	}
	tok, hash := newToken("srvnode_")
	if err := s.store.SetNodeToken(r.Context(), n.ID, hash); err != nil {
		s.fail(w, err)
		return
	}
	s.hub.Disconnect(n.ID, "node token rotated")
	cmd, err := s.joinCommandFor(r.Context(), n, tok)
	if err != nil {
		s.failPublish(w, err)
		return
	}
	s.audit(r, nil, "node.token.rotate", "node", &n.ID, nil)
	writeJSON(w, http.StatusOK, nodeJoin{Node: n, Token: tok, JoinCommand: cmd})
}

func (s *Server) nodeFromURL(r *http.Request) (Node, error) {
	id, err := uuidParam(r, "nodeID")
	if err != nil {
		return Node{}, err
	}
	n, err := s.store.GetNode(r.Context(), id)
	if err == nil && n.Extension != nil { // it is changed on its extension's page
		return Node{}, ErrNotFound
	}
	return n, err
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
	if in.Schedulable != nil && in.BuildServer != nil {
		writeError(w, http.StatusUnprocessableEntity, "give schedulable or buildServer, not both: a build server takes no new services")
		return
	}
	if in.BuildServer != nil {
		if *in.BuildServer {
			nodes, err := s.store.ListNodes(r.Context())
			if err != nil {
				s.fail(w, err)
				return
			}
			why := s.cannotBuild(r.Context(), n, nodes)
			if m, _, err := s.homeMove(r.Context()); err != nil {
				s.fail(w, err)
				return
			} else if m.State == homeMoveRunning && m.ToID == n.ID {
				why = "Servera is moving to " + n.Name + ": choose another server for builds"
			}
			if why != "" {
				writeError(w, http.StatusConflict, why)
				return
			}
		}
		if err := s.store.SetNodeBuildServer(r.Context(), n.ID, *in.BuildServer); err != nil {
			s.fail(w, err)
			return
		}
		s.audit(r, nil, "node.update", "node", &n.ID, in)
	}
	if in.Schedulable != nil {
		if err := s.store.SetNodeSchedulable(r.Context(), n.ID, *in.Schedulable); err != nil {
			s.fail(w, err)
			return
		}
		if n.BuildServer && *in.Schedulable {
			in.BuildServer = new(bool) // for the activity: it is an ordinary server again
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
	uid := principal(r.Context()).UserID
	moved, stateful, err := s.moveWithoutData(r.Context(), n, nil, &uid)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, nil, "node.drain", "node", &n.ID, map[string][]string{"moved": moved, "stateful": stateful})
	writeJSON(w, http.StatusOK, drainNodeResponse{Moved: moved, NeedsVolumeMove: stateful})
}

// moveWithoutData moves what keeps no data on n to another server, the one given or the least loaded,
// and names what does.
func (s *Server) moveWithoutData(ctx context.Context, n Node, to, by *uuid.UUID) (moved, stateful []string, err error) {
	moved, stateful = []string{}, []string{}
	deps, err := s.store.DeploymentsByStatus(ctx, "active", "crashed", "deploying")
	if err != nil {
		return nil, nil, err
	}
	seen := map[[2]uuid.UUID]bool{} // a service live and deploying at once moves once
	for _, d := range deps {
		if d.NodeID == nil || seen[[2]uuid.UUID{d.ServiceID, d.EnvironmentID}] || !slices.Contains(d.Nodes(), n.ID) {
			continue
		}
		seen[[2]uuid.UUID{d.ServiceID, d.EnvironmentID}] = true
		if *d.NodeID != n.ID {
			// Only some of its replicas run on this node: deploy it again where it is, and the
			// replicas are placed on the nodes that still take work (ADR 0031).
			if err := s.moveStateless(ctx, d.ServiceID, d.EnvironmentID, *d.NodeID, by); err != nil {
				s.log.Warn("drain: re-place replicas", "deployment", d.ID, "err", err)
			}
			continue
		}
		sv, err := s.store.GetService(ctx, d.ServiceID)
		if err != nil {
			continue
		}
		vols, err := s.store.MountedVolumes(ctx, d)
		if err != nil {
			return nil, nil, err
		}
		if len(vols) > 0 {
			stateful = append(stateful, sv.Name)
			continue
		}
		target := uuid.Nil
		if to != nil {
			target = *to
		} else if target, err = s.pickNode(ctx, n.ID); err != nil {
			return nil, nil, err
		}
		if err := s.moveStateless(ctx, d.ServiceID, d.EnvironmentID, target, by); err != nil {
			s.log.Warn("drain: move", "service", sv.Name, "err", err)
			continue
		}
		moved = append(moved, sv.Name)
	}
	return moved, stateful, nil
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
		writeError(w, http.StatusConflict, "the server still runs services or holds volumes; drain it and move its databases first")
		return
	}
	if n.Name == s.cfg.BootstrapNodeName {
		writeError(w, http.StatusConflict, "the server Servera runs on cannot be removed")
		return
	}
	if s.homeMoving(r.Context()) {
		writeError(w, http.StatusConflict, "Servera is moving to another server; try again when it has finished")
		return
	}
	if through, err := s.addressThrough(r.Context()); err != nil {
		s.fail(w, err)
		return
	} else if through != nil && *through == n.ID {
		writeError(w, http.StatusConflict, "Visitors still come in through "+n.Name+". Remove it when the address has moved.")
		return
	}
	if err := s.store.DeleteNode(r.Context(), n.ID); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.forgetFormerHome(r.Context(), n.ID); err != nil {
		s.log.Error("forget a former home", "node", n.Name, "err", err)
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
		return uuid.Nil, errors.New("no other server that takes new services is online")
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
	// DeploymentID is the move's deployment, whose detail says each step; none for a service
	// without a volume, which simply runs again on the target.
	DeploymentID *uuid.UUID `json:"deploymentId,omitempty"`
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
	if err == nil && target.Extension != nil {
		err = ErrNotFound
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if !s.hub.Online(target.ID) {
		writeError(w, http.StatusConflict, "the target server is offline")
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
	dep, err := s.doMoveService(r.Context(), sv, env.ID, target, &uid)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	res := moveServiceResponse{Status: "moving", Node: target.Name}
	if dep != nil {
		res.DeploymentID = &dep.ID
	}
	writeJSON(w, http.StatusAccepted, res)
}

// busyError refuses a move for something that ends by itself: a deployment, or a move, under way.
type busyError struct{ error }

// doMoveService moves a service to target. One without a volume runs again there at once. One with
// a volume moves in the background, on a deployment of its own in the status "moving" whose detail
// says each step (ADR 0090): the target is checked, a database is backed up, the service stops on
// its server, its volume is copied, and the deployment is queued to start it on the target. That
// deployment is returned, for the caller to show; nil when there is none.
func (s *Server) doMoveService(ctx context.Context, sv Service, envID uuid.UUID, target Node, by *uuid.UUID) (*Deployment, error) {
	// The register of automatic takeover names the database's server and its voters (ADR 0033):
	// a database moved, or its standby moved off them, would be stopped as replaced.
	db := sv.ID
	if sv.StandbyOf != nil {
		db = *sv.StandbyOf
	}
	if _, err := s.store.ActiveTakeover(ctx, db, envID); err == nil {
		return nil, errors.New("this database has automatic takeover: turn it off (Settings → Take over automatically) to move it or its standby, then on again")
	}
	if sv.Kind == "bucket" {
		return nil, errors.New("a bucket's files stay on the server that runs Servera, wherever the apps that use it run")
	}
	inst, err := s.store.GetInstance(ctx, sv.ID, envID)
	if err != nil {
		return nil, err
	}
	vols, err := s.store.ServiceVolumes(ctx, sv.ID, envID)
	if err != nil {
		return nil, err
	}
	if err := s.store.mayMove(ctx, sv.ID, envID); err != nil {
		return nil, err
	}
	// Its data would go there first, and it would not start.
	if e, err := s.store.ownExtension(ctx, sv.ID); err != nil {
		return nil, err
	} else if e != nil && s.hub.Online(target.ID) && !s.hub.hasFeature(target.ID, protocol.FeatureExtensionName) {
		return nil, errOldForExtensions
	}
	if len(vols) == 0 {
		// It keeps running where it is until the new deployment is live, so a target that cannot run
		// it costs nothing: that deployment fails and says why.
		return nil, s.moveStateless(ctx, sv.ID, envID, target.ID, by)
	}
	if len(vols) > 1 {
		return nil, errors.New("services with more than one volume cannot be moved yet")
	}
	vol := vols[0]
	// The volume is not shared with another service from here until the move is on record (AttachVolume).
	alone := func(do func(ctx context.Context) error) error {
		return s.store.atomically(ctx, func(ctx context.Context) error {
			if err := s.store.holdVolumes(ctx, `v.id=$1`, vol.ID); err != nil {
				return err
			}
			if err := s.store.mayMove(ctx, sv.ID, envID); err != nil {
				return err
			}
			return do(ctx)
		})
	}
	if vol.NodeID == nil {
		// Never deployed: nothing to copy.
		return nil, alone(func(ctx context.Context) error {
			if err := s.store.SetInstanceNode(ctx, sv.ID, envID, target.ID); err != nil {
				return err
			}
			_, err := s.store.db.Exec(ctx, `UPDATE volumes SET node_id=$2 WHERE id=$1`, vol.ID, target.ID)
			return err
		})
	}
	source := *vol.NodeID
	if source == target.ID {
		return nil, errors.New("the service is already on that server")
	}
	if !s.hub.Online(source) {
		return nil, errors.New("the server holding the volume is offline; restore from a backup on the target instead")
	}
	if target.MeshIndex == nil {
		return nil, errors.New("the target server has not joined the mesh yet")
	}
	// One under way, or waiting for its checks, would start it on the old server while the data goes.
	under, err := s.store.InFlightDeployments(ctx, envID)
	if err != nil {
		return nil, err
	}
	if d, ok := under[sv.ID]; ok && d.Status == StatusMoving {
		return nil, busyError{fmt.Errorf("it is moving already (%s)", d.StatusDetail)}
	} else if ok {
		return nil, busyError{errors.New("a deployment of it is under way: move it once that is done")}
	}
	src, err := s.store.GetNode(ctx, source)
	if err != nil {
		return nil, err
	}
	// Back to the server it just came from, having run nowhere since (a move that did not start,
	// ADR 0089): that server's copy is current, so nothing is backed up or copied.
	if vol.MovedFromNode != nil && *vol.MovedFromNode == target.ID {
		if ok, err := s.store.MoveBackable(ctx, vol.ID, target.ID); err == nil && ok {
			return nil, s.returnVolume(ctx, sv, envID, vol, target, src, by, "Moved back from "+src.Name+", where it had not run since it moved")
		}
	}
	if st, ok := s.hub.NodeStatus(target.ID); ok {
		if free := int64(st.Capacity.DiskFree); free > 0 && free < vol.UsedBytes+vol.UsedBytes/10+moveSpare {
			return nil, fmt.Errorf("%s has %s free, and the data to move is %s: make room there first", target.Name, words.Bytes(float64(free)), words.Bytes(float64(vol.UsedBytes)))
		}
	}
	dep, settings, err := s.moveDeployment(ctx, sv, envID, inst)
	if err != nil {
		return nil, err
	}
	dep.TriggeredBy, dep.NodeID = by, &target.ID
	dep.StatusDetail = "Checking that " + target.Name + " can run it"
	if err := alone(func(ctx context.Context) error { return s.store.CreateDeployment(ctx, &dep) }); err != nil {
		return nil, err
	}
	if err := s.store.SetDeploymentSettings(ctx, dep.ID, settings); err != nil {
		return nil, err
	}
	dep.Settings = settings
	s.publishChange(ctx, &sv.ProjectID, nil, "deployment", "moving", &dep.ID)
	go s.runMove(sv, envID, inst, vol, src, target, dep, by)
	return &dep, nil
}

// moveSpare is the room a move leaves free on the target beside the data it brings.
const moveSpare = 1 << 30

// moveDeployment is the deployment a service with a volume starts from on its new server, and the
// settings it was made from. What runs keeps running as it is: the same image and configuration,
// pending changes still pending, as for a service without a volume (runElsewhere). A service that
// is stopped starts from its settings, as any deployment does.
func (s *Server) moveDeployment(ctx context.Context, sv Service, envID uuid.UUID, inst ServiceInstance) (Deployment, model.ServiceConfig, error) {
	d := Deployment{ServiceID: sv.ID, EnvironmentID: envID, Trigger: "move", Status: StatusMoving}
	if prev, err := s.store.ActiveDeployment(ctx, sv.ID, envID); err == nil && prev.Image != "" {
		d.Config, d.Source = prev.Config, sameImageSource(prev)
		return d, prev.Settings, nil
	}
	src, err := s.sourceToDeploy(ctx, sv.ID, envID, inst.Config, "")
	if err != nil {
		return d, inst.Config, err
	}
	d.Config, d.Source = effectiveConfig(sv, inst.Config), src
	return d, inst.Config, nil
}

// runMove carries a move out, step by step, on its deployment (doMoveService). Each step is that
// deployment's detail, until it is queued to start on the target; a step that fails before the data
// moved leaves the service where it was, running.
func (s *Server) runMove(sv Service, envID uuid.UUID, inst ServiceInstance, vol Volume, src, target Node, dep Deployment, by *uuid.UUID) {
	ctx := context.Background()
	// step says what the move does now; false when the move ended meanwhile (its service deleted).
	step := func(detail string) bool {
		ok, err := s.store.SetMovingDetail(ctx, dep.ID, detail)
		if err == nil && ok {
			s.publishChange(ctx, &sv.ProjectID, nil, "deployment", "moving", &dep.ID)
		}
		return err == nil && ok
	}
	failed := func(why string) {
		s.deployer.logf(dep.ID, "deploy", "✖ %s", why)
		_ = s.store.SetDeploymentStatus(ctx, dep.ID, StatusFailed, why)
		s.emitDeployment(dep, EventDeploymentFailed, why)
	}
	// Once it stopped, a move that cannot go on runs the service on its server again.
	restart := func(why string) {
		again := "; it runs on " + src.Name + " again"
		if !s.hub.Online(src.ID) {
			again += " once that server is back"
		}
		failed(why + again)
		_, _ = s.enqueueDeployment(ctx, sv.ID, envID, "move-rollback", by)
	}

	// 1. The data can get there, and the target can run what it runs (ADR 0089).
	if err := s.waitForMesh(ctx, src, target, 2*time.Minute); err != nil {
		failed(err.Error() + ". Nothing was moved")
		return
	}
	update, err := s.moveImage(ctx, sv, envID, inst, target)
	if err != nil {
		failed(err.Error())
		return
	}
	// 2. A final backup before anything stops.
	if engineOf(sv.Template) != "" {
		if !step("Backing up") {
			return
		}
		if _, err := s.runBackup(ctx, sv.ID, envID, "pre-move"); err != nil {
			failed("The backup before the move failed, so nothing was changed: " + err.Error())
			return
		}
	}
	// 3. Its image goes ahead of it, while it still runs. When it cannot (the servers have different
	// processors), it is built there from the same source once the data has moved.
	if dep.Source.ReuseOf != "" {
		if !step("Copying its image to " + target.Name) {
			return
		}
		ahead := dep
		s.deployer.reuseImage(ctx, &ahead, target.ID)
	}
	// The target may hold a copy of this data that is not current: one the volume left there when it
	// moved away, or what an interrupted move had copied.
	stale := vol.MovedFromNode != nil && *vol.MovedFromNode == target.ID
	if !stale {
		stale, _ = s.store.LeftByFailedMove(ctx, vol.ID, target.ID, dep.ID)
	}
	// 4. Stop the service on its server.
	if !step("Stopping on " + src.Name) {
		return
	}
	if old, err := s.store.ActiveDeployment(ctx, sv.ID, envID); err == nil {
		_ = s.store.SetDeploymentStatus(ctx, old.ID, StatusRemoved, "moving to "+target.Name)
		_, _ = s.store.db.Exec(ctx, `UPDATE deployments SET finished_at=now() - interval '1 hour' WHERE id=$1`, old.ID)
		s.hub.Push(ctx, src.ID)
		deadline := time.Now().Add(2 * time.Minute)
		for len(s.hub.WorkloadStatuses(old.ID)) > 0 {
			if time.Now().After(deadline) {
				restart("It did not stop on " + src.Name + " within 2 minutes")
				return
			}
			time.Sleep(time.Second)
		}
	}
	// 5. Copy the volume directly between the servers, over the mesh.
	total := vol.UsedBytes // until the sender says how much there is
	copying := func(sent int64) string {
		switch {
		case total > 0:
			return fmt.Sprintf("Copying the data to %s: %s of %s", target.Name, words.Bytes(float64(min(sent, total))), words.Bytes(float64(total)))
		case sent > 0:
			return fmt.Sprintf("Copying the data to %s: %s so far", target.Name, words.Bytes(float64(sent)))
		}
		return "Copying the data to " + target.Name
	}
	if !step(copying(0)) {
		restart("The move was stopped")
		return
	}
	token := hex.EncodeToString(randomBytes(24))
	listen := fmt.Sprintf("10.127.0.%d:%d", *target.MeshIndex, protocol.VolumeReceivePort+int(randomBytes(1)[0]))
	recvDone := make(chan error, 1)
	var recvRes protocol.VolumeTransferResult
	cctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()
	go func() {
		recvDone <- s.hub.RequestOK(cctx, target.ID, protocol.RequestVolumeReceive,
			protocol.VolumeReceiveRequest{Volume: vol.DockerName(), Listen: listen, Token: token, Replace: stale}, nil, &recvRes)
	}()
	// The sender says how far it got every two seconds (agents from v0.1.0-rc.34); the step shows it
	// at most once a second.
	var last time.Time
	progress := func(lines []protocol.LogLine) {
		for _, l := range lines {
			rest, ok := strings.CutPrefix(l.Line, protocol.TransferProgress)
			if !ok || time.Since(last) < time.Second {
				continue
			}
			f := strings.Fields(rest)
			if len(f) == 0 {
				continue
			}
			sent, err := strconv.ParseInt(f[0], 10, 64)
			if err != nil {
				continue
			}
			if len(f) > 1 {
				if n, err := strconv.ParseInt(f[1], 10, 64); err == nil && n > 0 {
					total = n
				}
			}
			last = time.Now()
			step(copying(sent))
		}
	}
	var sendRes protocol.VolumeTransferResult
	sendErr := s.hub.RequestOK(cctx, src.ID, protocol.RequestVolumeSend,
		protocol.VolumeSendRequest{Volume: vol.DockerName(), Target: listen, Token: token}, progress, &sendRes)
	if sendErr != nil {
		cancel() // the receiver would otherwise wait for a sender that will not come
	}
	recvErr := <-recvDone
	if sendErr != nil || recvErr != nil || sendRes.SHA256 != recvRes.SHA256 {
		// The service runs again on its server, with its untouched volume.
		restart(fmt.Sprintf("Copying the data failed (send: %v, receive: %v)", sendErr, recvErr))
		return
	}
	s.log.Info("volume moved", "service", sv.Name, "bytes", sendRes.Bytes, "sha256", sendRes.SHA256)

	// 6. Point the volume and the service at the target, and start it there.
	if _, err := s.store.db.Exec(ctx, `UPDATE volumes SET node_id=$2, moved_from_node=$3, moved_at=now() WHERE id=$1`, vol.ID, target.ID, src.ID); err != nil {
		restart("Recording the move failed: " + err.Error())
		return
	}
	if err := s.store.SetInstanceNode(ctx, sv.ID, envID, target.ID); err != nil {
		failed("Recording the move failed: " + err.Error())
		return
	}
	if update != "" {
		if err := s.takeUpdatedImage(ctx, sv, envID, update, by); err != nil {
			failed("Taking this release's image failed: " + err.Error())
			return
		}
		s.deployer.logf(dep.ID, "build", "%s cannot run %s, so the database moves onto this release's build of it, %s",
			target.Name, imageName(inst.Config.Source.Image), update)
	}
	s.deployer.logf(dep.ID, "build", "Moved %s of data from %s, verified", words.Bytes(float64(sendRes.Bytes)), src.Name)
	if !s.queueMoved(ctx, sv, envID, dep) {
		return
	}
	// Should it fail to start there, it goes back to its data on the source (ADR 0089).
	go s.watchMove(sv, envID, vol, src, target, dep.ID, by)
}

// queueMoved hands a move whose data is on the target to the deployer. A database takes its settings
// as they are now: an image it took on the way (ADR 0089).
func (s *Server) queueMoved(ctx context.Context, sv Service, envID uuid.UUID, dep Deployment) bool {
	run, settings := dep.Config, dep.Settings
	if sv.Kind == "database" {
		inst, err := s.store.GetInstance(ctx, sv.ID, envID)
		if err != nil {
			return false
		}
		run, settings = effectiveConfig(sv, inst.Config), inst.Config
	}
	cfg, _ := json.Marshal(run)
	set, _ := json.Marshal(settings)
	tag, err := s.store.db.Exec(ctx, `UPDATE deployments SET status='queued', status_detail='', config=$2, settings_config=$3, updated_at=now()
		WHERE id=$1 AND status='moving'`, dep.ID, cfg, set)
	if err != nil || tag.RowsAffected() != 1 {
		return false
	}
	s.publishChange(ctx, &sv.ProjectID, nil, "deployment", "queued", &dep.ID)
	s.deployer.kick()
	return true
}

// recoverMoves runs at start: a move the control plane was carrying out when it stopped goes on
// on the target when its data got there, and otherwise the service runs on its server again.
func (s *Server) recoverMoves(ctx context.Context) {
	deps, err := s.store.DeploymentsByStatus(ctx, string(StatusMoving))
	if err != nil {
		return
	}
	for _, dep := range deps {
		sv, err := s.store.GetService(ctx, dep.ServiceID)
		if err != nil {
			continue
		}
		vols, _ := s.store.ServiceVolumes(ctx, dep.ServiceID, dep.EnvironmentID)
		if len(vols) == 1 && vols[0].NodeID != nil && dep.NodeID != nil && *vols[0].NodeID == *dep.NodeID {
			s.queueMoved(ctx, sv, dep.EnvironmentID, dep)
			continue
		}
		_, err = s.store.ActiveDeployment(ctx, dep.ServiceID, dep.EnvironmentID)
		now := "runs"
		if err != nil {
			now = "starts"
		}
		_ = s.store.SetDeploymentStatus(ctx, dep.ID, StatusFailed, "Servera restarted during the move; it "+now+" on its server again")
		if err != nil {
			_, _ = s.enqueueDeployment(ctx, dep.ServiceID, dep.EnvironmentID, "move-rollback", dep.TriggeredBy)
		}
	}
	// One that is starting on its target is followed again, so that it goes back if it does not start.
	deps, _ = s.store.DeploymentsByStatus(ctx, string(StatusQueued), string(StatusBuilding), string(StatusDeploying))
	for _, dep := range deps {
		if dep.Trigger == "move" {
			s.followMove(ctx, dep)
		}
	}
}

// followMove is watchMove for a move that this process did not begin.
func (s *Server) followMove(ctx context.Context, dep Deployment) {
	sv, err := s.store.GetService(ctx, dep.ServiceID)
	if err != nil {
		return
	}
	vols, err := s.store.ServiceVolumes(ctx, dep.ServiceID, dep.EnvironmentID)
	if err != nil || len(vols) != 1 || vols[0].NodeID == nil || vols[0].MovedFromNode == nil {
		return
	}
	source, err := s.store.GetNode(ctx, *vols[0].MovedFromNode)
	if err != nil {
		return
	}
	target, err := s.store.GetNode(ctx, *vols[0].NodeID)
	if err != nil {
		return
	}
	go s.watchMove(sv, dep.EnvironmentID, vols[0], source, target, dep.ID, dep.TriggeredBy)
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

// noMesh says what to do about two servers without a private network: one side has to be let in to.
func noMesh(from, to Node) string {
	open := to
	if !to.Public {
		open = from
	}
	return fmt.Sprintf("%s does not reach %s: the firewall of %s has to let in UDP 51820", from.Name, to.Name, open.Name)
}

// meshWay reports whether from has its private network with to. known is false while nobody can tell: one
// of them has just connected, and its handshakes are not reported yet.
func (s *Server) meshWay(from, to Node, now time.Time) (ok, known bool) {
	st, there := s.hub.NodeStatus(from.ID)
	if !there || st.MeshHandshakes == nil || to.WGPublicKey == "" || (!from.Public && !to.Public) {
		return true, true // nothing to tell it by, or the hub carries it
	}
	if hs := st.MeshHandshakes[to.WGPublicKey]; hs != 0 && now.Sub(time.Unix(hs, 0)) <= meshStale {
		return true, true
	}
	return false, len(s.meshUnreachable(from, []Node{to}, now)) > 0
}

// waitForMesh gives a server that has just joined a moment for its private network, and says what is wrong
// when it does not come.
func (s *Server) waitForMesh(ctx context.Context, from, to Node, most time.Duration) error {
	for end := time.Now().Add(most); ; {
		ok, known := s.meshWay(from, to, time.Now())
		if ok {
			return nil
		}
		if known || time.Now().After(end) {
			return errors.New(noMesh(from, to))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
