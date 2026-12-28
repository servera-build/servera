package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/extfile"
	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// Installing, changing, updating and removing an extension (ADR 0129). Each is done by a person at the
// dashboard or a paired app, and all of it or nothing.

// ---- what the other parts ask --------------------------------------------------------------------

// ExtensionUpdate says that there is a newer version.
type ExtensionUpdate struct {
	Version string `json:"version"`
}

// readExtensionFile reads what a Compose file says about its extension.
func readExtensionFile(file string) (extension, error) {
	o, err := readOffer(context.Background(), file)
	if err != nil {
		return extension{}, err
	}
	v := o.version
	return extension{Name: v.Name, About: v.About, Version: v.Version, Contract: v.Contract, Level: v.Level, Permissions: v.Permissions,
		Links: v.Links, VariableNames: v.VariableNames, PublicPort: v.PublicPort, Compose: file}, nil
}

// extensionLife fills in what installing and removing know: whose it is, its settings, whether there is an
// update, and what is left when it goes.
func (s *Server) extensionLife(ctx context.Context, e *extension, v *Extension) error {
	v.Settings, v.Standing.From = []ExtensionSetting{}, extensionOrigin(e.Source)
	if !e.Development {
		have, err := s.extensionValues(ctx, e)
		if err != nil {
			return err
		}
		for _, st := range s.agreedFile(ctx, e).Settings {
			setting := ExtensionSetting{Name: st.Name, Label: st.Label, Secret: st.Secret, Required: st.Required, Group: st.Group}
			setting.fill(have)
			v.Settings = append(v.Settings, setting)
		}
	}
	if e.State == "installed" {
		v.Update = s.extensionUpdate(e)
		if err := s.store.db.QueryRow(ctx, `SELECT previous IS NOT NULL FROM extensions WHERE id=$1`, e.ID).Scan(&v.CanGoBack); err != nil {
			return mapErr(err)
		}
	}
	var err error
	v.Left, err = s.store.extensionLeaves(ctx, e.ID)
	return err
}

// agreedFile is the file an extension was installed from. A later Servera may read files more strictly: then
// it is empty, so that the extension is still shown, and can be updated or removed.
func (s *Server) agreedFile(ctx context.Context, e *extension) *extfile.File {
	f, err := extfile.Parse(ctx, []byte(e.Compose))
	if err != nil {
		s.log.Warn("read the file of an installed extension", "extension", e.Name, "err", err)
		return &extfile.File{}
	}
	return f
}

// extensionPublicURL is the extension's own address, or "" where it has none that others reach.
func (s *Server) extensionPublicURL(ctx context.Context, e *extension) string {
	if e.PublicPort == nil || e.ServiceID == nil || e.EnvironmentID == nil || s.private() {
		return ""
	}
	ds, err := s.store.ListDomains(ctx, *e.ServiceID, *e.EnvironmentID)
	if err != nil || len(ds) == 0 {
		return ""
	}
	return s.openURL(ds[0].Hostname)
}

// extensionLeft removes an extension that has cleaned up.
func (s *Server) extensionLeft(ctx context.Context, e *extension) error {
	if e.ProjectID == nil {
		return s.dropExtension(ctx, e, nil)
	}
	return s.dropExtension(ctx, e, &deletion{Kind: deletedProject, Subject: *e.ProjectID, Name: e.Name, ProjectID: *e.ProjectID, ActorKind: "system", Keep: s.cfg.KeepDeleted})
}

// extensionLeaving tells an extension that it is to clean up and go: /next answers now.
func (s *Server) extensionLeaving(id uuid.UUID) { s.extensionWakes(id) }

// ---- its settings --------------------------------------------------------------------------------

// fill takes a setting's value from those of the service; a secret's is only said to be there.
func (st *ExtensionSetting) fill(have map[string]string) {
	v, ok := have[st.Name]
	if !ok {
		return
	}
	st.Set, st.Value = v != "", ""
	if !st.Secret {
		st.Value = v
	}
}

// extensionValues are the variables of an extension's service, its settings among them.
func (s *Server) extensionValues(ctx context.Context, e *extension) (map[string]string, error) {
	out := map[string]string{}
	if e.ServiceID == nil || e.EnvironmentID == nil {
		return out, nil
	}
	vars, err := s.store.ListVariables(ctx, *e.EnvironmentID, e.ServiceID, false)
	for _, v := range vars {
		out[v.Key] = v.Value
	}
	return out, err
}

func previousSettingsAAD(id uuid.UUID) []byte { return append(id[:], 'p') }

// filledIn are extensionValues with what a person had filled in for the version before, where the one that
// runs has no such setting: another version may have it again. Not of a group in f, the file they are for, that a
// person took out meanwhile: it would come back in part.
func (s *Server) filledIn(ctx context.Context, e *extension, f *extfile.File) (map[string]string, error) {
	have, err := s.extensionValues(ctx, e)
	if err != nil {
		return nil, err
	}
	var enc []byte
	if err := s.store.db.QueryRow(ctx, `SELECT previous_settings_enc FROM extensions WHERE id=$1`, e.ID).Scan(&enc); err != nil {
		return nil, mapErr(err)
	}
	if len(enc) == 0 {
		return have, nil
	}
	raw, err := s.store.box.Open(enc, previousSettingsAAD(e.ID))
	if err != nil {
		return nil, fmt.Errorf("read the settings of the version before: %w", err)
	}
	kept := map[string]string{}
	if err := json.Unmarshal(raw, &kept); err != nil {
		return nil, err
	}
	for _, st := range f.Settings {
		if st.Group != "" && tookOut(f, st.Group, have) {
			delete(kept, st.Name)
		}
	}
	maps.Copy(have, kept)
	return have, nil
}

// tookOut says whether the version that runs has settings of a group, and none of them is filled in.
func tookOut(f *extfile.File, group string, have map[string]string) bool {
	there := false
	for _, st := range f.Settings {
		if v, ok := have[st.Name]; ok && st.Group == group {
			if v != "" {
				return false
			}
			there = true
		}
	}
	return there
}

// settingsRefused says what is wrong with single settings, by their names.
type settingsRefused struct {
	apiError
	Fields map[string]string `json:"fields"`
}

func (e *settingsRefused) Error() string { return e.apiError.Error }

// settingValues are the values of a file's settings: what was given, else what is there, else the default.
func settingValues(f *extfile.File, have, given map[string]string) (map[string]string, error) {
	out, wrong := map[string]string{}, map[string]string{}
	for name := range given {
		if !slices.ContainsFunc(f.Settings, func(st extfile.Setting) bool { return st.Name == name }) {
			wrong[name] = "It has no such setting"
		}
	}
	for _, st := range f.Settings {
		v, ok := given[st.Name]
		if !ok {
			v = have[st.Name]
		}
		if strings.TrimSpace(v) == "" {
			v = st.Default
		}
		switch {
		case v == "" && st.Required:
			wrong[st.Name] = "Required"
		case len(v) > 64*1024:
			wrong[st.Name] = "At most 64 KiB"
		}
		out[st.Name] = v
	}
	for _, st := range f.Settings { // a group is there with all of its settings
		if st.Group != "" && out[st.Name] == "" && slices.ContainsFunc(f.Settings, func(o extfile.Setting) bool { return o.Group == st.Group && out[o.Name] != "" }) {
			wrong[st.Name] = "Required"
		}
	}
	if len(wrong) > 0 {
		names := slices.Sorted(maps.Keys(wrong))
		return nil, &settingsRefused{apiError{Error: "check these settings: " + strings.Join(names, ", ")}, wrong}
	}
	return out, nil
}

// extensionServiceVariables are the variables a version runs with: the file's, and its settings under their names.
// Seal are those nobody reads back.
func extensionServiceVariables(f *extfile.File, values map[string]string) (set map[string]string, seal []string) {
	set = maps.Clone(f.Service.Variables)
	if set == nil {
		set = map[string]string{}
	}
	for _, st := range f.Settings {
		set[st.Name] = values[st.Name] // where the file has KEY: ${KEY}, in place of the reference
		if st.Secret {
			seal = append(seal, st.Name)
		}
	}
	return set, seal
}

// ---- its app ------------------------------------------------------------------------------------

// extensionService is the app of one version, with the image at its digest and without variables.
func (s *Server) extensionService(project uuid.UUID, f *extfile.File, v extensionVersion) (NewService, error) {
	cs := f.Service
	cs.Image, cs.StartCommand, cs.StartArgs, cs.Variables = v.Image, v.StartCommand, v.StartArgs, nil
	ns, err := s.composeService(project, cs)
	ns.Slug, ns.Private = model.Slugify(v.Name), true // it has the address that was agreed to, and no other
	if err != nil {
		return ns, validationError{err}
	}
	return ns, nil
}

// placesExtension refuses while no server could run one: api.extensions.servera.internal needs an agent
// that serves it.
func (s *Server) placesExtension() error {
	online := s.hub.OnlineNodes() // with none it waits for one, as any app does
	if len(online) > 0 && !slices.ContainsFunc(online, func(n uuid.UUID) bool { return s.hub.hasFeature(n, protocol.FeatureExtensionName) }) {
		return conflictError{errOldForExtensions}
	}
	return nil
}

func (s *Server) deployExtension(ctx context.Context, service, env uuid.UUID, trigger string, by *uuid.UUID) error {
	inst, err := s.store.GetInstance(ctx, service, env)
	if err != nil {
		return err
	}
	src, err := s.sourceToDeploy(ctx, service, env, inst.Config, "")
	if err != nil {
		return err
	}
	return s.createDeployment(ctx, &Deployment{ServiceID: service, EnvironmentID: env, Trigger: trigger, TriggeredBy: by, Config: inst.Config, NodeID: inst.NodeID, Source: src})
}

// addressExtension gives its service the public address that was agreed to, or takes it back.
func (s *Server) addressExtension(ctx context.Context, sv Service, env uuid.UUID, wanted bool) error {
	have, err := s.store.ListDomains(ctx, sv.ID, env)
	if err != nil {
		return err
	}
	if !wanted {
		for _, d := range have {
			if err := s.store.DeleteDomain(ctx, d.ID); err != nil {
				return err
			}
		}
		return nil
	}
	if len(have) > 0 || s.baseDomain() == "" {
		return nil
	}
	// Not named after it: strangers see this address, and one for traps must not say what it is.
	host := strings.ToLower(rand.Text()[:10]) + "." + s.baseDomain()
	_, err = s.store.CreateDomain(ctx, sv.ID, env, host, "generated", nil)
	return err
}

// ---- preview and installing ---------------------------------------------------------------------

type previewExtensionRequest struct {
	Source    string     `json:"source,omitempty" description:"The https:// address of its Compose file."`
	Compose   string     `json:"compose,omitempty" description:"The Compose file itself, to look at: it cannot be installed from here."`
	Extension *uuid.UUID `json:"extension,omitempty" description:"The installed extension that would be updated: changes says what is different. Without source, its newest version."`
}

func (s *Server) previewExtension(w http.ResponseWriter, r *http.Request) {
	var in previewExtensionRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	var o *extensionOffer
	var err error
	switch {
	case in.Compose != "" && (in.Source != "" || in.Extension != nil):
		err = validationError{errors.New("give the file or its address, not both")}
	case in.Compose != "":
		o, err = s.offerFile(r.Context(), in.Compose)
	case in.Extension != nil:
		var e extension
		if e, err = s.changeableExtension(r.Context(), *in.Extension); err == nil {
			o, err = s.offerExtension(r.Context(), firstNonEmpty(in.Source, s.extensionNewest(&e)), &e)
		}
	default:
		if o, err = s.offerExtension(r.Context(), in.Source, nil); err == nil {
			err = s.store.extensionNameFree(r.Context(), o.version.Name, uuid.Nil)
		}
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, o.preview)
}

// extensionOfferChanged says that what was agreed to is not what is there now, and shows that.
type extensionOfferChanged struct {
	apiError
	Preview ExtensionPreview `json:"preview"`
}

func writeOfferChanged(w http.ResponseWriter, o *extensionOffer) {
	writeJSON(w, http.StatusConflict, extensionOfferChanged{apiError{Error: "the extension changed since this page was read: look at it again", Code: "changed"}, o.preview})
}

// extensionNameFree refuses a name another extension has.
func (s *Store) extensionNameFree(ctx context.Context, name string, but uuid.UUID) error {
	var development bool
	err := s.db.QueryRow(ctx, `SELECT development FROM extensions WHERE lower(name)=lower($1) AND id<>$2`, name, but).Scan(&development)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	case development:
		return conflictError{fmt.Errorf("%s runs here in development: remove it first", name)}
	}
	return conflictError{fmt.Errorf("%s is installed already", name)}
}

type installExtensionRequest struct {
	Source       string                 `json:"source"`
	Consent      string                 `json:"consent" description:"As the preview has it."`
	Projects     []uuid.UUID            `json:"projects,omitempty" description:"Those its permissions hold for."`
	Settings     map[string]string      `json:"settings,omitempty" description:"Values by the settings' names."`
	BuildServers *ExtensionBuildServers `json:"buildServers,omitempty" description:"How many build servers it may add. Omitted: as the preview says."`
}

func (s *Server) installExtension(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	var in installExtensionRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	o, err := s.offerExtension(r.Context(), in.Source, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	if o.preview.Consent != in.Consent {
		writeOfferChanged(w, o)
		return
	}
	projects, err := s.projectsToGive(r, o.version.Permissions, in.Projects)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := in.BuildServers.check(o.version.Permissions); err != nil {
		s.fail(w, err)
		return
	}
	values, err := settingValues(o.file, nil, in.Settings)
	if err != nil {
		s.failSettings(w, err)
		return
	}
	if err := s.placesExtension(); err != nil {
		s.fail(w, err)
		return
	}
	// Agreed to: it is done even if the browser goes away meanwhile.
	r = r.WithContext(context.WithoutCancel(r.Context()))
	id, err := s.makeExtension(r.Context(), o, projects, values, in.BuildServers, principal(r.Context()).UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "extension.install", "extension", &id, map[string]any{"name": o.version.Name, "version": o.version.Version, "source": o.version.Source,
		"image": o.version.Image, "reviewed": o.version.Reviewed, "permissions": o.version.Permissions, "projects": projects, "buildServers": buildServersOf(o.version.Permissions, *cmp.Or(in.BuildServers, o.preview.BuildServers, &ExtensionBuildServers{}))})
	s.extensionGoes(r.Context(), id, "extension.install")
	s.answerExtension(w, r, id, http.StatusCreated)
}

// makeExtension writes everything an installation is made of, or nothing.
func (s *Server) makeExtension(ctx context.Context, o *extensionOffer, projects []uuid.UUID, values map[string]string, servers *ExtensionBuildServers, by uuid.UUID) (id uuid.UUID, err error) {
	v := o.version
	v.Consent = o.preview.Consent
	err = s.store.atomically(ctx, func(ctx context.Context) error {
		// One after the other: the second to install the same one is told so.
		if _, err := s.store.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('extensions'))`); err != nil {
			return err
		}
		if err := s.store.extensionNameFree(ctx, v.Name, uuid.Nil); err != nil {
			return err
		}
		ws, err := s.store.systemWorkspace(ctx)
		if err != nil {
			return err
		}
		// Slugs are one list for the whole installation: "shop" stays free for somebody's project.
		p, env, err := s.store.CreateProject(ctx, ws, "Extension "+v.Name, v.About)
		if err != nil {
			return err
		}
		if err := s.store.UpdateProject(ctx, p.ID, v.Name, v.About); err != nil {
			return err
		}
		ns, err := s.extensionService(p.ID, o.file, v)
		if err != nil {
			return err
		}
		sv, err := s.store.CreateService(ctx, ns)
		if err != nil {
			return err
		}
		set, seal := extensionServiceVariables(o.file, values)
		if err := s.store.UpsertVariablesSealing(ctx, p.ID, env.ID, &sv.ID, set, nil, seal); err != nil {
			return err
		}
		if err := s.addressExtension(ctx, sv, env.ID, v.PublicPort != nil); err != nil {
			return err
		}
		if id, err = s.store.createExtension(ctx, v, p.ID, env.ID, sv.ID, by); err != nil {
			return err
		}
		if err := s.store.setExtensionProjects(ctx, id, projects); err != nil {
			return err
		}
		if servers != nil {
			if err := s.store.setExtensionBuildServers(ctx, id, *servers); err != nil {
				return err
			}
		}
		return s.deployExtension(ctx, sv.ID, env.ID, "create", &by)
	})
	return id, err
}

// extensionGoes gets what was written going, and shows it on open screens.
func (s *Server) extensionGoes(ctx context.Context, id uuid.UUID, action string) {
	s.hub.PushAll(ctx)
	s.deployer.kick()
	s.publishExtension(id, action)
}

func (s *Server) answerExtension(w http.ResponseWriter, r *http.Request, id uuid.UUID, status int) {
	e, err := s.store.Extension(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	v, err := s.extensionView(r.Context(), &e)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, status, v)
}

func (s *Server) failSettings(w http.ResponseWriter, err error) {
	var refused *settingsRefused
	if errors.As(err, &refused) {
		writeJSON(w, http.StatusUnprocessableEntity, refused)
		return
	}
	s.fail(w, err)
}

// ---- its row ------------------------------------------------------------------------------------

// versionColumns are what a version decides, in the order of values.
const versionColumns = `name, about, version, contract, level, permissions, links, variable_names, public_port, source, reviewed, compose, image, consent`

func (v extensionVersion) values() []any {
	list := func(l []string) []string { return append([]string{}, l...) } // never NULL
	return []any{v.Name, v.About, v.Version, v.Contract, v.Level, list(v.Permissions), list(v.Links), list(v.VariableNames), v.PublicPort, v.Source, v.Reviewed, v.Compose, v.Image, v.Consent}
}

// versionOf is the version an extension runs. The command is the service's, where the file has one.
func (e *extension) versionOf(command model.DeployConfig) extensionVersion {
	return extensionVersion{Name: e.Name, About: e.About, Version: e.Version, Contract: e.Contract, Level: e.Level, Permissions: e.Permissions, Links: e.Links,
		VariableNames: e.VariableNames, PublicPort: e.PublicPort, Source: e.Source, Reviewed: e.Reviewed, Compose: e.Compose, Image: e.Image, Consent: e.Consent, StartCommand: startText(command), StartArgs: command.Args()}
}

func (s *Store) createExtension(ctx context.Context, v extensionVersion, project, env, service, by uuid.UUID) (id uuid.UUID, err error) {
	id = ids.New()
	_, err = s.db.Exec(ctx, `INSERT INTO extensions (`+versionColumns+`, id, project_id, environment_id, service_id, installed_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`, append(v.values(), id, project, env, service, by)...)
	return id, mapErr(err)
}

// setVersion writes the version an extension runs from now on, and the one that Go Back leads to. What the
// new one may not do any more, its lines and variables, goes. filled is what a person had filled in that the
// new one does not ask for.
func (s *Store) setVersion(ctx context.Context, id uuid.UUID, v extensionVersion, previous *extensionVersion, filled map[string]string) error {
	var before any
	var values []byte
	if len(filled) > 0 {
		raw, err := json.Marshal(filled)
		if err != nil {
			return err
		}
		values = s.box.Seal(raw, previousSettingsAAD(id))
	}
	if previous != nil {
		raw, err := json.Marshal(previous)
		if err != nil {
			return err
		}
		before = raw
	}
	if _, err := s.db.Exec(ctx, `UPDATE extensions SET (`+versionColumns+`) = ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14), previous=$15, previous_settings_enc=$16 WHERE id=$17`,
		append(v.values(), before, values, id)...); err != nil {
		return mapErr(err)
	}
	return s.dropUnasked(ctx, id, v.VariableNames, v.Permissions)
}

// dropUnasked removes the variables and lines of an extension that its file does not ask for any more.
func (s *Store) dropUnasked(ctx context.Context, id uuid.UUID, variables, permissions []string) error {
	if !slices.Contains(permissions, mayBuildServers) { // it could not remove them any more, and they may cost money
		if left, err := s.extensionServersLeft(ctx, id); err != nil {
			return err
		} else if len(left) > 0 {
			return conflictError{errors.New("it still has build servers, and this version may have none: change to it when they are gone")}
		}
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM extension_variables WHERE extension_id=$1 AND key <> ALL($2)`, id, append([]string{}, variables...)); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `DELETE FROM extension_needs WHERE extension_id=$1 AND NOT $2`, id, slices.Contains(permissions, mayNeeds))
	return err
}

// setExtensionProjects writes the projects its permissions hold for. What it has in one that is taken away
// goes.
func (s *Store) setExtensionProjects(ctx context.Context, id uuid.UUID, projects []uuid.UUID) error {
	projects = append([]uuid.UUID{}, projects...)
	for _, q := range []string{
		`DELETE FROM extension_projects WHERE extension_id=$1 AND project_id <> ALL($2)`,
		`INSERT INTO extension_projects (extension_id, project_id) SELECT $1, unnest($2::uuid[]) ON CONFLICT DO NOTHING`,
		`DELETE FROM extension_variables x USING services sv WHERE x.extension_id=$1 AND sv.id=x.service_id AND sv.project_id <> ALL($2)`,
		`DELETE FROM extension_needs WHERE extension_id=$1 AND project_id <> ALL($2)`,
	} {
		if _, err := s.db.Exec(ctx, q, id, projects); err != nil {
			return err
		}
	}
	return nil
}

// extensionLeaves says what an extension has in other apps and in the private network, a sentence for each name.
func (s *Store) extensionLeaves(ctx context.Context, id uuid.UUID) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT x.key, count(DISTINCT sv.id), min(sv.name) FROM extension_variables x
		JOIN services sv ON sv.id=x.service_id AND sv.deleted_at IS NULL JOIN environments en ON en.id=x.environment_id AND en.deleted_at IS NULL
		WHERE x.extension_id=$1 GROUP BY x.key ORDER BY x.key`, id)
	if err != nil {
		return nil, err
	}
	left, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var key, service string
		var n int
		if err := r.Scan(&key, &n, &service); err != nil {
			return "", err
		}
		if n > 1 {
			return fmt.Sprintf("%s in %d services, until each is deployed again", key, n), nil
		}
		return fmt.Sprintf("%s in %s, until it is deployed again", key, service), nil
	})
	if err != nil {
		return nil, err
	}
	servers, err := s.extensionServersLeft(ctx, id)
	return append(left, servers...), err
}

// changeableExtension is an installed extension that is not on its way out.
func (s *Server) changeableExtension(ctx context.Context, id uuid.UUID) (extension, error) {
	e, err := s.store.Extension(ctx, id)
	switch {
	case err != nil:
		return e, err
	case e.State == "leaving":
		return e, conflictError{fmt.Errorf("%s is being removed", e.Name)}
	}
	return e, nil
}

// holdExtension is for a transaction that changes an extension: it is still the version the caller read.
func (s *Store) holdExtension(ctx context.Context, e *extension) error {
	var consent, state string
	if err := s.db.QueryRow(ctx, `SELECT consent, state FROM extensions WHERE id=$1 FOR UPDATE`, e.ID).Scan(&consent, &state); err != nil {
		return mapErr(err)
	}
	if consent != e.Consent || state != e.State {
		return conflictError{fmt.Errorf("%s was changed by somebody else: look at it again", e.Name)}
	}
	return nil
}

// ---- its projects and settings -------------------------------------------------------------------

type changeExtensionRequest struct {
	extensionParams
	Projects     *[]uuid.UUID           `json:"projects,omitempty" description:"Those its permissions hold for from now on. Omitted: as before."`
	Settings     map[string]string      `json:"settings,omitempty" description:"New values by the settings' names; the others stay. A new value restarts it."`
	BuildServers *ExtensionBuildServers `json:"buildServers,omitempty" description:"How many build servers it may add from now on. Those it has stay. Omitted: as before."`
}

func (s *Server) changeExtension(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	id, err := uuidParam(r, "extensionID")
	if err != nil {
		s.fail(w, err)
		return
	}
	var in changeExtensionRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	e, err := s.changeableExtension(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	said := map[string]any{"name": e.Name}
	var projects []uuid.UUID
	if in.Projects != nil {
		// One it has already may stay, whoever is asked now.
		added := slices.DeleteFunc(slices.Clone(*in.Projects), e.sees)
		if added, err = s.projectsToGive(r, e.Permissions, added); err != nil {
			s.fail(w, err)
			return
		}
		kept := slices.DeleteFunc(slices.Clone(e.Projects), func(p uuid.UUID) bool { return !slices.Contains(*in.Projects, p) })
		projects = append(kept, added...)
		said["projects"] = projects
	}
	if err := in.BuildServers.check(e.Permissions); err != nil {
		s.fail(w, err)
		return
	}
	if in.BuildServers != nil {
		said["buildServers"] = in.BuildServers
	}
	set, seal, err := s.newSettings(r.Context(), &e, in.Settings)
	if err != nil {
		s.failSettings(w, err)
		return
	}
	if len(set) > 0 {
		said["settings"] = slices.Sorted(maps.Keys(set)) // the names: a value may be a secret
	}
	r = r.WithContext(context.WithoutCancel(r.Context()))
	if err := s.store.atomically(r.Context(), func(ctx context.Context) error {
		if err := s.store.holdExtension(ctx, &e); err != nil {
			return err
		}
		// Only when asked: what was read above may be older than what another administrator took away.
		if in.Projects != nil {
			if err := s.store.setExtensionProjects(ctx, e.ID, projects); err != nil {
				return err
			}
		}
		if in.BuildServers != nil {
			if err := s.store.setExtensionBuildServers(ctx, e.ID, *in.BuildServers); err != nil {
				return err
			}
		}
		if len(set) == 0 {
			return nil
		}
		if err := s.store.UpsertVariablesSealing(ctx, *e.ProjectID, *e.EnvironmentID, e.ServiceID, set, nil, seal); err != nil {
			return err
		}
		return s.deployExtension(ctx, *e.ServiceID, *e.EnvironmentID, "config", &principal(ctx).UserID)
	}); err != nil {
		s.fail(w, err)
		return
	}
	if len(said) > 1 {
		s.audit(r, nil, "extension.change", "extension", &e.ID, said)
	}
	s.extensionChanged(r.Context(), e.ID, topicSettings)
	s.extensionGoes(r.Context(), e.ID, "extension.change")
	s.answerExtension(w, r, e.ID, http.StatusOK)
}

// newSettings are the given values that are not there already.
func (s *Server) newSettings(ctx context.Context, e *extension, given map[string]string) (set map[string]string, seal []string, err error) {
	if len(given) == 0 {
		return nil, nil, nil
	}
	if e.ServiceID == nil || e.EnvironmentID == nil || e.ProjectID == nil {
		return nil, nil, validationError{fmt.Errorf("%s does not run here, and has its settings where it runs", e.Name)}
	}
	f, err := extfile.Parse(ctx, []byte(e.Compose))
	if err != nil {
		return nil, nil, conflictError{fmt.Errorf("this Servera does not take the file of %s any more: update the extension first (%w)", e.Name, err)}
	}
	have, err := s.extensionValues(ctx, e)
	if err != nil {
		return nil, nil, err
	}
	values, err := settingValues(f, have, given)
	if err != nil {
		return nil, nil, err
	}
	all, secret := extensionServiceVariables(f, values)
	set = map[string]string{}
	for name := range given {
		if all[name] != have[name] {
			set[name] = all[name]
			if slices.Contains(secret, name) {
				seal = append(seal, name)
			}
		}
	}
	return set, seal, nil
}

// ---- updating and going back --------------------------------------------------------------------

type updateExtensionRequest struct {
	extensionParams
	Consent  string            `json:"consent" description:"As the preview for this extension has it."`
	Settings map[string]string `json:"settings,omitempty" description:"Values of settings that are new, or that change."`
	Source   string            `json:"source,omitempty" description:"The address the preview was made with, where it was given one."`
}

func (s *Server) updateExtension(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	id, err := uuidParam(r, "extensionID")
	if err != nil {
		s.fail(w, err)
		return
	}
	var in updateExtensionRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	e, err := s.changeableExtension(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if e.Development {
		s.fail(w, conflictError{fmt.Errorf("%s runs in development: its author updates it", e.Name)})
		return
	}
	o, err := s.offerExtension(r.Context(), firstNonEmpty(in.Source, s.extensionNewest(&e)), &e)
	if err != nil {
		s.fail(w, err)
		return
	}
	if o.preview.Consent != in.Consent {
		writeOfferChanged(w, o)
		return
	}
	if len(o.preview.Changes) == 0 {
		s.fail(w, conflictError{fmt.Errorf("%s is at its newest version", e.Name)})
		return
	}
	have, err := s.filledIn(r.Context(), &e, o.file)
	if err != nil {
		s.fail(w, err)
		return
	}
	values, err := settingValues(o.file, have, in.Settings)
	if err != nil {
		s.failSettings(w, err)
		return
	}
	next := o.version
	next.Consent = o.preview.Consent
	if err := s.runVersion(r, &e, o.file, next, values, true, triggerImageUpdate); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "extension.update", "extension", &e.ID, map[string]any{"name": next.Name, "from": e.Version, "version": next.Version, "source": next.Source,
		"image": next.Image, "reviewed": next.Reviewed, "permissions": next.Permissions})
	s.answerExtension(w, r, e.ID, http.StatusOK)
}

func (s *Server) backExtension(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	id, err := uuidParam(r, "extensionID")
	if err != nil {
		s.fail(w, err)
		return
	}
	e, err := s.changeableExtension(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	var raw []byte
	if err := s.store.db.QueryRow(r.Context(), `SELECT previous FROM extensions WHERE id=$1`, id).Scan(&raw); err != nil {
		s.fail(w, mapErr(err))
		return
	}
	if raw == nil {
		s.fail(w, conflictError{fmt.Errorf("there is no version of %s to go back to", e.Name)})
		return
	}
	var before extensionVersion
	if err := json.Unmarshal(raw, &before); err != nil {
		s.fail(w, err)
		return
	}
	f, err := extfile.Parse(r.Context(), []byte(before.Compose))
	if err != nil {
		s.fail(w, conflictError{fmt.Errorf("the version before does not install here any more: %w", err)})
		return
	}
	have, err := s.filledIn(r.Context(), &e, f)
	if err != nil {
		s.fail(w, err)
		return
	}
	values, err := settingValues(f, have, nil)
	if err != nil {
		s.failSettings(w, err)
		return
	}
	if err := s.runVersion(r, &e, f, before, values, false, "redeploy"); err != nil {
		s.fail(w, err)
		return
	}
	s.offerAgain(r.Context(), &e, before)
	s.audit(r, nil, "extension.back", "extension", &e.ID, map[string]any{"name": before.Name, "from": e.Version, "version": before.Version, "image": before.Image})
	s.answerExtension(w, r, e.ID, http.StatusOK)
}

// runVersion makes another version of an extension the one that runs, on the volume it has. keep keeps the
// present one for Go Back, and with it what was filled in for settings that only that one has.
func (s *Server) runVersion(r *http.Request, e *extension, f *extfile.File, v extensionVersion, values map[string]string, keep bool, trigger string) error {
	if e.ProjectID == nil || e.EnvironmentID == nil || e.ServiceID == nil {
		return conflictError{fmt.Errorf("the app of %s is gone: remove it, then install it again", e.Name)}
	}
	ctx := context.WithoutCancel(r.Context())
	was := s.agreedFile(ctx, e)
	by, service, env := principal(ctx).UserID, *e.ServiceID, *e.EnvironmentID
	if err := s.store.atomically(ctx, func(ctx context.Context) error {
		if err := s.store.holdExtension(ctx, e); err != nil {
			return err
		}
		if err := s.store.extensionNameFree(ctx, v.Name, e.ID); err != nil {
			return err
		}
		ns, err := s.extensionService(*e.ProjectID, f, v)
		if err != nil {
			return err
		}
		inst, err := s.store.GetInstance(ctx, service, env)
		if err != nil {
			return err
		}
		sv, err := s.store.GetService(ctx, service)
		if err != nil {
			return err
		}
		vols, err := s.store.OwnVolumes(ctx, service, env)
		if err != nil {
			return err
		}
		switch {
		case ns.VolumeMount == "":
		case len(vols) == 0:
			if _, err := s.store.CreateVolume(ctx, *e.ProjectID, env, service, sv.Slug+"-volume", ns.VolumeMount); err != nil {
				return err
			}
		case vols[0].MountPath != ns.VolumeMount: // the data goes with it
			if _, err := s.store.db.Exec(ctx, `UPDATE volumes SET mount_path=$2 WHERE id=$1`, vols[0].ID, ns.VolumeMount); err != nil {
				return err
			}
		}
		cfg := ns.Config
		if ns.VolumeMount != "" || len(vols) > 0 {
			cfg = withVolumeBackups(cfg, sv.Kind)
		}
		if err := s.store.UpdateInstanceConfig(ctx, service, env, cfg); err != nil {
			return err
		}
		set, seal := extensionServiceVariables(f, values)
		have, err := s.extensionValues(ctx, e)
		if err != nil {
			return err
		}
		remove := []string{}
		for name := range have {
			if _, stays := set[name]; !stays {
				remove = append(remove, name)
			}
		}
		if err := s.store.UpsertVariablesSealing(ctx, *e.ProjectID, env, &service, set, remove, seal); err != nil {
			return err
		}
		if err := s.addressExtension(ctx, sv, env, v.PublicPort != nil); err != nil {
			return err
		}
		var before *extensionVersion
		filled := map[string]string{}
		if keep {
			now := e.versionOf(inst.Config.Deploy)
			before = &now
			for _, st := range was.Settings {
				if v, ok := have[st.Name]; ok && !slices.ContainsFunc(f.Settings, func(n extfile.Setting) bool { return n.Name == st.Name }) {
					filled[st.Name] = v
				}
			}
		}
		if err := s.store.setVersion(ctx, e.ID, v, before, filled); err != nil {
			return err
		}
		if err := s.store.UpdateProject(ctx, *e.ProjectID, v.Name, v.About); err != nil {
			return err
		}
		if _, err := s.store.db.Exec(ctx, `UPDATE services SET name=$2 WHERE id=$1`, service, v.Name); err != nil {
			return err
		}
		return s.deployExtension(ctx, service, env, trigger, &by)
	}); err != nil {
		return err
	}
	s.extensionUpdates.Delete(e.ID)
	s.extensionChanged(ctx, e.ID, topicSettings)
	s.extensionGoes(ctx, e.ID, "extension.update")
	return nil
}

// ---- newer versions ------------------------------------------------------------------------------

// extensionNewest is the address of an extension's newest version: a reviewed one follows the list that
// comes with Servera, any other its own address.
func (s *Server) extensionNewest(e *extension) string {
	if c := s.reviewedExtension(e.Source); e.Reviewed && c != nil {
		return c.Source
	}
	return e.Source
}

// foundUpdate is a newer version than the one agreed to as after.
type foundUpdate struct {
	after string
	ExtensionUpdate
}

func (s *Server) extensionUpdate(e *extension) *ExtensionUpdate {
	if e.Development {
		return nil
	}
	if c := s.reviewedExtension(e.Source); e.Reviewed && c != nil {
		if c.Source == e.Source && c.SHA256 == fileHash(e.Compose) && c.Image == e.Image {
			return nil
		}
		return &ExtensionUpdate{Version: c.Version}
	}
	if u, ok := s.extensionUpdates.Load(e.ID); ok && u.(foundUpdate).after == e.Consent {
		return &ExtensionUpdate{Version: u.(foundUpdate).Version}
	}
	return nil
}

// offerAgain offers the version that somebody went back from at once, and then looks what is there now: the
// version before may be from another address.
func (s *Server) offerAgain(ctx context.Context, from *extension, to extensionVersion) {
	if to.Reviewed { // the list says it
		return
	}
	if from.Source == to.Source {
		s.extensionUpdates.Store(from.ID, foundUpdate{to.Consent, ExtensionUpdate{Version: from.Version}})
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		if e, err := s.store.Extension(ctx, from.ID); err == nil {
			s.lookForUpdate(ctx, &e)
		}
	}()
}

const extensionChecksEvery = 6 * time.Hour

// tendExtensions removes the extensions that have cleaned up without saying so, and looks now and then
// whether those that are on no list have a newer version. None is ever installed by itself.
func (s *Server) tendExtensions(ctx context.Context) {
	var looked time.Time
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		all, err := s.store.Extensions(ctx)
		if err != nil {
			s.log.Warn("look after the extensions", "err", err)
		}
		look := time.Since(looked) >= extensionChecksEvery
		for i := range all {
			switch e := &all[i]; {
			case e.State == "leaving":
				s.finishLeaving(ctx, e)
			case look && !e.Development && !e.Reviewed:
				s.lookForUpdate(ctx, e)
			}
			s.addressLate(ctx, &all[i])
		}
		if look && err == nil {
			looked = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// addressLate gives an extension the public address that was agreed to once the installation has a domain to
// make it of: it may have been installed before that.
func (s *Server) addressLate(ctx context.Context, e *extension) {
	if e.Development || e.State != "installed" || e.PublicPort == nil || e.ServiceID == nil || e.EnvironmentID == nil || s.baseDomain() == "" {
		return
	}
	if have, err := s.store.ListDomains(ctx, *e.ServiceID, *e.EnvironmentID); err != nil || len(have) > 0 {
		return
	}
	if err := s.store.atomically(ctx, func(ctx context.Context) error {
		if err := s.store.holdExtension(ctx, e); err != nil {
			return err
		}
		return s.addressExtension(ctx, Service{ID: *e.ServiceID}, *e.EnvironmentID, true)
	}); err != nil {
		s.log.Warn("give an extension its public address", "extension", e.Name, "err", err)
		return
	}
	s.extensionChanged(ctx, e.ID, topicSettings)
	s.extensionGoes(ctx, e.ID, "extension.state")
}

func (s *Server) lookForUpdate(ctx context.Context, e *extension) {
	o, err := s.offerExtension(ctx, e.Source, e)
	if err != nil {
		s.log.Info("look for a newer version of an extension", "extension", e.Name, "err", err)
		return
	}
	// That took a while, and somebody may have updated it or gone back.
	if now, err := s.store.Extension(ctx, e.ID); err != nil || now.Consent != e.Consent {
		return
	}
	if len(o.preview.Changes) == 0 {
		s.extensionUpdates.Delete(e.ID)
		return
	}
	s.extensionUpdates.Store(e.ID, foundUpdate{e.Consent, ExtensionUpdate{Version: o.version.Version}})
	s.publishExtension(e.ID, "extension.state")
}

// finishLeaving removes an extension that has taken back what it had here a minute ago or longer. The
// minute is for what it still does elsewhere before it says that it has left.
func (s *Server) finishLeaving(ctx context.Context, e *extension) {
	left, err := s.store.extensionLeaves(ctx, e.ID)
	if err != nil || len(left) > 0 || e.LeavingAt == nil || time.Since(*e.LeavingAt) < time.Minute {
		return
	}
	if err := s.extensionLeft(ctx, e); err != nil && !errors.Is(err, ErrNotFound) {
		s.log.Warn("remove an extension that has left", "extension", e.Name, "err", err)
	}
}

// ---- removing ------------------------------------------------------------------------------------

type removeExtensionRequest struct {
	extensionParams
	Anyway bool `query:"anyway" json:"-" description:"Removes it now, without waiting for it to clean up."`
}

type removedExtension struct {
	Removed bool     `json:"removed" description:"False while it cleans up: it is asked to, and goes when it has."`
	Left    []string `json:"left" nullable:"false" description:"What it has in other apps."`
}

func (s *Server) removeExtension(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	id, err := uuidParam(r, "extensionID")
	if err != nil {
		s.fail(w, err)
		return
	}
	e, err := s.store.Extension(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	left, err := s.store.extensionLeaves(r.Context(), e.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	left = append([]string{}, left...)
	if len(left) > 0 && r.URL.Query().Get("anyway") != "true" {
		tag, err := s.store.db.Exec(r.Context(), `UPDATE extensions SET state='leaving', leaving_at=now() WHERE id=$1 AND state='installed'`, e.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		if tag.RowsAffected() > 0 {
			s.audit(r, nil, "extension.leave", "extension", &e.ID, map[string]any{"name": e.Name})
		}
		s.extensionLeaving(e.ID)
		s.publishExtension(e.ID, "extension.leave")
		writeJSON(w, http.StatusOK, removedExtension{Left: left})
		return
	}
	var d *deletion
	if e.ProjectID != nil {
		d = s.newDeletion(r, deletedProject, *e.ProjectID, e.Name, *e.ProjectID)
	}
	servers, err := s.store.removeExtension(r.Context(), &e, d, r.URL.Query().Get("anyway") == "true")
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, l := range serversLeft(servers) { // one of them may have come since
		if !slices.Contains(left, l) {
			left = append(left, l)
		}
	}
	s.audit(r, nil, "extension.remove", "extension", &e.ID, map[string]any{"name": e.Name, "left": left})
	s.extensionServersGone(context.WithoutCancel(r.Context()), servers)
	s.extensionGone(context.WithoutCancel(r.Context()), &e)
	writeJSON(w, http.StatusOK, removedExtension{Removed: true, Left: left})
}

// dropExtension removes an extension that went by itself.
func (s *Server) dropExtension(ctx context.Context, e *extension, d *deletion) error {
	if _, err := s.store.removeExtension(ctx, e, d, false); err != nil {
		return err
	}
	s.store.Audit(ctx, nil, nil, "system", "extension.remove", "extension", &e.ID, map[string]any{"name": e.Name})
	s.extensionGone(ctx, e)
	return nil
}

func (s *Server) extensionGone(ctx context.Context, e *extension) {
	s.extensionWakes(e.ID) // a /next that waits has nobody to answer to any more
	s.extensions.forget(e.ID)
	s.extensionUpdates.Delete(e.ID)
	s.extensionGoes(ctx, e.ID, "extension.remove")
}

// ---- the catalog ---------------------------------------------------------------------------------

// CatalogExtension is a reviewed extension that can be installed.
type CatalogExtension struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	About     string `json:"about"`
	Source    string `json:"source" description:"The address to install it from."`
	Installed bool   `json:"installed"`
}

func (s *Server) extensionCatalog(w http.ResponseWriter, r *http.Request) {
	all, err := s.store.Extensions(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	out := []CatalogExtension{}
	for _, c := range s.reviewed {
		at, _ := addressOfExtension(c.Source)
		out = append(out, CatalogExtension{ID: c.ID, Name: c.Name, About: c.About, Source: c.Source, Installed: slices.ContainsFunc(all, func(e extension) bool {
			a, err := addressOfExtension(e.Source)
			return err == nil && !e.Development && a.file == at.file
		})})
	}
	writeJSON(w, http.StatusOK, out)
}
