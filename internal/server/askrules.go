package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/words"
)

// When a call waits for a person (ADR 0108), one function per route that can lose data or open it to
// strangers. Each stands beside its route in the route table, loads what the call is about with the
// handler's own checks, and returns nil when this one call loses and opens nothing. An error is an
// error, never a pass.

// inProject starts a question about a service, or an environment, or a project.
func inProject(p uuid.UUID, env, service *uuid.UUID, role string, what string, facts func(context.Context) []string) *question {
	return &question{what: what, role: role, project: &p, env: env, service: service, facts: facts}
}

// place names where something is: "shop / production".
func (s *Server) place(ctx context.Context, project uuid.UUID, env *Environment) (string, error) {
	p, err := s.store.GetProject(ctx, project)
	if err != nil {
		return "", err
	}
	if env == nil {
		return p.Name, nil
	}
	return p.Name + " / " + env.Name, nil
}

// lasting are a project's environments that are not previews.
func (s *Server) lasting(ctx context.Context, project uuid.UUID) ([]Environment, error) {
	envs, err := s.store.ListEnvironments(ctx, project)
	return slices.DeleteFunc(envs, func(e Environment) bool { return e.Preview != nil }), err
}

// ---- deleting -------------------------------------------------------------------------------------

func askDeleteService(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	sv, _, err := s.serviceCtx(r, routeAccess(r), false)
	if err != nil {
		return nil, err
	}
	var in deleteServiceRequest
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.ConfirmName != sv.Name {
		return nil, validationError{errors.New("type the service name to confirm deletion")}
	}
	if sv.StandbyOf != nil {
		return nil, nil // a copy of its database
	}
	if err := s.store.usedByOthers(ctx, `v.service_id=$1`, sv.ID); err != nil {
		return nil, err // a yes would not help
	}
	envs, err := s.lasting(ctx, sv.ProjectID)
	if err != nil {
		return nil, err
	}
	if sv.Kind != "database" && sv.Kind != "bucket" {
		// An app is put back whole; one with a volume holds data.
		if envs, err = s.withVolumes(ctx, sv, envs); err != nil || len(envs) == 0 {
			return nil, err
		}
	}
	where, err := s.place(ctx, sv.ProjectID, nil)
	if err != nil {
		return nil, err
	}
	if len(envs) == 1 {
		where += " / " + envs[0].Name
	}
	q := inProject(sv.ProjectID, nil, &sv.ID, routeAccess(r), "delete "+sv.Name+" in "+where, func(ctx context.Context) []string {
		var facts []string
		if len(envs) == 1 && sv.Kind == "database" {
			facts = s.aboutDatabase(ctx, sv, envs[0])
		} else {
			data := make([]dataAt, len(envs))
			for i, e := range envs {
				if data[i] = (dataAt{sv, e, ""}); len(envs) > 1 {
					data[i].label = e.Name
				}
			}
			facts = append([]string{s.calledBefore(ctx, sv.ID, sv.Name)}, s.dataIn(ctx, data)...)
			if len(envs) > 0 {
				facts = append(facts, s.usedBy(ctx, sv, envs[0]))
			}
		}
		if in.SkipFinalBackup {
			facts = append(facts, "It goes even when its last backup fails")
		}
		return append(facts, s.kept())
	})
	q.seen = []any{envIDs(envs)}
	return q, nil
}

func envIDs(envs []Environment) []uuid.UUID {
	out := make([]uuid.UUID, len(envs))
	for i, e := range envs {
		out[i] = e.ID
	}
	return out
}

func serviceIDs(services []Service) []uuid.UUID {
	out := make([]uuid.UUID, len(services))
	for i, sv := range services {
		out[i] = sv.ID
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) }) // not the order they are shown in
	return out
}

// withVolumes are the environments in which a service has a volume of its own. Another one's stays with that one.
func (s *Server) withVolumes(ctx context.Context, sv Service, envs []Environment) ([]Environment, error) {
	var out []Environment
	for _, e := range envs {
		vols, err := s.store.OwnVolumes(ctx, sv.ID, e.ID)
		if err != nil {
			return nil, err
		}
		if len(vols) > 0 {
			out = append(out, e)
		}
	}
	return out, nil
}

func askDeleteVolume(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		return nil, err
	}
	id, err := uuidParam(r, "volumeID")
	if err != nil {
		return nil, err
	}
	vols, err := s.store.ServiceVolumes(ctx, sv.ID, env.ID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(vols, func(v Volume) bool { return v.ID == id })
	if i < 0 {
		return nil, ErrNotFound
	}
	if !vols[i].ownedBy(sv.ID) {
		return nil, nil // it is taken away from this service, and stays with its own
	}
	if err := s.store.usedByOthers(ctx, `v.id=$1`, id); err != nil {
		return nil, err
	}
	// One that no deploy has mounted yet holds nothing, and goes while its service runs.
	if v := vols[i]; v.NodeID == nil && v.UsedBytes == 0 {
		var mounted bool
		if err := s.store.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE service_id=$1 AND environment_id=$2 AND created_at >= $3)`,
			sv.ID, env.ID, v.CreatedAt).Scan(&mounted); err != nil || !mounted {
			return nil, err
		}
	}
	if _, err := s.store.ActiveDeployment(ctx, sv.ID, env.ID); err == nil {
		return nil, conflictError{errors.New("stop the service before deleting its volume (servera down)")}
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if preview, err := s.isPreview(ctx, env.ID); err != nil || preview {
		return nil, err
	}
	where, err := s.place(ctx, sv.ProjectID, env)
	if err != nil {
		return nil, err
	}
	v := vols[i]
	return inProject(sv.ProjectID, &env.ID, &sv.ID, routeAccess(r), "delete the volume of "+sv.Name+" in "+where, func(ctx context.Context) []string {
		facts := []string{s.calledBefore(ctx, sv.ID, sv.Name), s.calledBefore(ctx, env.ID, env.Name), words.Bytes(float64(v.UsedBytes)) + " at " + v.MountPath}
		if sv.Kind == "database" {
			facts = append(facts, s.usedBy(ctx, sv, *env), s.lastBackup(ctx, sv, *env))
		}
		return append(facts, s.kept())
	}), nil
}

func askDeleteEnvironment(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	id, err := uuidParam(r, "environmentID")
	if err != nil {
		return nil, err
	}
	env, err := s.store.GetEnvironment(ctx, id)
	if err != nil || env.ProjectID != p.ID {
		return nil, ErrNotFound
	}
	var in deleteEnvironmentRequest
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.ConfirmName != env.Name {
		return nil, validationError{errors.New("type the environment name to confirm deletion")}
	}
	if envs, err := s.store.ListEnvironments(ctx, p.ID); err != nil {
		return nil, err
	} else if len(envs) <= 1 {
		return nil, conflictError{errors.New("a project needs at least one environment; delete the project instead")}
	}
	if preview, err := s.isPreview(ctx, env.ID); err != nil || preview {
		return nil, err
	}
	services, err := s.store.ListServices(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	q := inProject(p.ID, &env.ID, nil, routeAccess(r), "delete the environment "+env.Name+" of "+p.Name, func(ctx context.Context) []string {
		facts := []string{s.calledBefore(ctx, env.ID, env.Name)}
		facts = append(facts, s.dataIn(ctx, inEnv(services, env))...)
		facts = append(facts, words.Plural(len(services), "service", "services")+" in it")
		if in.SkipFinalBackup {
			facts = append(facts, "It goes even when a last backup fails")
		}
		return append(facts, s.kept())
	})
	q.seen = []any{serviceIDs(services)}
	return q, nil
}

func askDeleteProject(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in deleteProjectRequest
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.ConfirmName != p.Name {
		return nil, validationError{errors.New("type the project name to confirm deletion")}
	}
	envs, err := s.lasting(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	services, err := s.store.ListServices(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	q := inProject(p.ID, nil, nil, routeAccess(r), "delete the project "+p.Name, func(ctx context.Context) []string {
		var data []dataAt
		for _, e := range envs {
			for _, d := range inEnv(services, e) {
				if len(envs) > 1 {
					d.label = e.Name + ", " + d.label
				}
				data = append(data, d)
			}
		}
		facts := append([]string{s.calledBefore(ctx, p.ID, p.Name)}, s.dataIn(ctx, data)...)
		facts = append(facts, words.Plural(len(services), "service", "services")+" in "+words.Plural(len(envs), "environment", "environments"))
		if in.SkipFinalBackup {
			facts = append(facts, "It goes even when a last backup fails")
		}
		return append(facts, s.kept())
	})
	q.seen = []any{serviceIDs(services), envIDs(envs)}
	return q, nil
}

// askDeleteWorkspace: a workspace is deleted empty, but what was deleted in it can be put back only
// while it exists.
func askDeleteWorkspace(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	id, err := s.workspaceFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	held, err := s.store.heldBack(ctx, `d.workspace_id=$1`, id)
	if err != nil || len(held) == 0 {
		return nil, err
	}
	name, err := s.store.workspaceName(ctx, id)
	if err != nil {
		return nil, err
	}
	return &question{what: "delete the workspace " + name, role: routeAccess(r), workspace: &id, facts: func(context.Context) []string {
		return heldLines(held)
	}}, nil
}

// askDeleteNode: a server is removed empty, but what was deleted on it is kept there until its week
// is over.
func askDeleteNode(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	n, err := s.nodeFromURL(r)
	if err != nil {
		return nil, err
	}
	held, err := s.store.heldBack(ctx, `EXISTS (SELECT 1 FROM volumes v WHERE v.deletion_id=d.id AND v.node_id=$1)`, n.ID)
	if err != nil || len(held) == 0 {
		return nil, err
	}
	return &question{what: "remove the server " + n.Name, role: roleInstance, facts: func(context.Context) []string {
		return heldLines(held)
	}}, nil
}

// heldLines say what is lost for good with a server or a workspace: what was deleted and is still kept.
func heldLines(held []heldBack) []string {
	out := make([]string, len(held))
	for i, h := range held {
		out[i] = h.String()
	}
	if len(held) == 1 {
		return append(out, "After this it cannot be put back")
	}
	return append(atMost(out, 5, "deleted things"), "After this they cannot be put back")
}

func (s *Store) workspaceName(ctx context.Context, id uuid.UUID) (string, error) {
	var name string
	err := s.db.QueryRow(ctx, `SELECT name FROM workspaces WHERE id=$1`, id).Scan(&name)
	return name, mapErr(err)
}

// ---- writing over data ----------------------------------------------------------------------------

// overwrites asks before data is written over that is there. An empty database, read as empty, has
// nothing to lose, and neither has a preview.
func (s *Server) overwrites(ctx context.Context, sv Service, env Environment, role string, what string, first ...string) (*question, error) {
	if preview, err := s.isPreview(ctx, env.ID); err != nil || preview {
		return nil, err
	}
	if sv.Kind == "database" && s.databaseHolds(ctx, sv, env).empty {
		return nil, nil
	}
	where, err := s.place(ctx, sv.ProjectID, &env)
	if err != nil {
		return nil, err
	}
	return inProject(sv.ProjectID, &env.ID, &sv.ID, role, fmt.Sprintf(what, sv.Name+" in "+where), func(ctx context.Context) []string {
		facts := append(slices.Clone(first), s.calledBefore(ctx, sv.ID, sv.Name), s.calledBefore(ctx, env.ID, env.Name))
		if h := s.holds(ctx, sv, env); h != "" {
			facts = append(facts, "There now: "+lower(h))
		}
		facts = append(facts, s.usedBy(ctx, sv, env))
		if sv.Kind == "database" {
			facts = append(facts, "What is there now is backed up first")
		}
		return facts
	}), nil
}

func askRestore(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	id, err := uuidParam(r, "backupID")
	if err != nil {
		return nil, err
	}
	b, err := s.store.GetBackup(ctx, id)
	if err != nil {
		return nil, err
	}
	sv, err := s.store.GetService(ctx, b.ServiceID)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeProject(r, sv.ProjectID, routeAccess(r)); err != nil {
		return nil, err
	}
	env, err := s.store.GetEnvironment(ctx, b.EnvironmentID)
	if err != nil {
		return nil, err
	}
	return s.overwrites(ctx, sv, env, routeAccess(r), "restore a backup over %s", "The backup is from "+words.Ago(b.CreatedAt, time.Now())+", "+words.Bytes(float64(b.SizeBytes)))
}

func askImportData(s *Server, r *http.Request) (*question, error) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		return nil, err
	}
	var in importDataRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	from := "another server"
	if u, err := url.Parse(in.SourceURL); err == nil && u.Hostname() != "" { // never its user or password
		from = u.Hostname()
	}
	return s.overwrites(r.Context(), sv, *env, routeAccess(r), "copy another database over %s", "It comes from "+from)
}

func askBucketRestore(s *Server, r *http.Request) (*question, error) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		return nil, err
	}
	if _, err := s.store.GetBucketInstance(r.Context(), sv.ID, env.ID); err != nil {
		return nil, err
	}
	return s.overwrites(r.Context(), sv, *env, routeAccess(r), "restore the copy kept elsewhere over %s", "Files changed since the copy go back to how they were")
}

// askBucketMirror: a bucket copied "as it is" although it is empty, or half restored, takes what is
// missing from it out of its backup too.
func askBucketMirror(s *Server, r *http.Request) (*question, error) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil || r.URL.Query().Get("asIs") != "true" {
		return nil, err
	}
	ctx := r.Context()
	if _, err := s.store.GetBucketInstance(ctx, sv.ID, env.ID); err != nil {
		return nil, err
	}
	if preview, err := s.isPreview(ctx, env.ID); err != nil || preview {
		return nil, err
	}
	where, err := s.place(ctx, sv.ProjectID, env)
	if err != nil {
		return nil, err
	}
	return inProject(sv.ProjectID, &env.ID, &sv.ID, routeAccess(r), "take what is missing from "+sv.Name+" in "+where+" out of its backup", func(ctx context.Context) []string {
		facts := []string{s.calledBefore(ctx, sv.ID, sv.Name), s.calledBefore(ctx, env.ID, env.Name), "There now: " + lower(s.holdsNow(ctx, sv, *env))}
		if b := s.store.bucketBackupStatus(ctx, sv.ID, env.ID); b != nil {
			facts = append(facts, "In its backup: "+words.Plural(int(b.MirroredObjects), "file", "files"))
		}
		return append(facts, "What is missing leaves the backup after "+words.Plural(int(bucketMirrorKeepDeleted/(24*time.Hour)), "day", "days"))
	}), nil
}

func askMigrationCopy(s *Server, r *http.Request) (*question, error) {
	m, envID, err := s.migrationCtx(r, false)
	if err != nil {
		return nil, err
	}
	var in migrationCopyRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	var only []uuid.UUID
	if in.ServiceID != nil {
		only = []uuid.UUID{*in.ServiceID}
	}
	return s.copiesAgain(r, m, envID, only, "copy the data from Railway again over %s")
}

func askMigrationCommand(s *Server, r *http.Request) (*question, error) {
	m, envID, err := s.migrationCtx(r, false)
	if err != nil {
		return nil, err
	}
	var in migrationCommandRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.copiesAgain(r, m, envID, in.ServiceIDs, "copy the data from Dokploy again over %s")
}

func askCutover(s *Server, r *http.Request) (*question, error) {
	m, envID, err := s.migrationCtx(r, true)
	if err != nil {
		return nil, err
	}
	var in cutoverRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	what, from := "move %s from "+sourceNames[m.Source]+" to Servera", sourceNames[m.Source]
	if in.SkipCopy {
		return s.copiesAgain(r, m, envID, nil, what, "What is here stays as it is", "What was written on "+from+" since the last copy stays there")
	}
	return s.copiesAgain(r, m, envID, nil, what)
}

// copiesAgain asks before a move copies its databases and volumes once more, all of them or only some
// services', over what was written here since the last time. facts say what becomes of the data where it is
// something else.
func (s *Server) copiesAgain(r *http.Request, m *Migration, envID uuid.UUID, only []uuid.UUID, what string, facts ...string) (*question, error) {
	ctx := r.Context()
	menv := m.env(envID)
	if menv == nil {
		return nil, validationError{errors.New("query parameter environment is required")}
	}
	env, err := s.store.GetEnvironment(ctx, envID)
	if err != nil {
		return nil, err
	}
	services, err := s.store.ListServices(ctx, m.ProjectID)
	if err != nil {
		return nil, err
	}
	var full []dataAt
	for _, ms := range menv.Services {
		if len(only) > 0 && !slices.Contains(only, ms.ServiceID) {
			continue
		}
		i := slices.IndexFunc(services, func(sv Service) bool { return sv.ID == ms.ServiceID })
		if i < 0 {
			continue
		}
		if ms.Engine != "" && !s.databaseHolds(ctx, services[i], env).empty {
			full = append(full, dataAt{services[i], env, services[i].Name})
			continue
		}
		if len(ms.Volumes) == 0 {
			continue
		}
		// A volume that never had a server holds nothing, and another service's is not written over (movable).
		vols, err := s.store.OwnVolumes(ctx, ms.ServiceID, envID)
		if err != nil {
			return nil, err
		}
		var at []string
		for _, p := range ms.Volumes {
			if v := volumeAt(vols, p); v != nil && v.NodeID != nil {
				at = append(at, p)
			}
		}
		if len(at) > 0 {
			full = append(full, dataAt{services[i], env, services[i].Name + " (" + strings.Join(at, ", ") + ")"})
		}
	}
	if len(full) == 0 {
		return nil, nil
	}
	where, err := s.place(ctx, m.ProjectID, &env)
	if err != nil {
		return nil, err
	}
	var service *uuid.UUID
	if len(only) == 1 {
		service = &only[0]
	}
	if len(facts) == 0 {
		facts = []string{"What was written here since the last copy is written over", "What is there now is backed up first"}
		if !slices.ContainsFunc(menv.Copies, func(c MigrationCopy) bool { return c.State == "done" }) {
			facts[0] = "What is here is written over"
		}
	}
	return inProject(m.ProjectID, &env.ID, service, routeAccess(r), fmt.Sprintf(what, where), func(ctx context.Context) []string {
		return append(s.dataIn(ctx, full), facts...)
	}), nil
}

func askRebuild(s *Server, r *http.Request) (*question, error) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in dbRebuildRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Image == "" {
		return nil, nil // Servera's own image; the data before it stays for Roll Back
	}
	if preview, err := s.isPreview(r.Context(), t.env.ID); err != nil || preview {
		return nil, err
	}
	where, err := s.place(r.Context(), t.sv.ProjectID, &t.env)
	if err != nil {
		return nil, err
	}
	return inProject(t.sv.ProjectID, &t.env.ID, &t.sv.ID, routeAccess(r), "run another image on the data of "+t.sv.Name+" in "+where, func(ctx context.Context) []string {
		return append([]string{"The image: " + short(in.Image)}, s.aboutDatabase(ctx, t.sv, t.env)...)
	}), nil
}

func askRebuildRollback(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	rb, err := s.store.LatestRebuild(ctx, t.sv.ID, t.env.ID)
	if err != nil || rb.Status != "switched" {
		return nil, conflictError{errors.New("there is no rebuild to roll back")}
	}
	if preview, err := s.isPreview(ctx, t.env.ID); err != nil || preview {
		return nil, err
	}
	where, err := s.place(ctx, t.sv.ProjectID, &t.env)
	if err != nil {
		return nil, err
	}
	return inProject(t.sv.ProjectID, &t.env.ID, &t.sv.ID, routeAccess(r), "take "+t.sv.Name+" in "+where+" back to before its upgrade", func(ctx context.Context) []string {
		since := "the upgrade"
		if rb.SwitchedAt != nil {
			since += ", " + words.Ago(*rb.SwitchedAt, time.Now())
		}
		return append([]string{"What was written since " + since + ", is lost"}, s.aboutDatabase(ctx, t.sv, t.env)...)
	}), nil
}

// ---- inside a database ----------------------------------------------------------------------------

// inside asks for an hour in one database. what is all that is known of what comes: a shell in its
// container, or a change of its data.
func (s *Server) inside(ctx context.Context, sv Service, env Environment, what string, first ...string) (*question, error) {
	if preview, err := s.isPreview(ctx, env.ID); err != nil || preview {
		return nil, err
	}
	where, err := s.place(ctx, sv.ProjectID, &env)
	if err != nil {
		return nil, err
	}
	q := inProject(sv.ProjectID, &env.ID, &sv.ID, "admin", what+" "+sv.Name+" in "+where, func(ctx context.Context) []string {
		return append(first, s.aboutDatabase(ctx, sv, env)...)
	})
	q.database = true
	return q, nil
}

const changeData = "change the data of"

func askExec(s *Server, r *http.Request) (*question, error) {
	sv, env, err := s.serviceCtx(r, "member", true)
	if err != nil || sv.Kind != "database" {
		return nil, err
	}
	if err := s.authorizeProject(r, sv.ProjectID, "admin"); err != nil {
		return nil, err
	}
	return s.inside(r.Context(), sv, *env, "open a shell in", "A shell there can read, change and delete everything")
}

// askDatabaseWrite is for the routes that only ever change data: rows, keys and documents.
func askDatabaseWrite(s *Server, r *http.Request) (*question, error) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	return s.inside(r.Context(), t.sv, t.env, changeData)
}

// leavesTransaction are the functions with which a SELECT writes although its transaction may not: over
// a connection of its own, to the server's disk, in large objects (before PostgreSQL 16), or below the
// table itself. The last two lines are how such a name could be hidden: a statement passed as text, and
// an identifier written with escapes. Whole names only: a table may be called trello_imports.
var leavesTransaction = regexp.MustCompile(`(?i)\b(dblink(_\w+)?|pg_background_\w+|pg_file_\w+|heap_force_\w+` +
	`|lo_(create?|from_bytea|put|import|export|unlink|truncate(64)?|open)|lowrite` +
	`|(query|cursor)_to_xml\w*|ts_stat|ts_rewrite|crosstab(\d|n|_hash)?|connectby|xpath_table)\b` +
	`|\bu&["']`)

func askDatabaseQuery(s *Server, r *http.Request) (*question, error) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in dbQueryRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if !in.Write && (t.engine != "postgres" || !leavesTransaction.MatchString(in.Query)) {
		return nil, nil // read-only is a boundary the database keeps itself (ADR 0042)
	}
	if err := s.authorizeProject(r, t.sv.ProjectID, "admin"); err != nil {
		return nil, err
	}
	return s.inside(r.Context(), t.sv, t.env, changeData)
}

func askDatabaseAction(s *Server, r *http.Request) (*question, error) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in dbActionRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Action != "finish-upgrade" {
		return nil, nil // the others change nothing that is kept
	}
	return s.inside(r.Context(), t.sv, t.env, changeData) // the release before cannot open the data any more
}

func askDatabaseExtension(s *Server, r *http.Request) (*question, error) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in dbSetExtensionRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Install {
		return nil, nil
	}
	return s.inside(r.Context(), t.sv, t.env, changeData) // an extension's own tables go with it
}

// databaseRuns lists what changes in what runs on a database's data (decidesWhatRuns).
func databaseRuns(cur, next model.ServiceConfig) []string {
	named := map[string]string{
		"source.image": "Image", "deploy.startCommand": "Start command", "deploy.healthcheckCommand": "Health check command",
		"deploy.preDeployCommand": "Command before a deploy", "deploy.cronSchedule": "Schedule", "deploy.user": "User", "deploy.workingDir": "Working directory",
	}
	said := func(v json.RawMessage) string {
		var s string
		if json.Unmarshal(v, &s) != nil || s == "" {
			return "none"
		}
		return short(s)
	}
	from := func(c model.ServiceConfig) string { // where its image comes from, when that is not a name
		if c.Source.Type == model.SourceImage {
			return "none"
		}
		s := c.Source
		return cmp.Or(short(strings.Join([]string{s.Type, s.Repo, s.Branch, s.RootDir, s.Runtime, c.Build.Builder}, " ")), "none")
	}
	var out []string
	built := false
	for _, c := range settingChanges(cur, next) {
		switch name, ok := named[c.Path]; {
		case !decidesWhatRuns(c.Path):
		case ok:
			out = append(out, name+": "+said(c.From)+" → "+said(c.To))
		default:
			built = true
		}
	}
	if built {
		if a, b := from(cur), from(next); a != b {
			out = append(out, "Built from: "+a+" → "+b)
		} else {
			out = append(out, "It is built another way")
		}
	}
	return out
}

// short fits a value of the caller's into a line of a question.
func short(s string) string { return words.Cut(strings.Join(strings.Fields(s), " "), 80) }

// longestGap is the longest time a schedule leaves between two backups. Zero: it never makes one.
func longestGap(schedule string) time.Duration {
	sch, err := cron.ParseStandard(schedule)
	if err != nil {
		return 0
	}
	start := time.Now().UTC()
	var gap time.Duration
	at := sch.Next(start)
	// A year of days, or enough of a schedule that fires more often to have seen its week.
	for range 20000 {
		next := sch.Next(at)
		if at.IsZero() || next.IsZero() {
			return 0
		}
		gap = max(gap, next.Sub(at))
		if at = next; at.Sub(start) > 400*24*time.Hour {
			break
		}
	}
	return gap
}

func gapWords(d time.Duration) string {
	switch {
	case d < 2*time.Hour:
		return "every " + words.Plural(int(d/time.Minute), "minute", "minutes")
	case d < 24*time.Hour:
		return "every " + words.Plural(int(d/time.Hour), "hour", "hours")
	case d < 48*time.Hour:
		return "every day"
	}
	return "every " + words.Plural(int(d/(24*time.Hour)), "day", "days")
}

// keepsLess says how a change lowers what a service's backups keep. A schedule at another hour, or a
// closer one, lowers nothing.
func keepsLess(cur, next model.ServiceConfig) []string {
	if !cur.Weakens(next) {
		return nil
	}
	a, b := cur.Defaults().Backup, next.Defaults().Backup
	days := func(n int) string { return words.Plural(n, "day", "days") }
	var out []string
	if a.Schedule != b.Schedule {
		was, now := longestGap(a.Schedule), longestGap(b.Schedule)
		switch {
		case was == 0: // there was none
		case now == 0:
			out = append(out, "Backups stop")
		case now > was:
			out = append(out, "Backed up "+gapWords(was)+" → "+gapWords(now))
		}
	}
	if b.RetentionDays < a.RetentionDays {
		out = append(out, "Kept: "+days(a.RetentionDays)+" → "+days(b.RetentionDays)+"; older ones are deleted")
	}
	if a.PITROn() && !b.PITROn() {
		out = append(out, "It can no longer go back to any moment")
	} else if b.PITRDays < a.PITRDays {
		out = append(out, "Any moment of the last "+days(a.PITRDays)+" → "+days(b.PITRDays))
	}
	if a.DrillIntervalDays != b.DrillIntervalDays {
		if b.DrillIntervalDays < 0 {
			out = append(out, "Its backups are no longer tested")
		} else {
			out = append(out, "Tested every "+days(a.DrillIntervalDays)+" → "+days(b.DrillIntervalDays))
		}
	}
	return out
}

// changesDatabase asks when new settings of a service would run something else on a database's data, or
// keep less of a service's backups.
func (s *Server) changesDatabase(ctx context.Context, sv Service, env Environment, cur, next model.ServiceConfig) (*question, error) {
	var runs []string
	if sv.Kind == "database" {
		runs = databaseRuns(cur, next)
	}
	less := keepsLess(cur, next)
	if len(runs)+len(less) == 0 {
		return nil, nil
	}
	if preview, err := s.isPreview(ctx, env.ID); err != nil || preview {
		return nil, err
	}
	where, err := s.place(ctx, sv.ProjectID, &env)
	if err != nil {
		return nil, err
	}
	what := "keep less of the backups of "
	if len(runs) > 0 {
		what = "change what runs on the data of "
	}
	q := inProject(sv.ProjectID, &env.ID, &sv.ID, "admin", what+sv.Name+" in "+where, func(ctx context.Context) []string {
		facts := append(append(runs, less...), s.calledBefore(ctx, sv.ID, sv.Name), s.calledBefore(ctx, env.ID, env.Name), s.holdsNow(ctx, sv, env))
		if sv.Kind == "database" {
			facts = append(facts, s.lastBackup(ctx, sv, env))
		}
		return facts
	})
	// The call brings all settings, or names where they come from. Those of now are what the question
	// compares with: when somebody changed one since, it would be put back without a word.
	q.seen = []any{cur, next}
	return q, nil
}

func askConfig(s *Server, r *http.Request) (*question, error) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		return nil, err
	}
	var in putConfigRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if err := in.ServiceConfig.Validate(); err != nil {
		return nil, validationError{err}
	}
	cur, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		return nil, err
	}
	if stale(r, cur.Config) {
		return nil, errStale
	}
	if err := cur.Config.GivesReservedName(in.ServiceConfig); err != nil {
		return nil, validationError{err}
	}
	q, err := s.changesDatabase(r.Context(), sv, *env, cur.Config, in.ServiceConfig)
	if err != nil || q == nil {
		return nil, err
	}
	return q, s.mayConfigure(r, sv, env.ID, cur.Config, in.ServiceConfig)
}

// askDiscard: what waits for a deploy is taken back at once, but not going back to any moment, turned on
// since the last deploy: that is turning it off.
func askDiscard(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		return nil, err
	}
	var in discardServiceChangesRequest
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			return nil, err
		}
	}
	wanted := in.Settings == nil || *in.Settings
	if len(in.Keys)+len(in.Paths) > 0 {
		wanted = slices.Contains(in.Paths, string(changeBackup))
	}
	if engineOf(sv.Template) != "postgres" || !wanted {
		return nil, nil
	}
	dep, err := s.pendingDeployment(ctx, sv.ID, env.ID)
	if err != nil || dep == nil {
		return nil, err
	}
	was, err := s.store.DeploymentSettings(ctx, dep.ID)
	if err != nil {
		return nil, err
	}
	inst, err := s.store.GetInstance(ctx, sv.ID, env.ID)
	if err != nil {
		return nil, err
	}
	next := inst.Config
	next.Backup.PITR = was.Backup.PITR
	return s.changesDatabase(ctx, sv, *env, inst.Config, next)
}

// askSync: settings and variables copied from another environment are settings and variables changed.
func askSync(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in envSyncRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	from, to, err := s.syncPair(ctx, p.ID, in.From.String(), in.To.String())
	if err != nil {
		return nil, err
	}
	cmp, err := s.compare(ctx, p.ID, from, to)
	if err != nil {
		return nil, err
	}
	fv, err := s.envVariables(ctx, from)
	if err != nil {
		return nil, err
	}
	writes, _, err := s.syncWrites(r, cmp, fv, in)
	if err != nil {
		return nil, err
	}
	env, err := s.store.GetEnvironment(ctx, to)
	if err != nil {
		return nil, err
	}
	services, err := s.store.ListServices(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	var asks []*question
	var seen []any // the call names what to copy, not what that is
	for _, x := range writes {
		seen = append(seen, x.serviceID, x.set, x.remove)
		i := slices.IndexFunc(services, func(sv Service) bool { return x.serviceID != nil && sv.ID == *x.serviceID })
		if i < 0 {
			continue // shared variables: none that runs something reaches a database
		}
		q, err := s.loaderVariables(ctx, services[i], env, x.set)
		if err != nil {
			return nil, err
		}
		if q != nil {
			asks = append(asks, q)
		}
		if x.config == nil {
			continue
		}
		cur, err := s.store.GetInstance(ctx, *x.serviceID, to)
		if err != nil {
			return nil, err
		}
		next := cur.Config
		if err := x.config(&next); err != nil {
			return nil, err
		}
		seen = append(seen, cur.Config, next)
		if q, err = s.changesDatabase(ctx, services[i], env, cur.Config, next); err != nil {
			return nil, err
		}
		if q != nil {
			asks = append(asks, q)
		}
	}
	if len(asks) == 0 {
		return nil, nil
	}
	q := asks[0]
	if len(asks) > 1 {
		source, err := s.store.GetEnvironment(ctx, from)
		if err != nil {
			return nil, err
		}
		where, err := s.place(ctx, p.ID, &env)
		if err != nil {
			return nil, err
		}
		q = inProject(p.ID, &env.ID, nil, "admin", "copy settings from "+source.Name+" to "+where, func(ctx context.Context) []string {
			var facts []string
			for _, a := range asks {
				facts = append(append(facts, capital(a.what)), a.facts(ctx)...)
			}
			return facts
		})
	}
	q.seen = seen
	return q, nil
}

// runsFromVariables are the names a shell, a program loader or a database's start script takes code or
// a program from: a variable of one of these is a command in the database's container. As a shared
// variable, which is meant for apps, none of them reaches a database (envResolverSealed).
var runsFromVariables = regexp.MustCompile(`(?i)^(BASH_ENV|ENV|BASH_FUNC_.*|BASHOPTS|SHELLOPTS|PROMPT_COMMAND|PS[0-4]|IFS|HOME|PATH|LD_.*|GCONV_PATH|PERL5?(LIB|OPT|DB)|PYTHON(PATH|HOME|STARTUP)|NODE_OPTIONS|.*_ARGS|.*_EXTRA_FLAGS)$`)

// loaderVariables asks before a database gets variables that would run something in it.
func (s *Server) loaderVariables(ctx context.Context, sv Service, env Environment, set map[string]string) (*question, error) {
	if sv.Kind != "database" {
		return nil, nil
	}
	runs := slices.DeleteFunc(slices.Sorted(maps.Keys(set)), func(k string) bool { return !runsFromVariables.MatchString(k) })
	if len(runs) == 0 {
		return nil, nil
	}
	if preview, err := s.isPreview(ctx, env.ID); err != nil || preview {
		return nil, err
	}
	where, err := s.place(ctx, env.ProjectID, &env)
	if err != nil {
		return nil, err
	}
	return inProject(env.ProjectID, &env.ID, &sv.ID, "admin", "change what runs on the data of "+sv.Name+" in "+where, func(ctx context.Context) []string {
		return append([]string{"Variables that can run a command: " + short(strings.Join(runs, ", "))}, s.aboutDatabase(ctx, sv, env)...)
	}), nil
}

// askRedeploy: an app's older version is its own code again; a database's is another image or another
// command on its data, or its point-in-time recovery off.
func askRedeploy(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	old, sv, err := s.deploymentFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	if r.URL.Query().Get("unchecked") == "true" && old.Check != nil {
		return s.showsSecrets(ctx, sv, old)
	}
	if sv.Kind != "database" {
		return nil, nil
	}
	inst, err := s.store.GetInstance(ctx, old.ServiceID, old.EnvironmentID)
	if err != nil {
		return nil, err
	}
	env, err := s.store.GetEnvironment(ctx, old.EnvironmentID)
	if err != nil {
		return nil, err
	}
	if r.URL.Query().Get("rollback") != "true" {
		next := inst.Config
		next.Source = old.Config.Source
		return s.changesDatabase(ctx, sv, env, inst.Config, next)
	}
	// With what it ran, which becomes what is saved. The two differ where a file in the source said more.
	for _, was := range []model.ServiceConfig{old.Config, old.Settings} {
		next := inst.Config
		putBackSettings(&next, was, wholeSections)
		if q, err := s.changesDatabase(ctx, sv, env, inst.Config, next); err != nil || q != nil {
			return q, err
		}
	}
	return nil, nil
}

// showsSecrets asks before a version goes live that was held back because everybody could read a secret
// in it (ADR 0105). One that was only broken loses and opens nothing: visitors see it, and it goes back.
func (s *Server) showsSecrets(ctx context.Context, sv Service, d Deployment) (*question, error) {
	leaks := d.Check.newLeaks()
	if len(leaks) == 0 {
		return nil, nil
	}
	env, err := s.store.GetEnvironment(ctx, d.EnvironmentID)
	if err != nil {
		return nil, err
	}
	where, err := s.place(ctx, sv.ProjectID, &env)
	if err != nil {
		return nil, err
	}
	facts := make([]string, len(leaks))
	for i, l := range leaks {
		facts[i] = "Everyone could read " + l.Name + " at " + shortPath(l.Path)
	}
	return inProject(sv.ProjectID, &env.ID, &sv.ID, "member", "put a version of "+sv.Name+" online in "+where+" that shows a secret", func(context.Context) []string { return facts }), nil
}

// askPublicVariable: after it, no version is held back for showing this variable to everybody.
func askPublicVariable(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	sv, _, err := s.serviceCtx(r, routeAccess(r), false)
	if err != nil {
		return nil, err
	}
	var in publicVariableRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Public != nil && !*in.Public {
		return nil, nil
	}
	names, err := s.store.PublicVariables(ctx, sv.ID)
	if err != nil || slices.Contains(names, in.Name) {
		return nil, err
	}
	where, err := s.place(ctx, sv.ProjectID, nil)
	if err != nil {
		return nil, err
	}
	return inProject(sv.ProjectID, nil, &sv.ID, routeAccess(r), "let everyone read "+short(in.Name)+" of "+sv.Name+" in "+where, func(context.Context) []string {
		return []string{"No version is held back any more for showing it"}
	}), nil
}

func askVariables(s *Server, r *http.Request) (*question, error) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		return nil, err
	}
	var in patchVariablesRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.loaderVariables(r.Context(), sv, *env, in.Set)
}

// ---- opening to strangers -------------------------------------------------------------------------

// isDatabase reports whether a service is a database: one of Servera's, or a plain container of one.
func (s *Server) isDatabase(ctx context.Context, sv Service, env uuid.UUID) (bool, error) {
	if sv.Kind == "database" {
		return true, nil
	}
	inst, err := s.store.GetInstance(ctx, sv.ID, env)
	if err != nil {
		return false, err
	}
	return compose.IsDatabaseImage(inst.Config.Source.Image), nil
}

// teamOnly says why another way to a port of a service would open what only its team can open: it has
// such an address, or a token has just deleted it. Empty when anyone can reach the port already.
func (s *Server) teamOnly(ctx context.Context, sv Service, env uuid.UUID, port *int) (string, error) {
	ds, err := s.store.ListDomains(ctx, sv.ID, env)
	if err != nil {
		return "", err
	}
	why := ""
	if i := slices.IndexFunc(ds, func(d Domain) bool { return d.Protected }); i >= 0 {
		why = "Only your team can open " + ds[i].Hostname
	} else if host, at, err := s.store.lostProtection(ctx, sv.ID, env); err != nil {
		return "", err
	} else if host != "" {
		why = host + ", which only your team could open, was deleted " + words.Ago(at, time.Now())
	}
	if why == "" {
		return "", nil
	}
	inst, err := s.store.GetInstance(ctx, sv.ID, env)
	if err != nil {
		return "", err
	}
	vars, _, err := s.ResolvedEnv(ctx, sv.ProjectID, env, sv.ID, nil)
	if err != nil {
		return "", err
	}
	proxies, err := s.store.EnvironmentTCPProxies(ctx, env)
	if err != nil {
		return "", err
	}
	leadsTo := func(p *int) int {
		if p == nil {
			return servicePort(inst.Config.Networking.Port, vars)
		}
		return *p
	}
	if slices.ContainsFunc(ds, func(d Domain) bool { return !d.Protected && leadsTo(d.TargetPort) == leadsTo(port) }) ||
		slices.ContainsFunc(proxies, func(p TCPProxy) bool { return p.ServiceID == sv.ID && p.ApplicationPort == leadsTo(port) }) {
		return "", nil
	}
	return why, nil
}

// opens asks before a new way in: to a database, or to a port of a service that only its team can open.
func (s *Server) opens(r *http.Request, sv Service, env Environment, port *int, how string) (*question, error) {
	ctx := r.Context()
	where, err := s.place(ctx, sv.ProjectID, &env)
	if err != nil {
		return nil, err
	}
	database, err := s.isDatabase(ctx, sv, env.ID)
	if err != nil {
		return nil, err
	}
	if database {
		return inProject(sv.ProjectID, &env.ID, &sv.ID, routeAccess(r), "open "+sv.Name+" in "+where+" to the internet", func(ctx context.Context) []string {
			return []string{s.calledBefore(ctx, sv.ID, sv.Name), s.calledBefore(ctx, env.ID, env.Name), "Anyone with its address and password could connect", s.holdsNow(ctx, sv, env)}
		}), nil
	}
	team, err := s.teamOnly(ctx, sv, env.ID, port)
	if err != nil || team == "" {
		return nil, err
	}
	return inProject(sv.ProjectID, &env.ID, &sv.ID, routeAccess(r), "open "+sv.Name+" in "+where+" to everyone", func(ctx context.Context) []string {
		return []string{s.calledBefore(ctx, sv.ID, sv.Name), team, how}
	}), nil
}

func askCreateTCPProxy(s *Server, r *http.Request) (*question, error) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		return nil, err
	}
	var in createTCPProxyRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if s.tunnelEnabled() || s.private() {
		return nil, nil // nothing can be opened here: the handler says so
	}
	return s.opens(r, sv, *env, &in.ApplicationPort, "A TCP port asks nobody to sign in")
}

func askCreateDomain(s *Server, r *http.Request) (*question, error) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		return nil, err
	}
	var in createDomainRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	how := "Another address would ask nobody to sign in"
	if in.Hostname != "" {
		how = short(in.Hostname) + " would ask nobody to sign in"
	}
	return s.opens(r, sv, *env, in.TargetPort, how)
}

func askPatchDomain(s *Server, r *http.Request) (*question, error) {
	d, sv, err := s.domainFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in patchDomainRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	keeps := in.Keep && d.Unasked && (in.Protected == nil || !*in.Protected)
	if !keeps && (in.Protected == nil || *in.Protected || !d.Protected) {
		return nil, nil
	}
	env, err := s.store.GetEnvironment(r.Context(), d.EnvironmentID)
	if err != nil {
		return nil, err
	}
	where, err := s.place(r.Context(), sv.ProjectID, &env)
	if err != nil {
		return nil, err
	}
	if keeps {
		return inProject(sv.ProjectID, &env.ID, &sv.ID, routeAccess(r), "keep "+d.Hostname+" open to everyone", func(ctx context.Context) []string {
			return []string{sv.Name + " in " + where, "Servera opened it by itself; nothing had asked for it"}
		}), nil
	}
	return inProject(sv.ProjectID, &env.ID, &sv.ID, routeAccess(r), "open "+d.Hostname+" to everyone", func(ctx context.Context) []string {
		return []string{sv.Name + " in " + where, "Only your team can open it now"}
	}), nil
}

// askCompose: a file never opens a managed database by itself; the caller can choose to.
func askCompose(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in importComposeRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if s.tunnelEnabled() || s.private() {
		return nil, nil
	}
	var chosen []string
	for name, c := range in.Choices {
		if c.Public != nil && *c.Public == "tcp" {
			chosen = append(chosen, name)
		}
	}
	if len(chosen) == 0 {
		return nil, nil
	}
	existing, err := s.store.ListServices(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	pv, err := s.planCompose(s.withWorkspaceRegistries(ctx, p.WorkspaceID), in.composeRequest, existing)
	if err != nil {
		return nil, err
	}
	var open []string
	for _, cs := range pv.Plan.Services {
		if cs.Managed && cs.Public == "tcp" && slices.Contains(chosen, cs.Name) {
			open = append(open, cs.Name)
		}
	}
	if len(open) == 0 {
		return nil, nil
	}
	slices.Sort(open)
	return inProject(p.ID, nil, nil, "member", "import services into "+p.Name+" and open "+strings.Join(open, " and ")+" to the internet", func(context.Context) []string {
		if len(open) == 1 {
			return []string{"It is a new database, still empty", "Anyone with its address and password could connect"}
		}
		return []string{"They are new databases, still empty", "Anyone with an address and its password could connect"}
	}), nil
}

// ---- who may answer --------------------------------------------------------------------------------

// askInvite: an invitation's link is in the answer to this very call. Whoever makes one can accept it,
// and then say yes to itself.
func askInvite(s *Server, r *http.Request) (*question, error) {
	id, role, err := s.actorRole(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in createInviteRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if s.private() {
		return nil, nil // nobody can be invited: the handler says so
	}
	in.Email = strings.TrimSpace(in.Email)
	if !emailRe.MatchString(in.Email) || len(in.Email) > 254 || !validRole(in.Role) {
		return nil, validationError{errors.New("enter a valid email address and a role: owner, admin, member or viewer")}
	}
	if in.Role == "owner" && role != "owner" {
		return nil, errForbidden
	}
	name, err := s.store.workspaceName(r.Context(), id)
	if err != nil {
		return nil, err
	}
	least := "admin"
	if in.Role == "owner" {
		least = "owner"
	}
	return &question{what: "invite " + short(in.Email) + " to " + name + " as " + withArticle(in.Role), role: least, workspace: &id, facts: func(context.Context) []string {
		return []string{"They could see every project in " + name, "Whoever has the invitation's link can accept it, the one who asks too"}
	}}, nil
}

func withArticle(role string) string {
	if role == "owner" || role == "admin" {
		return "an " + role
	}
	return "a " + role
}

// askMemberRole: giving someone more rights, not fewer.
func askMemberRole(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	id, role, err := s.actorRole(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	target, err := uuidParam(r, "userID")
	if err != nil {
		return nil, err
	}
	var in setMemberRoleRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if !validRole(in.Role) {
		return nil, validationError{errors.New("role must be owner, admin, member or viewer")}
	}
	members, err := s.store.ListMembers(ctx, id)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(members, func(m Member) bool { return m.UserID == target })
	if i < 0 {
		return nil, ErrNotFound
	}
	m := members[i]
	if (m.Role == "owner" || in.Role == "owner") && role != "owner" {
		return nil, errForbidden
	}
	if roleRank[in.Role] <= roleRank[m.Role] {
		return nil, nil
	}
	name, err := s.store.workspaceName(ctx, id)
	if err != nil {
		return nil, err
	}
	least := "admin"
	if in.Role == "owner" {
		least = "owner"
	}
	who := m.Name
	if who == "" {
		who = m.Email
	}
	return &question{what: "make " + who + " " + withArticle(in.Role) + " of " + name, role: least, workspace: &id, facts: func(context.Context) []string {
		return []string{who + " is " + withArticle(m.Role) + " now"}
	}}, nil
}

// askMoveProject: a project moved to another workspace is seen by that workspace's people.
func askMoveProject(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	var in moveProjectRequest
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.WorkspaceID == p.WorkspaceID {
		return nil, nil
	}
	if role, err := s.store.WorkspaceRole(ctx, principal(ctx).UserID, in.WorkspaceID); errors.Is(err, ErrNotFound) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	} else if !can(role, routeAccess(r)) {
		return nil, errForbidden
	}
	here, err := s.store.ListMembers(ctx, p.WorkspaceID)
	if err != nil {
		return nil, err
	}
	there, err := s.store.ListMembers(ctx, in.WorkspaceID)
	if err != nil {
		return nil, err
	}
	var more []string
	for _, m := range there {
		if !m.Disabled && !slices.ContainsFunc(here, func(h Member) bool { return h.UserID == m.UserID && roleRank[h.Role] >= roleRank[m.Role] }) {
			more = append(more, m.Email)
		}
	}
	if len(more) == 0 {
		return nil, nil
	}
	name, err := s.store.workspaceName(ctx, in.WorkspaceID)
	if err != nil {
		return nil, err
	}
	return inProject(p.ID, nil, nil, routeAccess(r), "move "+p.Name+" to the workspace "+name, func(context.Context) []string {
		return []string{words.Plural(len(more), "person there gets", "people there get") + " more rights in it: " + strings.Join(atMost(more, 3, "people"), ", ")}
	}), nil
}

// askApprovePreview: a stranger's pull request runs with the preview's variables.
func askApprovePreview(s *Server, r *http.Request) (*question, error) {
	ctx := r.Context()
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	id, err := uuidParam(r, "previewID")
	if err != nil {
		return nil, err
	}
	rows, err := s.store.listPreviews(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(rows, func(v Preview) bool { return v.ID == id })
	if i < 0 {
		return nil, ErrNotFound
	}
	v := rows[i]
	if v.State != "fork" && v.State != "approval" {
		return nil, validationError{errors.New("only a pull request from a fork waits for approval")}
	}
	return inProject(p.ID, nil, nil, routeAccess(r), fmt.Sprintf("run pull request #%d of %s in %s", v.Number, v.Repo, p.Name), func(context.Context) []string {
		return []string{"Its code comes from someone else's repository, by " + short(v.Author), "It gets the variables of a preview"}
	}), nil
}
