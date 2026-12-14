package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tayfunerbilen/servera/internal/model"
	"github.com/tayfunerbilen/servera/internal/protocol"
)

// Image updates (ADR 0029). A deployment of an image runs it by digest; every six hours the
// control plane asks each registry what the tags in use name now. A tag that moved is an update a
// person applies with Update: a deployment of its own (trigger image-update), which for a database
// goes through the checks of ADR 0027. Nothing is applied by itself.

const imageCheckEvery = 6 * time.Hour

// ImageUpdate is a newer image for the tag a service runs.
type ImageUpdate struct {
	ServiceID      uuid.UUID `json:"serviceId"`
	EnvironmentID  uuid.UUID `json:"environmentId"`
	Image          string    `json:"image"`
	CurrentDigest  string    `json:"currentDigest"`
	LatestDigest   string    `json:"latestDigest"`
	CurrentVersion string    `json:"currentVersion"`
	LatestVersion  string    `json:"latestVersion"`
	FoundAt        time.Time `json:"foundAt"`
}

// imagedDeployment is a running deployment of an image source.
type imagedDeployment struct {
	ServiceID, EnvironmentID uuid.UUID
	NodeID                   *uuid.UUID
	Image                    string // tag@digest, or the tag alone for one deployed before digests were recorded
}

// ImagedDeployments are the running deployments of image sources.
func (s *Store) ImagedDeployments(ctx context.Context) ([]imagedDeployment, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (d.service_id, d.environment_id) d.service_id, d.environment_id, d.node_id, d.image
		FROM deployments d
		JOIN services sv ON sv.id = d.service_id AND sv.deleted_at IS NULL AND sv.standby_of IS NULL
		JOIN environments e ON e.id = d.environment_id AND e.deleted_at IS NULL
		WHERE d.status `+sqlIn(currentStatuses())+` AND coalesce(d.source->>'image', '') <> '' AND d.image <> ''
		ORDER BY d.service_id, d.environment_id, d.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []imagedDeployment
	for rows.Next() {
		var d imagedDeployment
		if err := rows.Scan(&d.ServiceID, &d.EnvironmentID, &d.NodeID, &d.Image); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) PutImageUpdate(ctx context.Context, u ImageUpdate) error {
	_, err := s.db.Exec(ctx, `INSERT INTO image_updates (service_id, environment_id, image, current_digest, latest_digest, current_version, latest_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (service_id, environment_id) DO UPDATE SET image = $3, current_digest = $4,
			current_version = $6, latest_version = $7,
			found_at = CASE WHEN image_updates.latest_digest = $5 THEN image_updates.found_at ELSE now() END,
			latest_digest = $5`,
		u.ServiceID, u.EnvironmentID, u.Image, u.CurrentDigest, u.LatestDigest, u.CurrentVersion, u.LatestVersion)
	return err
}

func (s *Store) DeleteImageUpdate(ctx context.Context, serviceID, envID uuid.UUID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM image_updates WHERE service_id = $1 AND environment_id = $2`, serviceID, envID)
	return err
}

// ImageUpdates are the updates of a project's services in an environment.
func (s *Store) ImageUpdates(ctx context.Context, projectID, envID uuid.UUID) ([]ImageUpdate, error) {
	rows, err := s.db.Query(ctx, `SELECT u.service_id, u.environment_id, u.image, u.current_digest, u.latest_digest, u.current_version, u.latest_version, u.found_at
		FROM image_updates u JOIN services sv ON sv.id = u.service_id AND sv.deleted_at IS NULL
		WHERE sv.project_id = $1 AND u.environment_id = $2 ORDER BY sv.name`, projectID, envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ImageUpdate{}
	for rows.Next() {
		var u ImageUpdate
		if err := rows.Scan(&u.ServiceID, &u.EnvironmentID, &u.Image, &u.CurrentDigest, &u.LatestDigest, &u.CurrentVersion, &u.LatestVersion, &u.FoundAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// runImageChecks checks the images in use shortly after start, then every six hours.
func (s *Server) runImageChecks(ctx context.Context) {
	t := time.NewTimer(2 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := s.checkImages(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("image updates: check failed", "err", err)
			}
			t.Reset(imageCheckEvery)
		}
	}
}

// checkImages asks the registries about every tag in use, once per tag, and records which services
// have an update. It returns how many have one.
func (s *Server) checkImages(ctx context.Context) (int, error) {
	deps, err := s.store.ImagedDeployments(ctx)
	if err != nil {
		return 0, err
	}
	type answer struct {
		digest string
		err    error
	}
	latest := map[string]answer{}
	versions := map[string]string{}
	version := func(tag, digest string) string {
		key := tag + "@" + digest
		if v, ok := versions[key]; ok {
			return v
		}
		vctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		v, _ := s.registry.Version(vctx, tag, digest)
		versions[key] = v
		return v
	}
	found := 0
	for _, d := range deps {
		if ctx.Err() != nil {
			return found, ctx.Err()
		}
		tag, current := splitImage(d.Image)
		if s.localImage(tag) {
			continue // built by every server, in no registry: Servera's upgrade updates it
		}
		if current == "" {
			// Deployed before digests were recorded: the node says which image it runs. The
			// deployment keeps its record (changing it would recreate the container).
			if current = s.localDigest(ctx, d.NodeID, tag); current == "" {
				continue
			}
		}
		a, ok := latest[tag]
		if !ok {
			dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			a.digest, a.err = s.registry.Digest(dctx, tag)
			cancel()
			latest[tag] = a
			if a.err != nil {
				// Usually an image in no registry (built from source, loaded offline) or a private one.
				s.log.Debug("image updates: could not ask the registry", "image", tag, "err", a.err)
			}
		}
		if a.err != nil {
			continue // a registry that did not answer changes nothing known
		}
		if a.digest == current {
			_ = s.store.DeleteImageUpdate(ctx, d.ServiceID, d.EnvironmentID)
			continue
		}
		u := ImageUpdate{ServiceID: d.ServiceID, EnvironmentID: d.EnvironmentID, Image: tag, CurrentDigest: current,
			LatestDigest: a.digest, CurrentVersion: version(tag, current), LatestVersion: version(tag, a.digest)}
		if err := s.store.PutImageUpdate(ctx, u); err != nil {
			return found, err
		}
		found++
	}
	return found, nil
}

// localDigest asks a node for the registry digest of an image it has; "" when it cannot say (an
// older agent, an image built there).
func (s *Server) localDigest(ctx context.Context, nodeID *uuid.UUID, ref string) string {
	if nodeID == nil {
		return ""
	}
	ictx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var res protocol.InspectImageResult
	if err := s.hub.RequestOK(ictx, *nodeID, protocol.RequestInspectImage, protocol.InspectImageRequest{Image: ref}, nil, &res); err != nil {
		return ""
	}
	return res.Digest
}

// GET /projects/{projectID}/image-updates?environment=: the services with a newer image.
func (s *Server) listImageUpdates(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, "viewer")
	if err != nil {
		s.fail(w, err)
		return
	}
	envID, err := envQuery(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	ups, err := s.store.ImageUpdates(r.Context(), p.ID, envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := []ImageUpdate{}
	for _, u := range ups {
		// What runs now: an update since taken, or a tag changed in settings, is no update.
		dep, err := s.store.ActiveDeployment(r.Context(), u.ServiceID, u.EnvironmentID)
		if err != nil {
			continue
		}
		tag, digest := splitImage(dep.Image)
		if tag != u.Image || digest == u.LatestDigest {
			continue
		}
		if digest != "" && digest != u.CurrentDigest {
			u.CurrentDigest, u.CurrentVersion = digest, ""
		}
		out = append(out, u)
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /services/{serviceID}/image-update?environment=: deploy the newest image of the tag. A
// database restarts on it after the checks of ADR 0027, so it needs an admin, as its other image
// changes do.
func (s *Server) applyImageUpdate(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if sv.Kind == "database" {
		if err := s.authorizeProject(r, sv.ProjectID, "admin"); err != nil {
			s.fail(w, err)
			return
		}
	}
	inst, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if inst.Config.Source.Type != model.SourceImage {
		s.fail(w, validationError{errors.New("the service does not run an image")})
		return
	}
	if tag, digest := splitImage(inst.Config.Source.Image); digest != "" {
		// A digest written in the settings is the person's pin: Update moves it to the newest.
		ups, err := s.store.ImageUpdates(r.Context(), sv.ProjectID, env.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		moved := false
		for _, u := range ups {
			if u.ServiceID == sv.ID && u.Image == tag {
				cfg := inst.Config
				cfg.Source.Image = pinImage(tag, u.LatestDigest)
				if err := s.store.UpdateInstanceConfig(r.Context(), sv.ID, env.ID, cfg); err != nil {
					s.fail(w, err)
					return
				}
				moved = true
			}
		}
		if !moved {
			s.fail(w, conflictError{errors.New("no newer image of " + tag + " is known: the next check looks again")})
			return
		}
	}
	uid := principal(r.Context()).UserID
	d, err := s.enqueueDeployment(r.Context(), sv.ID, env.ID, "image-update", &uid)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "service.image_update", "service", &sv.ID, map[string]string{"image": inst.Config.Source.Image})
	writeJSON(w, http.StatusAccepted, d)
}

// POST /image-updates/check: check every image now (installation admins).
func (s *Server) checkImagesNow(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	n, err := s.checkImages(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"updates": n})
}
