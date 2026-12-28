package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/model"
)

// ServiceChanges is what a service has changed since its deployment and would get on the next
// deploy (docs/design/experience.md, "Change"). Names only, never a secret's value.
type ServiceChanges struct {
	DeploymentID *uuid.UUID       `json:"deploymentId"`
	Variables    []VariableChange `json:"variables" nullable:"false"`
	Shared       []VariableChange `json:"shared" nullable:"false"`
	// Settings lists the changed sections.
	Settings []serviceChangeSection `json:"settings" nullable:"false"`
	// Fields are the changed settings one by one, with their values (ADR 0056).
	Fields []SettingChange `json:"fields" nullable:"false"`
	// VariablesRestorable: the deployment kept a snapshot, so variable changes can be discarded.
	VariablesRestorable bool `json:"variablesRestorable"`
}

type serviceChangeSection string

const (
	changeSource     serviceChangeSection = "source"
	changeBuild      serviceChangeSection = "build"
	changeDeploy     serviceChangeSection = "deploy"
	changeNetworking serviceChangeSection = "networking"
	changeDatabase   serviceChangeSection = "database"
	changeBackup     serviceChangeSection = "backup"
)

func (serviceChangeSection) Enum() []any {
	return []any{changeSource, changeBuild, changeDeploy, changeNetworking, changeDatabase, changeBackup}
}

// settingsSections are the parts of a service's configuration restored by discarding changes.
var settingsSections = []serviceChangeSection{changeSource, changeBuild, changeDeploy, changeNetworking}

// wholeSections are named only as a whole: the libraries a database loads at start, and point-in-time
// recovery. What else those parts hold applies without a deploy, and is no change.
var wholeSections = []serviceChangeSection{changeDatabase, changeBackup}

func isWhole(path string, changed []serviceChangeSection) bool {
	section := serviceChangeSection(path)
	return slices.Contains(wholeSections, section) && slices.Contains(changed, section)
}

// restoreSection puts what a deploy changes in one of wholeSections back to what base has.
func restoreSection(cur, base model.ServiceConfig, section serviceChangeSection) model.ServiceConfig {
	switch section {
	case changeBackup:
		cur.Backup.PITR = base.Backup.PITR
	case changeDatabase:
		db := model.DatabaseConfig{}
		if cur.Database != nil {
			db = *cur.Database
		}
		preloaded := func(e string) bool { return pgCatalog[e].Preload != "" }
		db.Extensions = slices.DeleteFunc(slices.Clone(db.Extensions), preloaded)
		if base.Database != nil {
			for _, e := range base.Database.Extensions {
				if preloaded(e) {
					db.Extensions = append(db.Extensions, e)
				}
			}
		}
		cur.Database = &db
	}
	return cur
}

func configSections(c any) map[serviceChangeSection]string {
	// The update window is the control plane's, read from the settings as they are: changing it
	// needs no deploy (ADR 0053).
	if sc, ok := c.(model.ServiceConfig); ok {
		sc.Source.AutoUpdate = nil
		if sc.Deploy.ChecksPages() {
			sc.Deploy.PageCheck = nil // saying that it is on changes nothing
		}
		c = sc
	}
	raw, _ := json.Marshal(c)
	var m map[serviceChangeSection]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	out := map[serviceChangeSection]string{}
	for _, k := range settingsSections {
		out[k] = string(m[k])
	}
	return out
}

// pendingDeployment is the deployment changes are measured against: the one the canvas shows, or
// a newer one on its way, which already carries what was changed before it. Once that one fails,
// its changes count as waiting again: they never ran.
func (s *Server) pendingDeployment(ctx context.Context, serviceID, envID uuid.UUID) (*Deployment, error) {
	latest, err := s.store.LatestDeployments(ctx, envID)
	if err != nil {
		return nil, err
	}
	inflight, err := s.store.InFlightDeployments(ctx, envID)
	if err != nil {
		return nil, err
	}
	for i := range latest {
		if latest[i].ServiceID == serviceID && latest[i].Status != StatusRemoved {
			return changesBase(latest[i], inflight), nil
		}
	}
	return nil, nil
}

// changesBase is d, or the service's deployment on its way when that is newer.
func changesBase(d Deployment, inflight map[uuid.UUID]Deployment) *Deployment {
	if f, ok := inflight[d.ServiceID]; ok && f.CreatedAt.After(d.CreatedAt) {
		return &f
	}
	return &d
}

// changedSections names the parts of a service's settings that only a deploy brings into effect.
func changedSections(sv Service, now, then model.ServiceConfig) []serviceChangeSection {
	out := []serviceChangeSection{}
	n, t := configSections(now), configSections(then)
	for _, k := range settingsSections {
		if n[k] != t[k] {
			out = append(out, k)
		}
	}
	// Declared extensions need a deploy only when the libraries loaded at start change (ADR 0027).
	if !slices.Equal(pgPreloads(now), pgPreloads(then)) {
		out = append(out, changeDatabase)
	}
	// Turning point-in-time recovery on or off changes the start command (ADR 0047).
	if engineOf(sv.Template) == "postgres" && now.Backup.PITROn() != then.Backup.PITROn() {
		out = append(out, changeBackup)
	}
	return out
}

func (s *Server) serviceChanges(ctx context.Context, sv Service, envID uuid.UUID) (ServiceChanges, *VariablesSnapshot, error) {
	out := ServiceChanges{Variables: []VariableChange{}, Shared: []VariableChange{}, Settings: []serviceChangeSection{}, Fields: []SettingChange{}}
	dep, err := s.pendingDeployment(ctx, sv.ID, envID)
	if err != nil || dep == nil || sv.Kind == "bucket" {
		return out, nil, err
	}
	out.DeploymentID = &dep.ID
	inst, err := s.store.GetInstance(ctx, sv.ID, envID)
	if err != nil {
		return out, nil, err
	}
	// Compared with the settings the deployment was made from, not its config: values the source's
	// railway.json set at build time are not edits.
	base, err := s.store.DeploymentSettings(ctx, dep.ID)
	if err != nil {
		return out, nil, err
	}
	out.Settings = changedSections(sv, inst.Config, base)
	out.Fields = settingChanges(base, inst.Config)
	vars, err := s.store.ListVariables(ctx, envID, nil, true)
	if err != nil {
		return out, nil, err
	}
	volumes, err := s.store.ServiceVolumes(ctx, sv.ID, envID)
	if err != nil {
		return out, nil, err
	}
	for _, v := range volumes {
		if v.waits(dep.CreatedAt) {
			mount, _ := json.Marshal(v.MountPath)
			out.Fields = append(out.Fields, SettingChange{Path: volumePath, From: json.RawMessage("null"), To: mount})
		}
	}
	current := snapshotOf(vars, sv.ID)
	snap, ok, err := s.store.DeploymentVariables(ctx, dep.ID)
	if err != nil {
		return out, nil, err
	}
	if ok {
		out.VariablesRestorable = true
		out.Variables = diffVariables(snap.Own, current.Own)
		out.Shared = diffVariables(snap.Shared, current.Shared)
		nameReferences(out.Variables, snap.Own, current.Own, slices.Concat(snap.Sealed, current.Sealed))
		nameReferences(out.Shared, snap.Shared, current.Shared, nil)
		return out, &snap, nil
	}
	// Before snapshots: edits are known by time only, deletions not at all.
	for _, v := range vars {
		if !v.UpdatedAt.After(dep.CreatedAt) {
			continue
		}
		c := VariableChange{Key: v.Key, Change: "edited"}
		if v.ServiceID == nil {
			out.Shared = append(out.Shared, c)
		} else if *v.ServiceID == sv.ID {
			out.Variables = append(out.Variables, c)
		}
	}
	return out, nil, nil
}

func (s *Server) getServiceChanges(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	out, _, err := s.serviceChanges(r.Context(), sv, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type discardServiceChangesRequest struct {
	serviceEnvParams
	Variables *bool `json:"variables,omitempty" default:"true"`
	Settings  *bool `json:"settings,omitempty" default:"true"`
	// Keys and Paths put back only these variables and settings; when either is given, nothing
	// else is touched (ADR 0056).
	Keys  []string `json:"keys,omitempty" description:"Only these variables of the service."`
	Paths []string `json:"paths,omitempty" description:"Only these settings: as fields lists them (deploy.replicas), or database and backup, as settings does."`
}

// discardServiceChanges puts a service's own variables and its settings back to what its
// deployment uses. Shared variables are left alone: they belong to every service.
func (s *Server) discardServiceChanges(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in discardServiceChangesRequest
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			s.fail(w, err)
			return
		}
	}
	targeted := len(in.Keys) > 0 || len(in.Paths) > 0
	wantVars := in.Variables == nil || *in.Variables
	wantSettings := in.Settings == nil || *in.Settings
	if targeted {
		wantVars, wantSettings = len(in.Keys) > 0, len(in.Paths) > 0
	}

	changes, snap, err := s.serviceChanges(r.Context(), sv, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if changes.DeploymentID == nil {
		s.fail(w, validationError{errors.New("the service has no deployment to go back to")})
		return
	}
	dep, err := s.pendingDeployment(r.Context(), sv.ID, env.ID)
	if err != nil || dep == nil {
		s.fail(w, ErrNotFound)
		return
	}

	takesVolumes := wantSettings && (!targeted || slices.Contains(in.Paths, volumePath))
	if takesVolumes { // before anything is put back; TakeBackVolumes looks again
		if err := s.store.usedByOthers(r.Context(), addedVolumes, sv.ID, env.ID, dep.CreatedAt); err != nil {
			s.fail(w, err)
			return
		}
	}

	discarded := map[string]any{}
	if wantSettings && len(changes.Settings) > 0 {
		base, err := s.store.DeploymentSettings(r.Context(), dep.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, p := range in.Paths {
			if !isWhole(p, changes.Settings) && !slices.ContainsFunc(changes.Fields, func(f SettingChange) bool { return f.Path == p }) {
				s.fail(w, validationError{errors.New(p + " has not changed")})
				return
			}
		}
		if _, err := s.store.ChangeInstanceConfig(r.Context(), sv.ID, env.ID, func(cfg *model.ServiceConfig) (err error) {
			was := *cfg
			if !targeted {
				putBackSettings(cfg, base, changes.Settings)
			}
			for _, p := range in.Paths {
				if p == volumePath {
					continue // no setting: below
				}
				if isWhole(p, changes.Settings) {
					*cfg = restoreSection(*cfg, base, serviceChangeSection(p))
					continue
				}
				if *cfg, err = restoreSetting(*cfg, base, p); err != nil {
					return err
				}
			}
			return s.mayConfigure(r, sv, env.ID, was, *cfg)
		}); err != nil {
			s.fail(w, err)
			return
		}
		if targeted {
			discarded["settings"] = in.Paths
		} else {
			discarded["settings"] = changes.Settings
		}
	}
	if takesVolumes {
		if err := s.store.TakeBackVolumes(r.Context(), sv.ID, env.ID, dep.CreatedAt); err != nil {
			s.fail(w, err)
			return
		}
	}
	if wantVars && len(changes.Variables) > 0 {
		if snap == nil {
			s.fail(w, validationError{errors.New("this deployment was made before Servera kept a copy of its variables, so variable changes cannot be discarded; edit them back by hand")})
			return
		}
		restore := changes.Variables
		if targeted {
			restore = nil
			for _, k := range in.Keys {
				i := slices.IndexFunc(changes.Variables, func(c VariableChange) bool { return c.Key == k })
				if i < 0 {
					s.fail(w, validationError{errors.New(k + " has not changed")})
					return
				}
				restore = append(restore, changes.Variables[i])
			}
		}
		if err := s.store.tx(r.Context(), func(tx pgx.Tx) error {
			if err := holdReferences(r.Context(), tx, sv.ProjectID); err != nil {
				return err
			}
			// Read again: a service it refers to may have been renamed since.
			snap, _, err := s.store.DeploymentVariables(within(r.Context(), tx), dep.ID)
			if err != nil {
				return err
			}
			set := map[string]string{}
			var remove, seal []string
			for _, c := range restore {
				if c.Change == "added" {
					remove = append(remove, c.Key)
					continue
				}
				set[c.Key] = snap.Own[c.Key]
				// A removed sealed variable comes back sealed, in the same transaction.
				if c.Change == "removed" && slices.Contains(snap.Sealed, c.Key) {
					seal = append(seal, c.Key)
				}
			}
			return s.store.upsertVariables(r.Context(), tx, sv.ProjectID, env.ID, &sv.ID, set, remove, seal)
		}); err != nil {
			s.fail(w, err)
			return
		}
		keys := make([]string, 0, len(restore))
		for _, c := range restore {
			keys = append(keys, c.Key)
		}
		discarded["variables"] = keys
	}
	s.audit(r, &sv.ProjectID, "service.changes.discard", "service", &sv.ID, discarded)

	out, _, err := s.serviceChanges(r.Context(), sv, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// putBackSettings gives a service the settings a deployment was made from, as far as a deploy brings
// them: of wholeSections, those among changed.
func putBackSettings(cfg *model.ServiceConfig, base model.ServiceConfig, changed []serviceChangeSection) {
	autoUpdate := cfg.Source.AutoUpdate // applies without a deploy (ADR 0053), so not a change
	cfg.Source, cfg.Build, cfg.Deploy, cfg.Networking = base.Source, base.Build, base.Deploy, base.Networking
	cfg.Source.AutoUpdate = autoUpdate
	for _, whole := range wholeSections {
		if slices.Contains(changed, whole) {
			*cfg = restoreSection(*cfg, base, whole)
		}
	}
}

// putBackDeployment makes an older deployment's settings, and an app's own variables, the saved ones, so
// that nothing waits once it is live again. Shared variables stay: every service uses them. So do a
// database's: its data has the password and the directory of today.
func (s *Server) putBackDeployment(r *http.Request, sv Service, old Deployment) error {
	ctx := r.Context()
	return s.store.tx(ctx, func(tx pgx.Tx) error {
		if err := holdReferences(ctx, tx, sv.ProjectID); err != nil {
			return err
		}
		snap, kept, err := s.store.DeploymentVariables(within(ctx, tx), old.ID)
		if err != nil {
			return err
		}
		if _, err := changeInstanceConfig(ctx, tx, sv.ID, old.EnvironmentID, func(cfg *model.ServiceConfig) error {
			was := *cfg
			var whole []serviceChangeSection
			if engineOf(sv.Template) == "postgres" {
				whole = wholeSections
			}
			putBackSettings(cfg, old.Settings, whole)
			return s.mayConfigure(r, sv, old.EnvironmentID, was, *cfg)
		}); err != nil || !kept || sv.Kind != "app" {
			return err
		}
		vars, err := s.store.listVariables(ctx, tx, `WHERE environment_id=$1 AND service_id=$2 ORDER BY id FOR UPDATE`, old.EnvironmentID, sv.ID)
		if err != nil {
			return err
		}
		set := map[string]string{}
		var remove, seal []string
		for _, c := range diffVariables(snap.Own, snapshotOf(vars, sv.ID).Own) {
			switch c.Change {
			case "added":
				remove = append(remove, c.Key)
			case "removed":
				if slices.Contains(snap.Sealed, c.Key) {
					seal = append(seal, c.Key)
				}
				fallthrough
			default:
				set[c.Key] = snap.Own[c.Key]
			}
		}
		return s.store.upsertVariables(ctx, tx, sv.ProjectID, old.EnvironmentID, &sv.ID, set, remove, seal)
	})
}

// volumePath names a volume that was added, among a service's changes: it is no setting, and only a
// deploy mounts it.
const volumePath = "volume"

// waits says whether a volume was added after a deployment, so that the next one brings it. One of its own is
// on no server yet; a shared one may be, with the service it belongs to.
func (v Volume) waits(deployed time.Time) bool {
	if !v.since.IsZero() {
		return v.since.After(deployed)
	}
	return v.NodeID == nil && v.CreatedAt.After(deployed)
}

// volumeWaits says whether a volume was added since the last deployment, so that nothing runs with it.
func (s *Server) volumeWaits(ctx context.Context, id, serviceID, envID uuid.UUID) (bool, error) {
	dep, err := s.pendingDeployment(ctx, serviceID, envID)
	if err != nil || dep == nil {
		return false, err
	}
	volumes, err := s.store.ServiceVolumes(ctx, serviceID, envID)
	return slices.ContainsFunc(volumes, func(v Volume) bool { return v.ID == id && v.waits(dep.CreatedAt) }), err
}

// countAddedVolumes marks a service whose new volume waits for a deploy, as a changed setting does.
func (n *canvasService) countAddedVolumes() {
	running := n.Next
	if running == nil {
		running = n.Deployment
	}
	if running == nil || running.Status == StatusRemoved {
		return
	}
	added := 0
	for _, v := range n.Volumes {
		if v.waits(running.CreatedAt) {
			added++
		}
	}
	if added > 0 && !n.VariablesChanged && !n.SettingsChanged {
		n.Changes = added // beside other changes it is counted with them
	}
	n.SettingsChanged = n.SettingsChanged || added > 0
}

// addedVolumes picks the volumes v of a service that TakeBackVolumes removes.
const addedVolumes = `v.service_id=$1 AND v.environment_id=$2 AND v.node_id IS NULL AND v.created_at > $3`

// TakeBackVolumes removes the volumes a service was given after a deployment. No server holds them, so
// nothing is lost with them. One of another service is only taken away from this one.
func (s *Store) TakeBackVolumes(ctx context.Context, serviceID, envID uuid.UUID, deployed time.Time) error {
	return s.atomically(ctx, func(ctx context.Context) error {
		if err := s.holdUnshared(ctx, addedVolumes, serviceID, envID, deployed); err != nil {
			return err
		}
		if _, err := s.db.Exec(ctx, `DELETE FROM volumes v WHERE v.deleted_at IS NULL AND `+addedVolumes, serviceID, envID, deployed); err != nil {
			return err
		}
		_, err := s.db.Exec(ctx, `DELETE FROM volume_mounts m USING volumes v WHERE v.id=m.volume_id AND m.service_id=$1 AND v.environment_id=$2 AND m.created_at > $3`,
			serviceID, envID, deployed)
		return err
	})
}
