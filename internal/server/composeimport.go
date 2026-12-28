package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/model"
)

// ---- Importing a Docker Compose file (ADR 0038) -----------------------------------------------
//
// POST /compose/preview plans a file without creating anything; POST /projects/{id}/compose creates
// what the same plan says, with the person's choices. The plan is always made again on the server.

type composeRequest struct {
	Content   string                   `json:"content,omitempty" description:"The Compose file. If omitted, the file is fetched from url."`
	URL       string                   `json:"url,omitempty" description:"HTTPS URL of the Compose file."`
	Values    map[string]string        `json:"values,omitempty" description:"Values for the file's variables."`
	Choices   map[string]composeChoice `json:"choices,omitempty" description:"Overrides by Compose service name."`
	ProjectID *uuid.UUID               `json:"projectId,omitempty" description:"For a preview, the project where the services' names must be available."`

	// suffix is added to a name that is taken, instead of a number; containersOnly makes no bucket of
	// an S3 server; dotEnv is the .env a service's env_file names. All are for the import from Dokploy.
	suffix         string
	containersOnly bool
	dotEnv         map[string]string
}

type composeChoice struct {
	Managed *bool   `json:"managed,omitempty" description:"For a database, use a managed database instead of a plain container."`
	Public  *string `json:"public,omitempty" enum:"domain,tcp," description:"How the service is reached from outside. An empty string keeps it private."`
}

type composePreview struct {
	Content string       `json:"content"`
	Plan    compose.Plan `json:"plan"`
	// Positions are where the services' cards go on the canvas, by Compose name.
	Positions map[string][2]float64 `json:"positions" nullable:"false"`
}

// githubBlob is a GitHub page of a file, which has a raw form.
var githubBlob = regexp.MustCompile(`^https://github\.com/([^/]+)/([^/]+)/blob/(.+)$`)

// fetchCompose reads a Compose file from a URL, through the outbound guard.
func (s *Server) fetchCompose(ctx context.Context, raw string) (string, error) {
	content, _, err := s.fetchComposeFrom(ctx, raw)
	return content, err
}

// fetchComposeFrom is fetchCompose, and says where it was led to: "" where the file is at its address.
func (s *Server) fetchComposeFrom(ctx context.Context, raw string) (content, led string, err error) {
	if m := githubBlob.FindStringSubmatch(raw); m != nil {
		raw = "https://raw.githubusercontent.com/" + m[1] + "/" + m[2] + "/" + m[3]
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", "", validationError{errors.New("the URL must be an https:// address of a Compose file")}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", "", err
	}
	resp, err := s.gitHTTP.Do(req)
	if err != nil {
		// Without the link, which the person has in front of them.
		if ue := (*url.Error)(nil); errors.As(err, &ue) {
			err = ue.Err
		}
		return "", "", validationError{fmt.Errorf("could not fetch the file: %v", err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", validationError{fmt.Errorf("could not fetch the file: %s", resp.Status)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, compose.MaxSize+1))
	if err != nil {
		return "", "", err
	}
	if len(body) > compose.MaxSize {
		return "", "", validationError{fmt.Errorf("the file is larger than %d KiB", compose.MaxSize>>10)}
	}
	if at := resp.Request.URL; at.String() != u.String() {
		led = at.Host + at.Path
	}
	return string(body), led, nil
}

// planCompose makes the plan of a request: the file, its slugs in the project, the choices, and
// what the images themselves say (their entrypoint and port).
func (s *Server) planCompose(ctx context.Context, in composeRequest, existing []Service) (*composePreview, error) {
	content := in.Content
	if strings.TrimSpace(content) == "" && in.URL != "" {
		var err error
		if content, err = s.fetchCompose(ctx, in.URL); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(content) == "" {
		return nil, validationError{errors.New("paste a Compose file, upload one, or give its URL")}
	}
	taken := map[string]bool{}
	for _, sv := range existing {
		taken[sv.Slug] = true
	}
	slugs := map[string]string{}
	unmanaged := map[string]bool{}
	for name, c := range in.Choices {
		if c.Managed != nil && !*c.Managed {
			unmanaged[name] = true
		}
	}
	plan, err := compose.Parse(ctx, []byte(content), in.Values, compose.Options{
		DotEnv: in.dotEnv,
		Offered: func(t string) []string {
			if tpl, ok := templateByKey(t); ok {
				return tpl.Versions
			}
			return nil
		},
		Slug: func(name string) string {
			if sl, ok := slugs[name]; ok {
				return sl
			}
			sl := model.Slugify(freeName(name, in.suffix, taken))
			taken[sl], slugs[name] = true, sl
			return sl
		},
		Unmanaged: unmanaged,
		Buckets:   !in.containersOnly && s.storageEnabled(),
	})
	if err != nil {
		if errors.Is(err, compose.ErrInvalid) {
			return nil, validationError{err}
		}
		return nil, err
	}
	for i := range plan.Services {
		sv := &plan.Services[i]
		c, ok := in.Choices[sv.Name]
		if !ok || c.Public == nil {
			continue
		}
		switch *c.Public {
		case "", "domain", "tcp":
			sv.Public = *c.Public
		default:
			return nil, validationError{fmt.Errorf("public must be domain, tcp or empty for %s", sv.Name)}
		}
		if sv.Managed && sv.Database == compose.Bucket && sv.Public != "" {
			return nil, validationError{fmt.Errorf("%s is a bucket: it is reached through the storage endpoint", sv.Name)}
		}
		if sv.Managed && sv.Public == "domain" {
			return nil, validationError{fmt.Errorf("%s is a database: it can have a TCP proxy, not a domain", sv.Name)}
		}
	}
	s.readImages(ctx, plan)
	for i := range plan.Services {
		sv := &plan.Services[i]
		if !sv.Managed || sv.Database == compose.Bucket {
			continue
		}
		vars, notes := databaseFileVariables(sv.Variables)
		sv.Variables = vars
		sv.NotCarried = append(sv.NotCarried, notes...)
	}

	var nodes []layoutNode
	var edges [][2]string
	for _, sv := range plan.Services {
		nodes = append(nodes, layoutNode{ID: sv.Name, Name: sv.Name, Database: sv.Managed})
		for _, u := range sv.Uses {
			edges = append(edges, [2]string{sv.Name, u})
		}
	}
	return &composePreview{Content: content, Plan: *plan, Positions: layeredLayout(nodes, edges)}, nil
}

// freeName is name, or where its slug is taken, name with suffix (a slug, or "") and then a number. A
// long name is cut for them: Slugify cuts at the end, where they are, and would give the taken slug again.
func freeName(name, suffix string, taken map[string]bool) string {
	const longest, longestSuffix = 48, 20 // of a slug (model.Slugify)
	if suffix != "" {
		suffix = "-" + strings.Trim(suffix[:min(len(suffix), longestSuffix)], "-")
	}
	free := name
	for i := 1; taken[model.Slugify(free)]; i++ {
		end := suffix
		if i > 1 {
			end += "-" + strconv.Itoa(i)
		}
		if free = name + end; !strings.HasSuffix(model.Slugify(free), end) {
			base := model.Slugify(name)
			free = strings.Trim(base[:min(len(base), longest-len(end))], "-") + end
		}
	}
	return free
}

// readImages asks the registries for what the file leaves to the images: the entrypoint a command
// runs with, and the port of a service that names none.
func (s *Server) readImages(ctx context.Context, plan *compose.Plan) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range plan.Services {
		sv := &plan.Services[i]
		// Every image is looked up: one the registry does not have fails its deployment, and the
		// preview is the place to say so.
		if sv.Managed || sv.Image == "" || strings.Contains(sv.Image, "${") {
			if sv.NeedsEntrypoint {
				sv.Start(sv.Command)
			}
			continue
		}
		if model.ImageByID(sv.Image) {
			sv.NotCarried = append([]compose.Note{{What: "image " + sv.Image, Why: "it is an image's ID, and the file " +
				"cannot be imported with it: use its name, such as nginx:1.29"}}, sv.NotCarried...)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cred := credentialFor(workspaceRegistriesOf(ctx), sv.Image)
			cfg, err := s.registry.Config(withRegistryCredential(ctx, cred), sv.Image)
			if imageMissing(err) || err != nil && strings.Contains(err.Error(), "refused the credentials") {
				why := "its registry does not have it, or it is private: the deployment fails until it can be pulled. Check the name " +
					"and tag; for a private image, add the registry's credentials under Settings → Sources"
				if cred != nil {
					why = "the registry did not hand it over with the credentials saved for " + cred.Registry +
						": check the name and tag, and that those credentials can read it"
				}
				sv.NotCarried = append([]compose.Note{{What: "image " + sv.Image, Why: why}}, sv.NotCarried...)
			}
			if sv.NeedsEntrypoint {
				switch {
				case err != nil || cfg == nil:
					sv.Start(sv.Command)
					sv.NotCarried = append(sv.NotCarried, compose.Note{What: "the image's entrypoint",
						Why: "the registry did not say it (a private image?): the command runs on its own; check the start command"})
				default:
					sv.Start(append(append([]string{}, cfg.Entrypoint...), sv.Command...))
				}
			}
			if sv.Port == 0 && err == nil && cfg != nil {
				sv.Port = exposedPort(cfg.ExposedPorts)
			}
		}()
	}
	wg.Wait()
}

// exposedPort is the lowest TCP port an image exposes; 0 for none.
func exposedPort(ports map[string]struct{}) int {
	best := 0
	for p := range ports {
		var n int
		var proto string
		if c, _ := fmt.Sscanf(strings.Replace(p, "/", " ", 1), "%d %s", &n, &proto); c >= 1 && (proto == "" || proto == "tcp") && n > 0 {
			if best == 0 || n < best {
				best = n
			}
		}
	}
	return best
}

// POST /compose/preview
func (s *Server) previewCompose(w http.ResponseWriter, r *http.Request) {
	var in composeRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	var existing []Service
	if in.ProjectID != nil {
		if err := s.authorizeProject(r, *in.ProjectID, "member"); err != nil {
			s.fail(w, err)
			return
		}
		var err error
		if existing, err = s.store.ListServices(r.Context(), *in.ProjectID); err != nil {
			s.fail(w, err)
			return
		}
	}
	ctx := r.Context()
	if in.ProjectID != nil {
		ctx = s.withWorkspaceRegistries(ctx, s.workspaceOfProject(ctx, *in.ProjectID))
	}
	out, err := s.planCompose(ctx, in, existing)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type importComposeRequest struct {
	projectParams
	composeRequest
}

// POST /projects/{projectID}/compose
func (s *Server) importCompose(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in importComposeRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	existing, err := s.store.ListServices(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	pv, err := s.planCompose(s.withWorkspaceRegistries(r.Context(), p.WorkspaceID), in.composeRequest, existing)
	if err != nil {
		s.fail(w, err)
		return
	}
	plan := pv.Plan
	if len(plan.Services) == 0 {
		writeError(w, http.StatusUnprocessableEntity, "the file has no services to import")
		return
	}
	var missing []string
	for _, v := range plan.Variables {
		if v.Required && strings.TrimSpace(in.Values[v.Name]) == "" {
			missing = append(missing, v.Name)
		}
	}
	if len(missing) > 0 {
		writeError(w, http.StatusUnprocessableEntity, "these variables need a value: "+strings.Join(missing, ", "))
		return
	}

	out, err := s.createPlanned(r.Context(), p, pv, existing, plannedOptions{})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "compose.import", "project", &p.ID, map[string]int{"services": len(out)})
	writeJSON(w, http.StatusCreated, out)
}

// plannedOptions change how a plan's services are created: the mark of a template's apps, and the
// word that tells a second "Postgres" apart.
type plannedOptions struct {
	Icon   string
	Prefix string
	// Node is the server the services run on from their first deployment (ADR 0091); nil lets
	// placement pick. Buckets live on the installation's storage either way.
	Node *Node
	// Whole makes everything or nothing (ADR 0106): inside the transaction the context carries, with
	// the services that are built deployed too, and without a word to the servers before it is
	// committed.
	Whole *planMaker
}

// createPlanned creates a plan's services in a project, beside what it has, with their domains and
// TCP proxies, and deploys them in every environment (a service to build waits for its source).
func (s *Server) createPlanned(ctx context.Context, p Project, pv *composePreview, existing []Service, o plannedOptions) ([]Service, error) {
	plan := pv.Plan
	plan.KeepOwners()
	offsetX := 0.0
	for _, sv := range existing {
		offsetX = max(offsetX, sv.CanvasX+layoutColumn)
	}
	// Databases first: the apps' references name them.
	order := append([]compose.Service{}, plan.Services...)
	sort.SliceStable(order, func(i, j int) bool { return order[i].Managed && !order[j].Managed })
	created := map[string]Service{}
	names := map[string]bool{}
	for _, sv := range existing {
		names[strings.ToLower(sv.Name)] = true
	}
	// Every one is checked before the first is made: a setting Servera refuses leaves none behind.
	planned := make([]NewService, len(order))
	for i, cs := range order {
		ns, err := s.composeService(p.ID, cs)
		if err != nil {
			return nil, validationError{fmt.Errorf("%s: %w", cs.Name, err)}
		}
		ns.Private = cs.Public != "domain"
		planned[i] = ns
	}
	var envs []Environment
	// All of them with the volumes they share, or none.
	if err := s.store.atomically(ctx, func(ctx context.Context) error {
		for i, cs := range order {
			pos, ns := pv.Positions[cs.Name], planned[i]
			if !cs.Managed && o.Icon != "" {
				ns.Icon = o.Icon
			}
			// A second "Postgres" says whose it is; a name still taken becomes the slug.
			if names[strings.ToLower(ns.Name)] && o.Prefix != "" {
				ns.Name = o.Prefix + " " + ns.Name
			}
			if names[strings.ToLower(ns.Name)] {
				ns.Name = cs.Slug
			}
			names[strings.ToLower(ns.Name)] = true
			ns.CanvasX, ns.CanvasY, ns.Placed = offsetX+pos[0], pos[1], true
			if o.Whole != nil {
				o.Whole.built(&ns, cs)
			}
			sv, err := s.store.CreateService(ctx, ns)
			if err != nil {
				return err
			}
			if o.Whole != nil && sv.Slug != cs.Slug {
				return ErrConflict // the name was taken in this moment: the others name the planned one
			}
			if sv.Slug != cs.Slug {
				s.log.Warn("compose import: slug differs from the plan", "service", cs.Name, "planned", cs.Slug, "got", sv.Slug)
			}
			if o.Node != nil && sv.Kind != "bucket" {
				if err := s.placeOn(ctx, p.ID, sv.ID, o.Node.ID); err != nil {
					return err
				}
			}
			created[cs.Name] = sv
		}
		// Only now: one that was being made beside this has the services too, and none is made until this ends.
		var err error
		if envs, err = s.store.ListEnvironments(ctx, p.ID); err != nil {
			return err
		}
		return s.sharePlanned(ctx, plan, created, envs)
	}); err != nil {
		return nil, err
	}
	// Every service of the stack exists: each node where the environment has a network gets their
	// addresses now, before any is queued to deploy (see announceService). An app and its database
	// placed on different nodes then find each other by name at their first start.
	if o.Whole == nil {
		s.announceService(ctx)
	}

	// soft keeps going after what a person can mend later, unless all of it is to be made.
	soft := func(what, service string, err error) error {
		if err == nil || o.Whole != nil {
			return err
		}
		s.log.Warn("compose import: "+what, "service", service, "err", err)
		return nil
	}
	if o.Whole != nil {
		envs = []Environment{o.Whole.env}
	}
	// A bucket exists before the apps that use it deploy: their references read its endpoint, key
	// and name, which only a created bucket has.
	for _, cs := range order {
		sv := created[cs.Name]
		if sv.Kind != "bucket" {
			continue
		}
		for _, e := range envs {
			b, made, err := s.ensureBucket(ctx, sv, e.ID)
			if made && o.Whole != nil {
				o.Whole.buckets = append(o.Whole.buckets, b)
			}
			if err == nil {
				var inst ServiceInstance
				if inst, err = s.store.GetInstance(ctx, sv.ID, e.ID); err == nil {
					err = s.applyBucketCORS(ctx, b, inst.Config)
				}
			}
			if err := soft("bucket", sv.Name, err); err != nil {
				return nil, err
			}
		}
	}
	lo, hi := s.tcpProxyRange()
	for _, cs := range order {
		sv := created[cs.Name]
		for _, e := range envs {
			switch cs.Public {
			case "domain":
				if s.baseDomain() != "" {
					_, err := s.store.CreateDomain(ctx, sv.ID, e.ID, s.generatedHost(ctx, sv, p, e, e.Slug == "production"), "generated", nil)
					if err := soft("generated domain", sv.Name, err); err != nil {
						return nil, err
					}
				}
			case "tcp":
				port := cs.Port
				if cs.Managed {
					if t, ok := templateByKey(cs.Database); ok {
						port = t.Port
					}
				}
				// A Cloudflare tunnel carries HTTP only (ADR 0086), and a server behind a router takes no
				// connection from outside (ADR 0085), nor does a private installation (ADR 0099).
				if port > 0 && !s.tunnelEnabled() && !s.private() && (o.Node == nil || o.Node.Public) {
					if _, err := s.store.CreateTCPProxy(ctx, sv.ID, e.ID, port, lo, hi); err != nil {
						if err := soft("tcp proxy", sv.Name, err); err != nil {
							return nil, err
						}
					} else if key, val := publicURLVariable(sv.Template); key != "" {
						_ = s.store.UpsertVariables(ctx, p.ID, e.ID, &sv.ID, map[string]string{key: val}, nil)
					}
				}
			}
			if o.Whole != nil {
				if err := o.Whole.deployPlanned(ctx, sv, cs); err != nil {
					return nil, err
				}
				continue
			}
			if cs.Build != nil {
				continue // no source yet: it is deployed once its repository is connected
			}
			if _, err := s.enqueueDeployment(ctx, sv.ID, e.ID, "create", askedBy(ctx)); err != nil {
				s.log.Warn("compose import: initial deploy", "service", sv.Name, "err", err)
			}
		}
	}
	if o.Whole == nil {
		s.hub.PushAll(ctx)
		s.hub.PushAll(ctx)
	}
	out := []Service{}
	for _, cs := range plan.Services {
		out = append(out, created[cs.Name])
	}
	return out, nil
}

// sharePlanned gives a plan's services the volumes that they share with another of them, in every
// environment. It runs before any is deployed: a deployment mounts only what its service had by then.
func (s *Server) sharePlanned(ctx context.Context, plan compose.Plan, created map[string]Service, envs []Environment) error {
	for _, cs := range plan.Services {
		for _, v := range cs.Volumes {
			if v.SharedWith == "" {
				continue
			}
			for _, e := range envs {
				vols, err := s.store.OwnVolumes(ctx, created[v.SharedWith].ID, e.ID)
				if err != nil {
					return err
				}
				i := slices.IndexFunc(vols, func(own Volume) bool { return own.MountPath == v.OwnerPath })
				if i < 0 {
					return fmt.Errorf("compose import: %s has no volume at %s to share with %s", v.SharedWith, v.OwnerPath, cs.Name)
				}
				shared := vols[i]
				shared.MountPath = v.Path // where this service wants it
				if err := s.mayShare(ctx, shared, created[cs.Name], e.ID); err != nil {
					return err
				}
				if _, err := s.store.AttachVolume(ctx, shared.ID, created[cs.Name].ID, v.Path); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// composeService is the service a planned Compose service becomes, without the volumes that it shares with
// another one (sharePlanned).
func (s *Server) composeService(projectID uuid.UUID, cs compose.Service) (NewService, error) {
	// The planned slug is its name on the private network, whatever the card is called.
	ns := NewService{ProjectID: projectID, Name: cs.Name, Slug: cs.Slug, Kind: "app"}
	switch {
	case cs.Title != "":
		ns.Name = cs.Title
	case cs.Slug != model.Slugify(cs.Name):
		ns.Name = cs.Slug // the name is taken in the project: two cards called "db" would be confusing
	}
	if cs.Managed && cs.Database == compose.Bucket {
		// An S3 server the apps use as one bucket (ADR 0080), open to their browser uploads.
		ns.Kind, ns.Template, ns.Icon, ns.Config = "bucket", bucketTemplate, "bucket", bucketConfig()
		ns.Config.Bucket = &model.BucketConfig{CORS: true}
		if cs.Title == "" {
			ns.Name = "Bucket"
		}
		ns.Variables = nil
		return ns, ns.Config.Validate()
	}
	if cs.Managed {
		t, ok := templateByKey(cs.Database)
		if !ok {
			return ns, fmt.Errorf("compose: unknown database %q", cs.Database)
		}
		cfg, vars, err := s.instantiate(t, cs.Version, cs.Slug, "")
		if err != nil {
			return ns, err
		}
		ns.Kind, ns.Template, ns.Icon, ns.VolumeMount = "database", t.Key, t.Icon, t.MountPath
		for _, setting := range cs.Settings {
			cfg.Deploy.StartCommand += " -c " + setting
		}
		cfg.Deploy.Resources, cfg.Deploy.ShmSizeMB = model.Resources{CPUs: cs.CPUs, MemoryMB: cs.MemoryMB}, cs.ShmSizeMB
		ns.Config, ns.Variables = cfg, databaseVariables(t.Key, cs.Slug, vars, cs.Variables)
		return ns, ns.Config.Validate()
	}
	cfg := model.ServiceConfig{}
	if cs.Image != "" {
		cfg.Source = model.SourceConfig{Type: model.SourceImage, Image: cs.Image}
	}
	cfg.Networking.Port = cs.Port
	cfg.Deploy = model.DeployConfig{
		StartCommand: cs.StartCommand, HealthcheckPath: cs.HealthcheckPath, Replicas: cs.Replicas,
		RestartPolicy: cs.Restart, DrainSeconds: cs.DrainSeconds,
		User: cs.User, WorkingDir: cs.WorkingDir, ShmSizeMB: cs.ShmSizeMB,
		Resources: model.Resources{CPUs: cs.CPUs, MemoryMB: cs.MemoryMB},
	}
	if len(cs.StartArgs) > 0 {
		cfg.Deploy.StartCommand, cfg.Deploy.StartArgs = "", cs.StartArgs
	}
	for _, v := range cs.Volumes {
		switch {
		case v.SharedWith != "":
		case ns.VolumeMount == "":
			ns.VolumeMount = v.Path
		default:
			ns.MoreVolumes = append(ns.MoreVolumes, v.Path)
		}
	}
	ns.Config, ns.Variables = cfg, cs.Variables
	return ns, cfg.Validate()
}

// databaseVariables are a managed database's variables: the template's, with the file's settings
// and credentials over them, and the template's derived names (PGUSER, DATABASE_URL…) following
// them. As the official images do, a Postgres database is named after its user unless the file
// names one.
// databaseFileVariables are the file's variables of a managed database as the template takes
// them: MariaDB's names become MySQL's (the image reads both, the templates use MySQL's), and the
// settings Servera keeps for itself are dropped, each with why.
func databaseFileVariables(file map[string]string) (map[string]string, []compose.Note) {
	out := map[string]string{}
	for k, v := range file {
		out[k] = v
	}
	for _, pair := range [][2]string{{"MARIADB_ROOT_PASSWORD", "MYSQL_ROOT_PASSWORD"}, {"MARIADB_DATABASE", "MYSQL_DATABASE"},
		{"MARIADB_USER", "MYSQL_USER"}, {"MARIADB_PASSWORD", "MYSQL_PASSWORD"}} {
		if v, ok := out[pair[0]]; ok {
			if out[pair[1]] == "" {
				out[pair[1]] = v
			}
			delete(out, pair[0])
		}
	}
	why := map[string]string{
		"PGDATA":                            "the data lives where the template keeps it",
		"POSTGRES_HOST_AUTH_METHOD":         "a managed database always asks for its password",
		"MYSQL_ALLOW_EMPTY_PASSWORD":        "a managed database always has a root password (MYSQL_ROOT_PASSWORD)",
		"MYSQL_RANDOM_ROOT_PASSWORD":        "the root password is generated and kept in MYSQL_ROOT_PASSWORD",
		"MARIADB_ALLOW_EMPTY_ROOT_PASSWORD": "a managed database always has a root password (MYSQL_ROOT_PASSWORD)",
		"MARIADB_RANDOM_ROOT_PASSWORD":      "the root password is generated and kept in MYSQL_ROOT_PASSWORD",
		"ALLOW_EMPTY_PASSWORD":              "a managed database always has a password",
	}
	var notes []compose.Note
	for k := range out {
		if w, ok := why[k]; ok {
			notes = append(notes, compose.Note{What: k, Why: w})
			delete(out, k)
		}
	}
	sort.Slice(notes, func(i, j int) bool { return notes[i].What < notes[j].What })
	return out, notes
}

func databaseVariables(tpl, slug string, base, file map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	file, _ = databaseFileVariables(file)
	for k, v := range file {
		if v == "" && out[k] != "" {
			continue // an empty value from the file never replaces a generated secret
		}
		out[k] = v
	}
	ref := func(k string) string { return "${{" + slug + "." + k + "}}" }
	host := ref("SERVERA_PRIVATE_DOMAIN")
	switch tpl {
	case "postgres":
		user := file["POSTGRES_USER"]
		if user == "" {
			user = "postgres"
		}
		db := file["POSTGRES_DB"]
		if db == "" {
			db = user
		}
		out["POSTGRES_USER"], out["POSTGRES_DB"], out["PGUSER"], out["PGDATABASE"] = user, db, user, db
		out["DATABASE_URL"] = "postgresql://" + user + ":" + ref("POSTGRES_PASSWORD") + "@" + host + ":5432/" + db
	case "mysql", "mariadb":
		if db := file["MYSQL_DATABASE"]; db != "" {
			out["MYSQLDATABASE"] = db
			out["MYSQL_URL"] = "mysql://root:" + ref("MYSQL_ROOT_PASSWORD") + "@" + host + ":3306/" + db
		}
	case "mongo":
		if user := file["MONGO_INITDB_ROOT_USERNAME"]; user != "" {
			out["MONGOUSER"] = user
			out["MONGO_URL"] = "mongodb://" + user + ":" + ref("MONGO_INITDB_ROOT_PASSWORD") + "@" + host + ":27017"
		}
	}
	return out
}
