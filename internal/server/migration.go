package server

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/protocol"
)

// Where a project can come from: migrations.source, and a plan's.
const (
	sourceRailway = "railway"
	sourceDokploy = "dokploy"
)

var sourceNames = map[string]string{sourceRailway: "Railway", sourceDokploy: "Dokploy"}

// A move from Railway (ADR 0025). Importing a project creates it; it remembers which Railway
// environment and service each Servera one came from, so the data can be copied again and the
// cutover can pause the Railway apps, copy once more and switch the domains, with Move Back. The
// Railway token is sealed with it and dropped when the move is finished.
type Migration struct {
	ID                 uuid.UUID      `json:"id"`
	ProjectID          uuid.UUID      `json:"projectId"`
	Source             string         `json:"source" enum:"railway,dokploy"`
	SourceURL          string         `json:"sourceUrl,omitempty" description:"Where the source answers, for one that runs at an address of its own (Dokploy)."`
	SourceProjectID    string         `json:"sourceProjectId"`
	SourceProjectName  string         `json:"sourceProjectName"`
	RailwayProjectID   string         `json:"railwayProjectId,omitempty" description:"The same as sourceProjectId, for a project from Railway."`
	RailwayProjectName string         `json:"railwayProjectName,omitempty" description:"The same as sourceProjectName, for a project from Railway."`
	HasToken           bool           `json:"hasToken"`
	Environments       []MigrationEnv `json:"environments" nullable:"false"`
	CreatedAt          time.Time      `json:"createdAt"`
	FinishedAt         *time.Time     `json:"finishedAt,omitempty"`

	createdBy *uuid.UUID
}

// MigrationEnv is one environment of the source and the Servera environment it became.
type MigrationEnv struct {
	SourceID      string             `json:"sourceId"`
	RailwayID     string             `json:"railwayId,omitempty"`
	Name          string             `json:"name"`
	EnvironmentID uuid.UUID          `json:"environmentId"`
	Services      []MigrationService `json:"services" nullable:"false"`
	Copies        []MigrationCopy    `json:"copies" nullable:"false"`
	Command       *MoveCommand       `json:"command,omitempty" description:"The command that copies the data from Dokploy, while more is waited for."`
	Cutover       *Cutover           `json:"cutover,omitempty"`
}

// MoveCommand is a command that was made for Dokploy's server (ADR 0123) and has not sent all it is to send.
type MoveCommand struct {
	MadeAt    time.Time `json:"madeAt"`
	ExpiresAt time.Time `json:"expiresAt" description:"Until when it is waited for: an hour after it was made, or after something of it last began or ended."`
}

// MigrationService is a service of the source in that environment and its Servera service.
type MigrationService struct {
	SourceID  string    `json:"sourceId"`
	RailwayID string    `json:"railwayId,omitempty"`
	ServiceID uuid.UUID `json:"serviceId"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind" enum:"app,database"`
	Engine    string    `json:"engine,omitempty" enum:"postgres,mysql,mongo,redis"` // present when its data can be copied
	// Volumes are where the volumes are mounted whose files can be copied, and Container is what the source
	// calls what it runs: an app's name on Dokploy, with /service for one of a Compose file.
	Volumes   []string `json:"volumes,omitempty"`
	Container string   `json:"container,omitempty"`
}

// MigrationCopy is the latest copy of a database's data or a volume's files, with what it verified.
type MigrationCopy struct {
	ServiceID  uuid.UUID              `json:"serviceId"`
	Path       string                 `json:"path,omitempty" description:"Where the volume is mounted whose files these are; empty for a database."`
	State      string                 `json:"state" enum:"running,done,failed"`
	StartedAt  time.Time              `json:"startedAt"`
	FinishedAt *time.Time             `json:"finishedAt,omitempty"`
	Error      string                 `json:"error,omitempty"`
	Counts     []protocol.ImportCount `json:"counts"`
	Warnings   []string               `json:"warnings,omitempty" description:"What the copy from Dokploy left out, or may not have whole."`
}

// Cutover is the switch of one environment: pause the Railway apps, copy the data a last time,
// point the domains here. Move Back reverses it.
type Cutover struct {
	State      string          `json:"state" enum:"running,switched,failed,moving-back,moved-back"`
	Pause      bool            `json:"pause"`
	StartedAt  time.Time       `json:"startedAt"`
	FinishedAt *time.Time      `json:"finishedAt,omitempty"`
	Steps      []CutoverStep   `json:"steps" nullable:"false"`
	Domains    []CutoverDomain `json:"domains" nullable:"false"`
	// Stopped are the Railway deployments the pause stopped; Move Back (or a failure) redeploys them.
	Stopped []string `json:"stopped" nullable:"false"`
	Error   string   `json:"error,omitempty"`
}

type CutoverStep struct {
	ID     string `json:"id"` // pause | copy | dns | certificate | proxy | revert | resume
	Title  string `json:"title"`
	State  string `json:"state" enum:"pending,running,done,failed,skipped"`
	Detail string `json:"detail,omitempty"`
}

// CutoverDomain is a custom domain the cutover handles: through Cloudflare, or left to the person
// (manual) with the record to create.
type CutoverDomain struct {
	DomainID uuid.UUID `json:"domainId"`
	Hostname string    `json:"hostname"`
	Mode     string    `json:"mode" enum:"cloudflare,manual"`
	// Proxy: the records were proxied by Cloudflare before; the proxy goes back on once the
	// certificate is in place.
	Proxy    bool `json:"proxy"`
	Switched bool `json:"switched"`
}

func (m *Migration) env(envID uuid.UUID) *MigrationEnv {
	for i := range m.Environments {
		if m.Environments[i].EnvironmentID == envID {
			return &m.Environments[i]
		}
	}
	return nil
}

// switching is true while the environment's traffic is moving or has moved here: copying the
// data again would then overwrite what was written on Servera since.
func (e *MigrationEnv) switching() bool {
	return e.Cutover != nil && (e.Cutover.State == "running" || e.Cutover.State == "switched" || e.Cutover.State == "moving-back")
}

func (e *MigrationEnv) copy(serviceID uuid.UUID) *MigrationCopy { return e.copyAt(serviceID, "") }

func (e *MigrationEnv) copyAt(serviceID uuid.UUID, path string) *MigrationCopy {
	for i := range e.Copies {
		if e.Copies[i].ServiceID == serviceID && e.Copies[i].Path == path {
			return &e.Copies[i]
		}
	}
	e.Copies = append(e.Copies, MigrationCopy{ServiceID: serviceID, Path: path})
	return &e.Copies[len(e.Copies)-1]
}

var errNoMigration = errors.New("this project was not imported from Railway or Dokploy")

// ---- store ----------------------------------------------------------------------------------------

func tokenAAD(id uuid.UUID) []byte { return append(id[:], []byte("railway-token")...) }

const migrationColumns = `id, project_id, source, source_url, railway_project_id, railway_project_name, token_enc IS NOT NULL, doc,
	created_by, created_at, finished_at`

func scanMigration(row pgx.Row) (*Migration, error) {
	m := &Migration{}
	var doc []byte
	if err := row.Scan(&m.ID, &m.ProjectID, &m.Source, &m.SourceURL, &m.SourceProjectID, &m.SourceProjectName, &m.HasToken, &doc,
		&m.createdBy, &m.CreatedAt, &m.FinishedAt); err != nil {
		return nil, mapErr(err)
	}
	if err := json.Unmarshal(doc, &m.Environments); err != nil && len(doc) > 2 {
		return nil, err
	}
	if m.Environments == nil {
		m.Environments = []MigrationEnv{}
	}
	m.fill()
	return m, nil
}

// fill gives a move from Railway both of its names: records from before sourceId have only railwayId.
func (m *Migration) fill() {
	if m.Source != sourceRailway {
		return
	}
	m.RailwayProjectID, m.RailwayProjectName = m.SourceProjectID, m.SourceProjectName
	for i := range m.Environments {
		e := &m.Environments[i]
		if e.SourceID == "" {
			e.SourceID = e.RailwayID
		}
		for j := range e.Services {
			if e.Services[j].SourceID == "" {
				e.Services[j].SourceID = e.Services[j].RailwayID
			}
		}
	}
}

func (s *Store) CreateMigration(ctx context.Context, m *Migration, token string) error {
	m.ID = ids.New()
	m.fill()
	doc, err := json.Marshal(m.Environments)
	if err != nil {
		return err
	}
	var enc []byte
	if token != "" {
		enc = s.box.Seal([]byte(token), tokenAAD(m.ID))
		m.HasToken = true
	}
	return s.db.QueryRow(ctx, `INSERT INTO migrations (id, project_id, source, railway_project_id, railway_project_name, token_enc, doc, created_by, source_url)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING created_at`,
		m.ID, m.ProjectID, m.Source, m.SourceProjectID, m.SourceProjectName, enc, doc, m.createdBy, m.SourceURL).Scan(&m.CreatedAt)
}

func (s *Store) ProjectMigration(ctx context.Context, projectID uuid.UUID) (*Migration, error) {
	m, err := scanMigration(s.db.QueryRow(ctx, `SELECT `+migrationColumns+` FROM migrations WHERE project_id=$1`, projectID))
	if errors.Is(err, ErrNotFound) {
		return nil, errNoMigration
	}
	return m, err
}

// UpdateMigration changes a migration's record under a row lock, so the copies and the cutover,
// which run in the background, never overwrite each other.
func (s *Store) UpdateMigration(ctx context.Context, projectID uuid.UUID, fn func(*Migration) error) (*Migration, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	m, err := scanMigration(tx.QueryRow(ctx, `SELECT `+migrationColumns+` FROM migrations WHERE project_id=$1 FOR UPDATE`, projectID))
	if errors.Is(err, ErrNotFound) {
		return nil, errNoMigration
	}
	if err != nil {
		return nil, err
	}
	if err := fn(m); err != nil {
		return nil, err
	}
	doc, err := json.Marshal(m.Environments)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE migrations SET doc=$2, finished_at=$3, updated_at=now() WHERE id=$1`, m.ID, doc, m.FinishedAt); err != nil {
		return nil, err
	}
	return m, tx.Commit(ctx)
}

// MigrationToken opens the sealed Railway token; "" when it was dropped.
func (s *Store) MigrationToken(ctx context.Context, m *Migration) (string, error) {
	var enc []byte
	if err := s.db.QueryRow(ctx, `SELECT token_enc FROM migrations WHERE id=$1`, m.ID).Scan(&enc); err != nil {
		return "", mapErr(err)
	}
	if enc == nil {
		return "", nil
	}
	raw, err := s.box.Open(enc, tokenAAD(m.ID))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (s *Store) ForgetMigrationToken(ctx context.Context, id uuid.UUID) error {
	_, err := s.db.Exec(ctx, `UPDATE migrations SET token_enc=NULL, updated_at=now() WHERE id=$1`, id)
	return err
}

// UnfinishedMigrations lists the projects with a move in progress, for the restart check: a
// restart ends whatever copy, cutover or Move Back was running.
func (s *Store) UnfinishedMigrations(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := s.db.Query(ctx, `SELECT project_id FROM migrations WHERE finished_at IS NULL`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}
