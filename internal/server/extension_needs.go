package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/extui"
	"github.com/servera-build/servera/internal/ids"
)

// The permission "needs" (ADR 0129): up to three lines of an extension in the list of what needs a person
// (needs.go), for administrators, who are the ones that see its pages. A line that appears is announced
// once, through the channels and phones that are there; one that goes is not, and neither is one whose
// words change. Past five a day the lines still appear, in silence.

var extensionNeedsRoutes = []extensionRoute{
	{Method: http.MethodPut, Path: "/needs/{key}", Permission: mayNeeds, Handler: (*Server).putExtensionNeed},
	{Method: http.MethodDelete, Path: "/needs/{key}", Permission: mayNeeds, Handler: (*Server).deleteExtensionNeed},
}

const (
	extensionNeedTitle  = 80
	extensionNeedDetail = 160

	extensionLostAfter = 10 * time.Minute // without a sign of life, Servera says so itself
)

type extensionNeedLine struct {
	Rank    string     `json:"rank"`
	Title   string     `json:"title"`
	Detail  string     `json:"detail"`
	Page    string     `json:"page"`
	Project *uuid.UUID `json:"project"`
}

func (n *extensionNeedLine) check() error {
	if n.Page == "" {
		n.Page = "home"
	}
	switch {
	case n.Rank != needBroken && n.Rank != needWaiting:
		return validationError{errors.New("The rank is broken or waiting")}
	case !extui.PageID(n.Page):
		return validationError{errors.New("This page is not the id of one")}
	}
	if err := extui.Words("title", n.Title, extensionNeedTitle, true); err != nil {
		return err
	}
	return extui.Words("detail", n.Detail, extensionNeedDetail, false)
}

// PUT /needs/{key}
func (s *Server) putExtensionNeed(w http.ResponseWriter, r *http.Request, e *extension) {
	key := chi.URLParam(r, "key")
	var in extensionNeedLine
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		s.failExtension(w, validationError{errors.New("This is no line: " + err.Error())})
		return
	}
	if !extui.PageID(key) {
		s.failExtension(w, validationError{errors.New("The key is written like the id of a page")})
		return
	}
	if err := in.check(); err != nil {
		s.failExtension(w, validationError{err})
		return
	}
	changed, announce, err := s.store.saveExtensionNeed(r.Context(), e.ID, key, in)
	switch {
	case errors.Is(err, errTooManyNeeds):
		s.tooMany(w, time.Minute, "An extension has at most %d lines: take one back first", extensionNeeds)
		return
	case errors.Is(err, errExtensionLeaving):
		s.failExtension(w, &extensionError{Status: http.StatusConflict, Code: "leaving", Message: "The extension is being removed"})
		return
	case err != nil:
		s.failExtension(w, err)
		return
	}
	if changed {
		s.live.publish(liveChange{Kind: "extension", Action: "extension.needs", Target: &e.ID}) // runNeeds looks again
	}
	if announce {
		s.announceExtensionNeed(e, key, in)
	}
	w.WriteHeader(http.StatusNoContent)
}

var (
	errTooManyNeeds     = errors.New("too many lines")
	errExtensionLeaving = errors.New("the extension is being removed")
)

// saveExtensionNeed writes a line, and says whether it is another than before, and whether it is new and may
// be announced.
func (s *Store) saveExtensionNeed(ctx context.Context, extension uuid.UUID, key string, n extensionNeedLine) (changed, announce bool, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var state string // held, so that two calls do not both count to two
		if err := tx.QueryRow(ctx, `SELECT state FROM extensions WHERE id = $1 FOR UPDATE`, extension).Scan(&state); err != nil {
			return mapErr(err)
		}
		if state != "installed" {
			return errExtensionLeaving
		}
		if n.Project != nil {
			var sees bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM extension_projects ep JOIN projects p ON p.id = ep.project_id AND p.deleted_at IS NULL
				WHERE ep.extension_id = $1 AND p.id = $2)`, extension, n.Project).Scan(&sees); err != nil {
				return err
			}
			if !sees {
				return ErrNotFound
			}
		}
		var same bool
		err := tx.QueryRow(ctx, `SELECT (rank, title, detail, page, project_id) IS NOT DISTINCT FROM ($3::text, $4::text, $5::text, $6::text, $7::uuid)
			FROM extension_needs WHERE extension_id = $1 AND key = $2`, extension, key, n.Rank, n.Title, n.Detail, n.Page, n.Project).Scan(&same)
		if changed = !same; err == nil {
			if same {
				return nil
			}
			_, err = tx.Exec(ctx, `UPDATE extension_needs SET rank = $3, title = $4, detail = $5, page = $6, project_id = $7 WHERE extension_id = $1 AND key = $2`,
				extension, key, n.Rank, n.Title, n.Detail, n.Page, n.Project)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var lines, said int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM extension_needs WHERE extension_id = $1),
			(SELECT count(*) FROM extension_notified WHERE extension_id = $1 AND at > now() - interval '1 day')`, extension).Scan(&lines, &said); err != nil {
			return err
		}
		if lines >= extensionNeeds {
			return errTooManyNeeds
		}
		if _, err := tx.Exec(ctx, `INSERT INTO extension_needs (extension_id, key, rank, title, detail, page, project_id) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			extension, key, n.Rank, n.Title, n.Detail, n.Page, n.Project); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM extension_notified WHERE extension_id = $1 AND at <= now() - interval '1 day'`, extension); err != nil {
			return err
		}
		if announce = said < extensionNotifies; !announce {
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO extension_notified (extension_id) VALUES ($1)`, extension)
		return err
	})
	return changed && err == nil, announce && err == nil, err
}

func (s *Server) announceExtensionNeed(e *extension, key string, n extensionNeedLine) {
	ev := &Event{ID: ids.New(), Type: EventExtensionNotice, Timestamp: time.Now().UTC(), Message: e.Name + ": " + n.Title, URL: s.extensionURL(e.ID, n.Page),
		Extension: map[string]any{"id": e.ID, "name": e.Name, "key": key, "rank": n.Rank, "page": n.Page}}
	if n.Detail != "" {
		ev.Message = strings.TrimSuffix(ev.Message, ".") + ". " + n.Detail
	}
	if n.Project != nil {
		ev.projectID = *n.Project // a channel may be for some projects only
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.dispatchChannels(ctx, ev)
	}()
}

// DELETE /needs/{key}
func (s *Server) deleteExtensionNeed(w http.ResponseWriter, r *http.Request, e *extension) {
	tag, err := s.store.db.Exec(r.Context(), `DELETE FROM extension_needs WHERE extension_id = $1 AND key = $2`, e.ID, chi.URLParam(r, "key"))
	if err != nil {
		s.failExtension(w, err)
		return
	}
	if tag.RowsAffected() > 0 {
		s.live.publish(liveChange{Kind: "extension", Action: "extension.needs", Target: &e.ID})
	}
	w.WriteHeader(http.StatusNoContent)
}

// extensionURL is a page of an extension in the dashboard.
func (s *Server) extensionURL(id uuid.UUID, page string) string {
	return s.publicURL() + "/settings/extensions/" + id.String() + "/" + page
}

// ---- in the list ---------------------------------------------------------------------

// extensionNeeds: the lines of extensions, and those of them that have fallen silent.
func (s *Server) extensionNeeds(ctx context.Context, sc *needScope, snap *needsSnapshot) error {
	opens := func(id uuid.UUID, page string) NeedAction {
		return NeedAction{Label: "Open", Place: "extension", ExtensionID: &id, Page: page}
	}
	rows, err := s.store.db.Query(ctx, `SELECT e.id, e.name, n.key, n.rank, n.title, n.detail, n.page, n.project_id, n.since
		FROM extension_needs n JOIN extensions e ON e.id = n.extension_id
		WHERE e.state = 'installed' AND '`+mayNeeds+`' = ANY(e.permissions) ORDER BY n.since, n.key`)
	if err != nil {
		return err
	}
	var id uuid.UUID
	var name, key string
	var n extensionNeedLine
	var since time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &name, &key, &n.Rank, &n.Title, &n.Detail, &n.Page, &n.Project, &since}, func() error {
		row := Need{ID: "extension:" + id.String() + ":" + key + ":" + strconv.FormatInt(since.Unix(), 10), // one that came back is another
			Rank: n.Rank, Title: n.Title, Detail: n.Detail, Where: name, Since: since, adminOnly: true, Snoozable: n.Rank == needWaiting, Action: opens(id, n.Page)}
		if n.Project != nil {
			p, there := sc.projects[*n.Project]
			if !there { // deleted: it comes back with the project
				n.Project = nil
				return nil
			}
			// The project first, as everywhere: in it the clients leave that part out, and never whose words these are.
			row.ProjectID, row.Where = &p.ID, p.Name+" · "+name
		}
		n.Project = nil
		snap.rows = append(snap.rows, row)
		return nil
	}); err != nil {
		return err
	}

	all, err := s.store.Extensions(ctx)
	if err != nil {
		return err
	}
	if n := s.extensionUpdateNeed(all); n != nil {
		snap.rows = append(snap.rows, *n)
	}

	// Until it has run this long itself, the silence is the control plane's own.
	if sc.now.Sub(s.startedAt) < extensionLostAfter {
		return nil
	}
	for _, e := range all {
		heard := e.InstalledAt
		if e.HeardAt != nil {
			heard = *e.HeardAt
		}
		if e.Development || e.State != "installed" || e.ProjectID == nil || e.ServiceID == nil || e.EnvironmentID == nil || sc.now.Sub(heard) < extensionLostAfter {
			continue
		}
		should, err := s.extensionShouldRun(ctx, sc, e)
		if err != nil {
			return err
		}
		if !should {
			continue
		}
		row := Need{ID: "extension-silent:" + e.ID.String() + ":" + strconv.FormatInt(heard.Unix(), 10), Rank: needWaiting, Title: e.Name + " has not been heard from yet",
			Detail: "It was installed, and has not called Servera.", Since: heard, adminOnly: true, Snoozable: true, Action: opens(e.ID, "home")}
		if e.HeardAt != nil { // the time follows the title, in the reader's own
			row.Title, row.Detail, row.At = e.Name+" was last heard from", "Its pages show what it said then.", e.HeardAt
		}
		snap.rows = append(snap.rows, row)
	}
	return nil
}

// extensionUpdateNeed says that extensions have newer versions, in one row for all of them: it is only a
// suggestion, and the clients show one of those. The clients know it by its ID, and mark Settings → Extensions.
func (s *Server) extensionUpdateNeed(all []extension) *Need {
	var ids, names []string
	var one *extension
	var version string
	for i := range all {
		e := &all[i]
		if e.State != "installed" {
			continue
		}
		if u := s.extensionUpdate(e); u != nil {
			ids, names, one, version = append(ids, e.ID.String()+"@"+u.Version), append(names, e.Name), e, u.Version
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	n := &Need{ID: "extension-update:" + strings.Join(ids, ","), Rank: needIdea, adminOnly: true, Snoozable: true}
	switch len(names) {
	case 1:
		n.Title, n.Where = one.Name+" "+version+" is out", "Extensions"
		if version == "" {
			n.Title = one.Name + " can be updated"
		}
		n.Action = NeedAction{Label: "Open", Place: "extension", ExtensionID: &one.ID, Page: "home"}
		return n
	case 2:
		n.Title = names[0] + " and " + names[1] + " can be updated"
	default:
		n.Title = strconv.Itoa(len(names)) + " extensions can be updated"
	}
	n.Action = NeedAction{Label: "Open", Place: "settings", Section: "extensions"}
	return n
}

// needsOfExtensions gives what is wrong with the apps of extensions to administrators: nobody is a member
// of their projects, so nobody would see it. What only the author can better is left out.
func (s *Server) needsOfExtensions(ctx context.Context, snap *needsSnapshot) error {
	rows, err := s.store.db.Query(ctx, `SELECT p.id FROM projects p JOIN workspaces w ON w.id = p.workspace_id AND w.system WHERE p.deleted_at IS NULL`)
	if err != nil {
		return err
	}
	of, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil || len(of) == 0 {
		return err
	}
	kept := snap.rows[:0]
	for _, n := range snap.rows {
		if n.ProjectID != nil && slices.Contains(of, *n.ProjectID) {
			if n.notAdmin || n.Rank == needIdea {
				continue
			}
			n.adminOnly, n.projectAdm, n.ProjectID, n.Where = true, false, nil, "Extensions"
		}
		kept = append(kept, n)
	}
	snap.rows = kept
	return nil
}

// extensionShouldRun says whether an extension's service has been up long enough to have called. One that
// somebody stopped, that is being deployed, or whose server is away, has its own reason.
func (s *Server) extensionShouldRun(ctx context.Context, sc *needScope, e extension) (bool, error) {
	if sc.onAway(*e.ServiceID, *e.EnvironmentID) {
		return false, nil
	}
	states, err := s.instanceStates(ctx, e.ProjectID)
	if err != nil {
		return false, err
	}
	for _, n := range states {
		if n.ServiceID != *e.ServiceID || n.EnvironmentID != *e.EnvironmentID {
			continue
		}
		if n.State.Doing != "" || n.State.Is == isNone || n.State.Is == isStopped || n.State.Is == isDown || n.State.Is == isUnknown {
			return false, nil
		}
		var live *time.Time
		if err := s.store.db.QueryRow(ctx, `SELECT max(live_at) FROM deployments WHERE service_id = $1 AND environment_id = $2`, n.ServiceID, n.EnvironmentID).Scan(&live); err != nil {
			return false, err
		}
		return live == nil || sc.now.Sub(*live) >= extensionLostAfter, nil
	}
	return false, nil
}
