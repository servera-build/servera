package server

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Seeding previews from chosen backups (ADR 0085): a new preview of a same-repository pull
// request restores the backup chosen for each of its databases before its apps deploy. The state
// is kept in preview_seeds, so a restart of Servera resumes it.

// SeedRun is a preview being started from its seeds.
type SeedRun struct {
	EnvironmentID uuid.UUID   `json:"-"`
	ProjectID     uuid.UUID   `json:"-"`
	Databases     []SeedState `json:"databases"`
	// Apps are the services deployed once the databases are seeded, whatever became of the seeds.
	Apps       []uuid.UUID `json:"apps"`
	AppsQueued bool        `json:"appsQueued"`
	FinishedAt *time.Time  `json:"-"`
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
