package server

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// Image copies between nodes (ADR 0031). Builds run on the node a service is placed on and
// there is no registry between nodes, so a built image exists only where it was built until it
// is copied. A copy goes over the mesh, agent to agent, and is loaded only once verified.

// builtImage reports whether an image was built by Servera (and so exists only on nodes that
// hold a copy). Images from registries are pulled by every node instead.
func builtImage(image string) bool {
	name, digest := splitImage(image)
	rest, ok := strings.CutPrefix(name, "servera/")
	if digest != "" || !ok {
		return false
	}
	svc, dep, ok := strings.Cut(rest, ":")
	if !ok {
		return false
	}
	_, err1 := uuid.Parse(svc)
	_, err2 := uuid.Parse(dep)
	return err1 == nil && err2 == nil
}

// othersBuiltImage reports whether image names a build Servera made for another service than own.
// Those exist only on the servers and carry another project's code, so a service may never run one as
// its image (ADR 0042): its own (a rollback) is fine. The agent decides again by what the name leads to.
func othersBuiltImage(image string, own uuid.UUID) bool {
	service, ok := model.BuiltFor(image)
	return ok && service != own
}

// mayRunImage refuses an image source that own may not run: another service's build, or an ID, which
// could be one.
func mayRunImage(image string, own uuid.UUID) error {
	switch {
	case othersBuiltImage(image, own):
		return errOthersImage
	case model.ImageByID(image):
		return model.ErrImageByID
	}
	return nil
}

// RecordImage notes that a node holds a deployment's built image.
func (s *Store) RecordImage(ctx context.Context, deploymentID, nodeID uuid.UUID, bytes int64) error {
	_, err := s.db.Exec(ctx, `INSERT INTO deployment_images (deployment_id, node_id, bytes) VALUES ($1, $2, $3)
		ON CONFLICT (deployment_id, node_id) DO UPDATE SET bytes=GREATEST(deployment_images.bytes, EXCLUDED.bytes)`, deploymentID, nodeID, bytes)
	return err
}

// ForgetImages takes back every note of who holds a deployment's image: it was built again, and those
// have the one before it under the same name.
func (s *Store) ForgetImages(ctx context.Context, deploymentID uuid.UUID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM deployment_images WHERE deployment_id=$1`, deploymentID)
	return err
}

// ImageHolders are the nodes that hold a deployment's built image.
func (s *Store) ImageHolders(ctx context.Context, deploymentID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.db.Query(ctx, `SELECT node_id FROM deployment_images WHERE deployment_id=$1 ORDER BY created_at`, deploymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// copyableNodes are the online nodes that can send or receive an image: on the mesh, with an
// agent that copies images.
func (s *Server) copyableNode(ctx context.Context, id uuid.UUID) (Node, bool) {
	if !s.hub.Online(id) || !s.hub.hasFeature(id, protocol.FeatureImageCopy) {
		return Node{}, false
	}
	n, err := s.store.GetNode(ctx, id)
	if err != nil || n.MeshIndex == nil {
		return Node{}, false
	}
	return n, true
}

// copyImage copies a deployment's built image from one node to another and records it.
func (s *Server) copyImage(ctx context.Context, dep Deployment, from, to uuid.UUID) (protocol.VolumeTransferResult, error) {
	var res protocol.VolumeTransferResult
	src, ok := s.copyableNode(ctx, from)
	if !ok {
		return res, errors.New("the server holding the image is offline or cannot copy images")
	}
	dst, ok := s.copyableNode(ctx, to)
	if !ok {
		return res, errors.New("the target server is offline or cannot copy images")
	}
	// An image runs on the processor it was built for: a server of another is given a build of its
	// own instead (ADR 0089).
	if !sameArch(src, dst) {
		return res, fmt.Errorf("the image was built on %s for %s processors, and %s's is %s", src.Name, nodeArch(src), dst.Name, nodeArch(dst))
	}
	token := hex.EncodeToString(randomBytes(24))
	listen := fmt.Sprintf("10.127.0.%d:%d", *dst.MeshIndex, protocol.ImageReceivePort+int(randomBytes(1)[0]))
	cctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	recvDone := make(chan error, 1)
	var recvRes protocol.VolumeTransferResult
	go func() {
		recvDone <- s.hub.RequestOK(cctx, dst.ID, protocol.RequestImageReceive,
			protocol.ImageReceiveRequest{Image: dep.Image, Listen: listen, Token: token}, nil, &recvRes)
	}()
	sendErr := s.hub.RequestOK(cctx, src.ID, protocol.RequestImageSend,
		protocol.ImageSendRequest{Image: dep.Image, Target: listen, Token: token}, nil, &res)
	if sendErr != nil {
		cancel() // the receiver would otherwise wait for a sender that will not come
	}
	recvErr := <-recvDone
	switch {
	case sendErr != nil:
		return res, fmt.Errorf("send from %s: %w", src.Name, sendErr)
	case recvErr != nil:
		return res, fmt.Errorf("receive on %s: %w", dst.Name, recvErr)
	case res.SHA256 != recvRes.SHA256 || res.Bytes != recvRes.Bytes:
		return res, errors.New("the two servers saw different bytes")
	}
	if err := s.store.RecordImage(context.WithoutCancel(ctx), dep.ID, dst.ID, res.Bytes); err != nil {
		return res, err
	}
	return res, nil
}

// ensureImageOn makes sure a node can run a deployment's image: registry images are pulled by the
// node itself; a built image is copied there from a node that holds it.
func (s *Server) ensureImageOn(ctx context.Context, dep Deployment, node uuid.UUID) error {
	if !builtImage(dep.Image) {
		return nil
	}
	holders, err := s.store.ImageHolders(ctx, dep.ID)
	if err != nil {
		return err
	}
	for _, h := range holders {
		if h == node {
			return nil
		}
	}
	var errs []error
	for _, h := range holders {
		if _, ok := s.copyableNode(ctx, h); !ok {
			continue
		}
		start := time.Now()
		res, err := s.copyImage(ctx, dep, h, node)
		if err == nil {
			s.log.Info("image copied", "deployment", dep.ID, "bytes", res.Bytes, "took", time.Since(start).Round(time.Millisecond))
			return nil
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return errors.New("no online server holds the image")
	}
	return errors.Join(errs...)
}

// keepSpareImage copies a deployment's built image to a second node when only one holds it, so the
// image survives the loss of that node (ADR 0031). With one node, or none that can take a copy, it
// does nothing. The copy on a build server counts only where no server that takes work can keep one: it may
// be off when it is needed, and runs nothing itself (ADR 0120). Failures are logged on the deployment and
// do not affect it.
func (s *Server) keepSpareImage(dep Deployment) {
	if !builtImage(dep.Image) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	holders, err := s.store.ImageHolders(ctx, dep.ID)
	if err != nil || len(holders) == 0 {
		return // nothing to copy from
	}
	var kept []uuid.UUID
	for _, h := range holders {
		if n, err := s.store.GetNode(ctx, h); err == nil && !n.BuildServer && n.Extension == nil {
			kept = append(kept, h)
		}
	}
	if len(kept) > 1 {
		return
	}
	from := append(kept, holders...)[0]
	src, ok := s.copyableNode(ctx, from)
	if !ok {
		return
	}
	var candidates []uuid.UUID
	for _, id := range s.hub.OnlineNodes() {
		if slices.Contains(holders, id) {
			continue
		}
		// A spare runs only on a server of the processor it was built for (ADR 0089).
		if n, ok := s.copyableNode(ctx, id); ok && n.takesWork() && sameArch(src, n) {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return
	}
	target := s.leastLoaded(candidates)
	name := target.String()
	if n, err := s.store.GetNode(ctx, target); err == nil {
		name = n.Name
	}
	start := time.Now()
	res, err := s.copyImage(ctx, dep, from, target)
	if err != nil {
		s.log.Warn("spare image copy failed", "deployment", dep.ID, "node", name, "err", err)
		s.deployer.logf(dep.ID, "deploy", "warning: could not keep a copy of the image on %s: %v", name, err)
		return
	}
	s.deployer.logf(dep.ID, "deploy", "Kept a copy of the image on %s (%d MB in %s), so it survives the loss of this server",
		name, max(res.Bytes>>20, 1), time.Since(start).Round(100*time.Millisecond))
}

// reuseImage prepares a deployment that runs another one's image (Source.ReuseOf: the one it moves, or
// the one deployed anyway) on node: the image is copied there when the node lacks it. It reports
// false when the image cannot be had, and the deployment is then built from the same source instead.
func (d *deployer) reuseImage(ctx context.Context, dep *Deployment, node uuid.UUID) bool {
	prevID, err := uuid.Parse(dep.Source.ReuseOf)
	if err != nil {
		return false
	}
	prev, err := d.srv.store.GetDeployment(ctx, prevID)
	if err != nil || !builtImage(prev.Image) {
		d.logf(dep.ID, "build", "The image of deployment %s is gone; building it again from the same source", compactID(prevID)[:8])
		return false
	}
	// The image keeps its name: the nodes that hold it for that deployment hold it for this one.
	holders, err := d.srv.store.ImageHolders(ctx, prev.ID)
	if err != nil {
		return false
	}
	for _, h := range holders {
		_ = d.srv.store.RecordImage(ctx, dep.ID, h, 0)
	}
	dep.Image = prev.Image
	if err := d.srv.ensureImageOn(ctx, *dep, node); err != nil {
		dep.Image = ""
		d.logf(dep.ID, "build", "Could not copy the image to this server (%v); building it again from the same source", err)
		return false
	}
	d.logf(dep.ID, "build", "Running the same image as deployment %s; nothing to build", compactID(prev.ID)[:8])
	return true
}

// moveStateless deploys a service without a volume on another node. It runs the live deployment's
// image and settings unchanged (the image copied over, nothing rebuilt; pending changes stay
// pending); without a live deployment, it deploys the service's settings as a redeploy would.
func (s *Server) moveStateless(ctx context.Context, serviceID, envID uuid.UUID, target uuid.UUID, by *uuid.UUID) error {
	if err := s.store.SetInstanceNode(ctx, serviceID, envID, target); err != nil {
		return err
	}
	prev, err := s.store.ActiveDeployment(ctx, serviceID, envID)
	if err != nil || prev.Image == "" {
		_, err := s.enqueueDeployment(ctx, serviceID, envID, "move", by)
		var ve validationError
		if errors.As(err, &ve) {
			return nil // nothing to deploy yet: the service starts on the target when it is deployed
		}
		return err
	}
	_, err = s.runElsewhere(ctx, prev, target, by, "move")
	return err
}

// sameImageSource is the source of a deployment that runs prev's own image on another server: copied
// there, or built again from the same source when no server can give it.
func sameImageSource(prev Deployment) DeploymentSource {
	src := repeatSource(prev)
	if builtImage(prev.Image) {
		src.ReuseOf = prev.ID.String()
		src.Repo, src.Branch = prev.Source.Repo, prev.Source.Branch
		src.Release = prev.Source.Release
	}
	return src
}

// runElsewhere creates a deployment that runs prev again, unchanged, with target as its node: the
// same image (copied there; built again from the same source when no node can give it), the same
// settings. Its replicas are placed afresh. Used by moves, drains and recovery from a lost node.
func (s *Server) runElsewhere(ctx context.Context, prev Deployment, target uuid.UUID, by *uuid.UUID, trigger string) (Deployment, error) {
	d := Deployment{ServiceID: prev.ServiceID, EnvironmentID: prev.EnvironmentID, Trigger: trigger, TriggeredBy: by, Config: prev.Config,
		Source: sameImageSource(prev), NodeID: &target}
	if err := s.store.atomically(ctx, func(ctx context.Context) error {
		if err := s.store.CreateDeployment(ctx, &d); err != nil {
			return err
		}
		// What prev does not mount yet goes on waiting, and does not decide where this one runs (ADR 0138).
		_, err := s.store.db.Exec(ctx, `UPDATE volume_mounts m SET created_at=clock_timestamp() FROM volumes v
			WHERE v.id=m.volume_id AND m.service_id=$1 AND v.environment_id=$2 AND m.created_at > $3`, prev.ServiceID, prev.EnvironmentID, prev.CreatedAt)
		return err
	}); err != nil {
		return d, err
	}
	_ = s.store.SetDeploymentSettings(ctx, d.ID, prev.Settings)
	s.deployer.kick()
	return d, nil
}

// spreadReplicas places the replicas of a stateless service on different nodes (ADR 0031): replica 0
// on the deployment's node, each next one on the least loaded node that runs none yet, sharing nodes
// only when there are more replicas than nodes. The image is copied to each node first; a node it
// cannot be copied to gives its replica back to the deployment's node. With one node, one replica,
// a volume or a cron schedule, nothing is recorded and every replica runs on the deployment's node.
func (d *deployer) spreadReplicas(ctx context.Context, dep *Deployment, cfg model.ServiceConfig, sv Service, primary uuid.UUID, storageName, extension bool) error {
	n := cfg.Deploy.Replicas
	if n < 2 || cfg.Deploy.CronSchedule != "" || sv.Kind != "app" || cfg.Source.Type == model.SourceCode && cfg.Deploy.Scale != nil {
		return nil // a serverless function's gateway runs its instances, on its home server (ADR 0067)
	}
	if vols, err := d.srv.store.MountedVolumes(ctx, *dep); err != nil || len(vols) > 0 {
		return err
	}
	var candidates []uuid.UUID
	for _, id := range d.srv.hub.OnlineNodes() {
		if id == primary {
			continue
		}
		if cfg.Source.Type == model.SourceCode && !d.srv.hub.hasFeature(id, protocol.FeatureFunctions) {
			continue // a function's replica runs only where the agent knows functions (ADR 0067)
		}
		if storageName && !d.srv.hub.hasFeature(id, protocol.FeatureStorageName) {
			continue // the buckets' private name leads nowhere there (ADR 0127)
		}
		if extension && !d.srv.hub.hasFeature(id, protocol.FeatureExtensionName) {
			continue // nor does the extensions' (ADR 0129)
		}
		if len(cfg.Deploy.Args()) > 0 && !d.srv.hub.hasFeature(id, protocol.FeatureStartArgs) {
			continue // it would run them in a shell, which the image may not have (ADR 0132)
		}
		if node, ok := d.srv.copyableNode(ctx, id); ok && node.takesWork() {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	if _, ok := d.srv.copyableNode(ctx, primary); !ok {
		return nil // an agent that predates image copies runs every replica itself
	}
	order := []uuid.UUID{primary}
	rest := slices.Clone(candidates)
	for len(rest) > 0 && len(order) < n {
		next := d.srv.leastLoaded(rest)
		order = append(order, next)
		rest = slices.DeleteFunc(rest, func(id uuid.UUID) bool { return id == next })
	}
	nodes := make([]uuid.UUID, n)
	for i := range nodes {
		nodes[i] = order[i%len(order)]
	}
	// The image on every node that runs a replica.
	names := map[uuid.UUID]string{}
	for _, id := range order[1:] {
		name := id.String()
		if node, err := d.srv.store.GetNode(ctx, id); err == nil {
			name = node.Name
		}
		names[id] = name
		if err := d.srv.ensureImageOn(ctx, *dep, id); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			d.logf(dep.ID, "deploy", "warning: could not get the image to %s (%v); its replicas run here instead", name, err)
			for i := range nodes {
				if nodes[i] == id {
					nodes[i] = primary
				}
			}
		}
	}
	if !slices.ContainsFunc(nodes, func(id uuid.UUID) bool { return id != primary }) {
		return nil
	}
	if err := d.srv.store.SetDeploymentReplicaNodes(ctx, dep.ID, nodes); err != nil {
		return err
	}
	dep.ReplicaNodes = nodes
	var where []string
	for i, id := range nodes {
		name := names[id]
		if id == primary {
			name = "this server"
		}
		where = append(where, fmt.Sprintf("%d on %s", i+1, name))
	}
	d.logf(dep.ID, "deploy", "Replicas spread across servers: %s", strings.Join(where, ", "))
	return nil
}
