package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/plan"
	"github.com/servera-build/servera/internal/protocol"
)

// A project saved as a template (ADR 0124): one environment's services, settings, volumes without what
// is on them, and variables. Secrets are never in it: each is made anew or asked for when it is used.

const (
	templateNameMax        = 60
	templateDescriptionMax = 200
)

const restrictedTemplates = "templates are the workspace's: a restricted token cannot save or use them"

// What becomes of a value in a template.
const (
	useKeep     = "keep"
	useGenerate = "generate"
	useAsk      = "ask"
)

// ProjectTemplate is a saved template as it is listed.
type ProjectTemplate struct {
	ID          uuid.UUID                `json:"id"`
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	CreatedAt   time.Time                `json:"createdAt"`
	Services    []ProjectTemplateService `json:"services" nullable:"false"`
	Asks        []ProjectTemplateAsk     `json:"asks" nullable:"false" description:"The values to give when it is used."`
	Notes       []string                 `json:"notes,omitempty" description:"What of the project it cannot carry, one sentence each."`

	content templateContent
}

type ProjectTemplateService struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Template string `json:"template,omitempty"`
	Icon     string `json:"icon,omitempty"`
}

type ProjectTemplateAsk struct {
	ID     string   `json:"id" description:"What its answer is given under."`
	Key    string   `json:"key"`
	Secret bool     `json:"secret"`
	For    []string `json:"for" nullable:"false" description:"The names of the services that use it; empty for a shared variable."`
}

// templateContent is what is stored, encrypted.
type templateContent struct {
	Shared   templateVariables `json:"shared"`
	Services []templateService `json:"services"`
	Values   []templateValue   `json:"values"`
	Notes    []string          `json:"notes,omitempty"` // what it cannot carry
}

type templateVariables struct {
	Kept map[string]string `json:"kept,omitempty"`
	// From names, for a variable whose value is not kept, its place in templateContent.Values.
	From   map[string]int `json:"from,omitempty"`
	Sealed []string       `json:"sealed,omitempty"`
}

type templateService struct {
	Name      string              `json:"name"`
	Slug      string              `json:"slug"`
	Kind      string              `json:"kind"`
	Template  string              `json:"template,omitempty"`
	Icon      string              `json:"icon,omitempty"`
	X         float64             `json:"x"`
	Y         float64             `json:"y"`
	Config    model.ServiceConfig `json:"config"`
	Volumes   []string            `json:"volumes,omitempty"`
	Domain    bool                `json:"domain,omitempty"`
	Port      *int                `json:"port,omitempty"`      // the domain's, when it is not the service's
	Protected bool                `json:"protected,omitempty"` // every address it had is behind sign-in
	RateLimit *protocol.RateLimit `json:"rateLimit,omitempty"`
	Variables templateVariables   `json:"variables"`
}

// templateValue is a value given when the template is used: made in Form, or asked for without one.
// Variables that held the same secret share it, so that two services still agree on it.
type templateValue struct {
	ID     string   `json:"id"`
	Key    string   `json:"key"`
	Secret bool     `json:"secret"`
	Form   string   `json:"form,omitempty"`
	For    []string `json:"for"`
}

type templateDraft struct {
	Services []ProjectTemplateService `json:"services" nullable:"false"`
	Values   []templateDraftValue     `json:"values" nullable:"false" description:"The values to decide about. References to other variables are always kept and are not listed."`
	Notes    []string                 `json:"notes,omitempty" description:"What of the project a template cannot carry, one sentence each."`
}

type templatePlace struct {
	Service string `json:"service" description:"The service's slug; empty for a shared variable."`
	Key     string `json:"key"`
}

type templateDraftValue struct {
	Places    []templatePlace `json:"places" nullable:"false" description:"The variables that hold it: more than one for a secret that several share."`
	Value     string          `json:"value,omitempty" description:"The value, unless it is secret."`
	Secret    bool            `json:"secret"`
	Suggested string          `json:"suggested" enum:"keep,generate,ask"`

	raw string
}

type saveTemplateRequest struct {
	projectParams
	EnvironmentID uuid.UUID        `json:"environmentId"`
	Name          string           `json:"name"`
	Description   string           `json:"description,omitempty"`
	Values        []templateChoice `json:"values" nullable:"false"`
}

type templateChoice struct {
	templatePlace
	Use string `json:"use" enum:"keep,generate,ask" description:"keep saves the value, generate makes a new one of the same form each time, ask has it entered when the template is used."`
}

type projectTemplateParams struct {
	workspaceParams
	TemplateID uuid.UUID `path:"templateID" json:"-"`
}

type useTemplateRequest struct {
	projectParams
	TemplateID uuid.UUID         `path:"templateID" json:"-"`
	Answers    map[string]string `json:"answers,omitempty" description:"A value for each of the template's asks, by its id. An empty one is an answer too."`
	NodeID     *uuid.UUID        `json:"nodeId,omitempty" description:"The server the services run on from the start (GET /nodes), instead of the ones Servera picks."`
}

// readTemplate reads what a template of an environment holds, with every variable's own value, and the
// values to decide about.
func (s *Server) readTemplate(ctx context.Context, p Project, envID uuid.UUID) (c templateContent, values []templateDraftValue, err error) {
	services, vars, err := s.store.servicesAndVariables(ctx, p.ID, envID)
	if err != nil {
		return c, nil, err
	}
	volumes, err := s.store.EnvironmentsVolumes(ctx, []uuid.UUID{envID})
	if err != nil {
		return c, nil, err
	}
	// Who shares a volume is not in a template yet (ADR 0138).
	sharings, err := s.store.sharings(ctx, `v.environment_id=$1`, envID)
	if err != nil {
		return c, nil, err
	}
	for _, sh := range sharings {
		c.Notes = append(c.Notes, fmt.Sprintf("%s share the volume %s. Made from the template, each gets a volume of its own, and does not see the files of the others.", listed(sh.everyone()), sh.volume))
	}
	domains, err := s.store.EnvironmentDomains(ctx, envID)
	if err != nil {
		return c, nil, err
	}
	// A standby is one server's copy of a database, not a part of the project (ADR 0032).
	services = slices.DeleteFunc(services, func(sv Service) bool { return sv.StandbyOf != nil })
	configs := map[uuid.UUID]model.ServiceConfig{}
	for _, sv := range services {
		inst, err := s.store.GetInstance(ctx, sv.ID, envID)
		if errors.Is(err, ErrNotFound) {
			continue // another environment's alone
		} else if err != nil {
			return c, nil, err
		}
		configs[sv.ID] = inst.Config
	}
	services = slices.DeleteFunc(services, func(sv Service) bool { _, here := configs[sv.ID]; return !here })
	plainly := func(value string) string { return value }
	if p.RailwayCompat {
		own := map[string]bool{}
		for _, v := range vars {
			own[v.Key] = true
		}
		plainly = notRailways(own)
	}
	own := map[string]Service{} // the service each domain leads to
	for _, sv := range services {
		ts := templateService{Name: sv.Name, Slug: sv.Slug, Kind: sv.Kind, Template: sv.Template, Icon: sv.Icon, X: sv.CanvasX, Y: sv.CanvasY, Config: configs[sv.ID]}
		eachText(&ts.Config, plainly)
		if othersBuiltImage(ts.Config.Source.Image, uuid.Nil) {
			ts.Config.Source = model.SourceConfig{} // it went back to a build of its own, which no other service may run
		}
		for _, v := range volumes[[2]uuid.UUID{sv.ID, envID}] {
			ts.Volumes = append(ts.Volumes, v.MountPath)
		}
		for _, d := range domains {
			if d.ServiceID != sv.ID {
				continue
			}
			own[d.Hostname] = sv
			if d.Unasked {
				continue
			}
			ts.Protected = d.Protected && (!ts.Domain || ts.Protected)
			if !ts.Domain || d.Kind == "generated" {
				ts.Domain, ts.Port, ts.RateLimit = true, d.TargetPort, d.RateLimit
			}
		}
		c.Services = append(c.Services, ts)
	}

	lead := leadHere(services, own)
	passwords := map[string]string{} // a database's password, and the reference that leads to it
	for _, v := range vars {
		if sv, ok := serviceOf(services, v.ServiceID); ok && sv.Kind == "database" && v.Key == passwordVariable(engineOf(sv.Template)) && v.Value != "" {
			passwords[v.Value] = "${{" + scopeOf(services, sv) + "." + v.Key + "}}"
		}
	}
	type read struct {
		at     templatePlace
		value  string
		sealed bool
		db     bool // it is a database's password
		given  bool // Servera gave it to the database: nothing to decide about
	}
	var all []read
	for _, v := range vars {
		sv, ok := serviceOf(services, v.ServiceID)
		if v.ServiceID != nil && !ok {
			continue
		}
		r := read{at: templatePlace{Key: v.Key}, value: plainly(v.Value), sealed: v.Sealed}
		if ok {
			r.at.Service = sv.Slug
			if sv.Kind == "database" {
				if public, _ := publicURLVariable(sv.Template); v.Key == public {
					continue // it is there with a TCP proxy, which a template has none of
				}
				r.db = v.Key == passwordVariable(engineOf(sv.Template))
				if t, ok := templateByKey(sv.Template); ok {
					_, r.given = t.variables(sv.Slug)[v.Key]
					r.given = r.given || t.Key == "postgres" && (v.Key == "PGDATA" || v.Key == "POSTGRES_INITDB_ARGS")
				}
			}
		}
		if !r.sealed && !r.db {
			for _, pw := range slices.Sorted(maps.Keys(passwords)) {
				r.value = leadToPassword(v.Key, r.value, pw, passwords[pw])
			}
			r.value = lead(r.value)
		}
		if r.sealed {
			at := c.variables(r.at.Service)
			at.Sealed = append(at.Sealed, v.Key)
		}
		all = append(all, r)
	}
	slices.SortStableFunc(all, func(a, b read) int {
		return strings.Compare(a.at.Service+"\x00"+a.at.Key, b.at.Service+"\x00"+b.at.Key)
	})

	secret := make([]bool, len(all))
	var known []string // secrets that can be told wherever they are written out once more
	for i, r := range all {
		secret[i] = r.db || r.sealed && written(r.value) != "" || isSecret(r.at.Key, r.value)
		if !secret[i] {
			continue
		}
		known = append(known, r.value)
		if from, to, ok := findPassword(r.value); ok {
			known = append(known, r.value[from:to])
			if plain, err := url.PathUnescape(r.value[from:to]); err == nil {
				known = append(known, plain)
			}
		}
	}
	known = slices.DeleteFunc(known, func(k string) bool { return !distinctive(k) })
	for i, r := range all {
		if v := withoutRefs(r.value); !r.given {
			secret[i] = secret[i] || slices.ContainsFunc(known, func(k string) bool { return strings.Contains(v, k) })
		}
	}
	shared := map[string]int{}
	for i, r := range all {
		if !secret[i] && (r.given || written(r.value) == "") {
			c.variables(r.at.Service).keep(r.at.Key, r.value)
			continue
		}
		d := templateDraftValue{Places: []templatePlace{r.at}, Value: r.value, Suggested: useKeep, raw: r.value}
		if secret[i] {
			d.Value, d.Secret, d.Suggested = "", true, useAsk
			if r.db || plan.OwnSecret(r.at.Key) {
				d.Suggested = useGenerate
			}
			if at, ok := shared[r.value]; ok && r.value != "" {
				values[at].Places = append(values[at].Places, r.at)
				if d.Suggested == useGenerate {
					values[at].Suggested = useGenerate
				}
				continue
			}
			shared[r.value] = len(values)
		}
		values = append(values, d)
	}
	held := map[templatePlace]string{}
	for _, r := range all {
		held[r.at] = r.value
	}
	c.leadRequests(services, own, held)
	return c, values, nil
}

func serviceOf(services []Service, id *uuid.UUID) (Service, bool) {
	i := slices.IndexFunc(services, func(sv Service) bool { return id != nil && sv.ID == *id })
	if i < 0 {
		return Service{}, false
	}
	return services[i], true
}

// name is how a value is called: a shared variable by its key alone.
func (p templatePlace) name() string {
	if p.Service == "" {
		return p.Key
	}
	return p.Service + "." + p.Key
}

// service is the one with a slug, nil for that of a shared variable.
func (c *templateContent) service(slug string) *templateService {
	for i := range c.Services {
		if c.Services[i].Slug == slug {
			return &c.Services[i]
		}
	}
	return nil
}

func (c *templateContent) variables(slug string) *templateVariables {
	if ts := c.service(slug); ts != nil {
		return &ts.Variables
	}
	return &c.Shared
}

func (v *templateVariables) keep(key, value string) {
	if v.Kept == nil {
		v.Kept = map[string]string{}
	}
	v.Kept[key] = value
}

// hostPattern finds a hostname that stands by itself: not as the end of a longer one.
func hostPattern(host string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(^|[^\w.-])` + regexp.QuoteMeta(host) + `($|[^\w.-])`)
}

// swapHost puts something in a hostname's place. Twice, as two that share the sign between them are
// found one at a time.
func swapHost(at *regexp.Regexp, value, with string) string {
	with = "${1}" + strings.ReplaceAll(with, "$", "$$") + "${2}"
	return at.ReplaceAllString(at.ReplaceAllString(value, with), with)
}

// leadHere writes the project's own domains in a value as references, so that a copy leads to itself
// and not to the project it was saved from.
func leadHere(services []Service, own map[string]Service) func(string) string {
	type swap struct {
		at   *regexp.Regexp
		with string
	}
	var swaps []swap
	for host, sv := range own {
		swaps = append(swaps, swap{hostPattern(host), "${{" + scopeOf(services, sv) + ".SERVERA_PUBLIC_DOMAIN}}"})
	}
	return func(value string) string {
		for _, w := range swaps {
			value = swapHost(w.at, value, w.with)
		}
		return value
	}
}

// leadRequests does the same for the requests cron jobs send. A request may only name its own service's
// variables (ADR 0118), so the domain becomes one of them, beside those held already.
func (c *templateContent) leadRequests(services []Service, own map[string]Service, held map[templatePlace]string) {
	for i := range c.Services {
		ts := &c.Services[i]
		if ts.Config.Source.Request == nil {
			continue
		}
		for _, host := range slices.Sorted(maps.Keys(own)) {
			sv := own[host]
			ref := "${{" + scopeOf(services, sv) + ".SERVERA_PUBLIC_DOMAIN}}"
			name := strings.ToUpper(strings.ReplaceAll(sv.Slug, "-", "_")) + "_DOMAIN"
			if name[0] >= '0' && name[0] <= '9' {
				name = "_" + name
			}
			key := name
			for n := 2; ; n++ {
				if value, ok := held[templatePlace{ts.Slug, key}]; !ok || value == ref {
					break
				}
				key = fmt.Sprintf("%s_%d", name, n)
			}
			at, used := hostPattern(host), false
			eachText(&model.ServiceConfig{Source: ts.Config.Source}, func(text string) string {
				used = used || at.MatchString(text)
				return text
			})
			if !used {
				continue
			}
			request := model.ServiceConfig{Source: ts.Config.Source}
			eachText(&request, func(text string) string { return swapHost(at, text, "${{"+key+"}}") })
			ts.Config.Source = request.Source
			ts.Variables.keep(key, ref)
			held[templatePlace{ts.Slug, key}] = ref
		}
	}
}

// secretForm is how a secret is made anew: as long as the last one and in the same letters, since an app
// may insist on both. The value itself is not kept.
func secretForm(value string) string {
	encoded, kind := value, "base64"
	if rest, ok := strings.CutPrefix(value, "base64:"); ok {
		encoded, kind = rest, "base64:"
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	switch n := len(value); {
	case hexSecret.MatchString(value):
		return fmt.Sprintf("hex:%d", n/2)
	case err == nil && len(raw) >= 16 && len(raw) <= 256 && (kind == "base64:" || strings.ContainsAny(encoded, "+/=")):
		return fmt.Sprintf("%s:%d", kind, len(raw))
	case n < 16 || n > 256:
		return "text:32"
	default:
		return fmt.Sprintf("text:%d", n)
	}
}

func newSecret(form string) (string, error) {
	var n int
	if _, err := fmt.Sscanf(form, "text:%d", &n); err == nil {
		return password(n), nil
	}
	return planSecret(form)
}

// decide writes what was chosen for each value into the template.
func (c *templateContent) decide(values []templateDraftValue, choices []templateChoice) error {
	chosen := map[templatePlace]string{}
	for _, ch := range choices {
		chosen[ch.templatePlace] = ch.Use
	}
	for _, v := range values {
		by := map[string]int{} // the same secret, treated alike, is one value
		for _, at := range v.Places {
			use := chosen[at]
			name := at.name()
			switch {
			case use == "":
				return validationError{fmt.Errorf("%s is not decided: keep it, generate a new one, or ask for it", name)}
			case use == useKeep && v.Secret:
				return validationError{fmt.Errorf("%s looks like a secret, which a template does not keep: generate a new one, or ask for it", name)}
			case use == useKeep:
				c.variables(at.Service).keep(at.Key, v.raw)
				continue
			case use != useGenerate && use != useAsk:
				return validationError{fmt.Errorf("%s: use is keep, generate or ask", name)}
			}
			i, ok := by[use]
			if !ok {
				i = len(c.Values)
				by[use] = i
				tv := templateValue{ID: name, Key: at.Key, Secret: v.Secret, For: []string{}}
				if use == useGenerate {
					tv.Form = secretForm(v.raw)
				}
				c.Values = append(c.Values, tv)
			}
			if ts := c.service(at.Service); ts != nil && !slices.Contains(c.Values[i].For, ts.Name) {
				c.Values[i].For = append(c.Values[i].For, ts.Name)
			}
			vars := c.variables(at.Service)
			if vars.From == nil {
				vars.From = map[string]int{}
			}
			vars.From[at.Key] = i
		}
	}
	return nil
}

func (c templateContent) services() []ProjectTemplateService {
	out := []ProjectTemplateService{}
	for _, ts := range c.Services {
		out = append(out, ProjectTemplateService{Name: ts.Name, Kind: ts.Kind, Template: ts.Template, Icon: ts.Icon})
	}
	return out
}

func (c templateContent) asks() []ProjectTemplateAsk {
	out := []ProjectTemplateAsk{}
	for _, v := range c.Values {
		if v.Form == "" {
			out = append(out, ProjectTemplateAsk{ID: v.ID, Key: v.Key, Secret: v.Secret, For: v.For})
		}
	}
	return out
}

// GET /projects/{projectID}/template
func (s *Server) draftTemplate(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	envID, err := envQuery(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if e, err := s.store.GetEnvironment(r.Context(), envID); err != nil || e.ProjectID != p.ID {
		s.fail(w, ErrNotFound)
		return
	}
	c, values, err := s.readTemplate(r.Context(), p, envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if values == nil {
		values = []templateDraftValue{}
	}
	writeJSON(w, http.StatusOK, templateDraft{Services: c.services(), Values: values, Notes: c.Notes})
}

// POST /projects/{projectID}/template
func (s *Server) saveTemplate(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if principal(r.Context()).Scope.restricted() {
		writeError(w, http.StatusForbidden, restrictedTemplates)
		return
	}
	var in saveTemplateRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	t := ProjectTemplate{ID: ids.New(), Description: strings.TrimSpace(in.Description)}
	if t.Name, err = givenName(in.Name, templateNameMax); err != nil {
		s.fail(w, err)
		return
	}
	if len([]rune(t.Description)) > templateDescriptionMax {
		s.fail(w, validationError{fmt.Errorf("the description may be %d characters long", templateDescriptionMax)})
		return
	}
	if e, err := s.store.GetEnvironment(r.Context(), in.EnvironmentID); err != nil || e.ProjectID != p.ID {
		s.fail(w, ErrNotFound)
		return
	}
	c, values, err := s.readTemplate(r.Context(), p, in.EnvironmentID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(c.Services) == 0 {
		s.fail(w, validationError{errors.New("the project has no services to save")})
		return
	}
	if err := c.decide(values, in.Values); err != nil {
		s.fail(w, err)
		return
	}
	t.content = c
	err = s.store.SaveProjectTemplate(r.Context(), p.WorkspaceID, &t)
	if errors.Is(err, ErrConflict) {
		err = conflictError{fmt.Errorf("a template is called %s already", t.Name)}
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "template.save", "project", &p.ID, map[string]string{"name": t.Name})
	writeJSON(w, http.StatusCreated, t)
}

// GET /workspaces/{workspaceID}/templates
func (s *Server) listProjectTemplates(w http.ResponseWriter, r *http.Request) {
	ws, err := s.workspaceFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	list, err := s.store.ProjectTemplates(r.Context(), ws)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// DELETE /workspaces/{workspaceID}/templates/{templateID}
func (s *Server) deleteProjectTemplate(w http.ResponseWriter, r *http.Request) {
	ws, t, err := s.projectTemplateFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteProjectTemplate(r.Context(), ws, t.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "template.delete", "workspace", &ws, map[string]string{"name": t.Name})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) projectTemplateFromURL(r *http.Request, min string) (uuid.UUID, ProjectTemplate, error) {
	ws, err := s.workspaceFromURL(r, min)
	if err != nil {
		return ws, ProjectTemplate{}, err
	}
	id, err := uuidParam(r, "templateID")
	if err != nil {
		return ws, ProjectTemplate{}, err
	}
	t, err := s.store.GetProjectTemplate(r.Context(), ws, id)
	return ws, t, err
}

// askDeleteTemplate: it cannot be brought back, and the project it was saved from may be gone.
func askDeleteTemplate(s *Server, r *http.Request) (*question, error) {
	ws, t, err := s.projectTemplateFromURL(r, routeAccess(r))
	if err != nil {
		return nil, err
	}
	return &question{what: "delete the template " + t.Name, role: routeAccess(r), workspace: &ws, facts: func(context.Context) []string {
		return []string{"It cannot be brought back. Projects made from it stay as they are."}
	}}, nil
}

// POST /projects/{projectID}/templates/{templateID}
func (s *Server) useTemplate(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if principal(r.Context()).Scope.restricted() {
		writeError(w, http.StatusForbidden, restrictedTemplates)
		return
	}
	id, err := uuidParam(r, "templateID")
	if err != nil {
		s.fail(w, err)
		return
	}
	var in useTemplateRequest
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			s.fail(w, err)
			return
		}
	}
	t, err := s.store.GetProjectTemplate(r.Context(), p.WorkspaceID, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if in.NodeID != nil {
		if _, err := s.chosenNode(r, *in.NodeID); err != nil {
			s.fail(w, err)
			return
		}
	}
	if !s.storageEnabled() && slices.ContainsFunc(t.content.Services, func(ts templateService) bool { return ts.Kind == "bucket" }) {
		s.fail(w, validationError{fmt.Errorf("%s has a bucket, and %w", t.Name, errStorageDisabled)})
		return
	}
	values := make([]string, len(t.content.Values))
	var missing []string
	for i, v := range t.content.Values {
		answer, given := in.Answers[v.ID]
		switch {
		case v.Form != "":
			if answer, err = newSecret(v.Form); err != nil {
				s.fail(w, err)
				return
			}
		case !given:
			missing = append(missing, v.ID)
		}
		values[i] = answer
	}
	if len(missing) > 0 {
		s.fail(w, validationError{fmt.Errorf("%s asks for %s", t.Name, strings.Join(missing, ", "))})
		return
	}
	created, err := s.createFromTemplate(r.Context(), p, t, values, in.NodeID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "template.use", "project", &p.ID, map[string]string{"name": t.Name})
	writeJSON(w, http.StatusCreated, created)
}

// createFromTemplate makes a template's services with their variables, all or none, and then gives them
// their domains and deploys them. values are those of the template's Values.
func (s *Server) createFromTemplate(ctx context.Context, p Project, t ProjectTemplate, values []string, node *uuid.UUID) ([]Service, error) {
	list := t.content.Services
	for _, ts := range list {
		// Servera may have become stricter since it was saved.
		if err := ts.Config.Validate(); err != nil {
			return nil, validationError{fmt.Errorf("%s: %w", ts.Name, err)}
		}
	}
	envs, err := s.store.ListEnvironments(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	created := make([]Service, 0, len(list))
	err = s.store.atomically(ctx, func(ctx context.Context) error {
		existing, err := s.store.ListServices(ctx, p.ID)
		if err != nil {
			return err
		}
		// Beside what the project has, laid out as they were.
		offset := 0.0
		if len(existing) > 0 {
			left, right := math.Inf(1), math.Inf(-1)
			for _, ts := range list {
				left = min(left, ts.X)
			}
			for _, sv := range existing {
				right = max(right, sv.CanvasX)
			}
			offset = right + layoutColumn - left
		}
		before := make([]Service, len(list)) // the template's services, called as in the template
		for i, ts := range list {
			ns := NewService{ProjectID: p.ID, Name: ts.Name, Slug: ts.Slug, Kind: ts.Kind, Template: ts.Template, Icon: ts.Icon,
				CanvasX: ts.X + offset, CanvasY: ts.Y, Placed: true, Config: ts.Config, Private: !ts.Domain}
			if len(ts.Volumes) > 0 {
				ns.VolumeMount, ns.MoreVolumes = ts.Volumes[0], ts.Volumes[1:]
			}
			sv, err := s.store.CreateService(ctx, ns)
			if err != nil {
				return err
			}
			if node != nil && sv.Kind != "bucket" {
				if err := s.placeOn(ctx, p.ID, sv.ID, *node); err != nil {
					return err
				}
			}
			created = append(created, sv)
			before[i] = Service{ID: sv.ID, Name: ts.Name, Slug: ts.Slug}
		}
		after, err := s.store.ListServices(ctx, p.ID)
		if err != nil {
			return err
		}
		renamed, err := s.newPrivateNames(ctx, list, created, existing, envs)
		if err != nil {
			return err
		}
		anew, hosts := renamer(before, after), privateHosts(renamed)
		fill := func(v templateVariables) map[string]string {
			out := map[string]string{}
			for k, value := range v.Kept {
				out[k] = hosts(k, anew(value))
			}
			for k, i := range v.From {
				out[k] = values[i]
			}
			return out
		}
		for _, e := range envs {
			for i, ts := range list {
				if err := s.store.UpsertVariablesSealing(ctx, p.ID, e.ID, &created[i].ID, fill(ts.Variables), nil, ts.Variables.Sealed); err != nil {
					return err
				}
				if len(renamed) == 0 {
					continue
				}
				if _, err := s.store.ChangeInstanceConfig(ctx, created[i].ID, e.ID, func(cfg *model.ServiceConfig) error {
					eachText(cfg, func(text string) string { return hosts("", text) })
					cfg.Networking.Aliases = slices.DeleteFunc(cfg.Networking.Aliases, func(a string) bool { return renamed[a] != "" })
					return nil
				}); err != nil {
					return err
				}
			}
			// What the project shares already stays: its own services read it.
			had, err := s.store.ListVariables(ctx, e.ID, nil, false)
			if err != nil {
				return err
			}
			shared := fill(t.content.Shared)
			maps.DeleteFunc(shared, func(k, _ string) bool {
				return slices.ContainsFunc(had, func(v Variable) bool { return v.Key == k })
			})
			sealed := slices.DeleteFunc(slices.Clone(t.content.Shared.Sealed), func(k string) bool { _, added := shared[k]; return !added })
			if err := s.store.UpsertVariablesSealing(ctx, p.ID, e.ID, nil, shared, nil, sealed); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	ctx = context.WithoutCancel(ctx) // they are there: whoever asked may go
	// Every node gets their addresses before any of them starts (see announceService).
	s.announceService(ctx)
	warn := func(what string, sv Service, err error) {
		if err != nil {
			s.log.Warn("project template: "+what, "service", sv.Name, "err", err)
		}
	}
	for i, sv := range created {
		for _, e := range envs {
			if sv.Kind == "bucket" { // before the apps that read its key
				_, _, err := s.ensureBucket(ctx, sv, e.ID)
				warn("bucket", sv, err)
			}
			if list[i].Domain && s.baseDomain() != "" {
				err := s.store.atomically(ctx, func(ctx context.Context) error {
					d, err := s.store.CreateDomain(ctx, sv.ID, e.ID, s.generatedHost(ctx, sv, p, e, e.Slug == "production"), "generated", list[i].Port)
					if err == nil && list[i].Protected {
						err = s.store.SetDomainProtected(ctx, d.ID, true)
					}
					if err == nil && list[i].RateLimit != nil {
						err = s.store.SetDomainRateLimit(ctx, d.ID, list[i].RateLimit)
					}
					return err
				})
				warn("generated domain", sv, err)
			}
		}
	}
	repo := false
	for i, sv := range created {
		src := list[i].Config.Source
		repo = repo || src.FromRepo()
		if sv.Kind == "app" && src.Type == "" {
			continue // it was uploaded: it runs once its files are uploaded here
		}
		for _, e := range envs {
			_, err := s.enqueueDeployment(ctx, sv.ID, e.ID, "create", askedBy(ctx))
			warn("initial deploy", sv, err)
		}
	}
	if repo {
		s.kickGitHooks()
	}
	s.hub.PushAll(ctx)
	return created, nil
}

// newPrivateNames are the names a template's services were found by and are not in this project: a slug
// that was taken, and an alias that another service here answers to.
func (s *Server) newPrivateNames(ctx context.Context, list []templateService, created, existing []Service, envs []Environment) (map[string]string, error) {
	renamed, taken := map[string]string{}, map[string]bool{}
	for _, sv := range existing {
		taken[sv.Slug] = true
		for _, e := range envs {
			inst, err := s.store.GetInstance(ctx, sv.ID, e.ID)
			if errors.Is(err, ErrNotFound) {
				continue
			} else if err != nil {
				return nil, err
			}
			for _, a := range inst.Config.Networking.Aliases {
				taken[a] = true
			}
		}
	}
	for i, ts := range list {
		for _, a := range ts.Config.Networking.Aliases {
			if taken[a] {
				renamed[a] = created[i].Slug
			}
		}
	}
	for i, ts := range list {
		if ts.Slug != created[i].Slug {
			renamed[ts.Slug] = created[i].Slug
		}
	}
	return renamed, nil
}

func templateAAD(id uuid.UUID) []byte { return append([]byte("template:"), id[:]...) }

const projectTemplateCols = `id, name, description, content_enc, created_at`

func (s *Store) scanProjectTemplate(r pgx.Row) (ProjectTemplate, error) {
	var t ProjectTemplate
	var enc []byte
	if err := r.Scan(&t.ID, &t.Name, &t.Description, &enc, &t.CreatedAt); err != nil {
		return t, mapErr(err)
	}
	raw, err := s.box.Open(enc, templateAAD(t.ID))
	if err != nil {
		return t, fmt.Errorf("decrypt template %s: %w", t.Name, err)
	}
	if err := json.Unmarshal(raw, &t.content); err != nil {
		return t, err
	}
	t.Services, t.Asks, t.Notes = t.content.services(), t.content.asks(), t.content.Notes
	return t, nil
}

func (s *Store) ProjectTemplates(ctx context.Context, workspaceID uuid.UUID) ([]ProjectTemplate, error) {
	rows, err := s.db.Query(ctx, `SELECT `+projectTemplateCols+` FROM project_templates WHERE workspace_id=$1 ORDER BY lower(name)`, workspaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ProjectTemplate, error) { return s.scanProjectTemplate(r) })
}

func (s *Store) GetProjectTemplate(ctx context.Context, workspaceID, id uuid.UUID) (ProjectTemplate, error) {
	return s.scanProjectTemplate(s.db.QueryRow(ctx, `SELECT `+projectTemplateCols+` FROM project_templates WHERE id=$1 AND workspace_id=$2`, id, workspaceID))
}

func (s *Store) SaveProjectTemplate(ctx context.Context, workspaceID uuid.UUID, t *ProjectTemplate) error {
	raw, err := json.Marshal(t.content)
	if err != nil {
		return err
	}
	t.Services, t.Asks, t.Notes = t.content.services(), t.content.asks(), t.content.Notes
	return mapErr(s.db.QueryRow(ctx, `INSERT INTO project_templates (id, workspace_id, name, description, content_enc) VALUES ($1,$2,$3,$4,$5) RETURNING created_at`,
		t.ID, workspaceID, t.Name, t.Description, s.box.Seal(raw, templateAAD(t.ID))).Scan(&t.CreatedAt))
}

func (s *Store) DeleteProjectTemplate(ctx context.Context, workspaceID, id uuid.UUID) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM project_templates WHERE id=$1 AND workspace_id=$2`, id, workspaceID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
