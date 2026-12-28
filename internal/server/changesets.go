package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
)

// Change sets (ADR 0056). What a service would get on its next deploy is what differs between its
// running deployment and its saved settings and variables; nothing is stored until then. This file
// says it in detail (each setting with its old and new value, each variable by name, and who made
// each change), puts one change back at a time, and deploys reviewed changes together with a note
// that stays in the environment's history.

// SettingChange is one setting that differs from the running deployment's.
type SettingChange struct {
	Path string          `json:"path" description:"The setting, as in the service's configuration: deploy.replicas, build.builder. A volume that was added is volume, with its mount path. deploy.startCommand stands for deploy.startArgs too: its value is a list where those run."`
	From json.RawMessage `json:"from" description:"Its value in the running deployment; null when it was not set."`
	To   json.RawMessage `json:"to" description:"Its saved value; null when it is no longer set."`
	By   string          `json:"by,omitempty" description:"Who changed it last, when the audit log says."`
	At   *time.Time      `json:"at,omitempty"`
}

// changeableSections are the parts of the configuration a deploy applies, and a discard restores.
var changeableSections = []string{"source", "build", "deploy", "networking"}

// startPath is the one setting that what a service starts with is, as text or as a list (ADR 0132): each
// takes the other's place, so they change, are put back and are copied together.
const startPath = "deploy.startCommand"

// configLeaves flattens the configuration's deploy-applied sections into dotted paths and their
// JSON values: an object is descended into, anything else (a list included) is one value. The
// update window is left out: it applies without a deploy (ADR 0053).
func configLeaves(c model.ServiceConfig) map[string]json.RawMessage {
	args := c.Deploy.Args()
	c.Source.AutoUpdate, c.Deploy.StartArgs = nil, nil
	raw, _ := json.Marshal(c)
	var top map[string]json.RawMessage
	_ = json.Unmarshal(raw, &top)
	out := map[string]json.RawMessage{}
	var walk func(prefix string, v json.RawMessage)
	walk = func(prefix string, v json.RawMessage) {
		var obj map[string]json.RawMessage
		if bytes.HasPrefix(bytes.TrimSpace(v), []byte("{")) && json.Unmarshal(v, &obj) == nil {
			for k, child := range obj {
				walk(prefix+"."+k, child)
			}
			return
		}
		out[prefix] = v
	}
	for _, s := range changeableSections {
		if v, ok := top[s]; ok {
			walk(s, v)
		}
	}
	if len(args) > 0 {
		out[startPath], _ = json.Marshal(args)
	}
	return out
}

// isUnset says a value is the same as not being set: null, empty, zero or false. Saved settings
// omit those, and a deployment's may hold them; neither is a change.
func isUnset(v json.RawMessage) bool {
	switch string(bytes.TrimSpace(v)) {
	case "", "null", `""`, "0", "false", "[]", "{}":
		return true
	}
	return false
}

// zeroIsSet are the settings where zero is a value of its own: no overlap, and no instance of a
// function while nobody calls it.
var zeroIsSet = []string{"deploy.overlapSeconds", "deploy.scale.minInstances"}

// isUnsetAt is isUnset for one setting. The check of new versions is on when nothing is said (ADR
// 0105): there it is false that says something.
func isUnsetAt(path string, v json.RawMessage) bool {
	if path == "deploy.pageCheck" {
		return string(bytes.TrimSpace(v)) != "false"
	}
	return isUnset(v) && !(string(bytes.TrimSpace(v)) == "0" && slices.Contains(zeroIsSet, path))
}

// settingChanges lists the settings that differ between a deployment's and the saved ones.
func settingChanges(base, now model.ServiceConfig) []SettingChange {
	then, cur := configLeaves(base), configLeaves(now)
	paths := map[string]bool{}
	for p := range then {
		paths[p] = true
	}
	for p := range cur {
		paths[p] = true
	}
	out := []SettingChange{}
	for p := range paths {
		a, b := then[p], cur[p]
		if isUnsetAt(p, a) && isUnsetAt(p, b) || bytes.Equal(compactJSON(a), compactJSON(b)) {
			continue
		}
		out = append(out, SettingChange{Path: p, From: orNull(p, a), To: orNull(p, b)})
	}
	slices.SortFunc(out, func(x, y SettingChange) int { return strings.Compare(x.Path, y.Path) })
	return out
}

func compactJSON(v json.RawMessage) []byte {
	var buf bytes.Buffer
	if json.Compact(&buf, v) != nil {
		return v
	}
	return buf.Bytes()
}

func orNull(path string, v json.RawMessage) json.RawMessage {
	if isUnsetAt(path, v) {
		return json.RawMessage("null")
	}
	return compactJSON(v)
}

// restoreSetting puts one setting of cur back to its value in base (unset when base has none).
func restoreSetting(cur, base model.ServiceConfig, path string) (model.ServiceConfig, error) {
	parts := strings.Split(path, ".")
	if len(parts) < 2 || !slices.Contains(changeableSections, parts[0]) {
		return cur, validationError{errors.New("not a setting a deploy changes: " + path)}
	}
	if path == startPath {
		cur.Deploy.StartCommand, cur.Deploy.StartArgs = base.Deploy.StartCommand, base.Deploy.StartArgs
		return cur, nil
	}
	toMap := func(c model.ServiceConfig) map[string]any {
		raw, _ := json.Marshal(c)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
	cm, bm := toMap(cur), toMap(base)
	// The value in base, if the path exists there.
	var bv any
	found := true
	node := any(bm)
	for _, p := range parts {
		obj, ok := node.(map[string]any)
		if !ok {
			found = false
			break
		}
		if node, ok = obj[p]; !ok {
			found = false
			break
		}
	}
	if found {
		bv = node
	}
	// A function scales to zero where it has a scale at all: put back to having none, it loses all of it.
	if !found && path == "deploy.scale.minInstances" {
		parts = parts[:len(parts)-1]
	}
	// Set it in cur, making the objects on the way as needed.
	obj := cm
	for _, p := range parts[:len(parts)-1] {
		next, ok := obj[p].(map[string]any)
		if !ok {
			if !found {
				return cur, nil // neither has it
			}
			next = map[string]any{}
			obj[p] = next
		}
		obj = next
	}
	last := parts[len(parts)-1]
	if found {
		obj[last] = bv
	} else {
		delete(obj, last)
	}
	raw, _ := json.Marshal(cm)
	var out model.ServiceConfig
	if err := json.Unmarshal(raw, &out); err != nil {
		return cur, err
	}
	out.Source.AutoUpdate = cur.Source.AutoUpdate
	return out, nil
}

// ---- who made each change ------------------------------------------------------------------------

type changeAuthor struct {
	name string
	at   time.Time
}

// attributeChanges fills in who made each change, from the audit log since the deployment: a
// variable by the last edit that set or removed it, a setting by the last configuration saved with
// a new value for it. Edits recorded before entries carried their environment are not attributed.
func (s *Server) attributeChanges(ctx context.Context, sv Service, envID uuid.UUID, since time.Time, base model.ServiceConfig, c *ServiceChanges) {
	rows, err := s.store.db.Query(ctx, `SELECT a.action, a.data, a.created_at, coalesce(nullif(u.name, ''), u.email, '')
		FROM audit_log a LEFT JOIN users u ON u.id = a.actor_id
		WHERE ((a.target_kind = 'service' AND a.target_id = $1 AND a.action IN ('variables.update', 'service.config.update'))
			OR (a.target_kind = 'environment' AND a.target_id = $2 AND a.action = 'shared_variables.update')
			OR (a.action = 'volume.create' AND a.target_id IN (SELECT id FROM volumes WHERE service_id = $1 AND environment_id = $2))
			OR (a.action = 'volume.attach' AND a.data->>'service' = $1::text AND a.data->>'environment' = $2::text))
			AND a.created_at > $3
		ORDER BY a.created_at`, sv.ID, envID, since)
	if err != nil {
		return
	}
	defer rows.Close()
	own, shared := map[string]changeAuthor{}, map[string]changeAuthor{}
	settings := map[string]changeAuthor{}
	values := configLeaves(base)
	for rows.Next() {
		var action, name string
		var data []byte
		var at time.Time
		if rows.Scan(&action, &data, &at, &name) != nil {
			return
		}
		var d struct {
			Environment string          `json:"environment"`
			Set         []string        `json:"set"`
			Remove      []string        `json:"remove"`
			Config      json.RawMessage `json:"config"`
		}
		if json.Unmarshal(data, &d) != nil {
			continue
		}
		who := changeAuthor{name, at}
		switch action {
		case "volume.create", "volume.attach":
			settings[volumePath] = who
		case "shared_variables.update":
			for _, k := range append(d.Set, d.Remove...) {
				shared[k] = who
			}
		case "variables.update":
			if d.Environment != envID.String() {
				continue
			}
			for _, k := range append(d.Set, d.Remove...) {
				own[k] = who
			}
		case "service.config.update":
			var cfg model.ServiceConfig
			if d.Environment != envID.String() || json.Unmarshal(d.Config, &cfg) != nil {
				continue
			}
			saved := configLeaves(cfg)
			for p, v := range saved {
				if !bytes.Equal(orNull(p, values[p]), orNull(p, v)) {
					settings[p] = who
				}
				values[p] = v
			}
			for p, v := range values {
				if _, still := saved[p]; !still {
					if !isUnsetAt(p, v) {
						settings[p] = who
					}
					delete(values, p)
				}
			}
		}
	}
	for i := range c.Variables {
		if a, ok := own[c.Variables[i].Key]; ok {
			c.Variables[i].By, c.Variables[i].At = a.name, &a.at
		}
	}
	for i := range c.Shared {
		if a, ok := shared[c.Shared[i].Key]; ok {
			c.Shared[i].By, c.Shared[i].At = a.name, &a.at
		}
	}
	for i := range c.Fields {
		if a, ok := settings[c.Fields[i].Path]; ok {
			c.Fields[i].By, c.Fields[i].At = a.name, &a.at
		}
	}
}

// ---- the environment's changes, deployed together --------------------------------------------------

var changeSetRoutes = []route{
	{Method: http.MethodGet, Path: "/projects/{projectID}/changes", Access: accessViewer,
		Description: "Every service with changes waiting for a deploy in the environment, in detail.",
		Request:     projectEnvParams{}, Response: environmentChanges{}, Handler: (*Server).environmentChangesHandler},
	{Method: http.MethodPost, Path: "/projects/{projectID}/changes/deploy", Access: accessMember, NoAsk: shipsCode,
		Description: "Deploys the listed services (every service with changes when none is listed) as one change set, with its note.",
		Request:     deployChangesRequest{}, Response: deployChangesResponse{}, Status: http.StatusCreated, Handler: (*Server).deployChanges},
	{Method: http.MethodGet, Path: "/projects/{projectID}/change-sets", Access: accessViewer,
		Description: "The environment's deployed change sets, newest first, 30 at a time; pass before for older ones.",
		Request:     changeSetsRequest{}, Response: changeSetsResponse{}, Handler: (*Server).listChangeSets},
}

type environmentChanges struct {
	Services []serviceChangesEntry `json:"services" nullable:"false"`
}

type serviceChangesEntry struct {
	Service Service        `json:"service"`
	Changes ServiceChanges `json:"changes"`
}

func (c ServiceChanges) any() bool {
	return len(c.Fields) > 0 || len(c.Settings) > 0 || len(c.Variables) > 0 || len(c.Shared) > 0
}

// count is how many changes wait, each setting and variable once; a section described only as a
// whole (the start libraries, point-in-time recovery) counts once. The dashboard counts the same way.
func (c ServiceChanges) count() int {
	n := len(c.Fields) + len(c.Variables) + len(c.Shared)
	for _, s := range c.Settings {
		if s == changeDatabase || s == changeBackup {
			n++
		}
	}
	return n
}

// pendingChangesOf lists the environment's services with changes, attributed.
func (s *Server) pendingChangesOf(ctx context.Context, projectID, envID uuid.UUID) ([]serviceChangesEntry, error) {
	svcs, err := s.store.ListServices(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := []serviceChangesEntry{}
	for _, sv := range svcs {
		if _, err := s.store.GetInstance(ctx, sv.ID, envID); err != nil {
			continue // not in this environment
		}
		c, _, err := s.serviceChanges(ctx, sv, envID)
		if err != nil {
			return nil, err
		}
		if !c.any() {
			continue
		}
		if dep, err := s.pendingDeployment(ctx, sv.ID, envID); err == nil && dep != nil {
			if base, err := s.store.DeploymentSettings(ctx, dep.ID); err == nil {
				s.attributeChanges(ctx, sv, envID, dep.CreatedAt, base, &c)
			}
		}
		out = append(out, serviceChangesEntry{Service: sv, Changes: c})
	}
	return out, nil
}

func (s *Server) environmentChangesHandler(w http.ResponseWriter, r *http.Request) {
	p, envID, err := s.projectEnv(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	entries, err := s.pendingChangesOf(r.Context(), p.ID, envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, environmentChanges{Services: entries})
}

// projectEnv is the project in the URL, for someone with at least role min, and its environment
// in the query.
func (s *Server) projectEnv(r *http.Request, min string) (Project, uuid.UUID, error) {
	p, err := s.projectFromURL(r, min)
	if err != nil {
		return p, uuid.Nil, err
	}
	envID, err := envQuery(r)
	if err != nil {
		return p, uuid.Nil, err
	}
	if e, err := s.store.GetEnvironment(r.Context(), envID); err != nil || e.ProjectID != p.ID {
		return p, uuid.Nil, ErrNotFound
	}
	return p, envID, nil
}

type deployChangesRequest struct {
	projectEnvParams
	Services []uuid.UUID `json:"services,omitempty" description:"The services to deploy; every service with changes when empty."`
	Message  string      `json:"message,omitempty" description:"What the changes are for, at most 500 characters."`
}

type deployChangesResponse struct {
	ChangeSet   ChangeSet    `json:"changeSet"`
	Deployments []Deployment `json:"deployments" nullable:"false"`
	// Failed are the services whose deploy could not start, with why.
	Failed []deployFailure `json:"failed" nullable:"false"`
}

type deployFailure struct {
	ServiceID uuid.UUID `json:"serviceId"`
	Name      string    `json:"name"`
	Error     string    `json:"error"`
}

// errorText is what a person is told of an error: why it is refused, or in general words that it failed.
func errorText(err error) string {
	var v validationError
	if errors.As(err, &v) {
		return v.Error()
	}
	var c conflictError
	if errors.As(err, &c) {
		return c.Error()
	}
	return "the deploy could not start"
}

// ChangeSet is changes deployed together.
type ChangeSet struct {
	ID          uuid.UUID          `json:"id"`
	Message     string             `json:"message"`
	Author      string             `json:"author,omitempty"`
	CreatedAt   time.Time          `json:"createdAt"`
	Summary     []changeSetService `json:"summary" nullable:"false"`
	Deployments []changeSetDeploy  `json:"deployments" nullable:"false"`
}

type changeSetService struct {
	ServiceID uuid.UUID        `json:"serviceId"`
	Name      string           `json:"name"`
	Settings  []SettingChange  `json:"settings" nullable:"false"`
	Variables []VariableChange `json:"variables" nullable:"false"`
	Shared    []VariableChange `json:"shared" nullable:"false"`
}

type changeSetDeploy struct {
	ID           uuid.UUID        `json:"id"`
	ServiceID    uuid.UUID        `json:"serviceId"`
	Status       DeploymentStatus `json:"status"`
	StatusDetail string           `json:"statusDetail,omitempty"`
}

func (s *Server) deployChanges(w http.ResponseWriter, r *http.Request) {
	p, envID, err := s.projectEnv(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in deployChangesRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	in.Message = strings.TrimSpace(in.Message)
	if len([]rune(in.Message)) > 500 {
		s.fail(w, validationError{errors.New("the note is at most 500 characters")})
		return
	}
	entries, err := s.pendingChangesOf(r.Context(), p.ID, envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(in.Services) > 0 {
		// Every listed service is deployed; those with changes are described. A service the
		// dashboard shows as edited may have nothing the comparison sees (a bucket, a first deploy).
		listed := []serviceChangesEntry{}
		for _, id := range in.Services {
			i := slices.IndexFunc(entries, func(e serviceChangesEntry) bool { return e.Service.ID == id })
			if i >= 0 {
				listed = append(listed, entries[i])
				continue
			}
			sv, err := s.store.GetService(r.Context(), id)
			if err != nil || sv.ProjectID != p.ID {
				s.fail(w, validationError{errors.New("a listed service is not in this project")})
				return
			}
			if _, err := s.store.GetInstance(r.Context(), id, envID); err != nil {
				s.fail(w, validationError{errors.New(sv.Name + " is not in this environment")})
				return
			}
			listed = append(listed, serviceChangesEntry{Service: sv})
		}
		entries = listed
	}
	if len(entries) == 0 {
		s.fail(w, conflictError{errors.New("nothing is waiting for a deploy")})
		return
	}
	uid := principal(r.Context()).UserID
	cs := ChangeSet{ID: ids.New(), Message: in.Message, Summary: []changeSetService{}, Deployments: []changeSetDeploy{}}
	for _, e := range entries {
		if !e.Changes.any() {
			continue
		}
		vars := make([]VariableChange, len(e.Changes.Variables))
		for i, v := range e.Changes.Variables {
			vars[i] = VariableChange{Key: v.Key, Change: v.Change} // names only
		}
		shared := make([]VariableChange, len(e.Changes.Shared))
		for i, v := range e.Changes.Shared {
			shared[i] = VariableChange{Key: v.Key, Change: v.Change}
		}
		settings := make([]SettingChange, len(e.Changes.Fields))
		for i, f := range e.Changes.Fields {
			settings[i] = SettingChange{Path: f.Path, From: f.From, To: f.To}
		}
		cs.Summary = append(cs.Summary, changeSetService{ServiceID: e.Service.ID, Name: e.Service.Name, Settings: settings, Variables: vars, Shared: shared})
	}
	if err := s.store.CreateChangeSet(r.Context(), p.ID, envID, &uid, &cs); err != nil {
		s.fail(w, err)
		return
	}
	out := deployChangesResponse{ChangeSet: cs, Deployments: []Deployment{}, Failed: []deployFailure{}}
	for _, e := range entries {
		d, err := s.enqueueDeploymentOf(r.Context(), e.Service.ID, envID, "manual", &uid, "", &cs)
		if err != nil {
			out.Failed = append(out.Failed, deployFailure{ServiceID: e.Service.ID, Name: e.Service.Name, Error: errorText(err)})
			continue
		}
		out.Deployments = append(out.Deployments, d)
	}
	if len(out.Deployments) == 0 {
		// Nothing started: no set to keep in the history.
		_ = s.store.DeleteChangeSet(r.Context(), cs.ID)
		s.fail(w, validationError{errors.New(out.Failed[0].Name + ": " + out.Failed[0].Error)})
		return
	}
	s.audit(r, &p.ID, "changes.deploy", "environment", &envID, map[string]any{"changeSet": cs.ID, "message": cs.Message, "services": len(out.Deployments)})
	writeJSON(w, http.StatusCreated, out)
}

type changeSetsRequest struct {
	projectEnvParams
	Before string `query:"before" json:"-" description:"The createdAt of the last set of the previous page."`
}

type changeSetsResponse struct {
	ChangeSets []ChangeSet `json:"changeSets" nullable:"false"`
}

func (s *Server) listChangeSets(w http.ResponseWriter, r *http.Request) {
	_, envID, err := s.projectEnv(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var before *time.Time
	if b := r.URL.Query().Get("before"); b != "" {
		t, err := time.Parse(time.RFC3339Nano, b)
		if err != nil {
			s.fail(w, validationError{errors.New("before is a time from this list")})
			return
		}
		before = &t
	}
	sets, err := s.store.ChangeSets(r.Context(), envID, before, 30)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, changeSetsResponse{ChangeSets: sets})
}

func (s *Store) CreateChangeSet(ctx context.Context, projectID, envID uuid.UUID, author *uuid.UUID, cs *ChangeSet) error {
	summary, _ := json.Marshal(cs.Summary)
	return s.db.QueryRow(ctx, `INSERT INTO change_sets (id, project_id, environment_id, author_id, message, summary) VALUES ($1,$2,$3,$4,$5,$6)
		RETURNING created_at`, cs.ID, projectID, envID, author, cs.Message, summary).Scan(&cs.CreatedAt)
}

func (s *Store) DeleteChangeSet(ctx context.Context, id uuid.UUID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM change_sets WHERE id = $1`, id)
	return err
}

// ChangeSets are an environment's sets, newest first, with their deployments as they are now.
func (s *Store) ChangeSets(ctx context.Context, envID uuid.UUID, before *time.Time, limit int) ([]ChangeSet, error) {
	rows, err := s.db.Query(ctx, `SELECT c.id, c.message, coalesce(nullif(u.name, ''), u.email, ''), c.created_at, c.summary,
			coalesce((SELECT json_agg(json_build_object('id', d.id, 'serviceId', d.service_id, 'status', d.status, 'statusDetail', d.status_detail) ORDER BY d.created_at)
				FROM deployments d WHERE d.change_set_id = c.id), '[]')
		FROM change_sets c LEFT JOIN users u ON u.id = c.author_id
		WHERE c.environment_id = $1 AND ($2::timestamptz IS NULL OR c.created_at < $2)
		ORDER BY c.created_at DESC LIMIT $3`, envID, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ChangeSet, error) {
		var cs ChangeSet
		var summary, deps []byte
		if err := r.Scan(&cs.ID, &cs.Message, &cs.Author, &cs.CreatedAt, &summary, &deps); err != nil {
			return cs, err
		}
		cs.Summary, cs.Deployments = []changeSetService{}, []changeSetDeploy{}
		_ = json.Unmarshal(summary, &cs.Summary)
		_ = json.Unmarshal(deps, &cs.Deployments)
		return cs, nil
	})
}
