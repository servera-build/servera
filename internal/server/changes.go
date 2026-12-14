package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/google/uuid"
)

// ServiceChanges is what a service has changed since its deployment and would get on the next
// deploy (docs/design/experience.md, "Change"). Names only, never values.
type ServiceChanges struct {
	DeploymentID *uuid.UUID       `json:"deploymentId"`
	Variables    []VariableChange `json:"variables" nullable:"false"`
	Shared       []VariableChange `json:"shared" nullable:"false"`
	// Settings lists the changed sections.
	Settings []serviceChangeSection `json:"settings" nullable:"false"`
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

func configSections(c any) map[serviceChangeSection]string {
	raw, _ := json.Marshal(c)
	var m map[serviceChangeSection]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	out := map[serviceChangeSection]string{}
	for _, k := range settingsSections {
		out[k] = string(m[k])
	}
	return out
}

// pendingDeployment is the deployment changes are measured against: the one the canvas shows.
func (s *Server) pendingDeployment(ctx context.Context, serviceID, envID uuid.UUID) (*Deployment, error) {
	latest, err := s.store.LatestDeployments(ctx, envID)
	if err != nil {
		return nil, err
	}
	for i := range latest {
		if latest[i].ServiceID == serviceID && latest[i].Status != StatusRemoved {
			return &latest[i], nil
		}
	}
	return nil, nil
}

func (s *Server) serviceChanges(ctx context.Context, sv Service, envID uuid.UUID) (ServiceChanges, *VariablesSnapshot, error) {
	out := ServiceChanges{Variables: []VariableChange{}, Shared: []VariableChange{}, Settings: []serviceChangeSection{}}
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
	now, then := configSections(inst.Config), configSections(base)
	for _, k := range settingsSections {
		if now[k] != then[k] {
			out.Settings = append(out.Settings, k)
		}
	}
	// Declared extensions need a deploy only when the libraries loaded at start change (ADR 0027).
	if !slices.Equal(pgPreloads(inst.Config), pgPreloads(base)) {
		out.Settings = append(out.Settings, changeDatabase)
	}
	// Turning point-in-time recovery on or off changes the start command (ADR 0047).
	if engineOf(sv.Template) == "postgres" && inst.Config.Backup.PITROn() != base.Backup.PITROn() {
		out.Settings = append(out.Settings, changeBackup)
	}
	vars, err := s.store.ListVariables(ctx, envID, nil, true)
	if err != nil {
		return out, nil, err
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
	wantVars := in.Variables == nil || *in.Variables
	wantSettings := in.Settings == nil || *in.Settings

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

	discarded := map[string]any{}
	if wantSettings && len(changes.Settings) > 0 {
		inst, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		cfg := inst.Config
		base, err := s.store.DeploymentSettings(r.Context(), dep.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		cfg.Source, cfg.Build, cfg.Deploy, cfg.Networking = base.Source, base.Build, base.Deploy, base.Networking
		if err := s.store.UpdateInstanceConfig(r.Context(), sv.ID, env.ID, cfg); err != nil {
			s.fail(w, err)
			return
		}
		discarded["settings"] = changes.Settings
	}
	if wantVars && len(changes.Variables) > 0 {
		if snap == nil {
			s.fail(w, validationError{errors.New("this deployment was made before Servera kept a copy of its variables, so variable changes cannot be discarded; edit them back by hand")})
			return
		}
		set := map[string]string{}
		var remove []string
		for _, c := range changes.Variables {
			if c.Change == "added" {
				remove = append(remove, c.Key)
			} else {
				set[c.Key] = snap.Own[c.Key]
			}
		}
		if err := s.store.UpsertVariables(r.Context(), sv.ProjectID, env.ID, &sv.ID, set, remove); err != nil {
			s.fail(w, err)
			return
		}
		keys := make([]string, 0, len(changes.Variables))
		for _, c := range changes.Variables {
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
