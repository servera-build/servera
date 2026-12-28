package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/secretbox"
	"github.com/servera-build/servera/internal/wire"
)

// ErrNotFound is returned when a row does not exist (or is soft-deleted).
var ErrNotFound = errors.New("not found")

// ErrConflict is returned on unique constraint violations.
var ErrConflict = errors.New("already exists")

// Store is the control plane's data access layer. All SQL lives in this package.
type Store struct {
	db       pool
	box      *secretbox.Box
	envCache *envCache
	// subnetReuseAfter is how long a deleted environment keeps its subnets (10 minutes if unset).
	subnetReuseAfter time.Duration
}

func NewStore(db *pgxpool.Pool, box *secretbox.Box) *Store {
	return &Store{db: pool{db}, box: box, envCache: newEnvCache(deploymentEnvCacheMax)}
}

func mapErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return ErrConflict
	}
	return err
}

// tx runs fn in a transaction.
func (s *Store) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.db, fn)
}

// ---- types ---------------------------------------------------------------------------

type User struct {
	ID        uuid.UUID `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
	// TwoStep is whether signing in asks for a code from an authenticator app (ADR 0034).
	TwoStep bool `json:"twoStep"`
	// Admin administers the installation: servers, its settings, upgrades (ADR 0042).
	Admin bool `json:"admin"`
	// Disabled accounts (ADR 0073: a provider deactivated them) cannot sign in, and their tokens do
	// not work.
	Disabled bool `json:"disabled,omitempty"`
	// Avatar is the address of their picture, versioned by its upload; empty without one (ADR 0084).
	Avatar string `json:"avatar,omitempty"`
	// ConfirmsWithPasskey is in the caller's own account only (GET /me).
	ConfirmsWithPasskey bool `json:"confirmsWithPasskey,omitempty" description:"Only in the caller's own account: it has a passkey that confirms a risky step for this caller now, in place of the password. For a browser at the address it is at, for a paired app at one it can open."`
	hash                string
	proven              bool // see addressProven
}

// addressProven reports whether the account's address is known to be its owner's: a link or a code mailed
// there came back, or an identity provider vouched for it. What goes by the address, other invitations and
// a provider's sign-in, is only for these accounts: whoever makes an invitation has its link too, and can
// make the account with it. An administrator decides about both anyway, and an account without a password
// opens only through a provider.
func (u *User) addressProven() bool { return u.proven || u.Admin || u.hash == "" }

type Workspace struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Slug string    `json:"slug"`
	Role string    `json:"role,omitempty" enum:"owner,admin,member,viewer"`
	// Logo is the address of its logo, versioned by when it changed; empty without one (ADR 0042).
	Logo string `json:"logo,omitempty"`
}

type Project struct {
	ID          uuid.UUID `json:"id"`
	WorkspaceID uuid.UUID `json:"workspaceId"`
	Name        string    `json:"name"`
	Slug        string    `json:"slug"`
	Description string    `json:"description"`
	// Logo is the address of the project's logo, versioned by its upload; empty without one.
	Logo string `json:"logo,omitempty"`
	// GitHubBuildLogs shows the end of a failed build's log on GitHub, for private repositories only
	// (ADR 0064).
	GitHubBuildLogs bool `json:"githubBuildLogs"`
	// RailwayCompat gives its services the RAILWAY_* variables and .railway.internal names: set
	// when it is imported from Railway, and never otherwise (ADR 0068).
	RailwayCompat bool      `json:"-"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

type Environment struct {
	ID        uuid.UUID `json:"id"`
	ProjectID uuid.UUID `json:"projectId"`
	Name      string    `json:"name"`
	Slug      string    `json:"slug"`
	CreatedAt time.Time `json:"createdAt"`
	// Preview is the pull request a preview environment runs (ADR 0041); set by ListEnvironments.
	Preview *EnvironmentPreview `json:"preview,omitempty"`
}

// EnvironmentPreview is the pull request behind a preview environment.
type EnvironmentPreview struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	HeadRef string `json:"headRef"`
}

type Service struct {
	ID        uuid.UUID `json:"id"`
	ProjectID uuid.UUID `json:"projectId"`
	Name      string    `json:"name"`
	Slug      string    `json:"slug"`
	Kind      string    `json:"kind"`
	Template  string    `json:"template"`
	Icon      string    `json:"icon"`
	CanvasX   float64   `json:"canvasX"`
	CanvasY   float64   `json:"canvasY"`
	CreatedAt time.Time `json:"createdAt"`
	// StandbyOf is the database this service is the standby of (ADR 0032).
	StandbyOf *uuid.UUID `json:"standbyOf,omitempty"`
	// RestoredFrom is the database it was restored beside, as that one was at a moment.
	RestoredFrom *uuid.UUID `json:"restoredFrom,omitempty" description:"The database it was made from by a restore to a moment."`
	// RestoringTo is set until that data is there: it may run before, empty or half filled.
	RestoringTo *time.Time `json:"restoringTo,omitempty" description:"The moment its data is being restored to now. Until it is there the database is empty or holds a part of it, and nothing can be pointed to it."`
	// Database is derived from the template when the service is read, not stored.
	Database *DatabaseSupport `json:"database,omitempty" description:"What the service can do as a database. Only databases have it."`
}

type ServiceInstance struct {
	ID            uuid.UUID           `json:"id"`
	ServiceID     uuid.UUID           `json:"serviceId"`
	EnvironmentID uuid.UUID           `json:"environmentId"`
	Config        model.ServiceConfig `json:"config"`
	NodeID        *uuid.UUID          `json:"nodeId"`
}

// DeploymentStatus is where a deployment stands. The deployments table's CHECK constraint
// lists the same values.
type DeploymentStatus string

const (
	StatusWaiting   DeploymentStatus = "waiting"   // a push waiting for its commit's CI checks
	StatusMoving    DeploymentStatus = "moving"    // a move copying the service's data to its server (ADR 0090)
	StatusQueued    DeploymentStatus = "queued"    // waiting for its build
	StatusBuilding  DeploymentStatus = "building"  // its image is being built
	StatusDeploying DeploymentStatus = "deploying" // its containers are starting
	StatusActive    DeploymentStatus = "active"    // live
	StatusFailed    DeploymentStatus = "failed"    // its build or start failed
	StatusCrashed   DeploymentStatus = "crashed"   // live, but its containers stopped
	StatusRemoved   DeploymentStatus = "removed"   // replaced, moved or deleted
	StatusCancelled DeploymentStatus = "cancelled" // stopped before it went live
	StatusSkipped   DeploymentStatus = "skipped"   // a waiting push whose CI failed, or that a newer push replaced
)

// Enum lists every status, for the API's document (ADR 0046). TestDeploymentStatusSets checks it
// against its table of every status.
func (DeploymentStatus) Enum() []any {
	return []any{StatusWaiting, StatusMoving, StatusQueued, StatusBuilding, StatusDeploying, StatusActive, StatusFailed,
		StatusCrashed, StatusRemoved, StatusCancelled, StatusSkipped}
}

// The sets of statuses that queries ask for, named for what the callers mean. Each is a function
// so that every caller gets its own slice. TestDeploymentStatusSets places every status.

// inProgressStatuses: on its way to going live: queued, building or starting its containers.
func inProgressStatuses() []DeploymentStatus {
	return []DeploymentStatus{StatusQueued, StatusBuilding, StatusDeploying}
}

// beforeStartStatuses: queued or building, so a newer deployment can cancel it before it
// starts any container.
func beforeStartStatuses() []DeploymentStatus {
	return []DeploymentStatus{StatusQueued, StatusBuilding}
}

// liveOrStartingStatuses: has taken the service's place, so an older deployment must not take
// it back.
func liveOrStartingStatuses() []DeploymentStatus {
	return []DeploymentStatus{StatusDeploying, StatusActive}
}

// currentStatuses: the service's deployment now, whether its containers run or crashed.
func currentStatuses() []DeploymentStatus {
	return []DeploymentStatus{StatusActive, StatusCrashed}
}

// runningStatuses: its containers are in its node's desired state: starting, live or crashed.
func runningStatuses() []DeploymentStatus {
	return []DeploymentStatus{StatusDeploying, StatusActive, StatusCrashed}
}

// inUseStatuses: holds its node, its image and its upload: moving there, in progress or running.
func inUseStatuses() []DeploymentStatus {
	return []DeploymentStatus{StatusMoving, StatusQueued, StatusBuilding, StatusDeploying, StatusActive, StatusCrashed}
}

// retiredOnDeleteStatuses: marked removed when its service, project or environment is deleted: every
// deployment that has not ended.
func retiredOnDeleteStatuses() []DeploymentStatus {
	return []DeploymentStatus{StatusWaiting, StatusMoving, StatusQueued, StatusBuilding, StatusDeploying, StatusActive, StatusCrashed}
}

// endedStatuses: given a finish time when a deployment moves to it.
func endedStatuses() []DeploymentStatus {
	return []DeploymentStatus{StatusFailed, StatusCrashed, StatusRemoved, StatusCancelled}
}

// shownAsDeployingStatuses and shownAsFailingStatuses: how the projects page counts a service's latest deployment.
func shownAsDeployingStatuses() []DeploymentStatus {
	return []DeploymentStatus{StatusWaiting, StatusMoving, StatusQueued, StatusBuilding, StatusDeploying}
}

// sqlIn writes a set into a query as `IN ('queued','building')`. A query passes its set as a
// parameter (`status = ANY($1)`), but pgx prepares every query, and Postgres may run a prepared
// statement on a generic plan, made without the parameter's value: it cannot use the partial index
// deployments_status_idx, and it guesses how many rows match. Where that changes the plan, the
// query writes its set with sqlIn. The statuses are plain words: nothing to escape.
func sqlIn(set []DeploymentStatus) string {
	quoted := make([]string, len(set))
	for i, s := range set {
		quoted[i] = "'" + string(s) + "'"
	}
	return "IN (" + strings.Join(quoted, ",") + ")"
}

type Deployment struct {
	ID            uuid.UUID           `json:"id"`
	ServiceID     uuid.UUID           `json:"serviceId"`
	EnvironmentID uuid.UUID           `json:"environmentId"`
	NodeID        *uuid.UUID          `json:"nodeId"`
	Status        DeploymentStatus    `json:"status"`
	StatusDetail  string              `json:"statusDetail"`
	Trigger       string              `json:"trigger"`
	TriggeredBy   *uuid.UUID          `json:"triggeredBy"`
	Config        model.ServiceConfig `json:"config"`
	// Settings are the service's settings the deployment was made from: Config before what the
	// source's railway.json merged in and the start libraries Servera added (ADR 0027).
	Settings        model.ServiceConfig `json:"-"`
	Source          DeploymentSource    `json:"source"`
	Image           string              `json:"image"`
	CreatedAt       time.Time           `json:"createdAt"`
	UpdatedAt       time.Time           `json:"updatedAt"`
	BuildStartedAt  *time.Time          `json:"buildStartedAt"`
	BuildFinishedAt *time.Time          `json:"buildFinishedAt"`
	StartedAt       *time.Time          `json:"startedAt"`
	FinishedAt      *time.Time          `json:"finishedAt"`
	// LiveAt is when it passed its healthcheck and took traffic (nil before migration 18).
	LiveAt *time.Time `json:"liveAt"`
	// ReplicaNodes is the node of each replica when they are spread across nodes (ADR 0031);
	// empty means every replica runs on NodeID.
	ReplicaNodes []uuid.UUID `json:"replicaNodes,omitempty"`
	// ChangeSetID and ChangeMessage: the reviewed changes it deployed, and their note (ADR 0056).
	ChangeSetID   *uuid.UUID `json:"changeSetId,omitempty"`
	ChangeMessage string     `json:"changeMessage,omitempty"`
	// Check is what the first visit saw before it went live (ADR 0105); nil when there was nothing to
	// compare it with.
	Check *DeploymentCheck `json:"check,omitempty" description:"The pages people open, compared with the version before, before this one went live. Absent when there was nothing to compare."`
	// Changes is filled where deployments are listed or read one by one.
	Changes *DeploymentChanges `json:"changes,omitempty" description:"What it changed, against the deployment before it; absent for the first one, and where deployments are not listed."`
}

// NodeOf is the node replica i runs on.
func (d Deployment) NodeOf(i int) uuid.UUID {
	if i >= 0 && i < len(d.ReplicaNodes) {
		return d.ReplicaNodes[i]
	}
	if d.NodeID == nil {
		return uuid.Nil
	}
	return *d.NodeID
}

// Nodes are the nodes running the deployment's replicas, its own node first.
func (d Deployment) Nodes() []uuid.UUID {
	var out []uuid.UUID
	if d.NodeID != nil {
		out = append(out, *d.NodeID)
	}
	for _, n := range d.ReplicaNodes {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

type DeploymentSource struct {
	Repo    string `json:"repo,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Message string `json:"message,omitempty"`
	// The commit's author: their name, and their GitHub login when known (a push says it; a GitHub
	// noreply address holds it), for the avatar beside the deployment.
	AuthorName  string `json:"authorName,omitempty"`
	AuthorLogin string `json:"authorLogin,omitempty"`
	Image       string `json:"image,omitempty"`
	// Digest is the registry digest the image ran by (ADR 0029); a deployment that repeats this
	// one runs the same.
	Digest string `json:"digest,omitempty"`
	// Upload is a source archive sent with `servera up`.
	Upload       string `json:"upload,omitempty"`
	UploadSHA256 string `json:"uploadSha256,omitempty"`
	// Folder is where the archive came from, when Servera planned it (ADR 0106).
	Folder *FolderSource `json:"folder,omitempty" description:"The folder it is a version of, when Servera worked out how to run it."`
	// Release is the release: line of the Procfile it was built from. It belongs to the version, so a
	// deployment that runs the same image again runs it too.
	Release string `json:"release,omitempty" description:"The release: line of its Procfile. Runs before the version starts, when the service has no pre-deploy command of its own."`
	// ReuseOf is the deployment whose built image this one runs unchanged (a move, ADR 0031; one
	// deployed anyway, ADR 0105): nothing is built when the image can be copied to the node.
	ReuseOf string `json:"reuseOf,omitempty"`
	// PutBack is the older deployment this one puts back: what it is called by.
	PutBack string `json:"putBack,omitempty" description:"The older deployment this one puts back."`
	// A function's (ADR 0067): its runtime and version, and its files' hash.
	Runtime        string `json:"runtime,omitempty"`
	RuntimeVersion string `json:"runtimeVersion,omitempty"`
	Bundle         string `json:"bundle,omitempty"`
}

type Variable struct {
	ID            uuid.UUID  `json:"id"`
	EnvironmentID uuid.UUID  `json:"environmentId"`
	ServiceID     *uuid.UUID `json:"serviceId"`
	Key           string     `json:"key"`
	Value         string     `json:"value" description:"Empty for a sealed variable: its value is never returned."`
	// Sealed: deployments get the value, nobody reads it back (ADR 0051).
	Sealed    bool      `json:"sealed,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Volume struct {
	ID            uuid.UUID  `json:"id"`
	ProjectID     uuid.UUID  `json:"projectId"`
	EnvironmentID uuid.UUID  `json:"environmentId"`
	ServiceID     *uuid.UUID `json:"serviceId"`
	Name          string     `json:"name"`
	MountPath     string     `json:"mountPath"`
	NodeID        *uuid.UUID `json:"nodeId"`
	UsedBytes     int64      `json:"usedBytes"`
	CreatedAt     time.Time  `json:"createdAt"`
	MovedFromNode *uuid.UUID `json:"movedFromNode"`
	// Users are the services of a shared volume (ADR 0138), its owner first.
	Users []VolumeUser `json:"users,omitempty" description:"Every service that mounts the volume, the one it belongs to first. Only for a volume that more than one service uses."`
	// since is when the service it is listed for was given the volume of another one; zero for its own.
	since time.Time
}

// VolumeUser is one of the services that mount a shared volume.
type VolumeUser struct {
	ServiceID uuid.UUID `json:"serviceId"`
	MountPath string    `json:"mountPath"`
	Since     time.Time `json:"since" description:"When the service was given the volume. Its deployments after that mount it."`
}

// DockerName is the name of the Docker volume backing this volume.
func (v Volume) DockerName() string { return "servera-vol-" + v.ID.String() }

// ownedBy says whether the volume belongs to a service, rather than being shared with it.
func (v Volume) ownedBy(serviceID uuid.UUID) bool {
	return v.ServiceID != nil && *v.ServiceID == serviceID
}

type Domain struct {
	ID            uuid.UUID `json:"id"`
	ServiceID     uuid.UUID `json:"serviceId"`
	EnvironmentID uuid.UUID `json:"environmentId"`
	Hostname      string    `json:"hostname"`
	Kind          string    `json:"kind" enum:"generated,custom"`
	TargetPort    *int      `json:"targetPort"`
	Status        string    `json:"status" enum:"pending,active,error"`
	StatusDetail  string    `json:"statusDetail"`
	CreatedAt     time.Time `json:"createdAt"`
	// DNS is where the domain's DNS was last found to point and whether a certificate
	// answered (domaincheck.go). Routing does not depend on it.
	DNS DomainDNS `json:"dns"`
	// ReachedAt is when a check last found that it leads here, with everything in place.
	ReachedAt *time.Time `json:"-"`
	// FailingSince is when the first of the checks that failed in a row was made; nil while they succeed.
	FailingSince *time.Time `json:"-"`
	// Records are the DNS records to create for it, filled in by the API.
	Records []DNSRecord `json:"records,omitempty"`
	// Cloudflare is set once the domain was set up through Cloudflare's API (ADR 0023).
	Cloudflare *DomainCloudflare `json:"cloudflare,omitempty"`
	// CloudflareZone is the Cloudflare zone that holds the domain, when the configured token can
	// edit it: the domain can be set up from the dashboard. Filled in by the API.
	CloudflareZone string `json:"cloudflareZone,omitempty"`
	// Protected: only people who can see the project get through, after signing in to Servera
	// (ADR 0058).
	Protected bool `json:"protected"`
	// Unasked: opened by itself, by an earlier version, for a service that came with a file or a move that
	// gave it no address. A person keeps it, puts it behind sign-in or removes it.
	Unasked bool `json:"unasked,omitempty" description:"An earlier version of Servera opened it by itself, although nothing asked for it: keep it (PATCH keep), protect it or remove it."`
	// PreviousHostname is the name it had under the apps domain before a move; it is served too
	// until the old names are retired (ADR 0095).
	PreviousHostname string `json:"previousHostname,omitempty"`
	// LocalHostname is where it opens on the installation's own computer while nothing is published
	// (ADR 0099), as plain HTTP on the port the edge has there. Filled in by the API.
	LocalHostname string `json:"localHostname,omitempty"`
	// RateLimit turns away a client address's requests beyond it with 429, at the edge (ADR 0063).
	RateLimit *protocol.RateLimit `json:"rateLimit,omitempty"`
}

type Node struct {
	ID           uuid.UUID     `json:"id"`
	Name         string        `json:"name"`
	Status       string        `json:"status"`
	Address      string        `json:"address"`
	Version      string        `json:"version"`
	Capacity     *nodeCapacity `json:"capacity"`
	LastSeenAt   *time.Time    `json:"lastSeenAt"`
	CreatedAt    time.Time     `json:"createdAt"`
	MeshIndex    *int          `json:"meshIndex"`
	WGPublicKey  string        `json:"-"`
	MeshEndpoint string        `json:"meshEndpoint"`
	Schedulable  bool          `json:"schedulable"`
	// Public: the other servers and the internet reach it. A server behind a router has no
	// public address (ADR 0085): it dials out, takes no work on its own and does not vote.
	Public bool `json:"public"`
	// ConnectHost is the host its agent last connected through: after the dashboard moved, a
	// server still on the old name has not followed yet (ADR 0095).
	ConnectHost string `json:"connectHost,omitempty"`
	// BuildServer: services that ask for a build server are built on it (ADR 0120). It takes no new
	// ones, so Schedulable is false.
	BuildServer bool `json:"buildServer"`
	// Extension is whose build server it is (ADR 0133), and ExtensionKey what that calls it. Such a server is
	// on the private network and in no list.
	Extension    *uuid.UUID `json:"-"`
	ExtensionKey string     `json:"-"`
}

type Backup struct {
	ID            uuid.UUID  `json:"id"`
	ServiceID     uuid.UUID  `json:"serviceId"`
	EnvironmentID uuid.UUID  `json:"environmentId"`
	Kind          string     `json:"kind" enum:"logical,base,volume"`
	Trigger       string     `json:"trigger"`
	Status        string     `json:"status" enum:"pending,running,succeeded,failed"`
	StatusDetail  string     `json:"statusDetail"`
	Location      string     `json:"location"`
	SizeBytes     int64      `json:"sizeBytes"`
	SHA256        string     `json:"sha256"`
	CreatedAt     time.Time  `json:"createdAt"`
	FinishedAt    *time.Time `json:"finishedAt"`
	OffsiteKey    string     `json:"offsiteKey"`
	OffsiteStatus string     `json:"offsiteStatus" enum:"none,pending,uploaded,failed"`
	OffsiteDetail string     `json:"offsiteDetail"`
	OffsiteAt     *time.Time `json:"offsiteAt"`
	NodeID        *uuid.UUID `json:"nodeId"` // where the local file is
	VolumeID      *uuid.UUID `json:"volumeId,omitempty" description:"The volume it is of, for one of kind volume."`
	// A base backup's cluster: the image, data directory and WAL prefix it belongs to (empty on
	// backups taken before rebuilds existed: the database's current ones).
	PGImage   string `json:"-"`
	PGData    string `json:"-"`
	WALPrefix string `json:"-"`
}

type LogLine struct {
	Seq    int64     `json:"seq"`
	TS     time.Time `json:"ts"`
	Stream string    `json:"stream"`
	Level  string    `json:"level"` // read from the line (loglevel.go), not stored
	Line   string    `json:"line"`
}

// ---- settings --------------------------------------------------------------------------

func (s *Store) GetSetting(ctx context.Context, key string, v any) error {
	var raw []byte
	if err := s.db.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&raw); err != nil {
		return mapErr(err)
	}
	return json.Unmarshal(raw, v)
}

func (s *Store) SetSetting(ctx context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1,$2)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_at=now()`, key, raw)
	return err
}

// ---- users, sessions, tokens -----------------------------------------------------------

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

// CreateOwner creates the first user and their workspace in one transaction.
func (s *Store) CreateOwner(ctx context.Context, email, name, hash string) (*User, *Workspace, error) {
	u := &User{ID: ids.New(), Email: email, Name: name, CreatedAt: time.Now(), Admin: true}
	ws := &Workspace{ID: ids.New(), Name: "Personal", Slug: "personal", Role: "owner"}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrConflict
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id,email,name,password_hash,admin) VALUES ($1,$2,$3,$4,true)`, u.ID, email, name, hash); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO workspaces (id,name,slug) VALUES ($1,$2,$3)`, ws.ID, ws.Name, ws.Slug); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO workspace_members (workspace_id,user_id,role) VALUES ($1,$2,'owner')`, ws.ID, u.ID); err != nil {
			return err
		}
		// What is connected later is for the one workspace there is, until its administrator says otherwise.
		_, err := tx.Exec(ctx, `INSERT INTO github_access (workspace_id,account) VALUES ($1,$2)`, ws.ID, githubAll)
		return err
	})
	if err != nil {
		return nil, nil, mapErr(err)
	}
	return u, ws, nil
}

func (s *Store) UserByEmail(ctx context.Context, email string) (*User, error) {
	u := &User{}
	var avatar *time.Time
	err := s.db.QueryRow(ctx, `SELECT id,email,name,created_at,password_hash,totp_enabled_at IS NOT NULL,admin,disabled_at IS NOT NULL,avatar_updated_at,email_proven FROM users WHERE lower(email)=lower($1)`, email).
		Scan(&u.ID, &u.Email, &u.Name, &u.CreatedAt, &u.hash, &u.TwoStep, &u.Admin, &u.Disabled, &avatar, &u.proven)
	if avatar != nil {
		u.Avatar = userAvatarURL(u.ID, *avatar)
	}
	return u, mapErr(err)
}

func (s *Store) UserByID(ctx context.Context, id uuid.UUID) (*User, error) {
	u := &User{}
	var avatar *time.Time
	err := s.db.QueryRow(ctx, `SELECT id,email,name,created_at,password_hash,totp_enabled_at IS NOT NULL,admin,disabled_at IS NOT NULL,avatar_updated_at,email_proven FROM users WHERE id=$1`, id).
		Scan(&u.ID, &u.Email, &u.Name, &u.CreatedAt, &u.hash, &u.TwoStep, &u.Admin, &u.Disabled, &avatar, &u.proven)
	if avatar != nil {
		u.Avatar = userAvatarURL(u.ID, *avatar)
	}
	return u, mapErr(err)
}

func (s *Store) CreateSession(ctx context.Context, idHash []byte, userID uuid.UUID, expires time.Time, ua, ip string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO sessions (id_hash,user_id,expires_at,user_agent,ip) VALUES ($1,$2,$3,$4,$5)`,
		idHash, userID, expires, ua, ip)
	return err
}

// sessionStands reports whether the user is still signed in through the session, without using it. A
// nil idHash asks for any session that is there since before.
func (s *Store) sessionStands(ctx context.Context, userID uuid.UUID, idHash []byte, before time.Time) (bool, error) {
	var stands bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id AND u.disabled_at IS NULL
		WHERE s.user_id=$1 AND s.expires_at > now() AND CASE WHEN $2::bytea IS NULL THEN s.created_at <= $3 ELSE s.id_hash=$2 END)`,
		userID, idHash, before).Scan(&stands)
	return stands, err
}

const sessionTouchInterval = time.Minute

// SessionUser returns the user of a valid session and slides its expiry, never past maxAge
// from its creation. Expiry, maxAge, and disabled-user status are checked on every call;
// last_seen_at and the sliding expiry are written at most once per sessionTouchInterval.
func (s *Store) SessionUser(ctx context.Context, idHash []byte, ttl, maxAge time.Duration) (uuid.UUID, error) {
	var uid uuid.UUID
	var stale bool
	err := s.db.QueryRow(ctx, `SELECT s.user_id, s.last_seen_at <= now() - make_interval(secs => $3)
		FROM sessions s
		WHERE s.id_hash=$1 AND s.expires_at > now() AND s.created_at > now()-make_interval(secs => $2)
			AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id=s.user_id AND u.disabled_at IS NOT NULL)`,
		idHash, maxAge.Seconds(), sessionTouchInterval.Seconds()).Scan(&uid, &stale)
	if err != nil {
		return uuid.Nil, mapErr(err)
	}
	if stale {
		// A session started through a provider keeps its day (ADR 0065); a password session slides.
		_, _ = s.db.Exec(ctx, `UPDATE sessions SET last_seen_at=now(),
			expires_at=CASE WHEN sso THEN expires_at ELSE least(greatest(expires_at, now()+make_interval(secs => $2)), created_at+make_interval(secs => $3)) END
			WHERE id_hash=$1 AND last_seen_at <= now() - make_interval(secs => $4)
				AND expires_at > now() AND created_at > now()-make_interval(secs => $3)`,
			idHash, ttl.Seconds(), maxAge.Seconds(), sessionTouchInterval.Seconds())
	}
	return uid, nil
}

// DeleteExpiredSessions removes sessions that can no longer be used.
func (s *Store) DeleteExpiredSessions(ctx context.Context, maxAge time.Duration) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE expires_at < now() OR created_at < now()-make_interval(secs => $1)`, maxAge.Seconds())
	return err
}

func (s *Store) DeleteSession(ctx context.Context, idHash []byte) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE id_hash=$1`, idHash)
	return err
}

func (s *Store) CreateAPIToken(ctx context.Context, userID uuid.UUID, name string, hash []byte, prefix string) (uuid.UUID, error) {
	id := ids.New()
	_, err := s.db.Exec(ctx, `INSERT INTO api_tokens (id,user_id,name,token_hash,prefix) VALUES ($1,$2,$3,$4,$5)`, id, userID, name, hash, prefix)
	return id, err
}

// ---- workspaces & authorization --------------------------------------------------------

func (s *Store) UserWorkspaces(ctx context.Context, userID uuid.UUID) ([]Workspace, error) {
	rows, err := s.db.Query(ctx, `SELECT w.id,w.name,w.slug,m.role,w.logo_updated_at FROM workspaces w
		JOIN workspace_members m ON m.workspace_id=w.id WHERE m.user_id=$1 AND w.deleted_at IS NULL ORDER BY w.created_at`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Workspace, error) {
		var w Workspace
		var logo *time.Time
		err := r.Scan(&w.ID, &w.Name, &w.Slug, &w.Role, &logo)
		if logo != nil {
			w.Logo = fmt.Sprintf("/api/v1/workspaces/%s/logo?v=%d", w.ID, logo.UnixMilli())
		}
		return w, err
	})
}

// What a person may do is decided by these three alone, so a deactivated account has no role anywhere,
// also where no session is asked first: a protected domain, a stream already open (ADR 0073).

// ProjectRole returns the user's role on the project's workspace. In the system workspace, which has no
// members, an administrator of the installation is a viewer (ADR 0129).
func (s *Store) ProjectRole(ctx context.Context, userID, projectID uuid.UUID) (string, error) {
	var role string
	err := s.db.QueryRow(ctx, `SELECT coalesce(m.role, 'viewer') FROM projects p JOIN workspaces w ON w.id=p.workspace_id
		JOIN users u ON u.id=$2 AND u.disabled_at IS NULL
		LEFT JOIN workspace_members m ON m.workspace_id=p.workspace_id AND m.user_id=u.id
		WHERE p.id=$1 AND p.deleted_at IS NULL AND (m.role IS NOT NULL OR w.system AND u.admin)`, projectID, userID).Scan(&role)
	return role, mapErr(err)
}

// IsAdmin reports whether the user administers the installation (ADR 0042).
func (s *Store) IsAdmin(ctx context.Context, userID uuid.UUID) (bool, error) {
	var admin bool
	err := s.db.QueryRow(ctx, `SELECT admin AND disabled_at IS NULL FROM users WHERE id=$1`, userID).Scan(&admin)
	return admin, mapErr(err)
}

// WorkspaceRole returns the user's role on the workspace; in the system workspace as ProjectRole does.
func (s *Store) WorkspaceRole(ctx context.Context, userID, workspaceID uuid.UUID) (string, error) {
	var role string
	err := s.db.QueryRow(ctx, `SELECT coalesce(m.role, 'viewer') FROM workspaces w
		JOIN users u ON u.id=$2 AND u.disabled_at IS NULL
		LEFT JOIN workspace_members m ON m.workspace_id=w.id AND m.user_id=u.id
		WHERE w.id=$1 AND w.deleted_at IS NULL AND (m.role IS NOT NULL OR w.system AND u.admin)`, workspaceID, userID).Scan(&role)
	return role, mapErr(err)
}

// CreateWorkspace creates a workspace owned by the user (ADR 0042).
func (s *Store) CreateWorkspace(ctx context.Context, userID uuid.UUID, name string) (Workspace, error) {
	ws := Workspace{ID: ids.New(), Name: name, Slug: model.Slugify(name), Role: "owner"}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		slug, err := uniqueSlug(ctx, tx, `SELECT 1 FROM workspaces WHERE $1::uuid IS NOT NULL AND slug=$2`, ws.ID, ws.Slug)
		if err != nil {
			return err
		}
		ws.Slug = slug
		if _, err := tx.Exec(ctx, `INSERT INTO workspaces (id,name,slug) VALUES ($1,$2,$3)`, ws.ID, ws.Name, ws.Slug); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO workspace_members (workspace_id,user_id,role) VALUES ($1,$2,'owner')`, ws.ID, userID)
		return err
	})
	return ws, mapErr(err)
}

func (s *Store) RenameWorkspace(ctx context.Context, id uuid.UUID, name string) error {
	tag, err := s.db.Exec(ctx, `UPDATE workspaces SET name=$2, updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, id, name)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// SetWorkspaceLogo stores the workspace's logo, or removes it when data is nil.
func (s *Store) SetWorkspaceLogo(ctx context.Context, id uuid.UUID, data []byte, contentType string) error {
	var err error
	if data == nil {
		_, err = s.db.Exec(ctx, `UPDATE workspaces SET logo=NULL, logo_type=NULL, logo_updated_at=NULL WHERE id=$1`, id)
	} else {
		_, err = s.db.Exec(ctx, `UPDATE workspaces SET logo=$2, logo_type=$3, logo_updated_at=now() WHERE id=$1`, id, data, contentType)
	}
	return err
}

// WorkspaceLogo returns the workspace's logo and its content type; ErrNotFound without one.
func (s *Store) WorkspaceLogo(ctx context.Context, id uuid.UUID) ([]byte, string, error) {
	var data []byte
	var ct *string
	err := s.db.QueryRow(ctx, `SELECT logo,logo_type FROM workspaces WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&data, &ct)
	if err == nil && (data == nil || ct == nil) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", mapErr(err)
	}
	return data, *ct, nil
}

// DeleteWorkspace deletes a workspace without projects; a conflictError says why it cannot.
func (s *Store) DeleteWorkspace(ctx context.Context, id uuid.UUID) error {
	return mapErr(s.tx(ctx, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM projects WHERE workspace_id=$1 AND deleted_at IS NULL`, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return conflictError{fmt.Errorf("the workspace has %d project(s): move or delete them first", n)}
		}
		tag, err := tx.Exec(ctx, `UPDATE workspaces SET deleted_at=now(), updated_at=now() WHERE id=$1 AND deleted_at IS NULL AND NOT system`, id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	}))
}

// MoveProject moves a project to another workspace; nothing it runs changes (ADR 0042). None comes to the
// system workspace or leaves it.
func (s *Store) MoveProject(ctx context.Context, projectID, workspaceID uuid.UUID) error {
	tag, err := s.db.Exec(ctx, `UPDATE projects SET workspace_id=$2, updated_at=now() WHERE id=$1 AND deleted_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM workspaces w WHERE w.system AND w.id IN ($2, projects.workspace_id))`, projectID, workspaceID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return mapErr(err)
}

// ---- projects & environments ------------------------------------------------------------

const projectCols = `id,workspace_id,name,slug,description,created_at,updated_at,logo_updated_at,github_build_logs,railway_compat`

func scanProject(r pgx.Row) (Project, error) {
	var p Project
	var logo *time.Time
	err := r.Scan(&p.ID, &p.WorkspaceID, &p.Name, &p.Slug, &p.Description, &p.CreatedAt, &p.UpdatedAt, &logo, &p.GitHubBuildLogs, &p.RailwayCompat)
	if logo != nil {
		p.Logo = projectLogoURL(p.ID, *logo)
	}
	return p, mapErr(err)
}

func projectLogoURL(id uuid.UUID, at time.Time) string {
	return fmt.Sprintf("/api/v1/projects/%s/logo?v=%d", id, at.UnixMilli())
}

// SetProjectLogo stores the project's logo, or removes it when data is nil.
func (s *Store) SetProjectLogo(ctx context.Context, id uuid.UUID, data []byte, contentType string) error {
	var err error
	if data == nil {
		_, err = s.db.Exec(ctx, `UPDATE projects SET logo=NULL, logo_type=NULL, logo_updated_at=NULL WHERE id=$1`, id)
	} else {
		_, err = s.db.Exec(ctx, `UPDATE projects SET logo=$2, logo_type=$3, logo_updated_at=now() WHERE id=$1`, id, data, contentType)
	}
	return err
}

// userAvatarURL is a person's picture, versioned by its upload so a copy never goes stale.
func userAvatarURL(id uuid.UUID, at time.Time) string {
	return fmt.Sprintf("/api/v1/users/%s/avatar?v=%d", id, at.UnixMilli())
}

// SetUserAvatar stores a person's picture, or removes it when data is nil (ADR 0084).
func (s *Store) SetUserAvatar(ctx context.Context, id uuid.UUID, data []byte, contentType string) error {
	var err error
	if data == nil {
		_, err = s.db.Exec(ctx, `UPDATE users SET avatar=NULL, avatar_type=NULL, avatar_updated_at=NULL WHERE id=$1`, id)
	} else {
		_, err = s.db.Exec(ctx, `UPDATE users SET avatar=$2, avatar_type=$3, avatar_updated_at=now() WHERE id=$1`, id, data, contentType)
	}
	return err
}

// UserAvatar returns a person's picture and its content type; ErrNotFound without one.
func (s *Store) UserAvatar(ctx context.Context, id uuid.UUID) ([]byte, string, error) {
	var data []byte
	var ct *string
	err := s.db.QueryRow(ctx, `SELECT avatar,avatar_type FROM users WHERE id=$1`, id).Scan(&data, &ct)
	if err == nil && (data == nil || ct == nil) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", mapErr(err)
	}
	return data, *ct, nil
}

// ProjectLogo returns the project's logo and its content type; ErrNotFound without one.
func (s *Store) ProjectLogo(ctx context.Context, id uuid.UUID) ([]byte, string, error) {
	var data []byte
	var ct *string
	err := s.db.QueryRow(ctx, `SELECT logo,logo_type FROM projects WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&data, &ct)
	if err == nil && (data == nil || ct == nil) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", mapErr(err)
	}
	return data, *ct, nil
}

func (s *Store) ListProjects(ctx context.Context, userID uuid.UUID) ([]Project, error) {
	rows, err := s.db.Query(ctx, `SELECT p.id,p.workspace_id,p.name,p.slug,p.description,p.created_at,p.updated_at,p.logo_updated_at,p.github_build_logs,p.railway_compat FROM projects p
		JOIN workspace_members m ON m.workspace_id=p.workspace_id AND m.user_id=$1
		WHERE p.deleted_at IS NULL ORDER BY p.updated_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Project, error) { return scanProject(r) })
}

// FavoriteProjects returns the projects a user starred.
func (s *Store) FavoriteProjects(ctx context.Context, userID uuid.UUID) map[uuid.UUID]bool {
	out := map[uuid.UUID]bool{}
	rows, err := s.db.Query(ctx, `SELECT project_id FROM project_favorites WHERE user_id=$1`, userID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			out[id] = true
		}
	}
	return out
}

// SetFavorite stars or unstars a project for a user; doing it twice changes nothing.
func (s *Store) SetFavorite(ctx context.Context, userID, projectID uuid.UUID, on bool) error {
	q := `DELETE FROM project_favorites WHERE user_id=$1 AND project_id=$2`
	if on {
		q = `INSERT INTO project_favorites (user_id, project_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`
	}
	_, err := s.db.Exec(ctx, q, userID, projectID)
	return err
}

// ServicePreview is one service as the overview shows it inside its project's card.
type ServicePreview struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Template   string    `json:"template"`
	Icon       string    `json:"icon"`
	SourceType string    `json:"sourceType"`
	// Repo is a repository source's address, so the card shows its provider's mark (ADR 0044).
	Repo string `json:"repo,omitempty"`
	// Image is what a service made from an image runs, for that image's logo.
	Image string `json:"image,omitempty"`
	// State is how it is in the environment the project opens with, else in the first that has it.
	State ServiceState `json:"state"`
	// Status is the state as a deployment's status, for apps from before State.
	Status  string     `json:"status"`
	Trigger string     `json:"trigger,omitempty"`
	At      *time.Time `json:"at,omitempty"`
	// Where it stands on the project's canvas: the card draws the project as its canvas has it.
	CanvasX float64 `json:"canvasX"`
	CanvasY float64 `json:"canvasY"`
	// Volume says that it keeps data on a volume, its own or another service's, which hangs under its card.
	Volume  bool            `json:"volume"`
	Volumes []VolumePreview `json:"volumes,omitempty" description:"The volumes that belong to it in every environment, so that Search finds them by name."`
}

// VolumePreview is a volume of a service in the projects list.
type VolumePreview struct {
	ID            uuid.UUID `json:"id"`
	Name          string    `json:"name"`
	EnvironmentID uuid.UUID `json:"environmentId"`
}

// ProjectPreviews returns, per project, its services as its card draws them; withStates says how each is.
func (s *Store) ProjectPreviews(ctx context.Context) map[uuid.UUID][]ServicePreview {
	out := map[uuid.UUID][]ServicePreview{}
	rows, err := s.db.Query(ctx, `SELECT sv.project_id, sv.id, sv.name, sv.kind, sv.template, sv.icon,
		coalesce(src.type, ''), coalesce(src.repo, ''), coalesce(src.image, ''),
		sv.canvas_x, sv.canvas_y,
		coalesce((SELECT json_agg(json_build_object('id', v.id, 'name', v.name, 'environmentId', v.environment_id) ORDER BY v.created_at)
			FROM volumes v WHERE v.service_id=sv.id AND v.deleted_at IS NULL), '[]'),
		EXISTS (SELECT 1 FROM volume_mounts m JOIN volumes v ON v.id=m.volume_id AND v.deleted_at IS NULL WHERE m.service_id=sv.id)
		FROM services sv
		LEFT JOIN LATERAL (SELECT si.config->'source'->>'type' AS type, si.config->'source'->>'repo' AS repo, si.config->'source'->>'image' AS image
			FROM service_instances si JOIN environments e ON e.id=si.environment_id WHERE si.service_id=sv.id ORDER BY e.created_at LIMIT 1) src ON true
		WHERE sv.deleted_at IS NULL ORDER BY sv.created_at`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var p ServicePreview
		if rows.Scan(&id, &p.ID, &p.Name, &p.Kind, &p.Template, &p.Icon, &p.SourceType, &p.Repo, &p.Image, &p.CanvasX, &p.CanvasY, &p.Volumes, &p.Volume) == nil {
			p.Volume = p.Volume || len(p.Volumes) > 0
			out[id] = append(out[id], p)
		}
	}
	return out
}

// EnvironmentSummary is one environment of a project on the projects page: how many services it has
// and how they are (ADR 0101).
type EnvironmentSummary struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Services  int       `json:"services"`
	Running   int       `json:"running" description:"Services that serve, a scheduled, idle or sleeping one included."`
	Deploying int       `json:"deploying"`
	Failing   int       `json:"failing" description:"Services that are down. One whose newest deployment failed while the one before it serves is not."`
	// LastFailed counts the services that serve although their newest deployment failed.
	LastFailed int  `json:"lastFailed"`
	Preview    bool `json:"preview,omitempty" description:"A pull request's preview: listed, never counted for its project."`
}

// ProjectEnvironments lists every live environment of every project, oldest first, still without
// their services' states.
func (s *Store) ProjectEnvironments(ctx context.Context) map[uuid.UUID][]EnvironmentSummary {
	out := map[uuid.UUID][]EnvironmentSummary{}
	rows, err := s.db.Query(ctx, `SELECT e.project_id, e.id, e.name, EXISTS (SELECT 1 FROM previews p WHERE p.environment_id=e.id)
		FROM environments e WHERE e.deleted_at IS NULL ORDER BY e.created_at`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var pid uuid.UUID
		var e EnvironmentSummary
		if rows.Scan(&pid, &e.ID, &e.Name, &e.Preview) == nil {
			out[pid] = append(out[pid], e)
		}
	}
	return out
}

func (s *Store) GetProject(ctx context.Context, id uuid.UUID) (Project, error) {
	return scanProject(s.db.QueryRow(ctx, `SELECT `+projectCols+` FROM projects WHERE id=$1 AND deleted_at IS NULL`, id))
}

// CreateProject creates a project with a "production" environment.
func (s *Store) CreateProject(ctx context.Context, workspaceID uuid.UUID, name, description string) (Project, Environment, error) {
	p := Project{ID: ids.New(), WorkspaceID: workspaceID, Name: name, Slug: model.Slugify(name), Description: description}
	env := Environment{ID: ids.New(), ProjectID: p.ID, Name: "production", Slug: "production"}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// Unique across the installation, not only the workspace: generated domains are made of it (ADR 0042).
		slug, err := uniqueSlug(ctx, tx, `SELECT 1 FROM projects WHERE $1::uuid IS NOT NULL AND slug=$2 AND deleted_at IS NULL`, workspaceID, p.Slug)
		if err != nil {
			return err
		}
		p.Slug = slug
		if err := tx.QueryRow(ctx, `INSERT INTO projects (id,workspace_id,name,slug,description) VALUES ($1,$2,$3,$4,$5)
			RETURNING created_at,updated_at`, p.ID, workspaceID, name, p.Slug, description).Scan(&p.CreatedAt, &p.UpdatedAt); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO environments (id,project_id,name,slug) VALUES ($1,$2,$3,$4) RETURNING created_at`,
			env.ID, p.ID, env.Name, env.Slug).Scan(&env.CreatedAt)
	})
	return p, env, mapErr(err)
}

func uniqueSlug(ctx context.Context, tx pgx.Tx, query string, scope uuid.UUID, base string) (string, error) {
	slug := base
	for i := 2; i < 1000; i++ {
		var one int
		err := tx.QueryRow(ctx, query, scope, slug).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return slug, nil
		}
		if err != nil {
			return "", err
		}
		slug = fmt.Sprintf("%s-%d", base, i)
	}
	return "", ErrConflict
}

// SetProjectRailwayCompat gives a project Railway's names, when it is imported from Railway (ADR 0068).
func (s *Store) SetProjectRailwayCompat(ctx context.Context, id uuid.UUID, on bool) error {
	_, err := s.db.Exec(ctx, `UPDATE projects SET railway_compat=$2, updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, id, on)
	return err
}

// RailwayCompatProjects are the projects with Railway compatibility on (ADR 0068).
func (s *Store) RailwayCompatProjects(ctx context.Context) (map[uuid.UUID]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT id FROM projects WHERE railway_compat AND deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]bool{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// SetProjectGitHubBuildLogs turns showing failed builds' logs on GitHub on or off (ADR 0064).
func (s *Store) SetProjectGitHubBuildLogs(ctx context.Context, id uuid.UUID, on bool) error {
	_, err := s.db.Exec(ctx, `UPDATE projects SET github_build_logs=$2, updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, id, on)
	return err
}

// DeploymentGitHub is the GitHub deployment and check run a deployment reports to (ADR 0064).
func (s *Store) DeploymentGitHub(ctx context.Context, id uuid.UUID) (deployment, checkRun int64, err error) {
	var d, c *int64
	err = s.db.QueryRow(ctx, `SELECT github_deployment_id, github_check_run_id FROM deployments WHERE id=$1`, id).Scan(&d, &c)
	if d != nil {
		deployment = *d
	}
	if c != nil {
		checkRun = *c
	}
	return deployment, checkRun, mapErr(err)
}

// SetDeploymentGitHub records the GitHub deployment and check run of a deployment; zero keeps one.
func (s *Store) SetDeploymentGitHub(ctx context.Context, id uuid.UUID, deployment, checkRun int64) error {
	_, err := s.db.Exec(ctx, `UPDATE deployments SET github_deployment_id=coalesce(nullif($2,0),github_deployment_id),
		github_check_run_id=coalesce(nullif($3,0),github_check_run_id) WHERE id=$1`, id, deployment, checkRun)
	return err
}

// GitHubDeploymentsOf are an environment's newest deployment of each service with a GitHub
// deployment, to mark inactive when the environment goes (ADR 0064).
func (s *Store) GitHubDeploymentsOf(ctx context.Context, envID uuid.UUID) ([]Deployment, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (service_id) `+deploymentCols+` FROM deployments
		WHERE environment_id=$1 AND github_deployment_id IS NOT NULL ORDER BY service_id, created_at DESC`, envID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Deployment, error) { return scanDeployment(r) })
}

// LastLogLines are the last n lines of a deployment's log, oldest first.
func (s *Store) LastLogLines(ctx context.Context, deploymentID uuid.UUID, n int) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT line FROM (SELECT seq,line FROM deployment_logs WHERE deployment_id=$1
		ORDER BY seq DESC LIMIT $2) t ORDER BY seq`, deploymentID, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) UpdateProject(ctx context.Context, id uuid.UUID, name, description string) error {
	_, err := s.db.Exec(ctx, `UPDATE projects SET name=$2, description=$3, updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, id, name, description)
	return err
}

// projectWorkspace is the workspace of a project, deleted or not; nil when there is no such project.
func (s *Store) projectWorkspace(ctx context.Context, id uuid.UUID) *uuid.UUID {
	var ws uuid.UUID
	if s.db.QueryRow(ctx, `SELECT workspace_id FROM projects WHERE id=$1`, id).Scan(&ws) != nil {
		return nil
	}
	return &ws
}

func (s *Store) SoftDeleteProject(ctx context.Context, id uuid.UUID, d *deletion) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := holdReferences(ctx, tx, id); err != nil {
			return err
		}
		by, err := d.record(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE services SET deleted_at=now(), deletion_id=$2 WHERE project_id=$1 AND deleted_at IS NULL`, id, by); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE volumes SET deleted_at=now(), deletion_id=$2 WHERE project_id=$1 AND deleted_at IS NULL`, id, by); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE deployments d SET status='removed', finished_at=now(), updated_at=now()
			FROM services s WHERE d.service_id=s.id AND s.project_id=$1 AND d.status = ANY($2)`, id, retiredOnDeleteStatuses()); err != nil {
			return err
		}
		// Domains and public TCP ports belong to running services: a deleted project releases
		// them, so they can be used again (for example by the same project imported again).
		if _, err := tx.Exec(ctx, `DELETE FROM domains WHERE service_id IN (SELECT id FROM services WHERE project_id=$1)`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM tcp_proxies WHERE service_id IN (SELECT id FROM services WHERE project_id=$1)`, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE projects SET deleted_at=now(), deletion_id=$2 WHERE id=$1`, id, by)
		return err
	})
}

func (s *Store) ListEnvironments(ctx context.Context, projectID uuid.UUID) ([]Environment, error) {
	rows, err := s.db.Query(ctx, `SELECT e.id,e.project_id,e.name,e.slug,e.created_at,p.repo,p.number,p.title,p.url,p.head_ref
		FROM environments e LEFT JOIN previews p ON p.environment_id=e.id
		WHERE e.project_id=$1 AND e.deleted_at IS NULL ORDER BY e.created_at`, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Environment, error) {
		var e Environment
		var repo, title, url, head *string
		var number *int
		if err := r.Scan(&e.ID, &e.ProjectID, &e.Name, &e.Slug, &e.CreatedAt, &repo, &number, &title, &url, &head); err != nil {
			return e, err
		}
		if repo != nil && number != nil {
			e.Preview = &EnvironmentPreview{Repo: *repo, Number: *number, Title: *title, URL: *url, HeadRef: *head}
		}
		return e, nil
	})
}

func (s *Store) GetEnvironment(ctx context.Context, id uuid.UUID) (Environment, error) {
	var e Environment
	err := s.db.QueryRow(ctx, `SELECT id,project_id,name,slug,created_at FROM environments WHERE id=$1 AND deleted_at IS NULL`, id).
		Scan(&e.ID, &e.ProjectID, &e.Name, &e.Slug, &e.CreatedAt)
	return e, mapErr(err)
}

// mayBeOpen says of the instance si whether its copy in a new environment may get a domain by itself: it has
// one, or it could still get one. One that ran without stays inside there too, and so does one whose domain
// a person removed.
const mayBeOpen = `(EXISTS (SELECT 1 FROM domains d WHERE d.service_id=si.service_id AND d.environment_id=si.environment_id AND NOT d.unasked)
	OR si.auto_domain AND NOT EXISTS (SELECT 1 FROM deployments dep WHERE dep.service_id=si.service_id AND dep.environment_id=si.environment_id AND dep.live_at IS NOT NULL))`

// CreateEnvironment creates an environment and copies every service's config, variables
// and volume definitions from the source environment (data is not copied).
func (s *Store) CreateEnvironment(ctx context.Context, projectID uuid.UUID, name string, from *uuid.UUID) (Environment, error) {
	env := Environment{ID: ids.New(), ProjectID: projectID, Name: name, Slug: model.Slugify(name)}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if err := holdReferences(ctx, tx, projectID); err != nil {
			return err
		}
		slug, err := uniqueSlug(ctx, tx, `SELECT 1 FROM environments WHERE project_id=$1 AND slug=$2 AND deleted_at IS NULL`, projectID, env.Slug)
		if err != nil {
			return err
		}
		env.Slug = slug
		if err := tx.QueryRow(ctx, `INSERT INTO environments (id,project_id,name,slug) VALUES ($1,$2,$3,$4) RETURNING created_at`,
			env.ID, projectID, name, env.Slug).Scan(&env.CreatedAt); err != nil {
			return err
		}
		if from == nil {
			// Every service exists in every environment; without a source environment it
			// starts unconfigured (no source), like a new service.
			_, err := tx.Exec(ctx, `INSERT INTO service_instances (id,service_id,environment_id,config,auto_domain)
				SELECT gen_random_uuid(), s.id, $2, '{}'::jsonb, COALESCE((SELECT bool_and(`+mayBeOpen+`) FROM service_instances si WHERE si.service_id=s.id), true)
				FROM services s WHERE s.project_id=$1 AND s.deleted_at IS NULL AND s.standby_of IS NULL`, projectID, env.ID)
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO service_instances (id,service_id,environment_id,config,auto_domain)
			SELECT gen_random_uuid(), si.service_id, $2, si.config, `+mayBeOpen+` FROM service_instances si
			JOIN services s ON s.id=si.service_id AND s.deleted_at IS NULL AND s.standby_of IS NULL WHERE si.environment_id=$1`, *from, env.ID); err != nil {
			return err
		}
		// Values are encrypted bound to their row id: re-encrypt each copy for its new id (a
		// plain copy of the ciphertext could never be decrypted).
		// A standby belongs to its environment only (ADR 0032): neither it nor its variables are copied.
		// A sealed variable stays where it was set (ADR 0051): a copy, and a pull request's preview
		// above all, runs code its value was not meant for.
		rows, err := tx.Query(ctx, `SELECT id, project_id, service_id, key, value_enc FROM variables WHERE environment_id=$1 AND NOT sealed
			AND (service_id IS NULL OR service_id NOT IN (SELECT id FROM services WHERE standby_of IS NOT NULL))`, *from)
		if err != nil {
			return err
		}
		type copied struct {
			project uuid.UUID
			service *uuid.UUID
			key     string
			value   []byte
		}
		var vars []copied
		for rows.Next() {
			var id uuid.UUID
			var c copied
			var enc []byte
			if err := rows.Scan(&id, &c.project, &c.service, &c.key, &enc); err != nil {
				rows.Close()
				return err
			}
			pt, err := s.box.Open(enc, id[:])
			if err != nil {
				rows.Close()
				return fmt.Errorf("copy variable %s: %w", c.key, err)
			}
			c.value = pt
			vars = append(vars, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, c := range vars {
			vid := ids.New()
			if _, err := tx.Exec(ctx, `INSERT INTO variables (id,project_id,environment_id,service_id,key,value_enc) VALUES ($1,$2,$3,$4,$5,$6)`,
				vid, c.project, env.ID, c.service, c.key, s.box.Seal(c.value, vid[:])); err != nil {
				return err
			}
		}
		// A shared volume is shared in the copy too, by the same services.
		_, err = tx.Exec(ctx, `WITH copied AS (
				SELECT id, gen_random_uuid() AS new_id, project_id, service_id, name, mount_path FROM volumes WHERE environment_id=$1 AND deleted_at IS NULL
				AND (service_id IS NULL OR service_id NOT IN (SELECT id FROM services WHERE standby_of IS NOT NULL))
			), made AS (
				INSERT INTO volumes (id,project_id,environment_id,service_id,name,mount_path)
				SELECT new_id, project_id, $2, service_id, name, mount_path FROM copied
			)
			INSERT INTO volume_mounts (volume_id,service_id,mount_path,created_at)
			SELECT c.new_id, m.service_id, m.mount_path, m.created_at FROM copied c JOIN volume_mounts m ON m.volume_id=c.id
			JOIN services s ON s.id=m.service_id AND s.deleted_at IS NULL`, *from, env.ID) // a deleted one is not in the copy
		return err
	})
	return env, mapErr(err)
}

// RenameEnvironment gives an environment a new name. The slug is an identifier (generated
// domains, CLI --env, links), so it changes only with reslug, which the importer uses on a fresh
// project whose main environment is not called production and that nothing refers to yet.
func (s *Store) RenameEnvironment(ctx context.Context, id uuid.UUID, name string, reslug bool) (Environment, error) {
	var env Environment
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var projectID uuid.UUID
		var slug string
		if err := tx.QueryRow(ctx, `SELECT project_id, slug FROM environments WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&projectID, &slug); err != nil {
			return err
		}
		if want := model.Slugify(name); reslug && want != slug {
			var err error
			if slug, err = uniqueSlug(ctx, tx, `SELECT 1 FROM environments WHERE project_id=$1 AND slug=$2 AND deleted_at IS NULL`, projectID, want); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, `UPDATE environments SET name=$2, slug=$3 WHERE id=$1 RETURNING id,project_id,name,slug,created_at`,
			id, name, slug).Scan(&env.ID, &env.ProjectID, &env.Name, &env.Slug, &env.CreatedAt)
	})
	return env, mapErr(err)
}

// RemoveInstance takes a service out of one environment, as on Railway where a service may live
// in some environments only: its instance, variables, volume, domains and TCP proxies there go.
// Only for instances that were never deployed (the importer uses it on fresh projects).
func (s *Store) RemoveInstance(ctx context.Context, serviceID, envID uuid.UUID) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var deployed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM deployments WHERE service_id=$1 AND environment_id=$2)`,
			serviceID, envID).Scan(&deployed); err != nil {
			return err
		}
		if deployed {
			return ErrConflict
		}
		if err := s.holdUnshared(within(ctx, tx), `v.service_id=$1 AND v.environment_id=$2`, serviceID, envID); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM variables WHERE service_id=$1 AND environment_id=$2`,
			`DELETE FROM volume_mounts m USING volumes v WHERE v.id=m.volume_id AND m.service_id=$1 AND v.environment_id=$2`,
			`DELETE FROM volumes WHERE service_id=$1 AND environment_id=$2`,
			`DELETE FROM domains WHERE service_id=$1 AND environment_id=$2`,
			`DELETE FROM tcp_proxies WHERE service_id=$1 AND environment_id=$2`,
			`DELETE FROM service_instances WHERE service_id=$1 AND environment_id=$2`,
		} {
			if _, err := tx.Exec(ctx, q, serviceID, envID); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---- services -----------------------------------------------------------------------

const serviceCols = `id,project_id,name,slug,kind,template,icon,canvas_x,canvas_y,created_at,standby_of,restored_from,restoring_to`

func scanService(r pgx.Row) (Service, error) {
	var sv Service
	err := r.Scan(&sv.ID, &sv.ProjectID, &sv.Name, &sv.Slug, &sv.Kind, &sv.Template, &sv.Icon, &sv.CanvasX, &sv.CanvasY, &sv.CreatedAt, &sv.StandbyOf, &sv.RestoredFrom, &sv.RestoringTo)
	sv.Database = databaseSupport(sv.Template, sv.StandbyOf != nil)
	return sv, mapErr(err)
}

// AddressedService is a service that has a stable private address in an environment (ADR 0028).
type AddressedService struct {
	Service
	EnvironmentID uuid.UUID
	Aliases       []string // its extra names (networking.aliases)
	ownAddress    bool     // see addressName
}

// AddressedServices are the services of the environments that have an address: every app and
// database that is not deleted, from the moment it is created. Its name resolves before its first
// container starts and while nothing runs (between an old container stopping and the next
// starting, or stopped by hand): connecting is refused at once, and no resolver ever caches "no
// such host" for it, which an app started beside a new database would otherwise do.
func (s *Store) AddressedServices(ctx context.Context, envIDs []uuid.UUID) ([]AddressedService, error) {
	rows, err := s.db.Query(ctx, `SELECT `+prefixCols("s.", serviceCols)+`, s.own_address, i.environment_id, i.config FROM services s
		JOIN service_instances i ON i.service_id = s.id
		WHERE i.environment_id = ANY($1) AND s.deleted_at IS NULL AND s.kind IN ('app','database')
		ORDER BY s.slug`, envIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AddressedService
	for rows.Next() {
		var a AddressedService
		var raw []byte
		if err := rows.Scan(&a.ID, &a.ProjectID, &a.Name, &a.Slug, &a.Kind, &a.Template, &a.Icon, &a.CanvasX, &a.CanvasY, &a.CreatedAt,
			&a.StandbyOf, &a.RestoredFrom, &a.RestoringTo, &a.ownAddress, &a.EnvironmentID, &raw); err != nil {
			return nil, err
		}
		var cfg model.ServiceConfig
		if err := json.Unmarshal(raw, &cfg); err == nil {
			a.Aliases = cfg.Networking.Aliases
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// prefixCols qualifies a column list with a table alias.
func prefixCols(prefix, cols string) string {
	parts := strings.Split(cols, ",")
	for i, c := range parts {
		parts[i] = prefix + strings.TrimSpace(c)
	}
	return strings.Join(parts, ",")
}

func (s *Store) ListServices(ctx context.Context, projectID uuid.UUID) ([]Service, error) {
	return listServices(ctx, s.db, projectID)
}

// listServices reads a project's services, in a transaction or outside of one. lock is what follows the
// query: FOR NO KEY UPDATE.
func listServices(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, projectID uuid.UUID) ([]Service, error) {
	rows, err := db.Query(ctx, `SELECT `+serviceCols+` FROM services WHERE project_id=$1 AND deleted_at IS NULL ORDER BY created_at, id`, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Service, error) { return scanService(r) })
}

func (s *Store) GetService(ctx context.Context, id uuid.UUID) (Service, error) {
	return scanService(s.db.QueryRow(ctx, `SELECT `+serviceCols+` FROM services WHERE id=$1 AND deleted_at IS NULL`, id))
}

func (s *Store) ServicesByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Service, error) {
	out := make(map[uuid.UUID]Service, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT `+serviceCols+` FROM services WHERE id = ANY($1) AND deleted_at IS NULL`, ids)
	if err != nil {
		return nil, err
	}
	svcs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Service, error) { return scanService(r) })
	if err != nil {
		return nil, err
	}
	for _, sv := range svcs {
		out[sv.ID] = sv
	}
	return out, nil
}

// NewService describes a service to create, with its config for every environment.
type NewService struct {
	ProjectID uuid.UUID
	Name      string
	Kind      string
	Template  string
	Icon      string
	CanvasX   float64
	CanvasY   float64
	// Placed says CanvasX and CanvasY were chosen (a layout's top-left card is at 0,0); without it
	// a card at 0,0 goes to the next free spot.
	Placed bool
	// Slug is the planned slug (a Compose service's name), still made unique in the project;
	// without it the slug comes from Name.
	Slug   string
	Config model.ServiceConfig
	// Variables are created as service variables in every environment.
	Variables map[string]string
	// Volume is created in every environment when set; MoreVolumes are further mount paths (a
	// Compose service with several volumes).
	VolumeMount string
	MoreVolumes []string
	// Private keeps it without a domain when it turns out to answer HTTP (autoDomain): what it came with
	// says which services have one.
	Private bool
	// StandbyOf makes the service a standby of that database (ADR 0032).
	StandbyOf *uuid.UUID
	// RestoredFrom is the database whose data it is made with.
	RestoredFrom *uuid.UUID
	// RestoringTo and RestoringIn say that this data is still to come: the moment it is of, and the
	// environment it comes in.
	RestoringTo *time.Time
	RestoringIn *uuid.UUID
}

// CreateService creates the service, an instance per environment, its variables and volume.
func (s *Store) CreateService(ctx context.Context, ns NewService) (Service, error) {
	sv := Service{ID: ids.New(), ProjectID: ns.ProjectID, Name: ns.Name, Slug: ns.Slug,
		Kind: ns.Kind, Template: ns.Template, Icon: ns.Icon, CanvasX: ns.CanvasX, CanvasY: ns.CanvasY, StandbyOf: ns.StandbyOf, RestoredFrom: ns.RestoredFrom, RestoringTo: ns.RestoringTo,
		Database: databaseSupport(ns.Template, ns.StandbyOf != nil)}
	if sv.Slug == "" {
		sv.Slug = model.Slugify(ns.Name)
	}
	if ns.VolumeMount != "" {
		ns.Config = withVolumeBackups(ns.Config, ns.Kind) // ADR 0035
	}
	cfg, err := json.Marshal(ns.Config)
	if err != nil {
		return sv, err
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := holdReferences(ctx, tx, ns.ProjectID); err != nil {
			return err
		}
		slug, err := uniqueSlug(ctx, tx, `SELECT 1 FROM services WHERE project_id=$1 AND slug=$2 AND deleted_at IS NULL`, ns.ProjectID, sv.Slug)
		if err != nil {
			return err
		}
		sv.Slug = slug
		others, err := listServices(ctx, tx, ns.ProjectID)
		if err != nil {
			return err
		}
		if sv.Name, err = freeServiceName(ctx, tx, ns.ProjectID, sv.Name); err != nil {
			return err
		}
		if sv.CanvasX == 0 && sv.CanvasY == 0 && !ns.Placed {
			// Beside the database it was made from, or the first free place.
			rows, err := tx.Query(ctx, `SELECT canvas_x, canvas_y, id = $2 OR id = $3 FROM services WHERE project_id=$1 AND deleted_at IS NULL`, ns.ProjectID, ns.RestoredFrom, ns.StandbyOf)
			if err != nil {
				return err
			}
			var taken [][2]float64
			var near *[2]float64
			var at [2]float64
			var origin *bool
			if _, err := pgx.ForEachRow(rows, []any{&at[0], &at[1], &origin}, func() error {
				taken = append(taken, at)
				if origin != nil && *origin {
					near = &[2]float64{at[0], at[1]}
				}
				return nil
			}); err != nil {
				return err
			}
			at = freePlace(taken, near)
			sv.CanvasX, sv.CanvasY = at[0], at[1]
		}
		if err := tx.QueryRow(ctx, `INSERT INTO services (id,project_id,name,slug,kind,template,icon,canvas_x,canvas_y)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING created_at`,
			sv.ID, sv.ProjectID, sv.Name, sv.Slug, sv.Kind, sv.Template, sv.Icon, sv.CanvasX, sv.CanvasY).Scan(&sv.CreatedAt); err != nil {
			return err
		}
		if err := s.followNames(ctx, tx, ns.ProjectID, others, append(slices.Clone(others), sv), time.Time{}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE services SET standby_of=$2, restored_from=$3, restoring_to=$4, restoring_in=$5 WHERE id=$1`, sv.ID, ns.StandbyOf, ns.RestoredFrom, ns.RestoringTo, ns.RestoringIn); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM environments WHERE project_id=$1 AND deleted_at IS NULL`, ns.ProjectID)
		if err != nil {
			return err
		}
		envIDs, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, envID := range envIDs {
			if _, err := tx.Exec(ctx, `INSERT INTO service_instances (id,service_id,environment_id,config,auto_domain) VALUES ($1,$2,$3,$4,$5)`,
				ids.New(), sv.ID, envID, cfg, !ns.Private); err != nil {
				return err
			}
			for k, v := range ns.Variables {
				vid := ids.New()
				if _, err := tx.Exec(ctx, `INSERT INTO variables (id,project_id,environment_id,service_id,key,value_enc) VALUES ($1,$2,$3,$4,$5,$6)`,
					vid, ns.ProjectID, envID, sv.ID, k, s.box.Seal([]byte(v), vid[:])); err != nil {
					return err
				}
			}
			if ns.VolumeMount != "" {
				if _, err := tx.Exec(ctx, `INSERT INTO volumes (id,project_id,environment_id,service_id,name,mount_path) VALUES ($1,$2,$3,$4,$5,$6)`,
					ids.New(), ns.ProjectID, envID, sv.ID, sv.Slug+"-volume", ns.VolumeMount); err != nil {
					return err
				}
				for i, mp := range ns.MoreVolumes {
					if _, err := tx.Exec(ctx, `INSERT INTO volumes (id,project_id,environment_id,service_id,name,mount_path) VALUES ($1,$2,$3,$4,$5,$6)`,
						ids.New(), ns.ProjectID, envID, sv.ID, fmt.Sprintf("%s-volume-%d", sv.Slug, i+2), mp); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	return sv, mapErr(err)
}

// UpdateService changes what it is given; with another name, what leads to the service follows it.
func (s *Store) UpdateService(ctx context.Context, id uuid.UUID, name string, icon *string, x, y *float64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if name != "" {
			if err := s.followName(ctx, tx, id, name); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE services SET name=coalesce(nullif($2,''),name), icon=coalesce($3,icon),
			canvas_x=coalesce($4,canvas_x), canvas_y=coalesce($5,canvas_y), updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, id, name, icon, x, y)
		return err
	})
}

// SoftDeleteService marks the service deleted and stops its deployments. Volumes are kept
// (soft-deleted) until the purge job removes them after the grace period. While another service uses one of
// them it is refused (conflictError). What it uses itself of others is kept in mind, for when it is put back.
func (s *Store) SoftDeleteService(ctx context.Context, id uuid.UUID, d *deletion) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		// Before its deployments: whoever renames a service holds them in turn.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM projects WHERE id=(SELECT project_id FROM services WHERE id=$1) FOR NO KEY UPDATE`, id); err != nil {
			return err
		}
		by, err := d.record(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE deployments SET status='removed', finished_at=now(), updated_at=now()
			WHERE service_id=$1 AND status = ANY($2)`, id, retiredOnDeleteStatuses()); err != nil {
			return err
		}
		if err := s.holdUnshared(within(ctx, tx), `v.service_id=$1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE volumes SET deleted_at=now(), deletion_id=$2 WHERE service_id=$1 AND deleted_at IS NULL`, id, by); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM domains WHERE service_id=$1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM tcp_proxies WHERE service_id=$1`, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE services SET deleted_at=now(), deletion_id=$2 WHERE id=$1`, id, by)
		return err
	})
}

func (s *Store) GetInstance(ctx context.Context, serviceID, envID uuid.UUID) (ServiceInstance, error) {
	var si ServiceInstance
	var raw []byte
	err := s.db.QueryRow(ctx, `SELECT id,service_id,environment_id,config,node_id FROM service_instances WHERE service_id=$1 AND environment_id=$2`,
		serviceID, envID).Scan(&si.ID, &si.ServiceID, &si.EnvironmentID, &raw, &si.NodeID)
	if err != nil {
		return si, mapErr(err)
	}
	return si, json.Unmarshal(raw, &si.Config)
}

func (s *Store) UpdateInstanceConfig(ctx context.Context, serviceID, envID uuid.UUID, cfg model.ServiceConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	tag, err := s.db.Exec(ctx, `UPDATE service_instances SET config=$3, updated_at=now() WHERE service_id=$1 AND environment_id=$2`, serviceID, envID, raw)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// ChangeInstanceConfig changes some of a service's settings and leaves the rest as they are at that
// moment: it reads, changes and saves them in one go, so that two changes at once both stay. It
// returns the settings as saved; an error from change saves nothing.
func (s *Store) ChangeInstanceConfig(ctx context.Context, serviceID, envID uuid.UUID, change func(*model.ServiceConfig) error) (model.ServiceConfig, error) {
	var cfg model.ServiceConfig
	err := s.tx(ctx, func(tx pgx.Tx) (err error) {
		cfg, err = changeInstanceConfig(ctx, tx, serviceID, envID, change)
		return err
	})
	return cfg, err
}

// changeInstanceConfig is ChangeInstanceConfig as one part of a transaction.
func changeInstanceConfig(ctx context.Context, tx pgx.Tx, serviceID, envID uuid.UUID, change func(*model.ServiceConfig) error) (model.ServiceConfig, error) {
	var cfg model.ServiceConfig
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT config FROM service_instances WHERE service_id=$1 AND environment_id=$2 FOR UPDATE`, serviceID, envID).Scan(&raw); err != nil {
		return cfg, mapErr(err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, err
	}
	before, err := json.Marshal(cfg)
	if err != nil {
		return cfg, err
	}
	if err := change(&cfg); err != nil {
		return cfg, err
	}
	next, err := json.Marshal(cfg)
	if err != nil || bytes.Equal(before, next) {
		return cfg, err
	}
	_, err = tx.Exec(ctx, `UPDATE service_instances SET config=$3, updated_at=now() WHERE service_id=$1 AND environment_id=$2`, serviceID, envID, next)
	return cfg, err
}

func (s *Store) SetInstanceNode(ctx context.Context, serviceID, envID, nodeID uuid.UUID) error {
	_, err := s.db.Exec(ctx, `UPDATE service_instances SET node_id=$3 WHERE service_id=$1 AND environment_id=$2`, serviceID, envID, nodeID)
	return err
}

// ---- variables ----------------------------------------------------------------------

// ListVariables returns decrypted variables of an environment: shared ones (serviceID nil)
// and, if serviceID is set, that service's.
func (s *Store) ListVariables(ctx context.Context, envID uuid.UUID, serviceID *uuid.UUID, all bool) ([]Variable, error) {
	where := `WHERE environment_id=$1`
	args := []any{envID}
	switch {
	case all:
	case serviceID == nil:
		where += ` AND service_id IS NULL`
	default:
		where += ` AND service_id=$2`
		args = append(args, *serviceID)
	}
	return s.listVariables(ctx, s.db, where+` ORDER BY key`, args...)
}

// listVariables reads variables, in a transaction or outside of one. rest is the query from its WHERE on.
func (s *Store) listVariables(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, rest string, args ...any) ([]Variable, error) {
	rows, err := db.Query(ctx, `SELECT id,environment_id,service_id,key,value_enc,sealed,updated_at FROM variables `+rest, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Variable, error) {
		var v Variable
		var enc []byte
		if err := r.Scan(&v.ID, &v.EnvironmentID, &v.ServiceID, &v.Key, &enc, &v.Sealed, &v.UpdatedAt); err != nil {
			return v, err
		}
		pt, err := s.box.Open(enc, v.ID[:])
		if err != nil {
			return v, fmt.Errorf("decrypt variable %s: %w", v.Key, err)
		}
		v.Value = string(pt)
		return v, nil
	})
}

// UpsertVariables sets variables and deletes the keys in remove, atomically. A sealed variable set
// again stays sealed.
func (s *Store) UpsertVariables(ctx context.Context, projectID, envID uuid.UUID, serviceID *uuid.UUID, set map[string]string, remove []string) error {
	return s.UpsertVariablesSealing(ctx, projectID, envID, serviceID, set, remove, nil)
}

// UpsertVariablesSealing is UpsertVariables that also seals the keys in seal (ADR 0051), in the same
// transaction, so a new secret is never stored unsealed for a moment. Each key must exist once set
// and removed are applied.
func (s *Store) UpsertVariablesSealing(ctx context.Context, projectID, envID uuid.UUID, serviceID *uuid.UUID, set map[string]string, remove, seal []string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := holdReferences(ctx, tx, projectID); err != nil {
			return err
		}
		return s.upsertVariables(ctx, tx, projectID, envID, serviceID, set, remove, seal)
	})
}

// upsertVariables is UpsertVariablesSealing as one part of a transaction, which holds the project's
// references (holdReferences).
func (s *Store) upsertVariables(ctx context.Context, tx pgx.Tx, projectID, envID uuid.UUID, serviceID *uuid.UUID, set map[string]string, remove, seal []string) error {
	for _, k := range remove {
		if _, err := tx.Exec(ctx, `DELETE FROM variables WHERE environment_id=$1 AND service_id IS NOT DISTINCT FROM $2 AND key=$3`, envID, serviceID, k); err != nil {
			return err
		}
	}
	for k, v := range set {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM variables WHERE environment_id=$1 AND service_id IS NOT DISTINCT FROM $2 AND key=$3`, envID, serviceID, k).Scan(&id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			id = ids.New()
			if _, err := tx.Exec(ctx, `INSERT INTO variables (id,project_id,environment_id,service_id,key,value_enc) VALUES ($1,$2,$3,$4,$5,$6)`,
				id, projectID, envID, serviceID, k, s.box.Seal([]byte(v), id[:])); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if _, err := tx.Exec(ctx, `UPDATE variables SET value_enc=$2, updated_at=now() WHERE id=$1`, id, s.box.Seal([]byte(v), id[:])); err != nil {
				return err
			}
		}
	}
	for _, k := range seal {
		tag, err := tx.Exec(ctx, `UPDATE variables SET sealed=true, updated_at=now() WHERE environment_id=$1 AND service_id IS NOT DISTINCT FROM $2 AND key=$3`, envID, serviceID, k)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return validationError{fmt.Errorf("there is no variable %s to seal", k)}
		}
	}
	return nil
}

// ---- volumes ------------------------------------------------------------------------

// volumeCols ends with the services that use the volume beside its owner; one that is deleted does not count.
const volumeCols = `id,project_id,environment_id,service_id,name,mount_path,node_id,used_bytes,created_at,moved_from_node,
	(SELECT json_agg(json_build_object('serviceId',m.service_id,'mountPath',m.mount_path,'since',m.created_at) ORDER BY m.created_at, m.service_id)
		FROM volume_mounts m JOIN services s ON s.id=m.service_id WHERE m.volume_id=volumes.id AND s.deleted_at IS NULL)`

func scanVolume(r pgx.Row) (Volume, error) {
	var v Volume
	var others []VolumeUser
	err := r.Scan(&v.ID, &v.ProjectID, &v.EnvironmentID, &v.ServiceID, &v.Name, &v.MountPath, &v.NodeID, &v.UsedBytes, &v.CreatedAt, &v.MovedFromNode, &others)
	if len(others) > 0 && v.ServiceID != nil {
		v.Users = append([]VolumeUser{{ServiceID: *v.ServiceID, MountPath: v.MountPath, Since: v.CreatedAt}}, others...)
	}
	return v, mapErr(err)
}

// usedBy is a volume as the service sees it that it is shared with.
func (v Volume) usedBy(u VolumeUser) Volume {
	v.MountPath, v.since = u.MountPath, u.Since
	return v
}

func (s *Store) ListVolumes(ctx context.Context, envID uuid.UUID) ([]Volume, error) {
	rows, err := s.db.Query(ctx, `SELECT `+volumeCols+` FROM volumes WHERE environment_id=$1 AND deleted_at IS NULL ORDER BY created_at`, envID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Volume, error) { return scanVolume(r) })
}

// ServiceVolumes lists the volumes a service mounts, always in the same order: its own, then those shared with it.
func (s *Store) ServiceVolumes(ctx context.Context, serviceID, envID uuid.UUID) ([]Volume, error) {
	all, err := s.EnvironmentsVolumes(ctx, []uuid.UUID{envID})
	if err != nil {
		return nil, err
	}
	if vols := all[[2]uuid.UUID{serviceID, envID}]; vols != nil {
		return vols, nil
	}
	return []Volume{}, nil
}

// OwnVolumes lists the volumes that belong to a service. What happens to a volume itself, such as its
// backups, is decided there and not by the services it is shared with.
func (s *Store) OwnVolumes(ctx context.Context, serviceID, envID uuid.UUID) ([]Volume, error) {
	vols, err := s.ServiceVolumes(ctx, serviceID, envID)
	return slices.DeleteFunc(vols, func(v Volume) bool { return !v.ownedBy(serviceID) }), err
}

// EnvironmentsVolumes lists what each service mounts, in the order of ServiceVolumes.
func (s *Store) EnvironmentsVolumes(ctx context.Context, envIDs []uuid.UUID) (map[[2]uuid.UUID][]Volume, error) {
	out := map[[2]uuid.UUID][]Volume{}
	if len(envIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT `+volumeCols+` FROM volumes WHERE environment_id = ANY($1) AND service_id IS NOT NULL AND deleted_at IS NULL ORDER BY created_at, name, id`, envIDs)
	if err != nil {
		return nil, err
	}
	vols, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Volume, error) { return scanVolume(r) })
	if err != nil {
		return nil, err
	}
	for _, v := range vols {
		k := [2]uuid.UUID{*v.ServiceID, v.EnvironmentID}
		out[k] = append(out[k], v)
	}
	// After every service's own, so that sharing one changes nothing about how those are mounted.
	shared := map[[2]uuid.UUID][]Volume{}
	for _, v := range vols {
		for _, u := range v.Users {
			if !v.ownedBy(u.ServiceID) {
				k := [2]uuid.UUID{u.ServiceID, v.EnvironmentID}
				shared[k] = append(shared[k], v.usedBy(u))
			}
		}
	}
	for k, vols := range shared {
		slices.SortStableFunc(vols, func(a, b Volume) int { return a.since.Compare(b.since) })
		out[k] = append(out[k], vols...)
	}
	return out, nil
}

// AttachVolume shares a volume with another service. Whether the two may share is for mayShare to say.
func (s *Store) AttachVolume(ctx context.Context, volumeID, serviceID uuid.UUID, mountPath string) (Volume, error) {
	var v Volume
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// Held against a deletion of the volume and a move of its service, which refuse while others use it.
		var err error
		if v, err = scanVolume(tx.QueryRow(ctx, `SELECT `+volumeCols+` FROM volumes WHERE id=$1 AND service_id<>$2 AND deleted_at IS NULL FOR UPDATE`, volumeID, serviceID)); err != nil {
			return err
		}
		ctx := within(ctx, tx)
		if err := s.settled(ctx, v, serviceID); err != nil {
			return err
		}
		// Another volume may have been given its path since that was looked at: one at a time for a service.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM service_instances WHERE service_id=$1 AND environment_id=$2 FOR UPDATE`, serviceID, v.EnvironmentID); err != nil {
			return err
		}
		sv, err := s.GetService(ctx, serviceID)
		if err != nil {
			return err
		}
		others, err := s.ServiceVolumes(ctx, serviceID, v.EnvironmentID)
		if err != nil {
			return err
		}
		others = slices.DeleteFunc(others, func(o Volume) bool { return o.ID == volumeID })
		if err := freeFolder(mountPath, sv, others); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO volume_mounts (volume_id,service_id,mount_path) VALUES ($1,$2,$3)`, volumeID, serviceID, mountPath); err != nil {
			return err
		}
		if v, err = scanVolume(tx.QueryRow(ctx, `SELECT `+volumeCols+` FROM volumes WHERE id=$1`, volumeID)); err != nil {
			return err
		}
		i := slices.IndexFunc(v.Users, func(u VolumeUser) bool { return u.ServiceID == serviceID })
		if i < 0 {
			return ErrNotFound // the service is deleted
		}
		v = v.usedBy(v.Users[i])
		return nil
	})
	return v, mapErr(err)
}

// DetachVolume takes a shared volume away from a service it does not belong to. The data stays.
func (s *Store) DetachVolume(ctx context.Context, volumeID, serviceID uuid.UUID) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM volume_mounts WHERE volume_id=$1 AND service_id=$2`, volumeID, serviceID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Store) CreateVolume(ctx context.Context, projectID, envID, serviceID uuid.UUID, name, mount string) (Volume, error) {
	return scanVolume(s.db.QueryRow(ctx, `INSERT INTO volumes (id,project_id,environment_id,service_id,name,mount_path)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING `+volumeCols, ids.New(), projectID, envID, serviceID, name, mount))
}

func (s *Store) SetVolumeNode(ctx context.Context, id, nodeID uuid.UUID) error {
	_, err := s.db.Exec(ctx, `UPDATE volumes SET node_id=$2 WHERE id=$1 AND node_id IS NULL`, id, nodeID)
	return err
}

// ---- domains ------------------------------------------------------------------------

const domainCols = `id,service_id,environment_id,hostname,kind,target_port,status,status_detail,created_at,
	dns_state,dns_detail,dns_found,dns_provider,dns_checked_at,cert_expires_at,cf_state,protected,rate_limit,COALESCE(previous_hostname,''),reached_at,failing_since,unasked`

func scanDomain(r pgx.Row) (Domain, error) {
	var d Domain
	err := r.Scan(&d.ID, &d.ServiceID, &d.EnvironmentID, &d.Hostname, &d.Kind, &d.TargetPort, &d.Status, &d.StatusDetail, &d.CreatedAt,
		&d.DNS.State, &d.DNS.Detail, &d.DNS.Found, &d.DNS.Provider, &d.DNS.CheckedAt, &d.DNS.CertExpiresAt, &d.Cloudflare, &d.Protected, &d.RateLimit, &d.PreviousHostname, &d.ReachedAt, &d.FailingSince, &d.Unasked)
	if d.DNS.Found == nil {
		d.DNS.Found = []string{}
	}
	return d, mapErr(err)
}

// SaveDomainCloudflare records (or, with nil, forgets) a domain's Cloudflare setup.
func (s *Store) SaveDomainCloudflare(ctx context.Context, id uuid.UUID, c *DomainCloudflare) error {
	_, err := s.db.Exec(ctx, `UPDATE domains SET cf_state=$2 WHERE id=$1`, id, c)
	return err
}

// SaveDomainCheck stores what a DNS and certificate check found, and keeps when it last led here and
// since when it does not. A lookup that failed says nothing about the domain and changes neither.
func (s *Store) SaveDomainCheck(ctx context.Context, id uuid.UUID, c DomainDNS) error {
	_, err := s.db.Exec(ctx, `UPDATE domains SET dns_state=$2, dns_detail=$3, dns_found=$4, dns_provider=$5, dns_checked_at=$6,
		cert_expires_at=$7, reached_at=CASE WHEN $2 IN ('live','local') THEN $6 ELSE reached_at END,
		failing_since=CASE WHEN $2 IN ('live','local') THEN NULL WHEN $8 THEN failing_since ELSE COALESCE(failing_since,$6) END WHERE id=$1`,
		id, c.State, c.Detail, c.Found, c.Provider, c.CheckedAt, c.CertExpiresAt, c.State == DNSError && !Domain{DNS: c}.outOfTunnel())
	return err
}

// DomainsToCheck returns the domains whose check is due: never checked, or ten minutes ago.
func (s *Store) DomainsToCheck(ctx context.Context) ([]Domain, error) {
	// A new domain that points here waits only for its certificate, which usually comes within a
	// minute: it is looked at every minute in its first hour, so it shows as live soon after. One that
	// answered and just failed is looked at every minute too: either it is back, or it is soon known.
	// Behind Cloudflare's proxy, a new one that waits for its certificate looks like one that leads elsewhere.
	rows, err := s.db.Query(ctx, `SELECT `+domainCols+` FROM domains WHERE dns_checked_at IS NULL
		OR (dns_state IN ('ready','proxied') AND created_at > now() - interval '1 hour' AND dns_checked_at < now() - interval '45 seconds')
		OR (reached_at IS NOT NULL AND failing_since > now() - interval '15 minutes' AND dns_checked_at < now() - interval '45 seconds')
		OR dns_checked_at < now() - interval '10 minutes'
		ORDER BY dns_checked_at NULLS FIRST LIMIT 50`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Domain, error) { return scanDomain(r) })
}

func (s *Store) ListDomains(ctx context.Context, serviceID, envID uuid.UUID) ([]Domain, error) {
	rows, err := s.db.Query(ctx, `SELECT `+domainCols+` FROM domains WHERE service_id=$1 AND environment_id=$2 ORDER BY created_at`, serviceID, envID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Domain, error) { return scanDomain(r) })
}

func (s *Store) EnvironmentDomains(ctx context.Context, envID uuid.UUID) ([]Domain, error) {
	rows, err := s.db.Query(ctx, `SELECT `+domainCols+` FROM domains WHERE environment_id=$1 ORDER BY created_at`, envID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Domain, error) { return scanDomain(r) })
}

func (s *Store) EnvironmentsDomains(ctx context.Context, envIDs []uuid.UUID) (map[uuid.UUID][]Domain, error) {
	out := make(map[uuid.UUID][]Domain, len(envIDs))
	if len(envIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT `+domainCols+` FROM domains WHERE environment_id = ANY($1) ORDER BY created_at`, envIDs)
	if err != nil {
		return nil, err
	}
	doms, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Domain, error) { return scanDomain(r) })
	if err != nil {
		return nil, err
	}
	for _, d := range doms {
		out[d.EnvironmentID] = append(out[d.EnvironmentID], d)
	}
	return out, nil
}

func (s *Store) CreateDomain(ctx context.Context, serviceID, envID uuid.UUID, host, kind string, port *int) (Domain, error) {
	return scanDomain(s.db.QueryRow(ctx, `INSERT INTO domains (id,service_id,environment_id,hostname,kind,target_port,status)
		VALUES ($1,$2,$3,lower($4),$5,$6,'active') RETURNING `+domainCols, ids.New(), serviceID, envID, host, kind, port))
}

// ProjectSlugTaken says whether another project was made with the slug.
func (s *Store) ProjectSlugTaken(ctx context.Context, slug string, projectID uuid.UUID) bool {
	var taken bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE slug=$1 AND id<>$2 AND deleted_at IS NULL)`, slug, projectID).Scan(&taken)
	return err != nil || taken // unsure: as taken, so its own slug is used
}

// HostnameTakenByOther says whether another service has the hostname, in any environment.
func (s *Store) HostnameTakenByOther(ctx context.Context, host string, serviceID uuid.UUID) bool {
	var taken bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE (hostname=lower($1) OR previous_hostname=lower($1)) AND service_id<>$2)`, host, serviceID).Scan(&taken)
	return err != nil || taken // unsure: as taken, so the long name is used
}

// DomainHostnames are the hostnames of every domain of every service.
func (s *Store) DomainHostnames(ctx context.Context) ([]string, error) {
	// The names still served after a move count too: the tunnel must keep their records (ADR 0095).
	rows, err := s.db.Query(ctx, `SELECT hostname FROM domains UNION SELECT previous_hostname FROM domains
		WHERE previous_hostname IS NOT NULL ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) DeleteDomain(ctx context.Context, id uuid.UUID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM domains WHERE id=$1`, id)
	return err
}

func (s *Store) DomainByHostname(ctx context.Context, host string) (Domain, error) {
	return scanDomain(s.db.QueryRow(ctx, `SELECT `+domainCols+` FROM domains WHERE hostname=lower($1)`, host))
}

func (s *Store) GetDomain(ctx context.Context, id uuid.UUID) (Domain, error) {
	return scanDomain(s.db.QueryRow(ctx, `SELECT `+domainCols+` FROM domains WHERE id=$1`, id))
}

// ---- deployments ----------------------------------------------------------------------

const deploymentCols = `id,service_id,environment_id,node_id,status,status_detail,trigger,triggered_by,config,source,image,
	created_at,updated_at,build_started_at,build_finished_at,started_at,finished_at,live_at,COALESCE(settings_config,config),
	COALESCE(replica_nodes,'{}'),change_set_id,change_message,page_check`

func scanDeployment(r pgx.Row) (Deployment, error) {
	var d Deployment
	var cfg, src, settings, check []byte
	err := r.Scan(&d.ID, &d.ServiceID, &d.EnvironmentID, &d.NodeID, &d.Status, &d.StatusDetail, &d.Trigger, &d.TriggeredBy,
		&cfg, &src, &d.Image, &d.CreatedAt, &d.UpdatedAt, &d.BuildStartedAt, &d.BuildFinishedAt, &d.StartedAt, &d.FinishedAt, &d.LiveAt, &settings,
		&d.ReplicaNodes, &d.ChangeSetID, &d.ChangeMessage, &check)
	if err != nil {
		return d, mapErr(err)
	}
	if check != nil {
		if err := json.Unmarshal(check, &d.Check); err != nil {
			return d, err
		}
	}
	if err := json.Unmarshal(cfg, &d.Config); err != nil {
		return d, err
	}
	if err := json.Unmarshal(settings, &d.Settings); err != nil {
		return d, err
	}
	return d, json.Unmarshal(src, &d.Source)
}

func (s *Store) CreateDeployment(ctx context.Context, d *Deployment) error {
	cfg, _ := json.Marshal(d.Config)
	src, _ := json.Marshal(d.Source)
	d.ID = ids.New()
	// A push waiting for its CI starts as 'waiting' (waitci.go), a move copying its data as 'moving'
	// (ADR 0090); everything else is queued.
	status := "queued"
	if d.Status == StatusWaiting || d.Status == StatusMoving {
		status = string(d.Status)
	}
	var check []byte // set from the start on one deployed without the check (ADR 0105)
	if d.Check != nil {
		check, _ = json.Marshal(d.Check)
	}
	if err := s.db.QueryRow(ctx, `INSERT INTO deployments (id,service_id,environment_id,node_id,status,status_detail,trigger,triggered_by,config,source,image,change_set_id,change_message,page_check)
		VALUES ($1,$2,$3,$4,$10,$11,$5,$6,$7,$8,$9,$12,$13,$14) RETURNING created_at,updated_at,status`,
		d.ID, d.ServiceID, d.EnvironmentID, d.NodeID, d.Trigger, d.TriggeredBy, cfg, src, d.Image, status, d.StatusDetail,
		d.ChangeSetID, d.ChangeMessage, check).Scan(&d.CreatedAt, &d.UpdatedAt, &d.Status); err != nil {
		return err
	}
	// A deployment wakes a service that sleeps (ADR 0066): it has to run to go live.
	_, err := s.db.Exec(ctx, `UPDATE service_instances SET asleep_at=NULL, woke_at=now() WHERE service_id=$1 AND environment_id=$2 AND asleep_at IS NOT NULL`,
		d.ServiceID, d.EnvironmentID)
	return err
}

// CreateClaimedDeployment creates a deployment already building, for a caller that runs it at once
// (a standby moved before its database, ADR 0032): the deployer's queue never sees it.
func (s *Store) CreateClaimedDeployment(ctx context.Context, d *Deployment) error {
	cfg, _ := json.Marshal(d.Config)
	src, _ := json.Marshal(d.Source)
	d.ID = ids.New()
	return s.db.QueryRow(ctx, `INSERT INTO deployments (id,service_id,environment_id,node_id,status,trigger,triggered_by,config,source,image,build_started_at)
		VALUES ($1,$2,$3,$4,'building',$5,$6,$7,$8,$9,now()) RETURNING created_at,updated_at,status`,
		d.ID, d.ServiceID, d.EnvironmentID, d.NodeID, d.Trigger, d.TriggeredBy, cfg, src, d.Image).Scan(&d.CreatedAt, &d.UpdatedAt, &d.Status)
}

// SetDeploymentSettings records the service settings a deployment was made from, when they differ
// from its config (a restore keeps the settings of the deployment it restores).
func (s *Store) SetDeploymentSettings(ctx context.Context, id uuid.UUID, cfg model.ServiceConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE deployments SET settings_config=$2 WHERE id=$1`, id, raw)
	return err
}

// RestorableDeployment is the deployment that was live before a failed one and was stopped for it,
// unless something else is running or on its way: then there is nothing to restore (ErrNotFound).
func (s *Store) RestorableDeployment(ctx context.Context, failed Deployment) (Deployment, error) {
	var busy bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE service_id=$1 AND environment_id=$2 AND id<>$3
		AND (status `+sqlIn(liveOrStartingStatuses())+` OR (created_at > $4 AND status `+sqlIn(beforeStartStatuses())+`)))`,
		failed.ServiceID, failed.EnvironmentID, failed.ID, failed.CreatedAt).Scan(&busy); err != nil {
		return Deployment{}, err
	}
	if busy {
		return Deployment{}, ErrNotFound
	}
	return scanDeployment(s.db.QueryRow(ctx, `SELECT `+deploymentCols+` FROM deployments
		WHERE service_id=$1 AND environment_id=$2 AND id<>$3 AND created_at < $4 AND live_at IS NOT NULL
		  AND status='removed' AND status_detail='replaced by a newer deployment'
		ORDER BY live_at DESC LIMIT 1`, failed.ServiceID, failed.EnvironmentID, failed.ID, failed.CreatedAt))
}

// NewerDeployment reports whether a deployment that came after d is live or on its way.
func (s *Store) NewerDeployment(ctx context.Context, d Deployment) (newer bool, err error) {
	err = s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE service_id=$1 AND environment_id=$2 AND id<>$3 AND created_at > $4
		AND status `+sqlIn(inUseStatuses())+`)`, d.ServiceID, d.EnvironmentID, d.ID, d.CreatedAt).Scan(&newer)
	return newer, err
}

func (s *Store) GetDeployment(ctx context.Context, id uuid.UUID) (Deployment, error) {
	return scanDeployment(s.db.QueryRow(ctx, `SELECT `+deploymentCols+` FROM deployments WHERE id=$1`, id))
}

func (s *Store) ListDeployments(ctx context.Context, serviceID, envID uuid.UUID, limit int) ([]Deployment, error) {
	return s.DeploymentsBefore(ctx, serviceID, envID, nil, limit)
}

// DeploymentsBefore are a service's deployments older than one of them, newest first; from the newest
// without one.
func (s *Store) DeploymentsBefore(ctx context.Context, serviceID, envID uuid.UUID, before *uuid.UUID, limit int) ([]Deployment, error) {
	rows, err := s.db.Query(ctx, `SELECT `+deploymentCols+` FROM deployments WHERE service_id=$1 AND environment_id=$2
		AND ($4::uuid IS NULL OR (created_at, id) < (SELECT created_at, id FROM deployments WHERE id=$4))
		ORDER BY created_at DESC, id DESC LIMIT $3`, serviceID, envID, limit, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Deployment, error) { return scanDeployment(r) })
}

// InFlightDeployments returns, per service of an environment, its newest deployment that is waiting,
// moving or on its way: the one that already carries the changes made before it.
func (s *Store) InFlightDeployments(ctx context.Context, envID uuid.UUID) (map[uuid.UUID]Deployment, error) {
	statuses := append(inProgressStatuses(), StatusWaiting, StatusMoving)
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (service_id) `+deploymentCols+` FROM deployments
		WHERE environment_id=$1 AND status = ANY($2) ORDER BY service_id, created_at DESC`, envID, statuses)
	if err != nil {
		return nil, err
	}
	deps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Deployment, error) { return scanDeployment(r) })
	out := map[uuid.UUID]Deployment{}
	for _, d := range deps {
		out[d.ServiceID] = d
	}
	return out, err
}

// LatestDeployments returns one deployment per service in an environment: the one that serves, else the
// one on its way, else the one that ended last: the one the service's state is about (instanceStates).
func (s *Store) LatestDeployments(ctx context.Context, envID uuid.UUID) ([]Deployment, error) {
	return s.deploymentPerService(ctx, envID, true)
}

// LatestOutcomes is LatestDeployments for whoever asks what became of a commit: one that ended last
// counts also when it never ran.
func (s *Store) LatestOutcomes(ctx context.Context, envID uuid.UUID) ([]Deployment, error) {
	return s.deploymentPerService(ctx, envID, false)
}

// deploymentPerService picks among those that ended the one that ended last. It is not always the newest:
// a service can be stopped after its newest deployment failed. With ran, one that was skipped, cancelled
// or held back counts only when there is no other.
func (s *Store) deploymentPerService(ctx context.Context, envID uuid.UUID, ran bool) ([]Deployment, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (service_id) `+deploymentCols+` FROM deployments
		WHERE environment_id=$1 ORDER BY service_id, (status='active') DESC, (status = ANY($2)) DESC,
			$3 AND (status = ANY($4) OR coalesce(page_check->>'result', '') = 'held'),
			coalesce(finished_at, created_at) DESC, created_at DESC`, envID, shownAsDeployingStatuses(), ran, []DeploymentStatus{StatusSkipped, StatusCancelled})
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Deployment, error) { return scanDeployment(r) })
}

// RunningDeployments returns deployments that must have containers on nodes: deploying
// and active ones, plus recently replaced ones still draining.
func (s *Store) RunningDeployments(ctx context.Context) ([]Deployment, error) {
	rows, err := s.db.Query(ctx, `SELECT `+deploymentCols+` FROM deployments d
		WHERE d.status = ANY($1)
		   OR (d.status='removed' AND d.trigger <> 'deleted' AND d.finished_at > now() - make_interval(secs => coalesce(
				-- The overlap is the deployment that replaced it's: the setting just deployed (ADR 0060).
				(SELECT coalesce((n.config->'deploy'->>'overlapSeconds')::int, (n.config->'deploy'->>'drainSeconds')::int)
					FROM deployments n WHERE n.service_id = d.service_id AND n.environment_id = d.environment_id
					AND n.status IN ('active', 'crashed') ORDER BY n.created_at DESC LIMIT 1),
				(d.config->'deploy'->>'overlapSeconds')::int, (d.config->'deploy'->>'drainSeconds')::int, 10)))`, runningStatuses())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Deployment, error) { return scanDeployment(r) })
}

// SetDeploymentStatus moves a deployment to a new status and stamps the matching times.
func (s *Store) SetDeploymentStatus(ctx context.Context, id uuid.UUID, status DeploymentStatus, detail string) error {
	_, err := s.db.Exec(ctx, `UPDATE deployments SET status=$2, status_detail=$3, updated_at=now(),
		build_started_at = CASE WHEN $2='building' THEN now() ELSE build_started_at END,
		build_finished_at = CASE WHEN $2='building' THEN NULL WHEN status='building' THEN coalesce(build_finished_at, now()) ELSE build_finished_at END,
		started_at = CASE WHEN $2='deploying' THEN now() ELSE started_at END,
		finished_at = CASE WHEN $2 = ANY($4) THEN now() ELSE finished_at END
		WHERE id=$1`, id, status, storable(detail), endedStatuses())
	return err
}

// SetDeploymentCheck saves what the first visit of a deployment saw (ADR 0105).
func (s *Store) SetDeploymentCheck(ctx context.Context, id uuid.UUID, c DeploymentCheck) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE deployments SET page_check=$2, updated_at=now() WHERE id=$1`, id, storableJSON(raw))
	return err
}

// HoldDeployment ends a deployment that was about to go live, with what the first visit saw. It is
// false when the deployment had come to another end already.
func (s *Store) HoldDeployment(ctx context.Context, id uuid.UUID, detail string, c DeploymentCheck) (bool, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return false, err
	}
	tag, err := s.db.Exec(ctx, `UPDATE deployments SET status='failed', status_detail=$2, page_check=$3, finished_at=now(), updated_at=now()
		WHERE id=$1 AND status='deploying'`, id, storable(detail), storableJSON(raw))
	return tag.RowsAffected() == 1, err
}

// FailDeployment marks a deployment failed, unless it was cancelled or replaced. It reports whether
// the deployment failed.
func (s *Store) FailDeployment(ctx context.Context, id uuid.UUID, detail string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE deployments SET status=$2, status_detail=$3, updated_at=now(), finished_at=now(),
		build_finished_at = CASE WHEN status='building' THEN coalesce(build_finished_at, now()) ELSE build_finished_at END
		WHERE id=$1 AND status <> ALL($4)`, id, StatusFailed, storable(detail), []DeploymentStatus{StatusCancelled, StatusRemoved})
	return tag.RowsAffected() > 0, err
}

// SetDeploymentReplicaNodes records where each replica runs; nil keeps them all on the
// deployment's node.
func (s *Store) SetDeploymentReplicaNodes(ctx context.Context, id uuid.UUID, nodes []uuid.UUID) error {
	var v any
	if len(nodes) > 0 {
		v = nodes
	}
	_, err := s.db.Exec(ctx, `UPDATE deployments SET replica_nodes=$2, updated_at=now() WHERE id=$1`, id, v)
	return err
}

// SetDeploymentBuilt records the image a deployment runs and what it was made of. What it puts back was
// known when it was asked for, and stays.
func (s *Store) SetDeploymentBuilt(ctx context.Context, id uuid.UUID, image string, src DeploymentSource) error {
	raw, _ := json.Marshal(src)
	_, err := s.db.Exec(ctx, `UPDATE deployments SET image=$2, source=$3::jsonb || jsonb_strip_nulls(jsonb_build_object('putBack', source->'putBack')), build_finished_at=now(), updated_at=now() WHERE id=$1`, id, image, raw)
	return err
}

// SetDeploymentConfig replaces a deployment's configuration (settings from the source's
// railway.json are merged in after the build).
func (s *Store) SetDeploymentConfig(ctx context.Context, id uuid.UUID, cfg model.ServiceConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	// The first time a deployment's config changes (railway.json merged in after the build), its
	// original config is kept as the settings it was made from.
	_, err = s.db.Exec(ctx, `UPDATE deployments SET settings_config=COALESCE(settings_config, config), config=$2, updated_at=now() WHERE id=$1`, id, raw)
	return err
}

// DeploymentSettings is the service settings a deployment was made from: its config before the
// source's railway.json/railway.toml was merged in, or its config when nothing was.
func (s *Store) DeploymentSettings(ctx context.Context, id uuid.UUID) (model.ServiceConfig, error) {
	var raw []byte
	var cfg model.ServiceConfig
	if err := s.db.QueryRow(ctx, `SELECT COALESCE(settings_config, config) FROM deployments WHERE id=$1`, id).Scan(&raw); err != nil {
		return cfg, err
	}
	err := json.Unmarshal(raw, &cfg)
	return cfg, err
}

// SetDeploymentEnv stores the resolved environment of a deployment, encrypted.
func (s *Store) SetDeploymentEnv(ctx context.Context, id uuid.UUID, env map[string]string) error {
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE deployments SET env_enc=$2 WHERE id=$1`, id, s.box.Seal(raw, id[:]))
	if err == nil {
		s.envCache.delete(id)
	}
	return err
}

// VariablesSnapshot is what a deployment's variables were made of, references unexpanded.
type VariablesSnapshot struct {
	Own    map[string]string `json:"own"`
	Shared map[string]string `json:"shared"`
	// Sealed names the service's own variables that were sealed (ADR 0051), so discarding a
	// removal brings a sealed variable back sealed. Absent in snapshots made before.
	Sealed []string `json:"sealed,omitempty"`
	// Extensions names the variables that extensions added (ADR 0129): not the service's own, and
	// no difference to what is deployed. What hides secrets in its lines has to know them.
	Extensions []string `json:"extensions,omitempty"`
}

func varsSnapshotAAD(id uuid.UUID) []byte { return append(id[:], "vars"...) }

// SetDeploymentVariables stores the variables fingerprint and the encrypted raw snapshot of
// the variables a deployment is built with.
func (s *Store) SetDeploymentVariables(ctx context.Context, id uuid.UUID, hash string, snap VariablesSnapshot) error {
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE deployments SET vars_hash=$2, vars_enc=$3 WHERE id=$1`, id, hash, s.box.Seal(raw, varsSnapshotAAD(id)))
	return err
}

// DeploymentVariables returns the raw variables a deployment was built with; ok is false for
// deployments made before snapshots were kept.
func (s *Store) DeploymentVariables(ctx context.Context, id uuid.UUID) (snap VariablesSnapshot, ok bool, err error) {
	var enc []byte
	if err := s.db.QueryRow(ctx, `SELECT vars_enc FROM deployments WHERE id=$1`, id).Scan(&enc); err != nil {
		return snap, false, mapErr(err)
	}
	if enc == nil {
		return snap, false, nil
	}
	raw, err := s.box.Open(enc, varsSnapshotAAD(id))
	if err != nil {
		return snap, false, err
	}
	return snap, true, json.Unmarshal(raw, &snap)
}

// DeploymentVarsHashes returns the variables fingerprints of deployments, by id.
func (s *Store) DeploymentVarsHashes(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := s.db.Query(ctx, `SELECT id, vars_hash FROM deployments WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]string{}
	for rows.Next() {
		var id uuid.UUID
		var h string
		if err := rows.Scan(&id, &h); err != nil {
			return nil, err
		}
		out[id] = h
	}
	return out, rows.Err()
}

// DeploymentEnv returns the frozen environment of a deployment.
func (s *Store) DeploymentEnv(ctx context.Context, id uuid.UUID) (map[string]string, error) {
	if env, ok := s.envCache.get(id); ok {
		return env, nil
	}
	var enc []byte
	if err := s.db.QueryRow(ctx, `SELECT env_enc FROM deployments WHERE id=$1`, id).Scan(&enc); err != nil {
		return nil, mapErr(err)
	}
	env, err := s.openEnv(id, enc)
	if err != nil {
		return nil, err
	}
	s.envCache.set(id, env)
	return env, nil
}

func (s *Store) openEnv(deployment uuid.UUID, enc []byte) (map[string]string, error) {
	env := map[string]string{}
	if enc == nil {
		return env, nil
	}
	raw, err := s.box.Open(enc, deployment[:])
	if err != nil {
		return nil, err
	}
	return env, json.Unmarshal(raw, &env)
}

// buildingSources are the kinds of source an image is made from; the rest is there already.
var buildingSources = []string{model.SourceRepo, model.SourceCode, "upload"}

// builds says whether a deployment makes an image on the server it runs on before it starts;
// buildsSQL is the same question to the database. One that repeats another's image builds only when
// nobody has that image any more.
func (d Deployment) builds() bool {
	return d.Source.ReuseOf == "" && (d.Source.Upload != "" || slices.Contains(buildingSources, d.Config.Source.Type)) && !d.buildsElsewhere()
}

// buildsElsewhere says whether a deployment's image is made on a build server (ADR 0120),
// where it takes nothing from the others.
func (d Deployment) buildsElsewhere() bool {
	return d.Config.Build.BuildServer && (d.Source.Upload != "" || d.Config.Source.Type == model.SourceRepo)
}

const (
	buildsSQL = `(coalesce(source->>'reuseOf','')='' AND (coalesce(source->>'upload','')<>'' OR coalesce(config->'source'->>'type','') IN ('repo','code'))
	AND NOT ` + buildsElsewhereSQL + `)`
	buildsElsewhereSQL = `(coalesce(config->'build'->>'buildServer','')='true' AND (coalesce(source->>'upload','')<>'' OR coalesce(config->'source'->>'type','')='repo'))`
)

// ClaimQueuedDeployment atomically moves the oldest queued deployment to building: of all of them, or
// with builds false of those that build nothing.
func (s *Store) ClaimQueuedDeployment(ctx context.Context, builds bool) (Deployment, error) {
	return scanDeployment(s.db.QueryRow(ctx, `UPDATE deployments SET status='building', status_detail='', build_started_at=now(), updated_at=now()
		WHERE id = (SELECT id FROM deployments WHERE status='queued' AND ($1 OR NOT `+buildsSQL+`) ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+deploymentCols, builds))
}

// SetMovingDetail says what a move does now (ADR 0090); false when it is not moving any more.
func (s *Store) SetMovingDetail(ctx context.Context, id uuid.UUID, detail string) (bool, error) {
	return s.SetProgressDetail(ctx, id, StatusMoving, detail)
}

// SetProgressDetail says what a deployment waits for or has found while it stays in the state it is
// in; false when it has left that state. SetDeploymentStatus would start its clock again.
func (s *Store) SetProgressDetail(ctx context.Context, id uuid.UUID, status DeploymentStatus, detail string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE deployments SET status_detail=$3, updated_at=now() WHERE id=$1 AND status=$2`, id, status, storable(detail))
	return tag.RowsAffected() == 1, err
}

// StartBuild starts the clock of a build that waited for a place on a build server, and takes back what it
// said of that; false when the deployment is over.
func (s *Store) StartBuild(ctx context.Context, id uuid.UUID) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE deployments SET build_started_at=now(), status_detail='', updated_at=now() WHERE id=$1 AND status='building'`, id)
	return tag.RowsAffected() == 1, err
}

// MovingDeployment is a service's move in progress, if it has one.
func (s *Store) MovingDeployment(ctx context.Context, serviceID, envID uuid.UUID) (Deployment, error) {
	return scanDeployment(s.db.QueryRow(ctx, `SELECT `+deploymentCols+` FROM deployments
		WHERE service_id=$1 AND environment_id=$2 AND status='moving' ORDER BY created_at DESC LIMIT 1`, serviceID, envID))
}

// RequeueInterrupted puts builds that were running when the control plane stopped back in the queue.
func (s *Store) RequeueInterrupted(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, `UPDATE deployments SET status='queued', status_detail='requeued after control plane restart', updated_at=now()
		WHERE status='building'`)
	return tag.RowsAffected(), err
}

// Requeue puts one build under way back in the queue; false when it is not under way any more.
func (s *Store) Requeue(ctx context.Context, id uuid.UUID) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE deployments SET status='queued', status_detail='', updated_at=now() WHERE id=$1 AND status='building'`, id)
	return tag.RowsAffected() > 0, err
}

// DeploymentsByStatus lists deployments in the given statuses.
func (s *Store) DeploymentsByStatus(ctx context.Context, statuses ...string) ([]Deployment, error) {
	rows, err := s.db.Query(ctx, `SELECT `+deploymentCols+` FROM deployments WHERE status = ANY($1)`, statuses)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Deployment, error) { return scanDeployment(r) })
}

// ActiveDeployment returns the active (or crashed) deployment of a service instance.
func (s *Store) ActiveDeployment(ctx context.Context, serviceID, envID uuid.UUID) (Deployment, error) {
	return scanDeployment(s.db.QueryRow(ctx, `SELECT `+deploymentCols+` FROM deployments WHERE service_id=$1 AND environment_id=$2
		AND status = ANY($3) ORDER BY created_at DESC LIMIT 1`, serviceID, envID, currentStatuses()))
}

// PooledInstances are the databases with a connection pooler on (ADR 0062), by service and
// environment: read from their settings as saved, since turning it on needs no deploy.
func (s *Store) PooledInstances(ctx context.Context) (map[[2]uuid.UUID]*model.DatabaseConfig, error) {
	rows, err := s.db.Query(ctx, `SELECT service_id,environment_id,config->'database' FROM service_instances
		WHERE (config->'database'->'pooling'->>'enabled')::boolean`)
	if err != nil {
		return nil, err
	}
	out := map[[2]uuid.UUID]*model.DatabaseConfig{}
	_, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (struct{}, error) {
		var sid, eid uuid.UUID
		var raw []byte
		if err := r.Scan(&sid, &eid, &raw); err != nil {
			return struct{}{}, err
		}
		var d model.DatabaseConfig
		if err := json.Unmarshal(raw, &d); err != nil {
			return struct{}{}, err
		}
		out[[2]uuid.UUID{sid, eid}] = &d
		return struct{}{}, nil
	})
	return out, err
}

// ScheduledInstances returns instances that have a backup schedule. It is read as saved.
func (s *Store) ScheduledInstances(ctx context.Context) ([]ServiceInstance, error) {
	rows, err := s.db.Query(ctx, `SELECT si.id,si.service_id,si.environment_id,si.config,si.node_id FROM service_instances si
		JOIN services s ON s.id=si.service_id AND s.deleted_at IS NULL
		JOIN environments e ON e.id=si.environment_id AND e.deleted_at IS NULL
		WHERE coalesce(si.config->'backup'->>'schedule','') <> ''`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ServiceInstance, error) {
		var si ServiceInstance
		var raw []byte
		if err := r.Scan(&si.ID, &si.ServiceID, &si.EnvironmentID, &raw, &si.NodeID); err != nil {
			return si, err
		}
		return si, json.Unmarshal(raw, &si.Config)
	})
}

// onlyByHandSQL says of a deployment that its schedule starts nothing: a request (ADR 0118) in a preview,
// where it would reach what the environment it was copied from calls already, once more for every open
// pull request.
const onlyByHandSQL = `(coalesce(config->'source'->>'type', '') = 'http' AND coalesce(source->>'upload', '') = ''
	AND EXISTS (SELECT 1 FROM previews p WHERE p.environment_id = deployments.environment_id))`

// RunsOnlyByHand says whether a deployment with a schedule is one that ActiveCrons leaves out.
func (s *Store) RunsOnlyByHand(ctx context.Context, deploymentID uuid.UUID) (byHand bool, err error) {
	err = s.db.QueryRow(ctx, `SELECT `+onlyByHandSQL+` FROM deployments WHERE id=$1`, deploymentID).Scan(&byHand)
	return byHand, mapErr(err)
}

// ActiveCrons returns the live deployments that their schedule starts. A schedule waits for a deploy as every
// setting does, so the one that counts is the deployment's, not the saved one.
func (s *Store) ActiveCrons(ctx context.Context) ([]Deployment, error) {
	rows, err := s.db.Query(ctx, `SELECT `+deploymentCols+` FROM deployments
		WHERE status='active' AND coalesce(config->'deploy'->>'cronSchedule','') <> '' AND NOT `+onlyByHandSQL+`
		AND EXISTS (SELECT 1 FROM services s WHERE s.id=service_id AND s.deleted_at IS NULL)
		AND EXISTS (SELECT 1 FROM environments e WHERE e.id=environment_id AND e.deleted_at IS NULL)`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Deployment, error) { return scanDeployment(r) })
}

// ExpiredBackups returns successful backups older than their service's retention. A service's newest
// successful backup of each kind, and of each of its volumes, is never one of them, however old: when its backups have been
// failing for longer than its retention, it is the one that is left.
func (s *Store) ExpiredBackups(ctx context.Context) ([]Backup, error) {
	rows, err := s.db.Query(ctx, `SELECT b.id,b.service_id,b.environment_id,b.kind,b.trigger,b.status,b.status_detail,b.location,b.size_bytes,b.sha256,b.created_at,b.finished_at,
		b.offsite_key,b.offsite_status,b.offsite_detail,b.offsite_at,b.node_id,b.pg_image,b.pg_data,b.wal_prefix,b.volume_id
		FROM backups b JOIN service_instances si ON si.service_id=b.service_id AND si.environment_id=b.environment_id
		WHERE b.status IN ('succeeded','failed') AND b.trigger='schedule'
		-- A backup chosen to start previews' databases stays while it is chosen (ADR 0087).
		AND NOT EXISTS (SELECT 1 FROM projects p, jsonb_array_elements(coalesce(p.previews->'seeds', '[]'::jsonb)) sd
			WHERE p.deleted_at IS NULL AND sd->>'backupId' = b.id::text)
		AND (
			-- Whatever was saved, one service's setting never ends the query for all: one that is no number of
			-- days is the default.
			b.created_at < now() - make_interval(days => coalesce(nullif(least(greatest((si.config->'backup'->>'retentionDays')::numeric, 0), $1), 0)::int, 14))
			-- More than one a day (hourly, every 6 hours): all of the last 48 hours stay, then the
			-- newest of each day (UTC).
			OR (b.status = 'succeeded' AND b.created_at < now() - interval '48 hours' AND EXISTS (
				SELECT 1 FROM backups n WHERE n.service_id = b.service_id AND n.environment_id = b.environment_id
					AND n.kind = b.kind AND n.volume_id IS NOT DISTINCT FROM b.volume_id AND n.trigger = 'schedule' AND n.status = 'succeeded' AND n.created_at > b.created_at
					AND (n.created_at AT TIME ZONE 'UTC')::date = (b.created_at AT TIME ZONE 'UTC')::date)))
		-- Point-in-time recovery starts from the newest base backup before its window, which can be
		-- longer than the retention (ADR 0047).
		AND (b.status <> 'succeeded' OR EXISTS (
			SELECT 1 FROM backups n WHERE n.service_id = b.service_id AND n.environment_id = b.environment_id
				AND n.kind = b.kind AND n.volume_id IS NOT DISTINCT FROM b.volume_id AND n.status = 'succeeded' AND n.created_at > b.created_at
				AND (b.kind <> 'base' OR coalesce(n.finished_at, n.created_at) <= now() - make_interval(days =>
					coalesce((si.config->'backup'->>'pitrDays')::int, 7)))))`, model.MaxRetentionDays)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Backup, error) { return scanBackup(r) })
}

func (s *Store) DeleteBackupRow(ctx context.Context, id uuid.UUID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM backups WHERE id=$1`, id)
	return err
}

func (s *Store) LastBackup(ctx context.Context, serviceID, envID uuid.UUID, trigger string) (*time.Time, error) {
	var t *time.Time
	err := s.db.QueryRow(ctx, `SELECT max(created_at) FROM backups WHERE service_id=$1 AND environment_id=$2 AND trigger=$3`, serviceID, envID, trigger).Scan(&t)
	return t, err
}

func (s *Store) SetDeploymentNode(ctx context.Context, id, nodeID uuid.UUID) error {
	_, err := s.db.Exec(ctx, `UPDATE deployments SET node_id=$2 WHERE id=$1`, id, nodeID)
	return err
}

// errSuperseded: a newer deployment of the same service instance is already live or starting,
// so an older one must not take its place.
var errSuperseded = errors.New("superseded by a newer deployment")

// errOver: the deployment got its end, by a person or a newer one, before it could go live.
var errOver = errors.New("the deployment is over")

// ActivateDeployment marks a deployment active and every other active deployment of the
// same service instance removed (draining), in one transaction. A deployment that a newer one
// has overtaken is cancelled instead (errSuperseded): the newest request always wins.
func (s *Store) ActivateDeployment(ctx context.Context, d Deployment) error {
	var newer bool
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deployments d, deployments me WHERE me.id=$3
			AND d.service_id=$1 AND d.environment_id=$2 AND d.id<>$3 AND d.created_at > me.created_at AND d.status `+sqlIn(liveOrStartingStatuses())+`)`,
			d.ServiceID, d.EnvironmentID, d.ID).Scan(&newer); err != nil {
			return err
		}
		if newer {
			_, err := tx.Exec(ctx, `UPDATE deployments SET status='cancelled', status_detail='superseded by a newer deployment',
				finished_at=now(), updated_at=now() WHERE id=$1 AND NOT status = ANY($2)`, d.ID, endedStatuses())
			return err
		}
		// A crashed one is retired too: it would otherwise stay in its node's desired state (a node
		// that comes back after its services ran elsewhere must not start it again, ADR 0031).
		if _, err := tx.Exec(ctx, `UPDATE deployments SET status='removed', status_detail='replaced by a newer deployment',
			finished_at=now(), updated_at=now() WHERE service_id=$1 AND environment_id=$2 AND id<>$3 AND status = ANY($4)`,
			d.ServiceID, d.EnvironmentID, d.ID, runningStatuses()); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE deployments SET status='active', status_detail='', updated_at=now(), live_at=coalesce(live_at, now())
			WHERE id=$1 AND NOT status = ANY($2)`, d.ID, endedStatuses())
		if err == nil && tag.RowsAffected() == 0 {
			return errOver // cancelled in this moment: the version before stays
		}
		return err
	})
	if err == nil && newer {
		return errSuperseded
	}
	return err
}

// SupersedeDeploying cancels older deployments of the same service instance that are still
// starting their containers: a newer deployment is about to start its own.
func (s *Store) SupersedeDeploying(ctx context.Context, d Deployment) ([]uuid.UUID, error) {
	rows, err := s.db.Query(ctx, `UPDATE deployments SET status='cancelled', status_detail='superseded by a newer deployment',
		finished_at=now() - interval '1 hour', updated_at=now() WHERE service_id=$1 AND environment_id=$2 AND id<>$3 AND created_at < $4
		AND status = 'deploying' RETURNING id`, d.ServiceID, d.EnvironmentID, d.ID, d.CreatedAt)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// SupersedeQueued cancels older queued/building deployments of the same service instance.
func (s *Store) SupersedeQueued(ctx context.Context, d Deployment) ([]uuid.UUID, error) {
	rows, err := s.db.Query(ctx, `UPDATE deployments SET status='cancelled', status_detail='superseded by a newer deployment',
		finished_at=now(), updated_at=now() WHERE service_id=$1 AND environment_id=$2 AND id<>$3 AND created_at < $4
		AND status `+sqlIn(beforeStartStatuses())+` RETURNING id`, d.ServiceID, d.EnvironmentID, d.ID, d.CreatedAt)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// storable is what a program printed as Postgres can hold it: without zero bytes, and valid UTF-8. One it
// refuses would leave what it is part of where it was: a deployment that never ends, a run that never stops.
func storable(s string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�")
}

// storableJSON is storable for JSON, where a zero byte is written \u0000.
func storableJSON(raw []byte) []byte {
	if !hasZeroByte(raw) {
		return raw
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			if bytes.HasPrefix(raw[i+1:], []byte("u0000")) {
				i += 5
				continue
			}
			out = append(out, raw[i]) // what is escaped is no beginning of another one
			i++
		}
		out = append(out, raw[i])
	}
	return out
}

func (s *Store) AppendLogs(ctx context.Context, deploymentID uuid.UUID, stream string, lines []LogLine) error {
	if len(lines) == 0 {
		return nil
	}
	var next int64
	if err := s.db.QueryRow(ctx, `SELECT coalesce(max(seq),0)+1 FROM deployment_logs WHERE deployment_id=$1`, deploymentID).Scan(&next); err != nil {
		return err
	}
	rows := make([][]any, len(lines))
	for i, l := range lines {
		rows[i] = []any{deploymentID, next + int64(i), l.TS, stream, storable(l.Line)}
	}
	_, err := s.db.CopyFrom(ctx, pgx.Identifier{"deployment_logs"}, []string{"deployment_id", "seq", "ts", "stream", "line"}, pgx.CopyFromRows(rows))
	return err
}

func (s *Store) DeploymentLogs(ctx context.Context, deploymentID uuid.UUID, after int64, limit int) ([]LogLine, error) {
	rows, err := s.db.Query(ctx, `SELECT seq,ts,stream,line FROM deployment_logs WHERE deployment_id=$1 AND seq>$2 ORDER BY seq LIMIT $3`,
		deploymentID, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LogLine, error) {
		var l LogLine
		err := r.Scan(&l.Seq, &l.TS, &l.Stream, &l.Line)
		l.Level, _, _ = parseLogLine(l.Line)
		return l, err
	})
}

// ---- nodes ----------------------------------------------------------------------------

const nodeCols = `id,name,status,address,version,capacity,last_seen_at,created_at,mesh_index,wg_public_key,mesh_endpoint,schedulable,public,connect_host,build_server,extension_id,coalesce(extension_key,'')`

func scanNode(r pgx.Row) (Node, error) {
	var n Node
	err := r.Scan(&n.ID, &n.Name, &n.Status, &n.Address, &n.Version, &n.Capacity, &n.LastSeenAt, &n.CreatedAt,
		&n.MeshIndex, &n.WGPublicKey, &n.MeshEndpoint, &n.Schedulable, &n.Public, &n.ConnectHost, &n.BuildServer, &n.Extension, &n.ExtensionKey)
	return n, mapErr(err)
}

// SetNodeConnectHost records the host a node's agent connected through.
func (s *Store) SetNodeConnectHost(ctx context.Context, id uuid.UUID, host string) error {
	_, err := s.db.Exec(ctx, `UPDATE nodes SET connect_host=$2, connect_host_at=now() WHERE id=$1 AND connect_host<>$2`, id, host)
	return err
}

func (s *Store) GetNode(ctx context.Context, id uuid.UUID) (Node, error) {
	return scanNode(s.db.QueryRow(ctx, `SELECT `+nodeCols+` FROM nodes WHERE id=$1`, id))
}

// SetNodeMesh records a node's WireGuard key and endpoint and gives it a mesh index
// (the smallest free one) if it has none.
func (s *Store) SetNodeMesh(ctx context.Context, id uuid.UUID, publicKey, endpoint string) (int, error) {
	var idx int
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE nodes IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		// A key is one node's: a second node with it would take the first one's place in every
		// peer list (ADR 0072).
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE wg_public_key=$2 AND id<>$1)`, id, publicKey).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return errors.New("another server already has this WireGuard key")
		}
		if _, err := tx.Exec(ctx, `UPDATE nodes SET wg_public_key=$2, mesh_endpoint=coalesce(nullif($3,''),mesh_endpoint) WHERE id=$1`, id, publicKey, endpoint); err != nil {
			return err
		}
		// Never 72: its environments' range, 10.200.0.0/16, is the address pool the installer gives
		// Docker for its own networks (servera-system among them).
		return tx.QueryRow(ctx, `UPDATE nodes SET mesh_index = coalesce(mesh_index, (
			SELECT min(i) FROM generate_series(1,126) i WHERE i <> 72 AND i NOT IN (SELECT mesh_index FROM nodes WHERE mesh_index IS NOT NULL)))
			WHERE id=$1 RETURNING mesh_index`, id).Scan(&idx)
	})
	return idx, err
}

// SetNodePublic records whether a server has a public address (ADR 0085). One without has no
// mesh endpoint: peers learn its current address from its own packets.
func (s *Store) SetNodePublic(ctx context.Context, id uuid.UUID, public bool) error {
	_, err := s.db.Exec(ctx, `UPDATE nodes SET public=$2, mesh_endpoint=CASE WHEN $2 THEN mesh_endpoint ELSE '' END, updated_at=now() WHERE id=$1`, id, public)
	return err
}

// SetNodeSchedulable opens a server to new services or closes it. One that takes them is no build server.
func (s *Store) SetNodeSchedulable(ctx context.Context, id uuid.UUID, v bool) error {
	_, err := s.db.Exec(ctx, `UPDATE nodes SET schedulable=$2, build_server=build_server AND NOT $2, updated_at=now() WHERE id=$1`, id, v)
	return err
}

// SetNodeBuildServer makes a server a build server (ADR 0120), closed to new services, or an ordinary one
// again. One that was none keeps what it had: an administrator may have closed it for another reason.
func (s *Store) SetNodeBuildServer(ctx context.Context, id uuid.UUID, v bool) error {
	_, err := s.db.Exec(ctx, `UPDATE nodes SET build_server=$2, schedulable=NOT $2 AND extension_id IS NULL AND (schedulable OR build_server), updated_at=now() WHERE id=$1`, id, v)
	return err
}

// DeleteNode forgets a server. The backups that were only on it went with it, and no longer count as
// good ones.
func (s *Store) DeleteNode(ctx context.Context, id uuid.UUID) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE backups SET status='failed', location='', offsite_status='none',
			status_detail='It was only on '||(SELECT name FROM nodes WHERE id=$1)||', which was removed' WHERE `+onlyBackupsSQL, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM nodes WHERE id=$1`, id)
		return err
	})
}

// EnsureNodeNetwork returns the routable subnet of an environment's network on a node,
// allocating the next free /24 in 10.(128+index).0.0/16 on first use. Given what the node
// last reported (reuse true), the subnets of environments deleted a while ago whose network is
// gone from the node are handed out again; nil means the node cannot tell (an older agent that
// keeps its networks), and nothing is reused.
func (s *Store) EnsureNodeNetwork(ctx context.Context, nodeID uuid.UUID, meshIndex int, envID uuid.UUID, present []uuid.UUID) (string, error) {
	var subnet string
	err := s.db.QueryRow(ctx, `SELECT subnet::text FROM node_networks WHERE node_id=$1 AND environment_id=$2`, nodeID, envID).Scan(&subnet)
	if err == nil {
		return subnet, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE node_networks IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT subnet::text FROM node_networks WHERE node_id=$1 AND environment_id=$2`, nodeID, envID).Scan(&subnet); err == nil {
			return nil
		}
		// A node has 256 subnets and preview environments come and go: a deleted environment's
		// subnet is free again once the node no longer has its network (agents remove networks
		// nothing uses, see Runtime.pruneNetworks). One Docker cannot remove keeps its subnet,
		// which a new network would collide with.
		if present != nil {
			after := s.subnetReuseAfter
			if after <= 0 {
				after = 10 * time.Minute
			}
			if _, err := tx.Exec(ctx, `DELETE FROM node_networks nn USING environments e JOIN projects p ON p.id=e.project_id
				WHERE nn.environment_id=e.id AND nn.node_id=$1 AND NOT (nn.environment_id = ANY($3))
				  AND least(coalesce(e.deleted_at,'infinity'), coalesce(p.deleted_at,'infinity')) < now() - $2 * interval '1 second'`,
				nodeID, int(after.Seconds()), present); err != nil {
				return err
			}
		}
		var k *int
		if err := tx.QueryRow(ctx, `SELECT min(k) FROM generate_series(0,255) k WHERE NOT EXISTS (
			SELECT 1 FROM node_networks WHERE node_id=$1 AND subnet = format('10.%s.%s.0/24', 128+$2::int, k)::cidr)`, nodeID, meshIndex).Scan(&k); err != nil {
			return err
		}
		if k == nil {
			return errors.New("all 256 environment subnets of this server are taken")
		}
		subnet = fmt.Sprintf("10.%d.%d.0/24", 128+meshIndex, *k)
		_, err := tx.Exec(ctx, `INSERT INTO node_networks (node_id, environment_id, subnet) VALUES ($1,$2,$3)`, nodeID, envID, subnet)
		return err
	})
	return subnet, err
}

// EnvironmentSubnets returns every node's subnet of an environment.
func (s *Store) EnvironmentSubnets(ctx context.Context, envID uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := s.db.Query(ctx, `SELECT node_id, subnet::text FROM node_networks WHERE environment_id=$1`, envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]string{}
	for rows.Next() {
		var id uuid.UUID
		var sn string
		if err := rows.Scan(&id, &sn); err != nil {
			return nil, err
		}
		out[id] = sn
	}
	return out, rows.Err()
}

// ListNodes are the installation's servers, without the build servers of extensions (ADR 0133).
func (s *Store) ListNodes(ctx context.Context) ([]Node, error) {
	return s.nodesWhere(ctx, `extension_id IS NULL`)
}

// ListMeshNodes is everything on the private network.
func (s *Store) ListMeshNodes(ctx context.Context) ([]Node, error) {
	return s.nodesWhere(ctx, `true`)
}

func (s *Store) nodesWhere(ctx context.Context, where string, args ...any) ([]Node, error) {
	rows, err := s.db.Query(ctx, `SELECT `+nodeCols+` FROM nodes WHERE `+where+` ORDER BY created_at`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Node, error) { return scanNode(r) })
}

func (s *Store) CreateNode(ctx context.Context, name string, tokenHash []byte, public bool) (Node, error) {
	return scanNode(s.db.QueryRow(ctx, `INSERT INTO nodes (id,name,token_hash,public) VALUES ($1,$2,$3,$4) RETURNING `+nodeCols, ids.New(), name, tokenHash, public))
}

func (s *Store) NodeByToken(ctx context.Context, tokenHash []byte) (Node, error) {
	return scanNode(s.db.QueryRow(ctx, `SELECT `+nodeCols+` FROM nodes WHERE token_hash=$1 AND status<>'disabled'`, tokenHash))
}

// nodeWithKey finds the node by the hash of its token, the one is says yes to, and gives both.
func (s *Store) nodeWithKey(ctx context.Context, is func(tokenHash []byte) bool) (Node, []byte, error) {
	rows, err := s.db.Query(ctx, `SELECT id, token_hash FROM nodes WHERE status<>'disabled' AND length(token_hash)=32`)
	if err != nil {
		return Node{}, nil, err
	}
	var id, found uuid.UUID
	var hash, key []byte
	if _, err := pgx.ForEachRow(rows, []any{&id, &hash}, func() error {
		if is(hash) {
			found, key = id, slices.Clone(hash)
		}
		return nil
	}); err != nil {
		return Node{}, nil, err
	}
	if key == nil {
		return Node{}, nil, ErrNotFound
	}
	n, err := s.GetNode(ctx, found)
	return n, key, err
}

// NodeByDownload is the node that asks for the files of its work: by its download token (ADR 0117),
// or as agents before it do by its own.
func (s *Store) NodeByDownload(ctx context.Context, bearer string) (Node, error) {
	n, err := s.NodeByToken(ctx, hashToken(bearer))
	if err == nil {
		return n, nil
	}
	n, _, err = s.nodeWithKey(ctx, func(hash []byte) bool { return hmac.Equal([]byte(bearer), []byte(wire.DownloadToken(hash))) })
	return n, err
}

func (s *Store) NodeByName(ctx context.Context, name string) (Node, error) {
	return scanNode(s.db.QueryRow(ctx, `SELECT `+nodeCols+` FROM nodes WHERE name=$1`, name))
}

func (s *Store) SetNodeToken(ctx context.Context, id uuid.UUID, tokenHash []byte) error {
	_, err := s.db.Exec(ctx, `UPDATE nodes SET token_hash=$2, updated_at=now() WHERE id=$1`, id, tokenHash)
	return err
}

func (s *Store) NodeSeen(ctx context.Context, id uuid.UUID, status, version, addr string, capacity []byte) error {
	_, err := s.db.Exec(ctx, `UPDATE nodes SET status=CASE WHEN status IN ('draining','disabled') THEN status ELSE $2 END,
		version=coalesce(nullif($3,''),version), address=coalesce(nullif($4,''),address),
		capacity=coalesce($5,capacity), last_seen_at=now(), updated_at=now() WHERE id=$1`, id, status, version, addr, capacity)
	return err
}

// ---- backups --------------------------------------------------------------------------

const backupCols = `id,service_id,environment_id,kind,trigger,status,status_detail,location,size_bytes,sha256,created_at,finished_at,
	offsite_key,offsite_status,offsite_detail,offsite_at,node_id,pg_image,pg_data,wal_prefix,volume_id`

func scanBackup(r pgx.Row) (Backup, error) {
	var b Backup
	err := r.Scan(&b.ID, &b.ServiceID, &b.EnvironmentID, &b.Kind, &b.Trigger, &b.Status, &b.StatusDetail, &b.Location, &b.SizeBytes, &b.SHA256, &b.CreatedAt, &b.FinishedAt,
		&b.OffsiteKey, &b.OffsiteStatus, &b.OffsiteDetail, &b.OffsiteAt, &b.NodeID, &b.PGImage, &b.PGData, &b.WALPrefix, &b.VolumeID)
	b.StatusDetail = backupFailure(b.StatusDetail) // one recorded before it was put into words
	return b, mapErr(err)
}

// CreateVolumeBackup is CreateBackup for a volume of an app.
func (s *Store) CreateVolumeBackup(ctx context.Context, v Volume, serviceID, envID uuid.UUID, trigger string) (Backup, error) {
	return scanBackup(s.db.QueryRow(ctx, `INSERT INTO backups (id,service_id,environment_id,kind,trigger,volume_id) VALUES ($1,$2,$3,'volume',$4,$5) RETURNING `+backupCols,
		ids.New(), serviceID, envID, trigger, v.ID))
}

func (s *Store) CreateBackup(ctx context.Context, serviceID, envID uuid.UUID, kind, trigger string) (Backup, error) {
	return scanBackup(s.db.QueryRow(ctx, `INSERT INTO backups (id,service_id,environment_id,kind,trigger) VALUES ($1,$2,$3,$4,$5) RETURNING `+backupCols,
		ids.New(), serviceID, envID, kind, trigger))
}

// SetBackupOffsite notes how a backup's copy to a place went. When the storage has changed since the
// copy was begun, it is not in the new one, and waits to be copied there.
func (s *Store) SetBackupOffsite(ctx context.Context, id uuid.UUID, place, key, status, detail string) error {
	return s.inPlace(ctx, place, func(tx pgx.Tx, still bool) error {
		if !still {
			if status == "uploaded" {
				if _, err := tx.Exec(ctx, `INSERT INTO left_copies (place, key, backup_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, place, key, id); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `UPDATE backups SET offsite_status='pending' WHERE id=$1 AND offsite_status='none' AND status='succeeded'`, id)
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE backups SET offsite_key=$2, offsite_status=$3, offsite_detail=$4,
			offsite_at=CASE WHEN $3='uploaded' THEN now() ELSE offsite_at END WHERE id=$1`, id, key, status, detail)
		return err
	})
}

// PendingOffsite returns successful backups whose off-site copy is missing.
func (s *Store) PendingOffsite(ctx context.Context) ([]Backup, error) {
	rows, err := s.db.Query(ctx, `SELECT `+backupCols+` FROM backups WHERE status='succeeded'
		AND offsite_status IN ('pending','failed') AND created_at > now() - interval '14 days' ORDER BY created_at LIMIT 20`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Backup, error) { return scanBackup(r) })
}

// SetBackupCluster records which Postgres cluster a base backup belongs to.
func (s *Store) SetBackupCluster(ctx context.Context, id uuid.UUID, image, pgdata, prefix string) error {
	_, err := s.db.Exec(ctx, `UPDATE backups SET pg_image=$2, pg_data=$3, wal_prefix=$4 WHERE id=$1`, id, image, pgdata, prefix)
	return err
}

// StampBaseBackups records the cluster of a database's base backups that do not say yet (those
// taken before its first rebuild).
func (s *Store) StampBaseBackups(ctx context.Context, serviceID, envID uuid.UUID, image, pgdata, prefix string) error {
	_, err := s.db.Exec(ctx, `UPDATE backups SET pg_image=$3, pg_data=$4, wal_prefix=$5
		WHERE service_id=$1 AND environment_id=$2 AND kind='base' AND pg_image=''`, serviceID, envID, image, pgdata, prefix)
	return err
}

// WALPrefix is where a database's WAL goes off-site: its own prefix once rebuilt, else the
// original one.
func (s *Store) WALPrefix(ctx context.Context, serviceID, envID uuid.UUID) string {
	var p string
	_ = s.db.QueryRow(ctx, `SELECT prefix FROM wal_shipping WHERE service_id=$1 AND environment_id=$2`, serviceID, envID).Scan(&p)
	if p == "" {
		return walPrefix(serviceID, envID)
	}
	return p
}

// SetWALPrefix moves a database's WAL to a new off-site prefix (a new cluster after a rebuild, or
// back after a Roll Back); what was shipped is forgotten with it.
func (s *Store) SetWALPrefix(ctx context.Context, serviceID, envID uuid.UUID, prefix string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO wal_shipping (service_id,environment_id,prefix) VALUES ($1,$2,$3)
		ON CONFLICT (service_id,environment_id) DO UPDATE SET prefix=$3, last_shipped='', last_shipped_at=NULL, last_error='', updated_at=now()`,
		serviceID, envID, prefix)
	return err
}

// SetWALShipping records a shipping round. archiveBytes is the archive's size, nil when the agent
// did not measure it (an agent from before ADR 0047). What was shipped to a place that is not the
// storage any more is not noted; without a place nothing was.
func (s *Store) SetWALShipping(ctx context.Context, serviceID, envID uuid.UUID, place, last, errMsg string, archiveBytes *int64) error {
	return s.inPlace(ctx, place, func(tx pgx.Tx, still bool) error {
		if !still {
			last = ""
			if place != "" {
				errMsg = ""
			}
		}
		return setWALShipping(ctx, tx, serviceID, envID, last, errMsg, archiveBytes)
	})
}

func setWALShipping(ctx context.Context, tx pgx.Tx, serviceID, envID uuid.UUID, last, errMsg string, archiveBytes *int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO wal_shipping (service_id,environment_id,last_shipped,last_shipped_at,last_error,archive_bytes)
		VALUES ($1,$2,$3,CASE WHEN $3<>'' THEN now() END,$4,$5)
		ON CONFLICT (service_id,environment_id) DO UPDATE SET
		  last_shipped=CASE WHEN $3<>'' THEN $3 ELSE wal_shipping.last_shipped END,
		  last_shipped_at=CASE WHEN $3<>'' THEN now() ELSE wal_shipping.last_shipped_at END,
		  last_error=$4, archive_bytes=coalesce($5, wal_shipping.archive_bytes), updated_at=now()`,
		serviceID, envID, last, errMsg, archiveBytes)
	return err
}

type WALStatus struct {
	LastShipped   string     `json:"lastShipped"`
	LastShippedAt *time.Time `json:"lastShippedAt"`
	LastError     string     `json:"lastError"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	// ArchiveBytes is the local archive's size when the agent last measured it (ADR 0047).
	ArchiveBytes *int64 `json:"archiveBytes"`
}

func (s *Store) GetWALShipping(ctx context.Context, serviceID, envID uuid.UUID) (*WALStatus, error) {
	var w WALStatus
	err := s.db.QueryRow(ctx, `SELECT last_shipped,last_shipped_at,last_error,updated_at,archive_bytes FROM wal_shipping WHERE service_id=$1 AND environment_id=$2`,
		serviceID, envID).Scan(&w.LastShipped, &w.LastShippedAt, &w.LastError, &w.UpdatedAt, &w.ArchiveBytes)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &w, nil
}

func (s *Store) FinishBackup(ctx context.Context, id uuid.UUID, status, detail, location, sha string, size int64) error {
	detail = storable(detail)
	_, err := s.db.Exec(ctx, `UPDATE backups SET status=$2, status_detail=$3, location=$4, sha256=$5, size_bytes=$6, finished_at=now() WHERE id=$1`,
		id, status, detail, location, sha, size)
	return err
}

// InterruptBackups closes what a control plane that stopped left open. A backup nobody recorded the
// end of cannot be restored, so it failed; a test restore without an end tested nothing, and the
// next one is due as if it had not been.
func (s *Store) InterruptBackups(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, `UPDATE backups SET status='failed', finished_at=now(),
		status_detail='Servera restarted while it was being made' WHERE status IN ('pending','running')`); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `DELETE FROM restore_drills WHERE status='running'`)
	return err
}

func (s *Store) SetBackupRunning(ctx context.Context, id, nodeID uuid.UUID) error {
	_, err := s.db.Exec(ctx, `UPDATE backups SET status='running', node_id=$2 WHERE id=$1`, id, nodeID)
	return err
}

func (s *Store) GetBackup(ctx context.Context, id uuid.UUID) (Backup, error) {
	return scanBackup(s.db.QueryRow(ctx, `SELECT `+backupCols+` FROM backups WHERE id=$1`, id))
}

// ListBackups lists the newest hundred of a database, or of each volume of an app, newest first.
func (s *Store) ListBackups(ctx context.Context, serviceID, envID uuid.UUID) ([]Backup, error) {
	rows, err := s.db.Query(ctx, `SELECT `+backupCols+` FROM (SELECT *, row_number() OVER (PARTITION BY volume_id ORDER BY created_at DESC) AS nth
		FROM backups WHERE service_id=$1 AND environment_id=$2) b WHERE nth <= 100 ORDER BY created_at DESC`, serviceID, envID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Backup, error) { return scanBackup(r) })
}

// ---- audit ----------------------------------------------------------------------------

func (s *Store) Audit(ctx context.Context, workspaceID *uuid.UUID, actorID *uuid.UUID, actorKind, action, targetKind string, targetID *uuid.UUID, data any) {
	raw, _ := json.Marshal(data)
	if raw == nil || string(raw) == "null" {
		raw = []byte("{}")
	}
	// With a token: which one, and what its holder says it is (ADR 0108). A revoked token is gone, so
	// its name is written down too.
	var token *uuid.UUID
	var tokenName, agent *string
	if p := principal(ctx); p != nil && p.Scope != nil && actorID != nil && *actorID == p.UserID {
		token, tokenName = &p.Scope.TokenID, &p.Scope.Name
		if p.Agent != "" {
			agent = &p.Agent
		}
	}
	_, _ = s.db.Exec(ctx, `INSERT INTO audit_log (id,workspace_id,actor_id,actor_kind,action,target_kind,target_id,data,token_id,token_name,agent_name)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		ids.New(), workspaceID, actorID, actorKind, action, targetKind, targetID, raw, token, tokenName, agent)
}

// StandbyPrimaries are the databases (service, environment) that have a standby (ADR 0032).
func (s *Store) StandbyPrimaries(ctx context.Context) (map[[2]uuid.UUID]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT s.standby_of, i.environment_id FROM services s
		JOIN service_instances i ON i.service_id = s.id
		WHERE s.standby_of IS NOT NULL AND s.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]uuid.UUID]bool{}
	for rows.Next() {
		var p, e uuid.UUID
		if err := rows.Scan(&p, &e); err != nil {
			return nil, err
		}
		out[[2]uuid.UUID{p, e}] = true
	}
	return out, rows.Err()
}

// StandbyOf returns the standby of a database in an environment, if it has one.
func (s *Store) StandbyOf(ctx context.Context, primaryID, envID uuid.UUID) (Service, error) {
	return scanService(s.db.QueryRow(ctx, `SELECT `+prefixCols("s.", serviceCols)+` FROM services s
		JOIN service_instances i ON i.service_id = s.id
		WHERE s.standby_of = $1 AND i.environment_id = $2 AND s.deleted_at IS NULL`, primaryID, envID))
}

// StandbysOf returns every standby of a database, in any environment.
func (s *Store) StandbysOf(ctx context.Context, primaryID uuid.UUID) ([]Service, error) {
	rows, err := s.db.Query(ctx, `SELECT `+serviceCols+` FROM services WHERE standby_of = $1 AND deleted_at IS NULL`, primaryID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Service, error) { return scanService(r) })
}

// HandOverStandby gives a promoted standby's volume to its database (ADR 0032), in one transaction:
// the database's old deployment is retired at once (no drain) and its volume, on the lost server,
// detached and kept under a name that says what it is; the standby's volume becomes the database's,
// the database is placed on the standby's server, and the standby service is deleted. It returns the
// previous volume's name.
func (s *Store) HandOverStandby(ctx context.Context, db, standby Service, envID, node, oldDeployment uuid.UUID) (string, error) {
	previous := db.Slug + "-previous-" + time.Now().UTC().Format("20060102-1504")
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if err := holdReferences(ctx, tx, db.ProjectID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE deployments SET status='removed', status_detail='replaced by its standby after its server was lost',
			finished_at=now() - interval '1 hour', updated_at=now()
			WHERE service_id=$1 AND environment_id=$2 AND status = ANY($3)`, db.ID, envID, inUseStatuses()); err != nil {
			return err
		}
		var dbVol, sbVol uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM volumes WHERE service_id=$1 AND environment_id=$2 AND deleted_at IS NULL`, db.ID, envID).Scan(&dbVol); err != nil {
			return fmt.Errorf("the database's volume: %w", err)
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM volumes WHERE service_id=$1 AND environment_id=$2 AND deleted_at IS NULL`, standby.ID, envID).Scan(&sbVol); err != nil {
			return fmt.Errorf("the standby's volume: %w", err)
		}
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM volumes WHERE id=$1`, dbVol).Scan(&name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE volumes SET service_id=NULL, name=$2, updated_at=now() WHERE id=$1`, dbVol, previous); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE volumes SET service_id=$2, name=$3, node_id=$4, updated_at=now() WHERE id=$1`, sbVol, db.ID, name, node); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE service_instances SET node_id=$3 WHERE service_id=$1 AND environment_id=$2`, db.ID, envID, node); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE deployments SET status='removed', status_detail='promoted to be its database', finished_at=now() - interval '1 hour', updated_at=now()
			WHERE service_id=$1 AND status = ANY($2)`, standby.ID, inUseStatuses()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE services SET deleted_at=now() WHERE id=$1`, standby.ID)
		return err
	})
	return previous, err
}

// previousDataPattern is the name a takeover gives the data it leaves on the lost server (HandOverStandby).
const previousDataPattern = `-previous-[0-9]{8}-[0-9]{4}$`

// SupersedePreviousData keeps the latest previous data of each database on each server and deletes
// the older copies (ADR 0076): a database taken over again and again would otherwise fill the
// servers it left. A deleted copy's data is removed a day later, like any deleted volume (ADR 0039),
// so it can still be copied out until then. It returns how many copies it deleted.
func (s *Store) SupersedePreviousData(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, `UPDATE volumes SET deleted_at = now(), updated_at = now() WHERE id IN (
		SELECT id FROM (
			SELECT id, row_number() OVER (
				PARTITION BY environment_id, node_id, regexp_replace(name, $1, '')
				ORDER BY substring(name from '-previous-([0-9]{8}-[0-9]{4})$') DESC, updated_at DESC, id DESC) AS rank
			FROM volumes
			WHERE service_id IS NULL AND deleted_at IS NULL AND node_id IS NOT NULL AND name ~ $1
		) copies WHERE rank > 1)`, previousDataPattern)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// RemoveEnvironment deletes an environment: its deployments stop, its volumes are deleted (their
// data is removed a day later, ADR 0039), its domains and TCP proxies go.
func (s *Store) RemoveEnvironment(ctx context.Context, envID uuid.UUID, d *deletion) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		by, err := d.record(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE deployments SET status='removed', finished_at=now() - interval '1 hour', updated_at=now()
			WHERE environment_id=$1 AND status = ANY($2)`, envID, retiredOnDeleteStatuses()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE volumes SET deleted_at=now(), deletion_id=$2 WHERE environment_id=$1 AND deleted_at IS NULL`, envID, by); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM domains WHERE environment_id=$1`, envID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM tcp_proxies WHERE environment_id=$1`, envID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE environments SET deleted_at=now(), deletion_id=$2 WHERE id=$1`, envID, by)
		return err
	})
}

// SoftDeleteVolume marks one volume of a stopped service deleted. While other services use it, it is refused
// (conflictError).
func (s *Store) SoftDeleteVolume(ctx context.Context, id, serviceID, envID uuid.UUID, d *deletion) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		by, err := d.record(ctx, tx)
		if err != nil {
			return err
		}
		if err := s.holdUnshared(within(ctx, tx), `v.id=$1`, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE volumes SET deleted_at=now(), deletion_id=$4 WHERE id=$1 AND service_id=$2 AND environment_id=$3 AND deleted_at IS NULL`, id, serviceID, envID, by)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}
