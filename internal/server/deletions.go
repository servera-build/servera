package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/servera-build/servera/internal/ids"
)

// Deleted things can be put back (ADR 0100). A deletion keeps what it took: the rows it marked carry
// its id, their data stays on the servers, and the domains, ports and live deployments are recorded.
// Until keep_until one request puts all of it back. After that, or when a person says so at the
// dashboard, the data goes for good.

// deletedKind is what was deleted.
type deletedKind string

const (
	deletedProject     deletedKind = "project"
	deletedEnvironment deletedKind = "environment"
	deletedService     deletedKind = "service"
	deletedVolume      deletedKind = "volume"
)

func (deletedKind) Enum() []any {
	return []any{deletedProject, deletedEnvironment, deletedService, deletedVolume}
}

// deletion is one to record. A nil deletion deletes without keeping: a preview's environment and a
// standby, which are copies.
type deletion struct {
	Kind      deletedKind
	Subject   uuid.UUID
	Name      string
	ProjectID uuid.UUID
	By        *uuid.UUID
	ActorKind string
	Keep      time.Duration
}

func (s *Server) newDeletion(r *http.Request, kind deletedKind, subject uuid.UUID, name string, project uuid.UUID) *deletion {
	p := principal(r.Context())
	actor := p.Kind
	if p.device() {
		actor = "app" // a person at their paired app, not a script holding a token
	}
	return &deletion{Kind: kind, Subject: subject, Name: name, ProjectID: project, By: &p.UserID, ActorKind: actor, Keep: s.cfg.KeepDeleted}
}

// scopes are the conditions, on service_id and environment_id, that pick a deletion's rows; $1 is
// its subject.
var deletionScopes = map[deletedKind]string{
	deletedProject:     `service_id IN (SELECT id FROM services WHERE project_id=$1 AND deleted_at IS NULL)`,
	deletedEnvironment: `environment_id=$1`,
	deletedService:     `service_id=$1`,
	deletedVolume:      `false AND service_id=$1`,
}

// record writes d down before its rows are touched, and returns its id for them (nil for nil).
func (d *deletion) record(ctx context.Context, tx pgx.Tx) (*uuid.UUID, error) {
	if d == nil {
		return nil, nil
	}
	id := ids.New()
	scope := deletionScopes[d.Kind]
	_, err := tx.Exec(ctx, `INSERT INTO deletions (id, workspace_id, project_id, kind, subject_id, name, deleted_by, actor_kind, keep_until, domains, tcp_proxies, live)
		SELECT $2, p.workspace_id, p.id, $4, $1, $5, $6, $7, now() + make_interval(secs => $8),
			(SELECT coalesce(jsonb_agg(to_jsonb(x)), '[]') FROM domains x WHERE `+scope+`),
			(SELECT coalesce(jsonb_agg(to_jsonb(x)), '[]') FROM tcp_proxies x WHERE `+scope+`),
			(SELECT coalesce(array_agg(x.id), '{}') FROM deployments x WHERE `+scope+` AND x.status = ANY($9))
		FROM projects p WHERE p.id=$3`,
		d.Subject, id, d.ProjectID, string(d.Kind), d.Name, d.By, d.ActorKind, d.Keep.Seconds(), currentStatuses())
	return &id, err
}

// Deleted is something that can still be put back.
type Deleted struct {
	// ID is the deleted thing's own id.
	ID          uuid.UUID    `json:"id"`
	Kind        deletedKind  `json:"kind"`
	Name        string       `json:"name"`
	Mark        *serviceMark `json:"mark,omitempty" description:"Of a service: what its icon is chosen by."`
	WorkspaceID uuid.UUID    `json:"workspaceId"`
	ProjectID   uuid.UUID    `json:"projectId"`
	Project     string       `json:"project"`
	DeletedAt   time.Time    `json:"deletedAt"`
	// KeptUntil: after this its data is removed from the servers.
	KeptUntil time.Time `json:"keptUntil"`
	Extension bool      `json:"extension,omitempty" description:"The project of an extension: it comes back installed, with what was agreed to. For administrators."`
	DeletedBy string    `json:"deletedBy,omitempty" description:"The person's name."`
	// ByToken: an API token deleted it, a script or an agent, in that person's name.
	ByToken  bool  `json:"byToken"`
	Services int   `json:"services" description:"How many services come back with it."`
	Bytes    int64 `json:"bytes" description:"How much its volumes hold."`
}

// serviceMark is what a service's icon is chosen by.
type serviceMark struct {
	Kind     string `json:"kind"`
	Template string `json:"template"`
	Icon     string `json:"icon"`
}

const deletedSQL = `SELECT d.subject_id, d.kind, d.name, d.workspace_id, d.project_id, p.name, d.deleted_at, d.keep_until, coalesce(u.name, ''), d.actor_kind = 'token',
	CASE WHEN d.kind = 'environment' THEN (SELECT count(DISTINCT x.service_id) FROM deployments x WHERE x.id = ANY(d.live))
		ELSE (SELECT count(*) FROM services s WHERE s.deletion_id = d.id) END,
	(SELECT coalesce(sum(v.used_bytes), 0)::bigint FROM volumes v WHERE v.deletion_id = d.id),
	(SELECT jsonb_build_object('kind', s.kind, 'template', s.template, 'icon', s.icon) FROM services s WHERE d.kind = 'service' AND s.id = d.subject_id),
	d.extension IS NOT NULL
	FROM deletions d JOIN projects p ON p.id = d.project_id LEFT JOIN users u ON u.id = d.deleted_by
	WHERE d.restored_at IS NULL AND d.gone_at IS NULL AND d.keep_until > now()`

func scanDeleted(r pgx.CollectableRow) (Deleted, error) {
	var d Deleted
	return d, r.Scan(&d.ID, &d.Kind, &d.Name, &d.WorkspaceID, &d.ProjectID, &d.Project, &d.DeletedAt, &d.KeptUntil, &d.DeletedBy, &d.ByToken, &d.Services, &d.Bytes, &d.Mark, &d.Extension)
}

// Deleted lists what a member of its workspace can still put back, newest first. What went with a
// deleted project is not listed on its own: the project is. Administrators see the extensions'.
func (s *Store) Deleted(ctx context.Context, userID uuid.UUID) ([]Deleted, error) {
	rows, err := s.db.Query(ctx, deletedSQL+` AND (d.kind = 'project' OR p.deleted_at IS NULL)
		AND (EXISTS (SELECT 1 FROM workspace_members m WHERE m.workspace_id = d.workspace_id AND m.user_id = $1)
			OR d.extension IS NOT NULL AND EXISTS (SELECT 1 FROM users a WHERE a.id = $1 AND a.admin AND a.disabled_at IS NULL))
		ORDER BY d.deleted_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanDeleted)
}

func (s *Store) DeletedByID(ctx context.Context, subject uuid.UUID) (Deleted, error) {
	rows, err := s.db.Query(ctx, deletedSQL+` AND d.subject_id = $1`, subject)
	if err != nil {
		return Deleted{}, err
	}
	d, err := pgx.CollectExactlyOneRow(rows, scanDeleted)
	return d, mapErr(err)
}

// deletedServices are a project's services that can still be put back, by slug and by name in small
// letters: what a variable that leads to one of them calls it.
func (s *Store) deletedServices(ctx context.Context, projectID uuid.UUID) (map[string]GoneService, error) {
	rows, err := s.db.Query(ctx, `SELECT sv.id, sv.name, sv.slug FROM deletions d JOIN services sv ON sv.id = d.subject_id
		WHERE d.kind = 'service' AND d.project_id = $1 AND d.restored_at IS NULL AND d.gone_at IS NULL AND d.keep_until > now()
		ORDER BY d.deleted_at`, projectID)
	if err != nil {
		return nil, err
	}
	out := map[string]GoneService{}
	var gone GoneService
	var slug string
	_, err = pgx.ForEachRow(rows, []any{&gone.ID, &gone.Name, &slug}, func() error {
		out[slug], out[strings.ToLower(gone.Name)] = gone, gone
		return nil
	})
	return out, err
}

// ExpireDeletions lets go of what was kept long enough: from now on its data may be removed.
func (s *Store) ExpireDeletions(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, `UPDATE deletions SET gone_at=now() WHERE restored_at IS NULL AND gone_at IS NULL AND keep_until <= now()`)
	return tag.RowsAffected(), err
}

// ForgetOver removes what nothing needs any more: rows of the one list that are not hidden any longer,
// and deletions that are over, once no server or bucket holds data of theirs. What such a one recorded,
// its domains and ports, goes at once.
func (s *Store) ForgetOver(ctx context.Context) error {
	for _, q := range []string{
		`DELETE FROM need_snoozes WHERE until <= now()`,
		`UPDATE deletions SET domains='[]', tcp_proxies='[]' WHERE (restored_at IS NOT NULL OR gone_at IS NOT NULL) AND (domains <> '[]' OR tcp_proxies <> '[]')`,
		`DELETE FROM deletions d WHERE (gone_at IS NOT NULL OR restored_at IS NOT NULL AND live = '{}')
			AND NOT EXISTS (SELECT 1 FROM volumes v WHERE v.deletion_id=d.id AND v.node_id IS NOT NULL AND v.purged_at IS NULL)
			AND NOT EXISTS (SELECT 1 FROM bucket_instances b JOIN services sv ON sv.id=b.service_id JOIN environments e ON e.id=b.environment_id
				JOIN projects p ON p.id=sv.project_id WHERE d.id IN (sv.deletion_id, e.deletion_id, p.deletion_id))`,
	} {
		if _, err := s.db.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// restored is what came back.
type restored struct {
	id            uuid.UUID // the deletion's
	Kind          deletedKind
	Name          string
	ProjectID     uuid.UUID
	EnvironmentID *uuid.UUID
	ServiceID     *uuid.UUID
	// Live are the deployments to start again: those that were live.
	Live []uuid.UUID
	// Notes say, in a sentence each, what could not come back as it was.
	Notes []string
}

// Restore puts a deleted thing back, all of it or nothing. What another deletion still holds (a
// service of a restored environment that was deleted on its own) goes to that one.
func (s *Store) Restore(ctx context.Context, subject uuid.UUID) (restored, error) {
	var out restored
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// The names check runs row by row here, so one taken name does not fail the whole.
		if _, err := tx.Exec(ctx, `SET CONSTRAINTS domains_names_disjoint IMMEDIATE`); err != nil {
			return err
		}
		var id uuid.UUID
		var domains, ports []json.RawMessage
		var deleted time.Time
		if _, err := tx.Exec(ctx, `SELECT 1 FROM projects WHERE id=(SELECT project_id FROM deletions WHERE subject_id=$1 AND restored_at IS NULL AND gone_at IS NULL) FOR NO KEY UPDATE`, subject); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id, kind, name, project_id, domains, tcp_proxies, live, deleted_at FROM deletions
			WHERE subject_id=$1 AND restored_at IS NULL AND gone_at IS NULL FOR UPDATE`, subject).
			Scan(&id, &out.Kind, &out.Name, &out.ProjectID, &domains, &ports, &out.Live, &deleted); err != nil {
			return mapErr(err)
		}
		var before []Service
		if out.Kind == deletedService {
			var err error
			if before, err = listServices(ctx, tx, out.ProjectID); err != nil {
				return err
			}
		}
		if err := out.reviveSubject(ctx, tx, id, subject); err != nil {
			return err
		}
		// It may take a name that another one has been referenced by since. What was written before it was
		// deleted led to it, and does again.
		if out.Kind == deletedService {
			after, err := listServices(ctx, tx, out.ProjectID)
			if err != nil {
				return err
			}
			if err := s.followNames(ctx, tx, out.ProjectID, before, after, deleted); err != nil {
				return err
			}
		}
		volumes, err := out.reviveVolumes(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := out.reviveSharing(ctx, s, tx, id, subject, volumes); err != nil {
			return err
		}
		held, err := heldElsewhere(ctx, tx, out.ProjectID)
		if err != nil {
			return err
		}
		if err := out.reviveRows(ctx, tx, "domains", domains, held, func(row map[string]any) string {
			return fmt.Sprintf("%v is used by another service now.", row["hostname"])
		}); err != nil {
			return err
		}
		if err := out.reviveRows(ctx, tx, "tcp_proxies", ports, held, func(row map[string]any) string {
			return fmt.Sprintf("Public port %v is used by another service now; add a new one.", row["public_port"])
		}); err != nil {
			return err
		}
		// live stays until those deployments are queued again: a server that stops before finishes it at
		// its start (finishRestores).
		out.id = id
		_, err = tx.Exec(ctx, `UPDATE deletions SET restored_at=now(), live=$2 WHERE id=$1`, id, append([]uuid.UUID{}, out.Live...))
		return err
	})
	return out, err
}

// reviveSubject brings back the deleted thing and its services, under a new name where another
// thing has taken the old one meanwhile.
func (o *restored) reviveSubject(ctx context.Context, tx pgx.Tx, id, subject uuid.UUID) error {
	if o.Kind != deletedProject {
		var gone bool
		var project string
		if err := tx.QueryRow(ctx, `SELECT deleted_at IS NOT NULL, name FROM projects WHERE id=$1`, o.ProjectID).Scan(&gone, &project); err != nil {
			return err
		}
		if gone {
			return conflictError{errors.New("put the project " + project + " back first")}
		}
	}
	// taken renames a row when its slug is in use beside it.
	taken := func(table, scope string) error {
		var slug string
		var parent uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT slug, `+scope+` FROM `+table+` WHERE id=$1`, subject).Scan(&slug, &parent); err != nil {
			return err
		}
		next, err := uniqueSlug(ctx, tx, `SELECT 1 FROM `+table+` WHERE `+scope+`=$1 AND slug=$2 AND deleted_at IS NULL`, parent, slug)
		if err != nil {
			return err
		}
		name := o.Name
		if table == "services" { // another may have been given its name and has a slug of its own
			if name, err = freeServiceName(ctx, tx, parent, name); err != nil {
				return err
			}
		} else {
			name += strings.ReplaceAll(strings.TrimPrefix(next, slug), "-", " ") // Shop 2
		}
		if name != o.Name {
			o.Notes = append(o.Notes, fmt.Sprintf("Another %s is called %s now, so this one came back as %s.", o.Kind, o.Name, name))
		}
		more := ""
		if table == "services" { // the old holder of its address is gone, and another may have its name by now
			more = ", own_address=true"
		}
		_, err = tx.Exec(ctx, `UPDATE `+table+` SET deleted_at=NULL, deletion_id=NULL, slug=$2, name=$3`+more+` WHERE id=$1`, subject, next, name)
		return err
	}
	switch o.Kind {
	case deletedProject:
		var workspaceGone bool
		if err := tx.QueryRow(ctx, `SELECT w.deleted_at IS NOT NULL FROM projects p JOIN workspaces w ON w.id=p.workspace_id WHERE p.id=$1`, subject).Scan(&workspaceGone); err != nil {
			return err
		}
		if workspaceGone {
			return conflictError{errors.New("its workspace has been deleted")}
		}
		if err := taken("projects", "workspace_id"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE services SET deleted_at=NULL, deletion_id=NULL WHERE deletion_id=$1`, id); err != nil {
			return err
		}
		return reviveExtension(ctx, tx, id)
	case deletedEnvironment:
		o.EnvironmentID = &subject
		return taken("environments", "project_id")
	case deletedService:
		o.ServiceID = &subject
		return taken("services", "project_id")
	case deletedVolume:
		var service, env uuid.UUID
		var name, mount string
		var ready, occupied bool
		if err := tx.QueryRow(ctx, `SELECT v.service_id, v.environment_id, s.name, v.mount_path, s.deleted_at IS NULL AND e.deleted_at IS NULL,
				EXISTS (SELECT 1 FROM volumes o WHERE o.service_id=v.service_id AND o.environment_id=v.environment_id AND o.mount_path=v.mount_path AND o.deleted_at IS NULL)
				OR EXISTS (SELECT 1 FROM volume_mounts m JOIN volumes o ON o.id=m.volume_id AND o.environment_id=v.environment_id AND o.deleted_at IS NULL
					WHERE m.service_id=v.service_id AND (starts_with(m.mount_path || '/', v.mount_path || '/') OR starts_with(v.mount_path || '/', m.mount_path || '/')))
			FROM volumes v JOIN services s ON s.id=v.service_id JOIN environments e ON e.id=v.environment_id WHERE v.id=$1`, subject).
			Scan(&service, &env, &name, &mount, &ready, &occupied); err != nil {
			return mapErr(err)
		}
		if !ready {
			return conflictError{errors.New("put " + name + " back first")}
		}
		if occupied {
			return conflictError{fmt.Errorf("%s has another volume at %s now; delete that one first", name, mount)}
		}
		o.ServiceID, o.EnvironmentID = &service, &env
		o.Notes = append(o.Notes, "Deploy "+name+" to use it.")
	}
	return nil
}

// reviveVolumes brings back the volumes, and returns them. One whose server is gone has no data to come back
// with: its service is not started, because it would start empty.
func (o *restored) reviveVolumes(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]uuid.UUID, error) {
	// What belongs to a service or an environment that was deleted on its own waits for that one.
	if _, err := tx.Exec(ctx, `UPDATE volumes v SET deletion_id=CASE WHEN s.deleted_at IS NOT NULL THEN s.deletion_id ELSE e.deletion_id END
		FROM services s, environments e WHERE s.id=v.service_id AND e.id=v.environment_id AND v.deletion_id=$1
		AND (s.deleted_at IS NOT NULL OR e.deleted_at IS NOT NULL)`, id); err != nil {
		return nil, err
	}
	// One added since the last deployment never had a server, and has nothing to lose.
	rows, err := tx.Query(ctx, `UPDATE volumes v SET deleted_at=NULL, deletion_id=NULL WHERE deletion_id=$1 AND purged_at IS NULL
		AND (node_id IS NOT NULL OR used_bytes=0 AND NOT EXISTS (SELECT 1 FROM deployments d
			WHERE d.service_id=v.service_id AND d.environment_id=v.environment_id AND d.created_at >= v.created_at)) RETURNING id`, id)
	if err != nil {
		return nil, err
	}
	volumes, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT DISTINCT s.name, d.id FROM volumes v JOIN services s ON s.id=v.service_id
		LEFT JOIN deployments d ON d.service_id=v.service_id AND d.environment_id=v.environment_id AND d.id=ANY($2)
		WHERE v.deletion_id=$1 ORDER BY 1`, id, o.Live)
	if err != nil {
		return nil, err
	}
	type lost struct {
		service    string
		deployment *uuid.UUID
	}
	empty, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (lost, error) {
		var l lost
		return l, r.Scan(&l.service, &l.deployment)
	})
	if err != nil {
		return nil, err
	}
	for _, l := range empty {
		note := "The data of " + l.service + " was on a server that has been removed: it is not running. Restore a backup into it."
		if !slices.Contains(o.Notes, note) {
			o.Notes = append(o.Notes, note)
		}
		if l.deployment != nil {
			o.Live = slices.DeleteFunc(o.Live, func(d uuid.UUID) bool { return d == *l.deployment })
		}
	}
	return volumes, nil
}

// holder is the deletion that still holds a service or an environment; nil when it kept nothing.
type holder struct{ services, environments map[uuid.UUID]*uuid.UUID }

func (h holder) of(service, env uuid.UUID) (by *uuid.UUID, held bool) {
	if by, held = h.services[service]; held {
		return by, true
	}
	by, held = h.environments[env]
	return by, held
}

func heldElsewhere(ctx context.Context, tx pgx.Tx, project uuid.UUID) (holder, error) {
	h := holder{map[uuid.UUID]*uuid.UUID{}, map[uuid.UUID]*uuid.UUID{}}
	for table, into := range map[string]map[uuid.UUID]*uuid.UUID{"services": h.services, "environments": h.environments} {
		rows, err := tx.Query(ctx, `SELECT id, deletion_id FROM `+table+` WHERE project_id=$1 AND deleted_at IS NOT NULL`, project)
		if err != nil {
			return h, err
		}
		var id uuid.UUID
		var by *uuid.UUID
		if _, err := pgx.ForEachRow(rows, []any{&id, &by}, func() error { into[id] = by; return nil }); err != nil {
			return h, err
		}
	}
	return h, nil
}

// reviveRows inserts recorded domains or TCP ports again. A row whose name is taken is left out, with a
// note.
func (o *restored) reviveRows(ctx context.Context, tx pgx.Tx, table string, recorded []json.RawMessage, held holder, takenNote func(map[string]any) string) error {
	if len(recorded) == 0 {
		return nil
	}
	for _, raw := range recorded {
		var row map[string]any
		var at struct {
			ServiceID     uuid.UUID `json:"service_id"`
			EnvironmentID uuid.UUID `json:"environment_id"`
		}
		if err := errors.Join(json.Unmarshal(raw, &row), json.Unmarshal(raw, &at)); err != nil {
			return err
		}
		if by, ok := held.of(at.ServiceID, at.EnvironmentID); ok {
			if by != nil {
				if _, err := tx.Exec(ctx, `UPDATE deletions SET `+table+`=`+table+` || jsonb_build_array($2::jsonb) WHERE id=$1`, *by, raw); err != nil {
					return err
				}
			}
			continue
		}
		err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error { return insertRecorded(ctx, sp, table, raw) })
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" { // unique_violation
			o.Notes = append(o.Notes, takenNote(row))
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// insertRecorded inserts a row written down as JSON. Only the columns that still exist are named, so one
// added by an upgrade in between takes its default.
func insertRecorded(ctx context.Context, tx pgx.Tx, table string, raw json.RawMessage) error {
	rows, err := tx.Query(ctx, `SELECT quote_ident(column_name) FROM information_schema.columns
		WHERE table_schema=current_schema() AND table_name=$1 AND $2::jsonb ? column_name`, table, raw)
	if err != nil {
		return err
	}
	cols, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	list := strings.Join(cols, ",")
	_, err = tx.Exec(ctx, `INSERT INTO `+table+` (`+list+`) SELECT `+list+` FROM jsonb_populate_record(NULL::`+table+`, $1)`, raw)
	return err
}

// ---- API ------------------------------------------------------------------------------

type deletedParams struct {
	ID uuid.UUID `path:"deletedID" json:"-" description:"The deleted thing's own id."`
}

type listDeletedRequest struct {
	Workspace string `query:"workspace" json:"-" description:"Only this workspace's."`
	Project   string `query:"project" json:"-" description:"Only this project's."`
}

type deletedList struct {
	// KeepHours is how long this installation keeps what is deleted; 0 when it keeps nothing.
	KeepHours int       `json:"keepHours"`
	Items     []Deleted `json:"items" nullable:"false"`
}

type restoreDeletedResponse struct {
	Kind          deletedKind `json:"kind"`
	ProjectID     uuid.UUID   `json:"projectId"`
	EnvironmentID *uuid.UUID  `json:"environmentId,omitempty"`
	ServiceID     *uuid.UUID  `json:"serviceId,omitempty"`
	// Starting is how many services start again.
	Starting int      `json:"starting"`
	Notes    []string `json:"notes" nullable:"false" description:"What could not come back as it was, one sentence each."`
}

var deletionRoutes = []route{
	{Method: http.MethodGet, Path: "/deleted", Access: accessSignedIn,
		Description: "What was deleted and can still be put back, newest first.",
		Request:     listDeletedRequest{}, Response: deletedList{}, Handler: (*Server).listDeleted},
	{Method: http.MethodPost, Path: "/deleted/{deletedID}/restore", Access: accessSignedIn, NoAsk: changesBack,
		Description: "Puts it back with its data, domains and ports, and starts what was running. It takes the role that deleting it takes. 409 while what it belongs to is itself deleted.",
		Request:     deletedParams{}, Response: restoreDeletedResponse{}, Handler: (*Server).restoreDeleted},
	{Method: http.MethodDelete, Path: "/deleted/{deletedID}", Access: accessSignedIn, NoAsk: personOnly,
		Description: "Removes it for good now. Only from the dashboard or a paired app: no API token can.",
		Request:     deletedParams{}, Status: http.StatusNoContent, Handler: (*Server).purgeDeleted},
}

// deletedRole is the role that deletes a thing, and so puts it back.
func deletedRole(kind deletedKind) string {
	if kind == deletedProject {
		return "owner"
	}
	return "admin"
}

// deletedRoleOf is the caller's role in the workspace of something deleted, within the token's
// limits; empty when the caller may not know that it exists.
func (s *Server) deletedRoleOf(r *http.Request, d Deleted) string {
	p := principal(r.Context())
	if !p.Scope.allowsProject(d.ProjectID) {
		return ""
	}
	role, err := s.store.WorkspaceRole(r.Context(), p.UserID, d.WorkspaceID)
	if err != nil {
		return ""
	}
	return p.Scope.capRole(role)
}

func (s *Server) listDeleted(w http.ResponseWriter, r *http.Request) {
	all, err := s.store.Deleted(r.Context(), principal(r.Context()).UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	workspace, project := r.URL.Query().Get("workspace"), r.URL.Query().Get("project")
	scope := principal(r.Context()).Scope
	out := deletedList{KeepHours: int(s.cfg.KeepDeleted.Hours()), Items: []Deleted{}}
	for _, d := range all {
		if scope.allowsProject(d.ProjectID) && (workspace == "" || d.WorkspaceID.String() == workspace) && (project == "" || d.ProjectID.String() == project) {
			out.Items = append(out.Items, d)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// deletedFromURL loads what the URL names and checks that the caller may decide about it.
func (s *Server) deletedFromURL(r *http.Request) (Deleted, error) {
	id, err := uuidParam(r, "deletedID")
	if err != nil {
		return Deleted{}, err
	}
	d, err := s.store.DeletedByID(r.Context(), id)
	if err != nil {
		return d, err
	}
	switch role := s.deletedRoleOf(r, d); {
	case role == "":
		return d, ErrNotFound
	case d.Extension:
		return d, nil // only an administrator has a role there
	case !can(role, deletedRole(d.Kind)):
		return d, errForbidden
	}
	return d, nil
}

func (s *Server) restoreDeleted(w http.ResponseWriter, r *http.Request) {
	d, err := s.deletedFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if d.Extension && !s.requireSession(w, r) { // as installing does
		return
	}
	back, err := s.store.Restore(r.Context(), d.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// It is back, and nobody asks again: what ran starts even if the browser has gone away meanwhile.
	r = r.WithContext(context.WithoutCancel(r.Context()))
	out := restoreDeletedResponse{Kind: back.Kind, ProjectID: back.ProjectID, EnvironmentID: back.EnvironmentID, ServiceID: back.ServiceID, Notes: append([]string{}, back.Notes...)}
	// Buckets first: the services that use them read their new keys as they start.
	if err := s.reviveBuckets(r.Context()); err != nil {
		s.log.Warn("restore: bucket keys", "err", err)
		out.Notes = append(out.Notes, "A bucket could not get its keys back yet; Servera tries again within the hour.")
	}
	out.Starting = s.startAgain(r.Context(), back.id, back.Live, &principal(r.Context()).UserID)
	s.kickGitHooks()
	if d.Extension { // nobody reads what is written down for its project
		s.audit(r, nil, "extension.restore", "extension", nil, map[string]any{"name": back.Name, "notes": back.Notes})
	} else {
		s.audit(r, &back.ProjectID, string(back.Kind)+".restore", string(back.Kind), &d.ID, map[string]any{"name": back.Name, "notes": back.Notes})
	}
	s.hub.PushAll(r.Context())
	writeJSON(w, http.StatusOK, out)
}

// finishRestores starts what a restore brought back and did not come to start before Servera stopped.
func (s *Server) finishRestores(ctx context.Context) {
	rows, err := s.store.db.Query(ctx, `SELECT id, live FROM deletions WHERE restored_at IS NOT NULL AND live <> '{}'`)
	if err != nil {
		s.log.Warn("restores to finish", "err", err)
		return
	}
	type half struct {
		ID   uuid.UUID
		Live []uuid.UUID
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[half])
	if err != nil || len(list) == 0 {
		return
	}
	if err := s.reviveBuckets(ctx); err != nil {
		s.log.Warn("restore: bucket keys", "err", err)
	}
	for _, h := range list {
		if n := s.startAgain(ctx, h.ID, h.Live, nil); n > 0 {
			s.log.Info("started what was put back before the restart", "services", n)
		}
	}
}

// startAgain runs the deployments that were live again: the same image and settings, databases first. A
// service that was deployed since it came back is left alone.
func (s *Server) startAgain(ctx context.Context, deletion uuid.UUID, live []uuid.UUID, by *uuid.UUID) int {
	type again struct {
		dep      Deployment
		database bool
	}
	var list []again
	for _, id := range live {
		dep, err := s.store.GetDeployment(ctx, id)
		if err != nil {
			continue
		}
		sv, err := s.store.GetService(ctx, dep.ServiceID)
		if err != nil {
			continue // its service was deleted on its own
		}
		if _, err := s.store.GetEnvironment(ctx, dep.EnvironmentID); err != nil {
			continue
		}
		var since bool
		if err := s.store.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM deployments d JOIN deletions x ON x.id=$3
			WHERE d.service_id=$1 AND d.environment_id=$2 AND d.created_at > x.restored_at)`, dep.ServiceID, dep.EnvironmentID, deletion).Scan(&since); err != nil || since {
			continue
		}
		list = append(list, again{dep, sv.Kind == "database"})
	}
	slices.SortStableFunc(list, func(a, b again) int {
		switch {
		case a.database == b.database:
			return 0
		case a.database:
			return -1
		}
		return 1
	})
	started, all := 0, true
	for _, a := range list {
		d := Deployment{ServiceID: a.dep.ServiceID, EnvironmentID: a.dep.EnvironmentID, NodeID: a.dep.NodeID, Trigger: "undelete", TriggeredBy: by,
			Config: a.dep.Config, Source: sameImageSource(a.dep)}
		if err := s.createDeployment(ctx, &d); err != nil {
			s.log.Error("restore: start again", "deployment", a.dep.ID, "err", err)
			all = false
			continue
		}
		_ = s.store.SetDeploymentSettings(ctx, d.ID, a.dep.Settings)
		started++
	}
	if started > 0 {
		s.deployer.kick()
	}
	if all {
		if _, err := s.store.db.Exec(ctx, `UPDATE deletions SET live='{}' WHERE id=$1`, deletion); err != nil {
			s.log.Warn("restore: record what started", "err", err)
		}
	}
	return started
}

func (s *Server) purgeDeleted(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	d, err := s.deletedFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	// With a project goes what was deleted in it before: nothing lists that any more.
	if _, err := s.store.db.Exec(r.Context(), `UPDATE deletions SET gone_at=now() WHERE (subject_id=$1 OR project_id=$1) AND restored_at IS NULL AND gone_at IS NULL`, d.ID); err != nil {
		s.fail(w, err)
		return
	}
	if d.Extension {
		s.audit(r, nil, "extension.purge", "extension", nil, map[string]string{"name": d.Name})
	} else {
		s.audit(r, &d.ProjectID, string(d.Kind)+".purge", string(d.Kind), &d.ID, map[string]string{"name": d.Name})
	}
	go func() {
		ctx := context.WithoutCancel(r.Context())
		s.collectVolumes(ctx)
		s.reconcileBuckets(ctx)
	}()
	w.WriteHeader(http.StatusNoContent)
}
