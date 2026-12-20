package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Seeding previews from chosen backups (ADR 0087): a new preview of a same-repository pull
// request restores the backup chosen for each of its databases before its apps deploy. The state
// is kept in preview_seeds, so a restart of Servera resumes it.

// SeedRun is a preview being started from its seeds.
type SeedRun struct {
	EnvironmentID uuid.UUID   `json:"-"`
	ProjectID     uuid.UUID   `json:"-"`
	Databases     []SeedState `json:"databases"`
	// Apps are the services deployed once the databases are seeded, whatever became of the seeds.
	Apps []uuid.UUID `json:"apps"`
	// HeldAutoDeploy are the apps whose deploy on push is off until the seeds are done, so a push
	// meanwhile does not deploy them on empty databases.
	HeldAutoDeploy []uuid.UUID `json:"heldAutoDeploy,omitempty"`
	AppsQueued     bool        `json:"appsQueued"`
	FinishedAt     *time.Time  `json:"-"`
}

// SeedState is what became of one database's seed in a preview.
type SeedState struct {
	ServiceID       uuid.UUID `json:"serviceId"`
	ServiceName     string    `json:"serviceName"`
	BackupID        uuid.UUID `json:"backupId"`
	BackupCreatedAt time.Time `json:"backupCreatedAt"`
	State           string    `json:"state" enum:"pending,restoring,done,failed"`
	Detail          string    `json:"detail,omitempty"`
}

func (s *Store) createSeedRun(ctx context.Context, r SeedRun) error {
	doc, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO preview_seeds (environment_id, project_id, doc) VALUES ($1,$2,$3)`, r.EnvironmentID, r.ProjectID, doc)
	return err
}

const seedRunCols = `ps.environment_id, ps.project_id, ps.doc, ps.finished_at`

// A run of a deleted environment (a closed preview) counts as gone: environments are soft-deleted.
const seedRunFrom = ` FROM preview_seeds ps JOIN environments e ON e.id = ps.environment_id AND e.deleted_at IS NULL`

func scanSeedRun(row pgx.Row) (*SeedRun, error) {
	var r SeedRun
	var doc []byte
	if err := row.Scan(&r.EnvironmentID, &r.ProjectID, &doc, &r.FinishedAt); err != nil {
		return nil, mapErr(err)
	}
	return &r, json.Unmarshal(doc, &r)
}

// seedRun is an environment's run, ErrNotFound when it has none or the environment is deleted.
func (s *Store) seedRun(ctx context.Context, envID uuid.UUID) (*SeedRun, error) {
	return scanSeedRun(s.db.QueryRow(ctx, `SELECT `+seedRunCols+seedRunFrom+` WHERE ps.environment_id=$1`, envID))
}

// updateSeedRun changes a run under a row lock.
func (s *Store) updateSeedRun(ctx context.Context, envID uuid.UUID, fn func(*SeedRun) error) (*SeedRun, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	r, err := scanSeedRun(tx.QueryRow(ctx, `SELECT `+seedRunCols+seedRunFrom+` WHERE ps.environment_id=$1 FOR UPDATE OF ps`, envID))
	if err != nil {
		return nil, err
	}
	if err := fn(r); err != nil {
		return nil, err
	}
	doc, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE preview_seeds SET doc=$2, finished_at=$3, updated_at=now() WHERE environment_id=$1`, envID, doc, r.FinishedAt); err != nil {
		return nil, err
	}
	return r, tx.Commit(ctx)
}

// unfinishedSeedRuns are the environments whose seeding has not finished.
func (s *Store) unfinishedSeedRuns(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := s.db.Query(ctx, `SELECT ps.environment_id`+seedRunFrom+` WHERE ps.finished_at IS NULL ORDER BY ps.created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// How long a seeded database may take to start, and its restore to run.
const (
	seedStartLimit   = 10 * time.Minute
	seedRestoreLimit = time.Hour
)

// seeding holds the environments whose seeds this process is restoring: one runner each.
var seeding sync.Map

// splitForSeeds orders a preview's first deploys around its seeds: with none, everything deploys
// at once; with some, apps and functions wait (later) until the databases are seeded, and every
// other service (databases, buckets) deploys now.
func splitForSeeds(deploy []Service, seeded map[uuid.UUID]bool) (now, later []Service) {
	if len(seeded) == 0 {
		return deploy, nil
	}
	for _, sv := range deploy {
		if sv.Kind == "database" || sv.Kind == "bucket" {
			now = append(now, sv)
		} else {
			later = append(later, sv)
		}
	}
	return now, later
}

// markInterrupted ends the restores whose runner stopped (a restart of Servera, or a database
// error); the pending ones still run.
func markInterrupted(r *SeedRun) {
	for i := range r.Databases {
		if r.Databases[i].State == "restoring" {
			r.Databases[i].State = "failed"
			r.Databases[i].Detail = "Interrupted before it finished; the database may hold part of the backup."
		}
	}
}

// seedStates are the seeds a new preview starts from: those of databases it deploys. A seed whose
// backup is gone or of another environment than the base is reported failed (the database starts
// empty).
func (s *Server) seedStates(ctx context.Context, seeds []PreviewSeed, deploy []Service, baseID uuid.UUID) []SeedState {
	byID := map[uuid.UUID]Service{}
	for _, sv := range deploy {
		if sv.Kind == "database" {
			byID[sv.ID] = sv
		}
	}
	var out []SeedState
	for _, sd := range seeds {
		sv, ok := byID[sd.ServiceID]
		if !ok {
			continue
		}
		st := SeedState{ServiceID: sv.ID, ServiceName: sv.Name, BackupID: sd.BackupID, State: "pending"}
		switch b, err := s.store.GetBackup(ctx, sd.BackupID); {
		case err != nil:
			st.State, st.Detail = "failed", "The chosen backup no longer exists."
		case b.EnvironmentID != baseID || b.ServiceID != sv.ID:
			st.State, st.Detail = "failed", "The chosen backup is not of the base environment's database."
		default:
			st.BackupCreatedAt = b.CreatedAt
		}
		out = append(out, st)
	}
	return out
}

// seedHome is the server holding a seed's backup file: the one it was taken on, or for an older
// backup, the one the base environment's database runs on.
func (s *Server) seedHome(ctx context.Context, b Backup) (Node, bool) {
	id := b.NodeID
	if id == nil {
		if dep, err := s.store.ActiveDeployment(ctx, b.ServiceID, b.EnvironmentID); err == nil {
			id = dep.NodeID
		}
	}
	if id == nil {
		return Node{}, false
	}
	n, err := s.store.GetNode(ctx, *id)
	return n, err == nil
}

// placeSeeds puts each seeded database of a new preview on the server holding its backup, when that
// server is online and takes work, so the restore reads the backup's file there whether or not
// off-site storage is set up (ADR 0087). Otherwise the database goes where the scheduler puts it.
func (s *Server) placeSeeds(ctx context.Context, envID uuid.UUID, states []SeedState) {
	for _, st := range states {
		if st.State != "pending" {
			continue
		}
		b, err := s.store.GetBackup(ctx, st.BackupID)
		if err != nil {
			continue
		}
		home, ok := s.seedHome(ctx, b)
		if !ok || !s.hub.Online(home.ID) || !home.takesWork() {
			continue
		}
		if err := s.store.SetInstanceNode(ctx, st.ServiceID, envID, home.ID); err != nil {
			s.log.Warn("previews: place a seeded database", "service", st.ServiceID, "err", err)
		}
	}
}

// unreachableSeed says, in words, why a restore on the server `on` cannot read a seed's backup: its
// file is on another server and there is no off-site copy to fetch. Nil when it can.
func (s *Server) unreachableSeed(ctx context.Context, b Backup, on uuid.UUID) error {
	if s.offsiteRef(ctx, b) != nil {
		return nil
	}
	home, ok := s.seedHome(ctx, b)
	switch {
	case !ok:
		return errors.New("the server that held its backup is gone, and there is no off-site copy")
	case home.ID == on:
		return nil
	case !s.hub.Online(home.ID):
		return fmt.Errorf("its backup is on %s, which is offline, and there is no off-site copy", home.Name)
	case !home.takesWork():
		return fmt.Errorf("its backup is on %s, which takes no new services, and there is no off-site copy", home.Name)
	default:
		return fmt.Errorf("its backup is on %s, and the database started on another server; there is no off-site copy", home.Name)
	}
}

// runSeeds restores a preview's pending seeds one by one, then deploys its apps whatever became of
// them. It stops quietly when the preview is closed meanwhile.
func (s *Server) runSeeds(ctx context.Context, envID uuid.UUID) {
	if _, busy := seeding.LoadOrStore(envID, true); busy {
		return
	}
	defer seeding.Delete(envID)
	for {
		r, err := s.store.seedRun(ctx, envID)
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				s.log.Warn("previews: seeds", "environment", envID, "err", err)
			}
			return
		}
		i := slices.IndexFunc(r.Databases, func(d SeedState) bool { return d.State == "pending" })
		if i < 0 {
			break
		}
		if _, err := s.store.updateSeedRun(ctx, envID, func(r *SeedRun) error { r.Databases[i].State = "restoring"; return nil }); err != nil {
			return
		}
		s.hub.PushAll(ctx)
		err = s.seedDatabase(ctx, envID, r.Databases[i])
		if _, uerr := s.store.updateSeedRun(ctx, envID, func(r *SeedRun) error {
			r.Databases[i].State, r.Databases[i].Detail = "done", ""
			if err != nil {
				r.Databases[i].State, r.Databases[i].Detail = "failed", err.Error()
			}
			return nil
		}); uerr != nil {
			return
		}
	}
	s.finishSeeds(ctx, envID)
}

// seedDatabase waits for a preview's database to run, then restores its seed into it.
func (s *Server) seedDatabase(ctx context.Context, envID uuid.UUID, st SeedState) error {
	sv, err := s.store.GetService(ctx, st.ServiceID)
	if err != nil {
		return errors.New("the database was deleted")
	}
	dep, err := s.waitActive(ctx, sv.ID, envID, seedStartLimit)
	if err != nil {
		return err
	}
	for deadline := time.Now().Add(seedStartLimit); !s.hub.Online(*dep.NodeID); {
		if time.Now().After(deadline) {
			return errors.New("the database's server is not connected")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	b, err := s.store.GetBackup(ctx, st.BackupID)
	if err != nil {
		return errors.New("the chosen backup no longer exists")
	}
	if err := s.unreachableSeed(ctx, b, *dep.NodeID); err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, seedRestoreLimit)
	defer cancel()
	if err := s.restoreInto(rctx, b, sv, envID); err != nil {
		if errors.Is(rctx.Err(), context.DeadlineExceeded) {
			return errors.New("the restore took longer than an hour and was stopped")
		}
		return err
	}
	return nil
}

// holdAutoDeploy turns off deploy on push for the services that wait for the seeds, and returns
// those it turned off.
func (s *Server) holdAutoDeploy(ctx context.Context, envID uuid.UUID, later []Service) []uuid.UUID {
	var held []uuid.UUID
	for _, sv := range later {
		inst, err := s.store.GetInstance(ctx, sv.ID, envID)
		if err != nil || !inst.Config.Source.AutoDeploy {
			continue
		}
		cfg := inst.Config
		cfg.Source.AutoDeploy = false
		if err := s.store.UpdateInstanceConfig(ctx, sv.ID, envID, cfg); err == nil {
			held = append(held, sv.ID)
		}
	}
	return held
}

// finishSeeds deploys a seeded preview's apps (once), records each seed's result, and updates the
// pull request's comment.
func (s *Server) finishSeeds(ctx context.Context, envID uuid.UUID) {
	r, err := s.store.seedRun(ctx, envID)
	if err != nil || r.FinishedAt != nil {
		return
	}
	for _, id := range r.HeldAutoDeploy {
		if inst, err := s.store.GetInstance(ctx, id, envID); err == nil && !inst.Config.Source.AutoDeploy {
			cfg := inst.Config
			cfg.Source.AutoDeploy = true
			if err := s.store.UpdateInstanceConfig(ctx, id, envID, cfg); err != nil {
				s.log.Warn("previews: deploy on push after seeds", "service", id, "err", err)
			}
		}
	}
	if !r.AppsQueued {
		started := map[uuid.UUID]bool{}
		if deps, err := s.store.LatestDeployments(ctx, envID); err == nil {
			for _, d := range deps {
				started[d.ServiceID] = true
			}
		}
		for _, id := range r.Apps {
			if started[id] {
				continue // a restart after it was queued: deploy it once
			}
			if _, err := s.enqueueDeployment(ctx, id, envID, "create", nil); err != nil {
				s.log.Warn("previews: deploy after seeds", "service", id, "err", err)
			}
		}
	}
	now := time.Now().UTC()
	r, err = s.store.updateSeedRun(ctx, envID, func(r *SeedRun) error { r.AppsQueued, r.FinishedAt = true, &now; return nil })
	if err != nil {
		return
	}
	ws := s.workspaceOfProject(ctx, r.ProjectID)
	for _, d := range r.Databases {
		s.store.Audit(ctx, &ws, nil, "system", "preview.seed", "environment", &envID,
			map[string]any{"service": d.ServiceName, "backup": d.BackupID, "state": d.State, "detail": d.Detail})
	}
	s.hub.PushAll(ctx)
	s.kickPreviews()
}

// resumeSeeds picks up the unfinished runs no runner of this process is working on: after a
// restart of Servera, or when a runner stopped on a database error. It runs at start and on every
// round of the previews' reconciler, so a preview's apps are never left unqueued.
func (s *Server) resumeSeeds(ctx context.Context) {
	envs, err := s.store.unfinishedSeedRuns(ctx)
	if err != nil {
		s.log.Warn("previews: resume seeds", "err", err)
		return
	}
	for _, envID := range envs {
		if _, busy := seeding.Load(envID); busy {
			continue
		}
		// Checked again under the run's lock: a runner that starts meanwhile marks its restore only
		// after this change.
		if _, err := s.store.updateSeedRun(ctx, envID, func(r *SeedRun) error {
			if _, busy := seeding.Load(envID); !busy {
				markInterrupted(r)
			}
			return nil
		}); err != nil {
			continue
		}
		go s.runSeeds(context.WithoutCancel(ctx), envID)
	}
}

// seedLines are the pull request comment's lines about a preview's seeds, one per database.
func seedLines(seeds []SeedState, baseName string) string {
	var b strings.Builder
	for _, d := range seeds {
		switch d.State {
		case "done":
			fmt.Fprintf(&b, "- %s started from a backup of %s taken %s\n", d.ServiceName, baseName, d.BackupCreatedAt.UTC().Format("2006-01-02 15:04 UTC"))
		case "failed":
			fmt.Fprintf(&b, "- %s started empty: %s\n", d.ServiceName, strings.TrimSuffix(d.Detail, "."))
		default:
			fmt.Fprintf(&b, "- %s: restoring its backup\n", d.ServiceName)
		}
	}
	return b.String()
}
