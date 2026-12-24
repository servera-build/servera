package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/plan"
	"github.com/servera-build/servera/internal/words"
)

// ---- Making what a plan says (ADR 0106) ---------------------------------------------------------
//
// Everything is one transaction: the project, its services, their variables, volumes and addresses,
// the deployments, and the plan's own note of what it made. A failure anywhere, or a server that
// stops in the middle, leaves nothing. What is outside the database is made before it (the folder's
// place among the uploads, a bucket) and taken back when it fails.

type applyPlanRequest struct {
	PlanID        uuid.UUID         `path:"planID" json:"-"`
	ProjectID     *uuid.UUID        `json:"projectId,omitempty" description:"The project to add to. Without it a new one is made."`
	Project       string            `json:"project,omitempty" description:"The new project's name; the folder's when it is left out."`
	WorkspaceID   *uuid.UUID        `json:"workspaceId,omitempty" description:"The new project's workspace. Defaults to the person's first."`
	EnvironmentID *uuid.UUID        `json:"environmentId,omitempty" description:"The environment it is deployed in; production when it is left out."`
	Update        bool              `json:"update,omitempty" description:"Deploy a new version of the services in the plan's update, where they are. Their settings and values stay; what is new is added."`
	Answers       map[string]string `json:"answers,omitempty" description:"Values by variable. An answer is used whatever the plan would have filled in; a database whose variables are all answered is not made."`
	Without       []string          `json:"without,omitempty" description:"Variables that stay empty on purpose, by name."`
	Start         map[string]string `json:"start,omitempty" description:"Start commands by app, for an app with askStart."`
	Databases     map[string]string `json:"databases,omitempty" description:"By kind: the service id of a database of the project to use instead of a new one."`
	Message       string            `json:"message,omitempty" description:"What the deployments of the folder say about themselves."`
	NodeID        *uuid.UUID        `json:"nodeId,omitempty" description:"The server everything runs on; Servera picks one when it is left out."`
}

type appliedPlan struct {
	Project     Project      `json:"project"`
	Environment Environment  `json:"environment"`
	Services    []Service    `json:"services" nullable:"false" description:"What was made or got a new version: apps in the plan's order, then databases."`
	Deployments []Deployment `json:"deployments" nullable:"false"`
	Updated     bool         `json:"updated" description:"Whether services that were there got a new version."`
}

// planResult is what the plan remembers of being applied.
type planResult struct {
	Project     uuid.UUID   `json:"project"`
	Environment uuid.UUID   `json:"environment"`
	Services    []uuid.UUID `json:"services"`
	Deployments []uuid.UUID `json:"deployments"`
	Updated     bool        `json:"updated"`
}

const codeMissing = "missing" // a plan needs values that only a person knows

// missingValues is the answer to an apply that lacks something.
type missingValues struct {
	Error   string         `json:"error"`
	Code    string         `json:"code"`
	Missing []missingValue `json:"missing"`
}

type missingValue struct {
	Name string   `json:"name,omitempty"`  // a variable, or
	App  string   `json:"start,omitempty"` // the app whose start command is not known
	Apps []string `json:"apps,omitempty"`
	Hint string   `json:"hint,omitempty"`
	File string   `json:"file,omitempty"`
}

func (m missingValue) String() string {
	if m.Name == "" {
		return "a start command for " + m.App
	}
	if m.Hint == "" || m.File == "" {
		return m.Name
	}
	return fmt.Sprintf("%s (%s says %q)", m.Name, m.File, m.Hint)
}

func missingAnswer(list []missingValue) missingValues {
	var words []string
	for _, m := range list {
		words = append(words, m.String())
	}
	return missingValues{Error: "missing: " + strings.Join(words, ", "), Code: codeMissing, Missing: list}
}

var errPlanGone = "this folder is no longer here: it is kept for an hour. Send it again"

// POST /plans/{planID}/apply
func (s *Server) applyPlan(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "planID")
	if err != nil {
		s.fail(w, err)
		return
	}
	var in applyPlanRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	ctx, who := r.Context(), principal(r.Context())
	pl, err := s.store.LockPlan(ctx, id, who.UserID)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, errPlanGone)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if pl.Result != nil {
		s.answerApplied(w, r, pl.Result)
		return
	}
	if pl.Plan.Kind == plan.KindUnclear {
		writeError(w, http.StatusUnprocessableEntity, pl.Plan.Problem)
		return
	}
	job := &planJob{s: s, id: id, plan: &pl.Plan, src: pl.Source, in: in, by: who.UserID}
	if in.Update {
		if pl.Source.Update == nil {
			writeError(w, http.StatusConflict, "this project has none of its apps")
			return
		}
		job.update = pl.Source.Update
		in.ProjectID, in.EnvironmentID = &job.update.ProjectID, &job.update.EnvironmentID
	}
	if job.project, job.env, job.workspace, err = s.planTarget(r, routeAccess(r), in.ProjectID, in.EnvironmentID, in.WorkspaceID); err != nil {
		s.refusePlan(w, r, err)
		return
	}
	if in.NodeID != nil {
		node, err := s.chosenNode(r, *in.NodeID)
		if err != nil {
			s.fail(w, err)
			return
		}
		job.node = &node
	}
	missing, err := job.prepare(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(missing) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, missingAnswer(missing))
		return
	}

	// From here on it is made or not, whether or not somebody still waits for the answer: a browser
	// that is closed while the last word is written would leave nobody knowing which.
	ctx = context.WithoutCancel(ctx)
	r = r.WithContext(ctx)
	result, made, err := job.run(ctx)
	switch {
	case errors.Is(err, errNotKnown):
		s.log.Error("a plan was applied, or not", "plan", id, "err", err)
		writeError(w, http.StatusServiceUnavailable, "the database did not answer: press Deploy again to see whether it was made")
		return
	case errors.Is(err, ErrNotFound) && job.project != nil:
		writeError(w, http.StatusConflict, "the project changed meanwhile: try again")
		return
	case err != nil:
		s.fail(w, err)
		return
	case !made: // another click was faster
		s.answerApplied(w, r, result)
		return
	}
	_ = os.Remove(s.planFile(id))
	var res planResult
	_ = json.Unmarshal(result, &res)
	if job.project == nil {
		s.audit(r, &res.Project, "project.create", "project", &res.Project, map[string]string{"name": job.name})
	}
	for _, sv := range job.made {
		s.audit(r, &res.Project, "service.create", "service", &sv.ID, map[string]string{"name": sv.Name, "template": sv.Template})
	}
	for _, d := range job.uploads {
		s.audit(r, &res.Project, "deployment.upload", "deployment", &d, map[string]any{"bytes": pl.Plan.Bytes})
	}
	for id, names := range job.set {
		s.audit(r, &res.Project, "variables.update", "service", &id, map[string]any{"environment": res.Environment, "set": names, "remove": nil, "seal": nil})
	}
	for id, cfg := range job.changed {
		s.audit(r, &res.Project, "service.config.update", "service", &id, map[string]any{"environment": res.Environment, "config": cfg})
	}
	// Every node learns of the new services before any of them starts (announceService).
	s.hub.PushAll(ctx)
	s.deployer.kick()
	if job.src.Repo != "" {
		s.kickGitHooks()
	}
	s.answerApplied(w, r, result)
}

// errNotKnown is an apply whose end nobody knows: the database went away with the last word.
var errNotKnown = errors.New("not known whether it was made")

// run makes everything in one transaction. made says that it was this run that made it.
func (j *planJob) run(ctx context.Context) (result []byte, made bool, err error) {
	once := func() error {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		made = false
		return j.s.store.atomically(ctx, func(ctx context.Context) error {
			locked, err := j.s.store.LockPlan(ctx, j.id, j.by)
			if err != nil {
				return err
			}
			if result = locked.Result; result != nil {
				return nil
			}
			res, err := j.make(ctx)
			if err != nil {
				return err
			}
			if result, err = json.Marshal(res); err != nil {
				return err
			}
			made = true
			return j.s.store.SetPlanResult(ctx, j.id, result)
		})
	}
	for try := 0; ; try++ {
		if err = once(); err == nil {
			return result, made, nil
		}
		// An error of the last word itself says nothing about what the database did with it. The plan
		// says it: it is locked until that transaction has ended, one way or the other.
		if made {
			ask, cancel := context.WithTimeout(ctx, 30*time.Second)
			after, readErr := j.s.store.LockPlan(ask, j.id, j.by)
			cancel()
			if readErr != nil {
				return nil, false, errors.Join(errNotKnown, err, readErr) // and nothing is taken back
			}
			if after.Result != nil {
				var ours, theirs planResult
				_ = json.Unmarshal(result, &ours)
				_ = json.Unmarshal(after.Result, &theirs)
				return after.Result, ours.Project == theirs.Project && slices.Equal(ours.Deployments, theirs.Deployments), nil
			}
		}
		j.undo(ctx)
		if !errors.Is(mapErr(err), ErrConflict) || try == 3 {
			return nil, false, err
		}
		// Something else took one of its names meanwhile: plan the names again.
		if j.compose != nil {
			if err := j.prepareCompose(ctx); err != nil {
				return nil, false, err
			}
		}
	}
}

// answerApplied shows what an applied plan made, as it is now, to somebody who may still see it.
func (s *Server) answerApplied(w http.ResponseWriter, r *http.Request, raw []byte) {
	ctx := r.Context()
	var res planResult
	if err := json.Unmarshal(raw, &res); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.authorizeProject(r, res.Project, routeAccess(r)); err != nil {
		s.fail(w, err)
		return
	}
	out := appliedPlan{Services: []Service{}, Deployments: []Deployment{}, Updated: res.Updated}
	var err error
	if out.Project, err = s.store.GetProject(ctx, res.Project); err == nil {
		out.Environment, err = s.store.GetEnvironment(ctx, res.Environment)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	services, err := s.store.ServicesByID(ctx, res.Services)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, id := range res.Services {
		if sv, ok := services[id]; ok {
			out.Services = append(out.Services, sv)
		}
	}
	for _, id := range res.Deployments {
		if d, err := s.store.GetDeployment(ctx, id); err == nil {
			out.Deployments = append(out.Deployments, d)
		}
	}
	writeJSON(w, http.StatusCreated, out)
}

// planJob is one apply of a plan.
type planJob struct {
	s         *Server
	id        uuid.UUID
	plan      *plan.Plan
	src       planSource
	in        applyPlanRequest
	by        uuid.UUID
	project   *Project // nil: a new one
	env       *Environment
	workspace uuid.UUID
	node      *Node
	update    *planUpdate

	name    string // the project's
	compose *composePreview
	have    hasVariables
	without map[string][]string // what the apps that are there go without already
	extra   map[string]string   // answers for variables that nobody planned

	linked  bool // the folder is among the uploads
	buckets []BucketInstance
	made    []Service
	uploads []uuid.UUID
	set     map[uuid.UUID][]string            // variables of services that were there
	changed map[uuid.UUID]model.ServiceConfig // and their settings
}

func (j *planJob) answered(name string) bool { return strings.TrimSpace(j.in.Answers[name]) != "" }

// lacks reports whether a variable is to be set for an app: always for a new one, and for one that
// is there when it does not have it yet, or when it was answered.
func (j *planJob) lacks(app, name string) bool {
	return j.have.lacks(app, name) || j.answered(name)
}

// prepare finds what is missing, and does what cannot be done inside the transaction.
func (j *planJob) prepare(ctx context.Context) (missing []missingValue, err error) {
	if j.in.Project == "" {
		j.in.Project = j.plan.Name
	}
	if j.name, err = givenName(j.in.Project, projectNameMax); err != nil {
		return nil, err
	}
	if err := (variablesPatch{Set: j.in.Answers, Seal: j.in.Without}).validate(); err != nil {
		return nil, err
	}
	j.in.Message = words.Cut(j.in.Message, 200)
	if j.plan.Compose != "" {
		for kind, id := range j.in.Databases {
			if id != "" && id != "new" {
				return nil, validationError{fmt.Errorf("databases: %s names its own %s, so none of the project can take its place", j.plan.Compose, kind)}
			}
		}
	}
	if j.update != nil {
		if j.have, j.without, err = j.s.variablesOf(ctx, j.env.ID, j.update.Services); err != nil {
			return nil, err
		}
	}
	for _, v := range j.plan.Variables {
		if j.update != nil && v.File == j.plan.Compose && v.File != "" {
			// Its values were written into the services when they were made: only for what is new in
			// them is one missing.
			if slices.Contains(j.update.Ask, v.Name) && !j.answered(v.Name) && !slices.Contains(j.in.Without, v.Name) {
				missing = append(missing, missingValue{Name: v.Name, Apps: v.Apps, Hint: v.Hint, File: v.File})
			}
			continue
		}
		if v.From == plan.FromPerson && !v.Optional && !j.answered(v.Name) && !slices.Contains(j.in.Without, v.Name) &&
			slices.ContainsFunc(v.Apps, func(a string) bool { return j.lacks(a, v.Name) }) {
			missing = append(missing, missingValue{Name: v.Name, Apps: v.Apps, Hint: v.Hint, File: v.File})
		}
	}
	for _, a := range j.plan.Apps {
		if _, there := j.have[a.Name]; a.AskStart && !there && strings.TrimSpace(j.in.Start[a.Name]) == "" {
			missing = append(missing, missingValue{App: a.Name})
		}
	}
	j.extra = map[string]string{}
	for name, value := range j.in.Answers {
		if !slices.ContainsFunc(j.plan.Variables, func(v plan.Variable) bool { return v.Name == name }) && strings.TrimSpace(value) != "" {
			j.extra[name] = value
		}
	}
	if len(missing) > 0 || j.plan.Compose == "" || j.update != nil {
		return missing, nil
	}
	return nil, j.prepareCompose(ctx)
}

// undo takes back what a failed apply made outside the database.
func (j *planJob) undo(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	if j.linked {
		_ = os.Remove(j.upload())
		j.linked = false
	}
	for _, b := range j.buckets {
		_ = j.s.garage.deleteKey(ctx, b.AccessKeyID)
		_ = j.s.garage.deleteBucket(ctx, b.GarageBucketID)
	}
	j.buckets, j.made, j.uploads, j.set, j.changed = nil, nil, nil, nil, nil
}

func (j *planJob) upload() string {
	return filepath.Join(j.s.uploadDir(), j.id.String()+".tar.gz")
}

// link puts the folder among the uploads, where the building server fetches it. It is the same file
// under a second name: it takes no space, and the plan's goes when the plan does.
func (j *planJob) link() error {
	if j.src.Repo != "" || j.linked {
		return nil
	}
	if err := os.MkdirAll(j.s.uploadDir(), 0o700); err != nil {
		return err
	}
	err := os.Link(j.s.planFile(j.id), j.upload())
	if errors.Is(err, os.ErrExist) { // left by a server that stopped in the middle: the same bytes
		err = nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return validationError{errors.New(errPlanGone)}
	}
	j.linked = err == nil
	return err
}

// make writes everything into the transaction that ctx carries.
func (j *planJob) make(ctx context.Context) (*planResult, error) {
	if err := j.link(); err != nil {
		return nil, err
	}
	p, env := j.project, j.env
	if p == nil {
		np, ne, err := j.s.store.CreateProject(ctx, j.workspace, j.name, "")
		if err != nil {
			return nil, err
		}
		p, env = &np, &ne
	}
	res := &planResult{Project: p.ID, Environment: env.ID, Services: []uuid.UUID{}, Deployments: []uuid.UUID{}, Updated: j.update != nil}
	existing, err := j.s.store.ListServices(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	m := &planMaker{planJob: j, project: *p, env: *env, existing: existing, res: res}
	if j.plan.Compose != "" {
		return res, m.fromCompose(ctx)
	}
	return res, m.apps(ctx)
}

// planMaker makes the services in a project.
type planMaker struct {
	*planJob
	project  Project
	env      Environment
	existing []Service
	res      *planResult
	taken    map[string]bool // the slugs in use, and those the names would have
	of       map[string]Service
	db       map[string]Service // by the database's name in the plan
	hosts    map[string]string
}

// free is a name nothing else in the project has.
func (m *planMaker) free(name string) string {
	if m.taken == nil {
		m.taken = map[string]bool{}
		for _, sv := range m.existing {
			// One that was renamed keeps the slug of its first name.
			m.taken[model.Slugify(sv.Name)], m.taken[sv.Slug] = true, true
		}
	}
	got := freeName(name, "", m.taken)
	m.taken[model.Slugify(got)] = true
	return got
}

func (m *planMaker) apps(ctx context.Context) error {
	m.of, m.db, m.hosts = map[string]Service{}, map[string]Service{}, map[string]string{}
	if err := m.updated(); err != nil {
		return err
	}
	places := m.places()
	// Databases first: the apps' variables name them.
	fresh := []Service{}
	for _, d := range m.plan.Databases {
		sv, isNew, err := m.database(ctx, d, places)
		if err != nil {
			return err
		}
		if isNew {
			fresh = append(fresh, sv)
		}
	}
	for i := range m.plan.Apps {
		if err := m.app(ctx, &m.plan.Apps[i], places); err != nil {
			return err
		}
	}
	for _, a := range m.plan.Apps {
		if err := m.address(ctx, a); err != nil {
			return err
		}
	}
	for _, a := range m.plan.Apps {
		if err := m.variables(ctx, a, m.plan.Variables); err != nil {
			return err
		}
	}
	// A database is on its way before the apps that wait for it.
	for _, sv := range fresh {
		if err := m.deploy(ctx, sv, DeploymentSource{}, "create"); err != nil {
			return err
		}
	}
	for _, a := range m.plan.Apps {
		sv := m.of[a.Name]
		src, trigger := m.source(a), "cli"
		if m.src.Repo != "" {
			src, trigger = DeploymentSource{}, "create"
		}
		if err := m.deploy(ctx, sv, src, trigger); err != nil {
			return err
		}
	}
	for _, a := range m.plan.Apps {
		m.res.Services = append(m.res.Services, m.of[a.Name].ID)
	}
	for _, sv := range fresh {
		m.res.Services = append(m.res.Services, sv.ID)
	}
	return nil
}

// updated finds the services that get a new version.
func (m *planMaker) updated() error {
	if m.update == nil {
		return nil
	}
	for name, id := range m.update.Services {
		i := slices.IndexFunc(m.existing, func(sv Service) bool { return sv.ID == id })
		if i < 0 {
			return ErrNotFound // deleted since the folder was read
		}
		m.of[name] = m.existing[i]
	}
	return nil
}

// source is the folder as an app's deployment remembers it.
func (m *planMaker) source(a plan.App) DeploymentSource {
	f := &FolderSource{Name: m.plan.Name, By: m.by, Stack: a.Stack}
	if m.src.Compose != "" {
		f.Compose = hashOf(m.src.Compose)
	}
	for _, name := range append(slices.Clone(m.without[a.Name]), m.in.Without...) {
		if !m.answered(name) && !slices.Contains(f.Without, name) {
			f.Without = append(f.Without, name)
		}
	}
	changed := ""
	if m.update != nil {
		changed = m.src.Changed[a.Name]
	}
	return DeploymentSource{Upload: m.id.String(), UploadSHA256: m.src.SHA256, Message: firstNonEmpty(m.in.Message, changed, "Uploaded"), Folder: f}
}

func hashOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// places are where the new cards go on the map, beside what is there.
func (m *planMaker) places() map[string][2]float64 {
	var nodes []layoutNode
	var edges [][2]string
	for _, a := range m.plan.Apps {
		nodes = append(nodes, layoutNode{ID: "app " + a.Name, Name: a.Name})
	}
	for _, d := range m.plan.Databases {
		nodes = append(nodes, layoutNode{ID: "db " + d.Name, Name: d.Name, Database: true})
		for _, a := range d.Apps {
			edges = append(edges, [2]string{"app " + a, "db " + d.Name})
		}
	}
	for _, v := range m.plan.Variables {
		for _, a := range v.Apps {
			if v.From == plan.FromAddress && v.Of != a {
				edges = append(edges, [2]string{"app " + a, "app " + v.Of})
			}
		}
	}
	offset := 0.0
	for _, sv := range m.existing {
		offset = max(offset, sv.CanvasX+layoutColumn)
	}
	out := layeredLayout(nodes, edges)
	for id, at := range out {
		out[id] = [2]float64{at[0] + offset, at[1]}
	}
	return out
}

// create adds a service, on the chosen server when there is one.
func (m *planMaker) create(ctx context.Context, ns NewService, at [2]float64) (Service, error) {
	ns.ProjectID, ns.CanvasX, ns.CanvasY, ns.Placed = m.project.ID, at[0], at[1], true
	if err := ns.Config.Validate(); err != nil {
		return Service{}, validationError{err}
	}
	sv, err := m.s.store.CreateService(ctx, ns)
	if err != nil {
		return sv, err
	}
	if m.node != nil && sv.Kind != "bucket" {
		if err := m.s.placeOn(ctx, m.project.ID, sv.ID, m.node.ID); err != nil {
			return sv, err
		}
	}
	m.made = append(m.made, sv)
	return sv, nil
}

// database finds or makes the database d of the plan. None is made when every variable that would
// name it has a value already.
func (m *planMaker) database(ctx context.Context, d plan.Database, places map[string][2]float64) (sv Service, isNew bool, err error) {
	if id := m.in.Databases[d.Kind]; id != "" && id != "new" {
		i := slices.IndexFunc(m.existing, func(sv Service) bool { return sv.ID.String() == id })
		if i < 0 || m.existing[i].Kind != "database" || !sameEngine(m.existing[i].Template, d.Kind) {
			return sv, false, validationError{fmt.Errorf("databases: %s is no %s database of this project", id, d.Name)}
		}
		m.db[d.Name] = m.existing[i]
		return m.existing[i], false, nil
	}
	needed := false
	for _, v := range m.plan.Variables {
		if v.From == plan.FromDatabase && v.Of == d.Name && !m.answered(v.Name) && slices.ContainsFunc(v.Apps, func(a string) bool { return m.lacks(a, v.Name) }) {
			needed = true
		}
	}
	if !needed {
		return sv, false, nil
	}
	if m.update != nil { // the one its apps already talk to
		if sv, ok, err := m.connected(ctx, d); ok || err != nil {
			m.db[d.Name] = sv
			return sv, false, err
		}
	}
	t, ok := templateByKey(d.Kind)
	if !ok {
		return sv, false, validationError{fmt.Errorf("there is no template for %s", d.Name)}
	}
	name := m.free(d.Name)
	slug := model.Slugify(name)
	cfg, vars, err := m.s.instantiate(t, d.Version, slug, "")
	if err != nil {
		return sv, false, validationError{err}
	}
	sv, err = m.create(ctx, NewService{Name: name, Slug: slug, Kind: "database", Template: t.Key, Icon: t.Icon, Config: cfg, Variables: vars, VolumeMount: t.MountPath}, places["db "+d.Name])
	if err == nil && sv.Slug != slug {
		err = ErrConflict // somebody took the name in this moment: its variables name the other one
	}
	m.db[d.Name] = sv
	return sv, true, err
}

// connected is the database of a kind that the apps to be updated already use.
func (m *planMaker) connected(ctx context.Context, d plan.Database) (Service, bool, error) {
	for _, id := range m.update.Services {
		vars, err := m.s.store.ListVariables(ctx, m.env.ID, &id, false)
		if err != nil {
			return Service{}, false, err
		}
		for _, v := range vars {
			for _, ref := range refRe.FindAllStringSubmatch(v.Value, -1) {
				for _, sv := range m.existing {
					if sv.Kind == "database" && sameEngine(sv.Template, d.Kind) && (strings.EqualFold(refScope(ref[1]), sv.Slug) || strings.EqualFold(refScope(ref[1]), sv.Name)) {
						return sv, true, nil
					}
				}
			}
		}
	}
	return Service{}, false, nil
}

// settings are an app's, in the words of a service.
func (m *planMaker) settings(a plan.App) model.ServiceConfig {
	cfg := model.ServiceConfig{}
	cfg.Source.RootDir = a.RootDir
	if m.src.Repo != "" {
		cfg.Source = model.SourceConfig{Type: model.SourceRepo, Repo: m.src.Repo, Branch: m.src.Branch, AutoDeploy: true,
			RootDir: strings.Trim(m.src.Path+"/"+a.RootDir, "/")}
	}
	cfg.Build = model.BuildConfig{Builder: a.Builder, DockerfilePath: a.Dockerfile, BuildCommand: a.BuildCommand, StaticDir: a.StaticDir}
	cfg.Deploy.StartCommand, cfg.Deploy.PreDeployCommand = a.Start, a.PreDeploy
	if start := strings.TrimSpace(m.in.Start[a.Name]); start != "" {
		cfg.Deploy.StartCommand = start
	}
	if a.Builder != "dockerfile" {
		cfg.Networking.Port = a.Port
	}
	return cfg
}

func (m *planMaker) app(ctx context.Context, a *plan.App, places map[string][2]float64) error {
	if sv, there := m.of[a.Name]; there {
		// Its settings are the person's. Only the command that fills a database that is new with
		// this version comes along.
		if a.PreDeploy == "" || !slices.ContainsFunc(m.plan.Databases, func(d plan.Database) bool {
			return slices.Contains(d.Apps, a.Name) && slices.ContainsFunc(m.made, func(sv Service) bool { return sv.ID == m.db[d.Name].ID })
		}) {
			return nil
		}
		inst, err := m.s.store.GetInstance(ctx, sv.ID, m.env.ID)
		if err != nil || inst.Config.Deploy.PreDeployCommand != "" {
			return err
		}
		inst.Config.Deploy.PreDeployCommand = a.PreDeploy
		if m.changed == nil {
			m.changed = map[uuid.UUID]model.ServiceConfig{}
		}
		m.changed[sv.ID] = inst.Config
		return m.s.store.UpdateInstanceConfig(ctx, sv.ID, m.env.ID, inst.Config)
	}
	name := m.free(a.Name)
	sv, err := m.create(ctx, NewService{Name: name, Slug: model.Slugify(name), Kind: "app", Config: m.settings(*a), VolumeMount: a.Volume,
		Private: m.plan.Kind == plan.KindCompose && !a.Answers}, places["app "+a.Name])
	m.of[a.Name] = sv
	return err
}

// address gives a new app that answers requests its address at once: others may have to be told it
// before it runs.
func (m *planMaker) address(ctx context.Context, a plan.App) error {
	sv := m.of[a.Name]
	domains, err := m.s.store.ListDomains(ctx, sv.ID, m.env.ID)
	if err != nil {
		return err
	}
	if len(domains) > 0 {
		m.hosts[a.Name] = domains[0].Hostname
		return nil
	}
	if !a.Answers || m.s.baseDomain() == "" || m.update != nil && m.have[a.Name] != nil {
		return nil // one whose address was taken away stays without
	}
	host := m.s.generatedHost(ctx, sv, m.project, m.env, m.env.Slug == "production")
	err = m.s.store.atomically(ctx, func(ctx context.Context) error {
		_, err := m.s.store.CreateDomain(ctx, sv.ID, m.env.ID, host, "generated", nil)
		return err
	})
	if errors.Is(mapErr(err), ErrConflict) {
		return nil // somebody else's domain already: it gets another once it is live
	}
	m.hosts[a.Name] = host
	return err
}

// variables sets those of vars that the app lacks, and what was answered for them.
func (m *planMaker) variables(ctx context.Context, a plan.App, vars []plan.Variable) error {
	set := map[string]string{}
	_, there := m.have[a.Name]
	put := func(k, v string) {
		if m.lacks(a.Name, k) {
			set[k] = v
		}
	}
	for k, v := range a.Env {
		put(k, v)
	}
	if a.Builder == "dockerfile" && a.Port > 0 && !there {
		put("PORT", strconv.Itoa(a.Port)) // the image says where it listens; one that reads PORT listens there too
	}
	for _, v := range vars {
		if !slices.Contains(v.Apps, a.Name) || !m.lacks(a.Name, v.Name) {
			continue
		}
		if m.answered(v.Name) {
			set[v.Name] = m.in.Answers[v.Name]
			continue
		}
		if slices.Contains(m.in.Without, v.Name) || v.From == plan.FromPerson {
			continue
		}
		value, err := m.fill(ctx, v)
		if err != nil {
			return err
		}
		if value != "" {
			set[v.Name] = value
		}
	}
	// What nobody planned was given for a reason: a value for every app of the folder.
	maps.Copy(set, m.extra)
	return m.store(ctx, a.Name, set)
}

// store writes an app's variables, and notes them when the app was there: whoever looks at its
// activity finds who changed them.
func (m *planMaker) store(ctx context.Context, app string, set map[string]string) error {
	if len(set) == 0 {
		return nil
	}
	id := m.of[app].ID
	if _, there := m.have[app]; there {
		if m.set == nil {
			m.set = map[uuid.UUID][]string{}
		}
		m.set[id] = slices.Compact(slices.Sorted(slices.Values(append(m.set[id], slices.Collect(maps.Keys(set))...))))
	}
	return m.s.store.UpsertVariables(ctx, m.project.ID, m.env.ID, &id, set, nil)
}

var planPart = regexp.MustCompile(`\{([A-Za-z_]+)\}`)

// fill makes the value of a variable that Servera knows.
func (m *planMaker) fill(ctx context.Context, v plan.Variable) (string, error) {
	switch v.From {
	case plan.FromDatabase:
		db, ok := m.db[v.Of]
		if !ok {
			return "", nil
		}
		scope, err := m.scope(ctx, db)
		if err != nil {
			return "", err
		}
		return planPart.ReplaceAllStringFunc(v.Value, func(part string) string {
			return "${{" + scope + "." + strings.Trim(part, "{}") + "}}"
		}), nil
	case plan.FromAddress:
		return m.addressOf(ctx, v)
	case plan.FromSecret:
		return planSecret(v.Value)
	}
	return v.Value, nil
}

// addressOf is the value of an address, "" when the app it belongs to has none.
func (m *planMaker) addressOf(ctx context.Context, v plan.Variable) (string, error) {
	sv, ok := m.of[v.Of]
	if !ok || m.hosts[v.Of] == "" && !strings.Contains(v.Value, "private}") {
		return "", nil
	}
	scope, err := m.scope(ctx, sv)
	return m.at(v, scope, m.hosts[v.Of]), err
}

// scope is what a reference to a service calls it.
func (m *planMaker) scope(ctx context.Context, sv Service) (string, error) {
	services, err := m.s.store.ListServices(ctx, m.project.ID)
	return scopeOf(services, sv), err
}

// at writes an address as references to the service that has it. A WebSocket's address has no
// variable of its own to refer to: it is written out.
func (j *planJob) at(v plan.Variable, scope, host string) string {
	port := "8080"
	if i := slices.IndexFunc(j.plan.Apps, func(a plan.App) bool { return a.Name == v.Of }); i >= 0 && j.plan.Apps[i].Port > 0 {
		port = strconv.Itoa(j.plan.Apps[i].Port)
	}
	ref := func(key string) string { return "${{" + scope + "." + key + "}}" }
	return planPart.ReplaceAllStringFunc(v.Value, func(part string) string {
		switch part {
		case "{private}":
			return "http://" + ref("SERVERA_PRIVATE_DOMAIN") + ":" + port
		case "{wsprivate}":
			return "ws://" + ref("SERVERA_PRIVATE_DOMAIN") + ":" + port
		case "{host}":
			return ref("SERVERA_PUBLIC_DOMAIN")
		case "{wsurl}":
			return "ws" + strings.TrimPrefix(j.s.openURL(host), "http")
		}
		return ref("SERVERA_PUBLIC_URL")
	})
}

// planSecret makes a secret in the form a plan asks for (plan.Variable.Value).
func planSecret(form string) (string, error) {
	kind, size, ok := strings.Cut(strings.Replace(form, "base64::", "base64-:", 1), ":")
	n, err := strconv.Atoi(size)
	if !ok || err != nil || n < 1 || n > 256 {
		return "", fmt.Errorf("a plan asks for a secret of an unknown form %q", form)
	}
	draw := func(n int) []byte {
		b := make([]byte, n)
		if _, err := rand.Read(b); err != nil {
			panic(err)
		}
		return b
	}
	switch kind {
	case "hex":
		return hex.EncodeToString(draw(n)), nil
	case "base64":
		return base64.StdEncoding.EncodeToString(draw(n)), nil
	case "base64-":
		return "base64:" + base64.StdEncoding.EncodeToString(draw(n)), nil
	case "list":
		var out []string
		for range n {
			out = append(out, base64.StdEncoding.EncodeToString(draw(16)))
		}
		return strings.Join(out, ","), nil
	}
	return "", fmt.Errorf("a plan asks for a secret of an unknown form %q", form)
}

// deploy queues a service's deployment, from the folder when src names it.
func (m *planMaker) deploy(ctx context.Context, sv Service, src DeploymentSource, trigger string) error {
	inst, err := m.s.store.GetInstance(ctx, sv.ID, m.env.ID)
	if err != nil {
		return err
	}
	if _, err := m.s.store.MovingDeployment(ctx, sv.ID, m.env.ID); err == nil {
		return conflictError{fmt.Errorf("%s is moving to another server: deploy it once the move is done", sv.Name)}
	}
	d := Deployment{ServiceID: sv.ID, EnvironmentID: m.env.ID, Trigger: trigger, TriggeredBy: &m.by, Config: inst.Config, NodeID: inst.NodeID, Source: src}
	if err := m.s.store.CreateDeployment(ctx, &d); err != nil {
		return err
	}
	// As enqueueDeployment: a Postgres runs with the start libraries of its extensions, and the
	// settings stay what they were.
	if eff := effectiveConfig(sv, inst.Config); eff.Deploy.StartCommand != inst.Config.Deploy.StartCommand {
		if err := m.s.store.SetDeploymentConfig(ctx, d.ID, eff); err != nil {
			return err
		}
	}
	m.res.Deployments = append(m.res.Deployments, d.ID)
	if src.Upload != "" {
		m.uploads = append(m.uploads, d.ID)
	}
	return nil
}
