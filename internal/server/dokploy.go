package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/netguard"
	"github.com/servera-build/servera/internal/words"
)

// Dokploy importer (ADR 0121).
//
// Reads a Dokploy project through the API of the installation it runs on and makes the ImportPlan
// that applyImport creates, as the Railway reader does. It only reads. Written against Dokploy v0.31.

// ---- the API -------------------------------------------------------------------------------

const (
	dokployAnswer = 8 << 20          // the most one answer may hold
	dokployWhole  = 60 * time.Second // the most the whole reading may take
)

var (
	dokployPrivateHTTP = netguard.Client(20*time.Second, true, false)
	dokployGuardedHTTP = netguard.Client(20*time.Second, false, false)
)

type dokployClient struct {
	base, key string
	http      *http.Client
}

// newDokployClient takes the address a person opens Dokploy at. Its answers carry every secret of the
// project, so plain HTTP is only for a private network, by the rule for Git servers (ADR 0044).
func newDokployClient(address, key string) (*dokployClient, error) {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return nil, validationError{errors.New("the address is where you open Dokploy: https://dokploy.example.com")}
	}
	private := model.PrivateGitHost(u.Hostname())
	if u.Scheme == "http" && !private {
		return nil, validationError{errors.New("the project's passwords would cross the internet unencrypted: give Dokploy a domain with HTTPS first, on the Web Server page of its settings, and enter that (plain http:// is only for a private network)")}
	}
	c := &dokployClient{base: u.Scheme + "://" + u.Host, key: strings.TrimSpace(key), http: dokployGuardedHTTP}
	if private {
		c.http = dokployPrivateHTTP
	}
	return c, nil
}

// get reads one procedure of the API. An error says how Dokploy answered, and of what it says only Dokploy's
// own reason (dokploySaid): the answer can hold secrets, and with an address someone typed it can be anything.
func (c *dokployClient) get(ctx context.Context, procedure string, query url.Values, into any) error {
	raw, err := c.call(ctx, c.http, http.MethodGet, procedure, "?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	if hasZeroByte(raw) || json.Unmarshal(raw, into) != nil {
		return validationError{errors.New("this address does not answer like Dokploy's API")}
	}
	return nil
}

// post has Dokploy do something. It waits longer than a read: Dokploy answers once Docker has done it.
func (c *dokployClient) post(ctx context.Context, procedure string, in any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	patient := *c.http
	patient.Timeout = 3 * time.Minute
	_, err = c.call(ctx, &patient, http.MethodPost, procedure, "", body)
	return err
}

// dokployError is a request that did not succeed; status is 0 where Dokploy did not answer.
type dokployError struct {
	error
	status int
	gone   bool   // Dokploy itself says that there is no such thing, and not a proxy in front of it
	closed bool   // the key is good, but not for this
	said   string // Dokploy's own reason; empty where a proxy answered in its place
}

func (e dokployError) Unwrap() error { return e.error }

// refused says whether the key may not do it.
func (e dokployError) refused() bool {
	return e.status == http.StatusUnauthorized || e.status == http.StatusForbidden
}

func isGone(err error) bool {
	de := dokployError{}
	return errors.As(err, &de) && de.gone
}

// passes says whether Dokploy is away and may be back in a while, and fails whether it is there and could not do
// it: that hardly changes. While its own database is away it knows no key, and says no more than that; a key that
// may not do something is told so with a reason.
func (e dokployError) passes() bool {
	return e.status == 0 || e.status == http.StatusTooManyRequests || (e.status >= 500 || e.status == http.StatusUnauthorized) && e.said == ""
}

func (e dokployError) fails() bool { return e.status >= 500 && e.said != "" }

// dokploySaid is what Dokploy itself says went wrong, in {"message": "...", "code": "..."}. An error of its own
// database holds the query with its values, and comes of a Dokploy that is not all there yet: that is left out.
func dokploySaid(answer []byte) string {
	var own struct{ Message, Code string }
	if json.Unmarshal(answer, &own) != nil || own.Code == "" || strings.Contains(own.Message, "Failed query") {
		return ""
	}
	return strings.TrimSpace(storable(own.Message))
}

// lastLine is what a person is shown of it: of a command that failed there, why and not the command.
func lastLine(said string) string {
	return words.Cut(strings.Join(strings.Fields(said[strings.LastIndex(said, "\n")+1:]), " "), 300)
}

func (c *dokployClient) call(ctx context.Context, client *http.Client, method, procedure, query string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/"+procedure+query, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", c.key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "servera-importer")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ue := (*url.Error)(nil); errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, dokployError{error: validationError{fmt.Errorf("Dokploy did not answer: %w", err)}, status: 0}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		failed := dokployError{status: resp.StatusCode, said: dokploySaid(answer)}
		switch {
		case failed.refused() && strings.Contains(failed.said, "access"):
			failed.closed = true
			failed.error = validationError{errors.New("this API key has no access to it on Dokploy")}
		case failed.refused():
			failed.error = validationError{errors.New("Dokploy does not accept this API key")}
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			failed.error = validationError{errors.New("Dokploy's address leads to another one: enter the one your browser ends up at")}
		default:
			failed.gone = resp.StatusCode == http.StatusNotFound && json.Valid(answer)
			why := cmp.Or(lastLine(failed.said), strconv.Itoa(resp.StatusCode)+" "+http.StatusText(resp.StatusCode))
			failed.error = validationError{fmt.Errorf("Dokploy answered %s with %s", procedure, why)}
		}
		return nil, failed
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, dokployAnswer+1))
	if err != nil {
		return nil, validationError{fmt.Errorf("Dokploy did not answer: %w", err)}
	}
	if len(raw) > dokployAnswer {
		return nil, validationError{fmt.Errorf("Dokploy's answer to %s is larger than %d MiB", procedure, dokployAnswer>>20)}
	}
	return raw, nil
}

// ---- its shapes (only what is read) ----------------------------------------------------------

// dkNumber is a number Dokploy keeps as one or as text; what is neither is 0.
type dkNumber float64

func (n *dkNumber) UnmarshalJSON(b []byte) error {
	f, err := strconv.ParseFloat(strings.TrimSpace(strings.Trim(string(b), `"`)), 64)
	if err != nil || f < 0 || f > 1<<50 {
		f = 0
	}
	*n = dkNumber(f)
	return nil
}

type dkProject struct {
	ProjectID    string          `json:"projectId"`
	Name         string          `json:"name"`
	Env          string          `json:"env"`
	Environments []dkEnvironment `json:"environments"`
}

// dkRef names a service in an environment, whichever field its ID is in.
type dkRef struct {
	Name          string `json:"name"`
	ApplicationID string `json:"applicationId"`
	ComposeID     string `json:"composeId"`
	PostgresID    string `json:"postgresId"`
	MySQLID       string `json:"mysqlId"`
	MariaDBID     string `json:"mariadbId"`
	MongoID       string `json:"mongoId"`
	RedisID       string `json:"redisId"`
	// How an application or a stack is there: "idle" for one that was stopped or never deployed.
	ApplicationStatus string `json:"applicationStatus"`
	ComposeStatus     string `json:"composeStatus"`
}

func (r dkRef) id() string {
	return r.ApplicationID + r.ComposeID + r.PostgresID + r.MySQLID + r.MariaDBID + r.MongoID + r.RedisID
}

type dkEnvironment struct {
	EnvironmentID string  `json:"environmentId"`
	Name          string  `json:"name"`
	IsDefault     bool    `json:"isDefault"`
	Env           string  `json:"env"`
	Applications  []dkRef `json:"applications"`
	Compose       []dkRef `json:"compose"`
	Postgres      []dkRef `json:"postgres"`
	MySQL         []dkRef `json:"mysql"`
	MariaDB       []dkRef `json:"mariadb"`
	Mongo         []dkRef `json:"mongo"`
	Redis         []dkRef `json:"redis"`
	LibSQL        []dkRef `json:"libsql"`
}

func (e dkEnvironment) services() int {
	return len(e.Applications) + len(e.Compose) + len(e.Postgres) + len(e.MySQL) + len(e.MariaDB) + len(e.Mongo) + len(e.Redis) + len(e.LibSQL)
}

// dkService is what applications, Compose stacks and databases have in common, and what each of them
// has of its own: a kind answers only its fields.
type dkService struct {
	Name     string     `json:"name"`
	AppName  string     `json:"appName"`
	ServerID string     `json:"serverId"` // empty for Dokploy's own
	Env      string     `json:"env"`
	Command  string     `json:"command"`
	Args     []string   `json:"args"`
	Replicas dkNumber   `json:"replicas"`
	Memory   dkNumber   `json:"memoryLimit"` // bytes
	CPU      dkNumber   `json:"cpuLimit"`    // billionths of a CPU
	ShmSize  dkNumber   `json:"shmSize"`     // bytes
	Domains  []dkDomain `json:"domains"`
	Mounts   []struct {
		Type      string `json:"type"` // volume | bind | file
		HostPath  string `json:"hostPath"`
		Volume    string `json:"volumeName"`
		MountPath string `json:"mountPath"`
	} `json:"mounts"`
	Backups []struct{} `json:"backups"`

	// How an application or a stack is there: "idle" for one that was stopped or never deployed.
	ApplicationStatus string `json:"applicationStatus"`
	ComposeStatus     string `json:"composeStatus"`

	// An application.
	SourceType    string     `json:"sourceType"`
	AutoDeploy    bool       `json:"autoDeploy"`
	WatchPaths    []string   `json:"watchPaths"`
	Owner         string     `json:"owner"`
	Repository    string     `json:"repository"`
	Branch        string     `json:"branch"`
	BuildPath     string     `json:"buildPath"`
	GitLabPath    string     `json:"gitlabPathNamespace"`
	GitLabOwner   string     `json:"gitlabOwner"`
	GitLabRepo    string     `json:"gitlabRepository"`
	GitLabBranch  string     `json:"gitlabBranch"`
	GitLabBuild   string     `json:"gitlabBuildPath"`
	GiteaOwner    string     `json:"giteaOwner"`
	GiteaRepo     string     `json:"giteaRepository"`
	GiteaBranch   string     `json:"giteaBranch"`
	GiteaBuild    string     `json:"giteaBuildPath"`
	CustomURL     string     `json:"customGitUrl"`
	CustomBranch  string     `json:"customGitBranch"`
	CustomBuild   string     `json:"customGitBuildPath"`
	CustomKey     string     `json:"customGitSSHKeyId"`
	Image         string     `json:"dockerImage"` // a database's too
	Username      string     `json:"username"`
	BuildType     string     `json:"buildType"`
	Dockerfile    string     `json:"dockerfile"`
	DockerContext string     `json:"dockerContextPath"`
	DockerStage   string     `json:"dockerBuildStage"`
	PublishDir    string     `json:"publishDirectory"`
	StaticSPA     bool       `json:"isStaticSpa"`
	BuildArgs     string     `json:"buildArgs"`
	BuildSecrets  string     `json:"buildSecrets"`
	Redirects     []struct{} `json:"redirects"`
	Security      []struct{} `json:"security"`
	Ports         []struct {
		Published dkNumber `json:"publishedPort"`
		Target    dkNumber `json:"targetPort"`
		Protocol  string   `json:"protocol"`
	} `json:"ports"`
	GitLab *struct {
		URL string `json:"gitlabUrl"`
	} `json:"gitlab"`
	Gitea *struct {
		URL string `json:"giteaUrl"`
	} `json:"gitea"`
	Registry *struct {
		Username string `json:"username"`
	} `json:"registry"`

	// A Compose stack.
	ComposeFile   string `json:"composeFile"`
	ComposePath   string `json:"composePath"`
	ComposeType   string `json:"composeType"` // docker-compose, or stack for one of a Swarm
	CreateEnvFile *bool  `json:"createEnvFile"`

	// A database.
	DatabaseName string   `json:"databaseName"`
	DatabaseUser string   `json:"databaseUser"`
	Password     string   `json:"databasePassword"`
	RootPassword string   `json:"databaseRootPassword"`
	ExternalPort dkNumber `json:"externalPort"`
	ReplicaSets  bool     `json:"replicaSets"`

	swarm  bool // one of its Swarm settings is set
	global bool // it runs on every server of the Swarm
}

func (d *dkService) UnmarshalJSON(b []byte) error {
	type plain dkService
	if err := json.Unmarshal(b, (*plain)(d)); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	for k, v := range all {
		if strings.HasSuffix(k, "Swarm") && !slices.Contains([]string{"null", "{}", "[]", `""`}, string(v)) {
			d.swarm = true
		}
	}
	var mode struct{ Global *struct{} }
	d.global = json.Unmarshal(all["modeSwarm"], &mode) == nil && mode.Global != nil
	return nil
}

type dkDomain struct {
	Host        string   `json:"host"`
	Port        dkNumber `json:"port"`
	Path        string   `json:"path"`
	ServiceName string   `json:"serviceName"`
	Enabled     *bool    `json:"enabled"`
}

// ---- variables -------------------------------------------------------------------------------

var (
	dkLine = regexp.MustCompile(`(?m)^\s*(?:export\s+)?([\w.-]+)(?:\s*=\s*?|:\s+?)(\s*'(?:\\'|[^'])*'|\s*"(?:\\"|[^"])*"|\s*` + "`(?:\\\\`|[^`])*`" + `|[^#\r\n]+)?\s*(?:#.*)?$`)
	dkRefs = regexp.MustCompile(`\$\{\{(.*?)\}\}`)
)

// dkEnv reads variables as Dokploy does, with the grammar of the dotenv package of npm, so that an app
// gets the values it had there: a # ends a value without quotes, and only \n and \r mean something
// else within double quotes.
func dkEnv(text string) map[string]string {
	out := map[string]string{}
	for _, m := range dkLine.FindAllStringSubmatch(strings.ReplaceAll(text, "\r\n", "\n"), -1) {
		v := strings.TrimSpace(m[2])
		if n := len(v); n > 1 && strings.ContainsRune("'\"`", rune(v[0])) && v[n-1] == v[0] {
			double := v[0] == '"'
			v = v[1 : n-1]
			if double {
				v = strings.NewReplacer(`\n`, "\n", `\r`, "\r").Replace(v)
			}
		}
		out[m[1]] = v
	}
	return out
}

// dkFill fills in what a service's variables take from its project and environment, and names those
// left out because they lead to a vault or to nothing. ${{X}}, a variable of the service itself, stays
// a reference with keep, else it gets its value too.
func dkFill(own, project, environment map[string]string, keep bool) (vars map[string]string, left []string) {
	vars = map[string]string{}
	for key, value := range own {
		ok := true
		value = dkRefs.ReplaceAllStringFunc(value, func(ref string) string {
			name := strings.TrimSpace(ref[3 : len(ref)-2])
			from, scoped := map[string]string(nil), false
			if n, is := strings.CutPrefix(name, "project."); is {
				name, from, scoped = n, project, true
			} else if n, is := strings.CutPrefix(name, "environment."); is {
				name, from, scoped = n, environment, true
			}
			if !scoped {
				return ref
			}
			v, found := from[name]
			ok = ok && found
			return v
		})
		value = dkRefs.ReplaceAllStringFunc(value, func(ref string) string {
			name := strings.TrimSpace(ref[3 : len(ref)-2])
			v, found := own[name]
			ok = ok && found && (!keep || varKeyRe.MatchString(name))
			if keep {
				return "${{" + name + "}}"
			}
			return v
		})
		if !ok || (variablesPatch{Set: map[string]string{key: value}}).validate() != nil {
			left = append(left, key)
			continue
		}
		vars[key] = value
	}
	sort.Strings(left)
	return vars, left
}

// ---- the plan --------------------------------------------------------------------------------

func (c *dokployClient) projects(ctx context.Context) ([]railwayProject, error) {
	ctx, cancel := context.WithTimeout(ctx, dokployWhole)
	defer cancel()
	var all []dkProject
	if err := c.get(ctx, "project.all", nil, &all); err != nil {
		return nil, err
	}
	out := []railwayProject{}
	for _, p := range all {
		rp := railwayProject{ID: p.ProjectID, Name: p.Name, Environments: []railwayEnvironment{}}
		for _, e := range p.Environments {
			rp.Services += e.services()
			rp.Environments = append(rp.Environments, railwayEnvironment{ID: e.EnvironmentID, Name: e.Name})
		}
		out = append(out, rp)
	}
	return out, nil
}

// dkPlanner makes the plan of one project.
type dkPlanner struct {
	s       *Server
	c       *dokployClient
	project map[string]string // its variables
	slugs   map[string]bool   // the names given so far, in every environment
	mounted map[string]string // who mounts a volume or a folder of a server first
}

// dokployPlan reads the chosen environments of a project (all of them when none is named).
func (s *Server) dokployPlan(ctx context.Context, c *dokployClient, projectID string, envIDs []string) (*ImportPlan, error) {
	ctx, cancel := context.WithTimeout(ctx, dokployWhole)
	defer cancel()
	var pr dkProject
	if err := c.get(ctx, "project.one", url.Values{"projectId": {projectID}}, &pr); err != nil {
		return nil, err
	}
	envs := slices.DeleteFunc(pr.Environments, func(e dkEnvironment) bool {
		return len(envIDs) > 0 && !slices.Contains(envIDs, e.EnvironmentID)
	})
	if len(envs) == 0 {
		return nil, validationError{errors.New("environment not found in the Dokploy project")}
	}
	// The main environment leads: it becomes the project's first one, and its services keep their names.
	main := func(e dkEnvironment) bool { return e.IsDefault || e.Name == "production" }
	sort.SliceStable(envs, func(i, j int) bool { return main(envs[i]) && !main(envs[j]) })

	p := &dkPlanner{s: s, c: c, project: dkEnv(pr.Env), slugs: map[string]bool{}}
	plan := &ImportPlan{Source: sourceDokploy, ProjectName: pr.Name, Environments: []*ImportEnvPlan{}}
	for _, e := range envs {
		ep, err := p.environment(ctx, e.EnvironmentID)
		if err != nil {
			return nil, err
		}
		plan.Environments = append(plan.Environments, ep)
	}
	plan.writeChecklists()
	return plan, nil
}

func (p *dkPlanner) environment(ctx context.Context, id string) (*ImportEnvPlan, error) {
	var e dkEnvironment
	if err := p.c.get(ctx, "environment.one", url.Values{"environmentId": {id}}, &e); err != nil {
		return nil, err
	}
	ep := &ImportEnvPlan{SourceID: id, Name: e.Name, Services: []ImportServicePlan{}, SharedVariables: []string{}}
	env := dkEnv(e.Env)
	add := func(sp ImportServicePlan) {
		if err := p.check(&sp); err != nil {
			if hidden := sp.hidden(); sp.shown != nil && (p.check(&hidden) == nil || hidden.Config.Validate() == nil) {
				err = errors.New("one of its variables has a value that its settings do not take")
			}
			ep.Notes = append(ep.Notes, fmt.Sprintf("%s does not come over: %v", sp.Name, err))
			return
		}
		p.slugs[model.Slugify(sp.Name)] = true
		ep.Services = append(ep.Services, sp)
	}
	var unread []string // whose schedules Dokploy did not give: a key may not be allowed to see them
	schedules := func(ref, kind, name string, services []ImportServicePlan) {
		notes, err := p.schedules(ctx, ref, kind, name, services)
		if err != nil {
			unread = append(unread, name)
		}
		ep.Notes = append(ep.Notes, notes...)
	}
	// ponytail: one after the other, side by side if a project ever comes near the 60 seconds
	for _, kind := range []struct {
		procedure, id string
		refs          []dkRef
		plan          func(ref string, d dkService)
	}{
		{"application.one", "applicationId", e.Applications, func(ref string, d dkService) {
			services := []ImportServicePlan{p.application(ref, d, e.Name, env)}
			schedules(ref, "application", d.Name, services)
			add(services[0])
		}},
		{"postgres.one", "postgresId", e.Postgres, func(ref string, d dkService) { add(p.database(ref, "postgres", d, e.Name, env)) }},
		{"mysql.one", "mysqlId", e.MySQL, func(ref string, d dkService) { add(p.database(ref, "mysql", d, e.Name, env)) }},
		{"mariadb.one", "mariadbId", e.MariaDB, func(ref string, d dkService) { add(p.database(ref, "mariadb", d, e.Name, env)) }},
		{"mongo.one", "mongoId", e.Mongo, func(ref string, d dkService) { add(p.database(ref, "mongo", d, e.Name, env)) }},
		{"redis.one", "redisId", e.Redis, func(ref string, d dkService) { add(p.database(ref, "redis", d, e.Name, env)) }},
		{"compose.one", "composeId", e.Compose, func(ref string, d dkService) {
			services, notes := p.compose(ctx, ref, d, e.Name, env)
			ep.Notes = append(ep.Notes, notes...)
			if len(services) > 0 {
				schedules(ref, "compose", d.Name, services)
			}
			for _, sp := range services {
				add(sp)
			}
		}},
	} {
		sort.SliceStable(kind.refs, func(i, j int) bool { return kind.refs[i].Name < kind.refs[j].Name })
		for _, ref := range kind.refs {
			var d dkService
			if err := p.c.get(ctx, kind.procedure, url.Values{kind.id: {ref.id()}}, &d); err != nil {
				return nil, err
			}
			kind.plan(ref.id(), d)
		}
	}
	if len(unread) > 0 {
		ep.Notes = append(ep.Notes, "Dokploy did not give the schedules of "+strings.Join(unread, ", ")+": look there for jobs to make again")
	}
	for _, ref := range e.LibSQL {
		ep.Notes = append(ep.Notes, ref.Name+" does not come over: Servera has no libSQL database")
	}
	ep.connect()
	ep.connectAliases()
	return ep, nil
}

// check puts a service through what adding it by hand would, and completes its plan.
func (p *dkPlanner) check(sp *ImportServicePlan) error {
	if sp.Config.Source.Type == model.SourceImage {
		if err := mayRunImage(sp.Config.Source.Image, uuid.Nil); err != nil {
			return err
		}
	}
	if err := sp.Config.Validate(); err != nil {
		return err
	}
	sp.Variables = make([]string, 0, len(sp.vars))
	for k := range sp.vars {
		sp.Variables = append(sp.Variables, k)
	}
	sort.Strings(sp.Variables)
	return nil
}

// name is what a service is called here: its own name, with its environment's where another
// environment has a service of that name (they are two services on Dokploy).
func (p *dkPlanner) name(name, env string) string {
	return freeName(name, model.Slugify(env), p.slugs)
}

// begin is what applications and databases share.
func (p *dkPlanner) begin(id, kind string, d dkService, envName string, env map[string]string) ImportServicePlan {
	sp := ImportServicePlan{SourceID: id, Name: p.name(d.Name, envName), Kind: kind, CustomDomains: []string{}, Warnings: []string{}}
	var left []string
	sp.vars, left = dkFill(dkEnv(d.Env), p.project, env, true)
	if len(left) > 0 {
		sp.warn("Set by hand, they lead to a vault or to nothing, or cannot be a variable: " + strings.Join(left, ", "))
	}
	if d.swarm {
		sp.warn("Its Swarm settings stay on Dokploy")
	}
	sp.global = d.global
	for _, m := range d.Mounts {
		source := m.Volume
		switch {
		case m.Type == "file":
			sp.warn("The file " + m.MountPath + " was written in Dokploy: add it to the repository or the image")
			continue
		case m.Type == "bind" && (compose.OfTheHost(m.HostPath) || compose.LooksLikeFile(m.HostPath)):
			continue
		case m.Type == "bind":
			source = path.Clean(m.HostPath)
		}
		if source == "" {
			continue
		}
		on := d.ServerID + " " + source
		if first, ok := p.mounted[on]; !ok {
			if p.mounted == nil {
				p.mounted = map[string]string{}
			}
			p.mounted[on] = sp.Name
		} else if first != sp.Name {
			sp.warn(sharedOnDokploy(source, first, m.MountPath))
		}
	}
	return sp
}

// schedules names the jobs that Dokploy runs in an application or a Compose stack, on the service they
// run in. They do not come over.
func (p *dkPlanner) schedules(ctx context.Context, id, kind, name string, services []ImportServicePlan) (notes []string, err error) {
	var all []struct {
		Name        string `json:"name"`
		ServiceName string `json:"serviceName"` // of a stack's
	}
	if err := p.c.get(ctx, "schedule.list", url.Values{"id": {id}, "scheduleType": {kind}}, &all); err != nil {
		return nil, err
	}
	jobs := map[string][]string{}
	for _, job := range all {
		in := id
		if kind == "compose" {
			in += "/" + job.ServiceName
		}
		if !slices.ContainsFunc(services, func(sp ImportServicePlan) bool { return sp.SourceID == in }) {
			notes = append(notes, name+": its schedule "+job.Name+" does not come over")
			continue
		}
		jobs[in] = append(jobs[in], job.Name)
	}
	for i := range services {
		if names := jobs[services[i].SourceID]; len(names) > 0 {
			services[i].warn("Its schedules stay on Dokploy: " + strings.Join(names, ", "))
		}
	}
	return notes, nil
}

// alias keeps the name a service had on Dokploy's private network, so that what calls it by that name
// still reaches it.
func (sp *ImportServicePlan) alias(appName string) {
	name := strings.ToLower(appName)
	if name == "" || name == model.Slugify(sp.Name) {
		return
	}
	next := model.ServiceConfig{Networking: model.NetworkingConfig{Aliases: []string{name}}}
	if model.ReservedName(name) || next.Validate() != nil {
		sp.warn("Its private name " + appName + " cannot be kept: update what calls it by that name")
		return
	}
	sp.Config.Networking.Aliases = append(sp.Config.Networking.Aliases, name)
}

func (sp *ImportServicePlan) warn(what string) { sp.Warnings = append(sp.Warnings, what) }

// limits are what a service may use, and the megabytes of its shared memory.
func (d dkService) limits() (model.Resources, int) {
	return model.Resources{CPUs: float64(d.CPU) / 1e9, MemoryMB: int(d.Memory) >> 20}, int(d.ShmSize) >> 20
}

func (p *dkPlanner) database(id, engine string, d dkService, envName string, env map[string]string) ImportServicePlan {
	sp := p.begin(id, "database", d, envName, env)
	vars := map[string]string{}
	switch engine {
	case "postgres":
		vars["POSTGRES_USER"], vars["POSTGRES_PASSWORD"], vars["POSTGRES_DB"] = d.DatabaseUser, d.Password, d.DatabaseName
	case "mysql", "mariadb":
		vars["MYSQL_ROOT_PASSWORD"], vars["MYSQL_DATABASE"] = d.RootPassword, d.DatabaseName
		if d.DatabaseUser != "" && d.DatabaseUser != "root" {
			vars["MYSQL_USER"], vars["MYSQL_PASSWORD"] = d.DatabaseUser, d.Password
		}
	case "mongo":
		vars["MONGO_INITDB_ROOT_USERNAME"], vars["MONGO_INITDB_ROOT_PASSWORD"] = d.DatabaseUser, d.Password
	case "redis":
		vars["REDIS_PASSWORD"] = d.Password
		if strings.Contains(strings.ToLower(d.Image), "valkey") {
			engine = "valkey"
		}
	}
	for k, v := range sp.vars {
		vars[k] = v
	}
	// As the Compose import makes a database of a file's service, with its credentials.
	tpl, _ := templateByKey(engine)
	limits, shm := d.limits()
	cs := compose.Service{Name: sp.Name, Slug: model.Slugify(sp.Name), Managed: true, Database: engine, Variables: vars,
		CPUs: limits.CPUs, MemoryMB: limits.MemoryMB, ShmSizeMB: shm}
	if len(tpl.Versions) > 0 {
		cs.Version = compose.Series(d.Image, tpl.Versions)
	}
	ns, err := p.s.composeService(uuid.Nil, cs)
	if err != nil {
		sp.warn(err.Error())
	}
	sp.Template, sp.Config, sp.vars, sp.VolumeMount = ns.Template, ns.Config, ns.Variables, ns.VolumeMount
	sp.Becomes = strings.TrimSpace(tpl.Name + " " + cs.Version)
	if engine == "postgres" && !strings.Contains(d.Image, "alpine") {
		// The collation of the official image, so that the app sorts as it did (ADR 0027); Alpine's
		// has none but C.
		sp.vars["POSTGRES_INITDB_ARGS"] = pgInitDBArgs(cs.Version, "en_US.UTF-8")
	}
	sp.alias(d.AppName)
	sp.container = d.AppName
	if d.Command != "" || len(d.Args) > 0 {
		sp.warn("Its own command stays on Dokploy: it starts with Servera's settings")
	}
	if d.ReplicaSets {
		sp.warn("Runs as one server, not as a replica set")
	}
	if d.ExternalPort > 0 {
		p.public(&sp, int(d.ExternalPort), tpl.Port)
	}
	if len(d.Backups) > 0 {
		sp.warn("Its backups on Dokploy stay there: here it is backed up every day")
	}
	return sp
}

func (p *dkPlanner) application(id string, d dkService, envName string, env map[string]string) ImportServicePlan {
	sp := p.begin(id, "app", d, envName, env)
	sp.alias(d.AppName)
	sp.container = d.AppName
	cfg := &sp.Config
	d.source(&sp)
	if cfg.Source.Type != model.SourceImage {
		d.build(&sp)
		p.buildVars(&sp, d, env)
	}

	cfg.Deploy.RestartPolicy = model.RestartAlways
	cfg.Deploy.StartCommand = strings.TrimSpace(d.Command)
	switch {
	case cfg.Deploy.StartCommand != "" && len(d.Args) > 0:
		cfg.Deploy.StartCommand += " " + compose.ShellJoin(d.Args)
	case len(d.Args) > 0:
		sp.warn("Its arguments (" + compose.ShellJoin(d.Args) + ") go to the image's own command: set both as the start command")
	}
	if d.Replicas > 1 {
		cfg.Deploy.Replicas = int(d.Replicas)
	}
	cfg.Deploy.Resources, cfg.Deploy.ShmSizeMB = d.limits()

	for _, m := range d.Mounts {
		switch {
		case m.Type == "file": // said already
		case m.Type == "bind" && (compose.OfTheHost(m.HostPath) || compose.LooksLikeFile(m.HostPath)):
			sp.warn(m.HostPath + " is of Dokploy's server and stays there")
		default:
			sp.volume(m.MountPath)
		}
	}
	sp.domains(d.Domains)
	if len(d.Redirects) > 0 {
		sp.warn("Its redirects stay on Dokploy")
	}
	if len(d.Security) > 0 {
		sp.warn("It is no longer behind Dokploy's user name and password: anyone with the address can open it")
	}
	for _, port := range d.Ports {
		if port.Protocol == "udp" {
			sp.warn(fmt.Sprintf("Port %d is not public here: it is UDP, and Servera forwards TCP only", int(port.Published)))
			continue
		}
		p.public(&sp, int(port.Published), int(port.Target))
	}
	return sp
}

// sharedOnDokploy says what becomes of a volume or a folder that two services have there.
func sharedOnDokploy(source, with, at string) string {
	return source + " is shared with " + with + " on Dokploy. Here each has a volume of its own, this one at " + at +
		", and does not see what the other writes. Two apps of one environment can share a volume again after the import: " +
		"delete this one, and add the other's in its place"
}

// volume adds an empty volume where the service had one.
func (sp *ImportServicePlan) volume(at string) {
	switch at = path.Clean(at); {
	case !path.IsAbs(at) || at == "/":
		sp.warn("Its volume at " + at + " does not come over: a volume's folder starts with a slash")
	case at == sp.VolumeMount || slices.Contains(sp.MoreVolumes, at):
	case sp.VolumeMount == "":
		sp.VolumeMount = at
	default:
		sp.MoreVolumes = append(sp.MoreVolumes, at)
	}
}

// source says where an application's code or image comes from.
func (d dkService) source(sp *ImportServicePlan) {
	repo, branch, dir := "", "", ""
	switch d.SourceType {
	case "docker":
		sp.Config.Source = model.SourceConfig{Type: model.SourceImage, Image: strings.TrimSpace(d.Image)}
		user := d.Username
		if d.Registry != nil && user == "" {
			user = d.Registry.Username
		}
		if user != "" {
			sp.warn("Its image is private: sign in to the registry as " + user + " in Settings → Sources first")
		}
		return
	case "github":
		repo, branch, dir = d.Owner+"/"+d.Repository, d.Branch, d.BuildPath
	case "gitlab":
		base, name := "https://gitlab.com", d.GitLabPath
		if d.GitLab != nil && d.GitLab.URL != "" {
			base = strings.TrimSuffix(d.GitLab.URL, "/")
		}
		if name == "" {
			name = d.GitLabOwner + "/" + d.GitLabRepo
		}
		if name != "/" {
			repo = base + "/" + name + ".git"
		}
		branch, dir = d.GitLabBranch, d.GitLabBuild
	case "gitea":
		if d.Gitea != nil && d.Gitea.URL != "" {
			repo = strings.TrimSuffix(d.Gitea.URL, "/") + "/" + d.GiteaOwner + "/" + d.GiteaRepo + ".git"
		}
		branch, dir = d.GiteaBranch, d.GiteaBuild
	case "git":
		repo, branch, dir = d.CustomURL, d.CustomBranch, d.CustomBuild
		if u, err := url.Parse(repo); err == nil && u.User != nil && u.Scheme == "https" {
			u.User = nil // credentials belong to a connection, not to an address people see
			repo = u.String()
			sp.warn("Its repository was read with a password in the address: connect its Git server in Settings → Sources")
		}
	}
	if _, err := model.NormalizeRepoURL(repo); err != nil {
		why := map[string]string{"drop": "It was uploaded to Dokploy", "bitbucket": "It is built from Bitbucket", "azure-devops": "It is built from Azure DevOps"}[d.SourceType]
		if why == "" && (d.CustomKey != "" || strings.HasPrefix(repo, "git@") || strings.HasPrefix(repo, "ssh://")) {
			why = "Its repository is read over SSH"
		}
		if why == "" {
			why = "Its repository could not be read from Dokploy"
		}
		sp.warn(why + ": connect a repository after the import")
		return
	}
	sp.Config.Source = model.SourceConfig{Type: model.SourceRepo, Repo: repo, Branch: branch, RootDir: inRepository(dir),
		WatchPaths: d.WatchPaths, AutoDeploy: d.AutoDeploy}
}

// inRepository is a path of Dokploy's as it is written here: from the top of the repository, which is "".
func inRepository(p string) string {
	if p = strings.Trim(path.Clean(p), "/"); p == "." {
		return ""
	}
	return p
}

// build says how an application is built.
func (d dkService) build(sp *ImportServicePlan) {
	b := &sp.Config.Build
	b.Builder = model.BuilderRailpack
	switch d.BuildType {
	case "dockerfile":
		b.Builder, b.DockerfilePath = model.BuilderDockerfile, inRepository(d.Dockerfile)
		if inRepository(d.DockerContext) != "" {
			sp.warn("Its Dockerfile was built in the folder " + d.DockerContext + ": check the root directory")
		}
		if d.DockerStage != "" {
			sp.warn("Builds the whole Dockerfile, not only the stage " + d.DockerStage)
		}
	case "static":
		b.Builder, b.StaticDir, b.SPAFallback = model.BuilderStatic, inRepository(d.PublishDir), d.StaticSPA
	case "railpack", "":
	case "nixpacks":
		sp.warn("Builds with Railpack instead of Nixpacks: check the first build")
	default:
		sp.warn("Builds with Railpack instead of " + d.BuildType + ": check the first build")
	}
	if d.PublishDir != "" && d.BuildType != "static" {
		sp.warn("Dokploy served its folder " + d.PublishDir + " after the build: check that it starts a web server")
	}
}

// buildVars takes over what only the build gets on Dokploy. A build here gets every variable of its
// service, so they become variables; one the app has already keeps the app's value.
func (p *dkPlanner) buildVars(sp *ImportServicePlan, d dkService, env map[string]string) {
	app, _ := dkFill(dkEnv(d.Env), p.project, env, false)
	args, left := dkFill(dkEnv(d.BuildArgs), p.project, env, false)
	secrets, leftToo := dkFill(dkEnv(d.BuildSecrets), p.project, env, false)
	if left = append(left, leftToo...); len(left) > 0 {
		sp.warn("Set by hand for the build, they lead to a vault or to nothing, or cannot be a variable: " + strings.Join(left, ", "))
	}
	var differ, exposed []string
	add := func(vars map[string]string, secret bool) {
		for _, key := range slices.Sorted(maps.Keys(vars)) {
			if _, taken := sp.vars[key]; !taken {
				sp.vars[key] = vars[key]
				if app[key] = vars[key]; secret {
					exposed = append(exposed, key)
				}
			} else if app[key] != vars[key] {
				differ = append(differ, key)
			}
		}
	}
	add(secrets, true)
	add(args, false)
	if len(differ) > 0 {
		sp.warn("Had another value while building, and has one for both here: " + strings.Join(differ, ", "))
	}
	if len(exposed) > 0 {
		sp.warn("Only the build saw these secrets on Dokploy; here the running app gets them too: " + strings.Join(exposed, ", "))
	}
}

// public gives a port that Dokploy published a TCP proxy, unless a domain leads to it. Its number is one
// of Servera's own, so what connects from outside has to change.
func (p *dkPlanner) public(sp *ImportServicePlan, published, target int) {
	if target < 1 || target > 65535 || target == sp.DomainPort || slices.Contains(sp.TCPProxyPorts, target) {
		return
	}
	sp.TCPProxyPorts = append(sp.TCPProxyPorts, target)
	if p.s.tunnelEnabled() || p.s.private() {
		return // the import says that it cannot be public
	}
	sp.warn(fmt.Sprintf("Port %d gets a new public address here, shown in its settings: update what connects from outside", published))
	if key, value := publicURLVariable(sp.Template); key != "" && sp.vars[key] == "" {
		sp.vars[key] = value
	}
}

// domains takes over the domains of whole hosts. The names Dokploy gave out lead to its own server, so
// the service gets one of Servera's for them.
func (sp *ImportServicePlan) domains(all []dkDomain) {
	for _, d := range all {
		host := strings.ToLower(strings.TrimSpace(d.Host))
		if host == "" || d.Enabled != nil && !*d.Enabled {
			continue
		}
		if d.Path != "" && d.Path != "/" {
			sp.warn(host + d.Path + " does not come over: a domain here leads to one service, whatever the path")
			continue
		}
		if port := int(d.Port); port > 0 && port <= 65535 {
			if sp.DomainPort == 0 {
				sp.DomainPort = port
			} else if sp.DomainPort != port {
				sp.warn(fmt.Sprintf("%s led to port %d: set it on the domain after the import", host, port))
			}
		}
		if strings.HasSuffix(host, ".sslip.io") || strings.HasSuffix(host, ".traefik.me") {
			sp.GenerateURL = true
			sp.oldHosts = append(sp.oldHosts, host)
			continue
		}
		sp.CustomDomains = append(sp.CustomDomains, host)
	}
	sort.Strings(sp.CustomDomains)
}

// composeDir is the folder of the repository that a Compose file's paths start from: its own, or the
// repository's when the stack has mounts of Dokploy's.
func (d dkService) composeDir() string {
	if len(d.Mounts) > 0 {
		return "."
	}
	return path.Dir(strings.TrimPrefix(path.Clean(d.ComposePath), "/"))
}

// composeBuild connects a Compose service that is built to the repository its file is in.
func (d dkService) composeBuild(sp *ImportServicePlan, b *compose.Build) {
	dir := path.Join(d.composeDir(), b.Context)
	if strings.Contains(b.Context, ":") || strings.HasPrefix(b.Context, "/") || dir == ".." || strings.HasPrefix(dir, "../") {
		sp.warn("It is built from " + b.Context + ", which is not in the repository of its Compose file: connect a repository after the import")
		return
	}
	d.source(sp)
	if dir == "." {
		dir = ""
	}
	if sp.Config.Source.Type == model.SourceRepo {
		sp.Config.Source.RootDir = dir
	} else if dir != "" {
		sp.warn("It is built in the folder " + dir + " of the repository: set it as the root directory")
	}
	sp.Config.Build.Builder = model.BuilderDockerfile
	switch file := path.Clean(b.Dockerfile); {
	case b.Inline:
		sp.warn("Its Dockerfile is written in the Compose file: add it to the repository")
	case strings.HasPrefix(file, "..") || strings.HasPrefix(file, "/"):
		sp.warn("Its Dockerfile " + b.Dockerfile + " is outside the folder it is built from: set the root directory and the Dockerfile's path")
	case file != "." && file != "Dockerfile":
		sp.Config.Build.DockerfilePath = file
	}
	if b.Target != "" {
		sp.warn("Builds the whole Dockerfile, not only the stage " + b.Target)
	}
}

// composeArgs makes variables of a build's arguments, as a build here gets those of its service.
func (sp *ImportServicePlan) composeArgs(b *compose.Build, env map[string]string) {
	var differ, left []string
	for _, key := range slices.Sorted(maps.Keys(b.Args)) {
		value, ok := env[key]
		if v := b.Args[key]; v != nil {
			value, ok = *v, true
		}
		have, taken := sp.vars[key]
		switch {
		case !ok || taken && have == value:
		case taken:
			differ = append(differ, key)
		case !varKeyRe.MatchString(key):
			left = append(left, key)
		default:
			sp.vars[key] = value
		}
	}
	if len(differ) > 0 {
		sp.warn("Had another value while building, and has one for both here: " + strings.Join(differ, ", "))
	}
	if len(left) > 0 {
		sp.warn("Build arguments that cannot be a variable: " + strings.Join(left, ", "))
	}
}

// compose plans the services of a Compose file through the Compose import. One that is kept in a
// repository is read from the copy Dokploy deployed, so no Git server has to be connected for it.
func (p *dkPlanner) compose(ctx context.Context, id string, d dkService, envName string, env map[string]string) ([]ImportServicePlan, []string) {
	file, inRepo := d.ComposeFile, d.SourceType != "raw"
	if inRepo {
		const instead = "Deploy it there once, or add the file with + → Compose File"
		if err := p.c.get(ctx, "compose.getConvertedCompose", url.Values{"composeId": {id}}, &file); err != nil {
			return nil, []string{fmt.Sprintf("%s does not come over: its Compose file is in a repository, and %v. %s", d.Name, err, instead)}
		}
		if f := strings.TrimSpace(file); f == "" || f == "null" {
			return nil, []string{d.Name + " does not come over: its Compose file is in a repository, and Dokploy has no copy of it. " + instead}
		}
	}
	own := dkEnv(d.Env)
	if _, ok := own["APP_NAME"]; !ok {
		own["APP_NAME"] = d.AppName // Dokploy gives it to every file
	}
	values, left := dkFill(own, p.project, env, false)
	notes := []string{}
	if len(left) > 0 {
		notes = append(notes, d.Name+": set by hand, they lead to a vault or to nothing: "+strings.Join(left, ", "))
	}
	var existing []Service
	for slug := range p.slugs {
		existing = append(existing, Service{Slug: slug})
	}
	// The file is planned twice: with the values, and with the variables' names in their place, which is
	// what the preview may show.
	in := composeRequest{Content: file, Values: values, suffix: model.Slugify(envName), containersOnly: true}
	named := in
	named.Values = nil
	// Dokploy writes the stack's variables to .env beside its Compose file.
	if (d.CreateEnvFile == nil || *d.CreateEnvFile) && (len(d.Mounts) == 0 || !strings.Contains(strings.TrimPrefix(path.Clean(d.ComposePath), "/"), "/")) {
		in.dotEnv, named.dotEnv = values, map[string]string{}
		for key := range values {
			named.dotEnv[key] = compose.Placeholder(key)
		}
	}
	pv, err := p.s.planCompose(ctx, in, existing)
	shown, shownErr := p.s.planCompose(ctx, named, existing)
	if err != nil {
		if shownErr == nil || shownErr.Error() != err.Error() {
			err = errors.New("one of its variables has a value that does not fit its Compose file")
		}
		return nil, append(notes, fmt.Sprintf("%s does not come over: %v", d.Name, err))
	}
	for _, v := range pv.Plan.Variables {
		if _, ok := values[v.Name]; !ok && v.Default == "" {
			// As Docker Compose does with one that is not set.
			pv.Plan.Replace(compose.Placeholder(v.Name), "")
			notes = append(notes, d.Name+": "+v.Name+" has no value")
		}
	}
	out, said := p.composeServices(id, d, pv.Plan)
	var outShown []ImportServicePlan
	var saidShown []string
	if shownErr == nil {
		outShown, saidShown = p.composeServices(id, d, shown.Plan)
	}
	notes = append(notes, withoutValues(d.Name, said, saidShown)...)
	for i := range out {
		sp := &out[i]
		sp.shown = &ImportServicePlan{}
		if j := slices.IndexFunc(outShown, func(o ImportServicePlan) bool { return o.SourceID == sp.SourceID }); j >= 0 {
			sp.shown = &outShown[j]
		}
		sp.Warnings = withoutValues(sp.Name, sp.Warnings, sp.shown.Warnings)
		cs := pv.Plan.Services[slices.IndexFunc(pv.Plan.Services, func(cs compose.Service) bool { return id+"/"+cs.Name == sp.SourceID })]
		if cs.Build != nil && inRepo {
			sp.composeArgs(cs.Build, values)
		}
		sp.domains(d.domainsOf(cs.Name))
		for _, port := range cs.Published {
			p.public(sp, port, port)
		}
		for _, port := range cs.Local {
			if port != sp.DomainPort {
				sp.warn(fmt.Sprintf("Only Dokploy's own server or private network reached port %d: it stays private here", port))
			}
		}
	}
	return out, notes
}

func (d dkService) domainsOf(service string) []dkDomain {
	return slices.DeleteFunc(slices.Clone(d.Domains), func(dom dkDomain) bool { return dom.ServiceName != service })
}

// withoutValues are the texts that may be shown: one that is the same when the file is planned with the
// names of its variables holds no value of theirs, and any other is taken from that plan.
func withoutValues(name string, texts, shown []string) []string {
	out := []string{}
	for i, text := range texts {
		if !slices.Contains(shown, text) {
			text = name + ": something that a variable sets in the Compose file does not come over: compare the two"
			if len(texts) == len(shown) {
				text = shown[i]
			}
		}
		if !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	return out
}

// hidden is the service as it may be shown: the texts its Compose file gave it, without values.
func (sp ImportServicePlan) hidden() ImportServicePlan {
	if sp.shown == nil {
		return sp
	}
	from := sp.shown.Config
	sp.Config.Source, sp.Config.Build = from.Source, from.Build
	to := &sp.Config.Deploy
	to.StartCommand, to.HealthcheckPath, to.User, to.WorkingDir = from.Deploy.StartCommand, from.Deploy.HealthcheckPath, from.Deploy.User, from.Deploy.WorkingDir
	to.StartArgs = from.Deploy.StartArgs
	sp.VolumeMount, sp.MoreVolumes = sp.shown.VolumeMount, sp.shown.MoreVolumes
	return sp
}

// hideValues leaves no variable's value in a plan that is about to be answered, nor in its checklists,
// which name the paths of volumes.
func (p *ImportPlan) hideValues() {
	for _, ep := range p.Environments {
		for i, sp := range ep.Services {
			ep.Services[i] = sp.hidden()
		}
	}
	p.writeChecklists()
}

// composeServices is what a planned file's own text says: its services, and what of it stays.
func (p *dkPlanner) composeServices(id string, d dkService, plan compose.Plan) (out []ImportServicePlan, notes []string) {
	inRepo := d.SourceType != "raw"
	for _, n := range plan.Notes {
		notes = append(notes, d.Name+": "+n)
	}
	for _, sk := range plan.Skipped {
		notes = append(notes, fmt.Sprintf("%s: %s does not come over: %s", d.Name, sk.Name, sk.Reason))
	}
	for _, cs := range plan.Services {
		// Its card says its name in the file, or the one that was free.
		cs.Title = ""
		var apart []string // each keeps its data in a volume of its own here: a copy brings it one by one
		cs.Volumes = slices.Clone(cs.Volumes)
		for i, v := range cs.Volumes {
			if v.SharedWith != "" {
				apart = append(apart, sharedOnDokploy(v.Source, v.SharedWith, v.Path))
				cs.Volumes[i].SharedWith = ""
			}
		}
		ns, err := p.s.composeService(uuid.Nil, cs)
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s: %s does not come over: %v", d.Name, cs.Name, err))
			continue
		}
		sp := ImportServicePlan{SourceID: id + "/" + cs.Name, Name: ns.Name, Kind: ns.Kind, Template: ns.Template, Config: ns.Config,
			CustomDomains: []string{}, Warnings: []string{}, VolumeMount: ns.VolumeMount, MoreVolumes: ns.MoreVolumes, vars: ns.Variables, container: d.AppName + "/" + cs.Name}
		if sp.vars == nil {
			sp.vars = map[string]string{}
		}
		if ns.Kind == "database" {
			tpl, _ := templateByKey(ns.Template)
			sp.Becomes = strings.TrimSpace(tpl.Name + " " + cs.Version)
		}
		switch {
		case cs.Build != nil && inRepo:
			d.composeBuild(&sp, cs.Build)
		case cs.Build != nil:
			sp.warn("It is built from a folder on Dokploy's server: connect a repository after the import")
		}
		sp.Warnings = append(sp.Warnings, apart...)
		for _, n := range cs.NotCarried {
			if strings.HasPrefix(n.What, compose.ReadOnlyVolume("")) {
				continue // it is not shared here
			}
			// The build is connected above, and Dokploy itself writes labels for the domains.
			if inRepo && (cs.Build != nil && strings.HasPrefix(n.What, "build: ") || len(d.domainsOf(cs.Name)) > 0 && n.What == "routing labels") {
				continue
			}
			// A published port gets its TCP proxy below, where the others are named too.
			if !slices.ContainsFunc(cs.Published, func(port int) bool { return n.What == fmt.Sprintf("port %d", port) }) &&
				!slices.ContainsFunc(cs.Local, func(port int) bool { return n.What == compose.LocalPort(port) }) {
				sp.warn(n.What + ": " + n.Why)
			}
		}
		out = append(out, sp)
	}
	return out, notes
}

// connectAliases finds who calls whom by the private name a service had on Dokploy. An app nobody gave
// a domain says nowhere which port it listens on, and those that call it do.
func (ep *ImportEnvPlan) connectAliases() {
	for i := range ep.Services {
		to := &ep.Services[i]
		for _, alias := range to.Config.Networking.Aliases {
			calls := regexp.MustCompile(`(?i)(?:^|[^a-z0-9-])` + regexp.QuoteMeta(alias) + `(?::(\d{1,5}))?(?:[^a-z0-9-]|$)`)
			for j := range ep.Services {
				from := &ep.Services[j]
				for _, v := range from.vars {
					m := calls.FindStringSubmatch(v)
					if m == nil || i == j {
						continue
					}
					if !slices.Contains(from.Uses, to.SourceID) {
						from.Uses = append(from.Uses, to.SourceID)
					}
					if port, _ := strconv.Atoi(m[1]); port > 0 && port <= 65535 && to.Kind == "app" && to.DomainPort == 0 && to.Config.Networking.Port == 0 {
						to.Config.Networking.Port = port
					}
				}
				sort.Strings(from.Uses)
			}
		}
	}
}

// ---- handlers --------------------------------------------------------------------------------

type dokployProjectsRequest struct {
	URL string `json:"url" description:"Where Dokploy is opened: https://dokploy.example.com. Plain http:// only on a private network."`
	Key string `json:"key" description:"A Dokploy API key."`
}

type dokployImportRequest struct {
	dokployProjectsRequest
	ProjectID       string    `json:"projectId"`
	EnvironmentIDs  []string  `json:"environmentIds,omitempty" description:"Environments to import; all of them when empty."`
	WithoutServices []string  `json:"withoutServices,omitempty" description:"Source IDs of services to leave out."`
	WithoutDomains  []string  `json:"withoutDomains,omitempty" description:"Custom domains to leave out."`
	Deploy          *bool     `json:"deploy,omitempty" description:"Whether every service is deployed right away, databases first (default true)."`
	WorkspaceID     uuid.UUID `json:"workspaceId,omitempty" description:"Where the project is created: your first workspace when empty."`
}

func (s *Server) importDokployProjects(w http.ResponseWriter, r *http.Request) {
	var in dokployProjectsRequest
	if err := decode(r, &in); err != nil || in.URL == "" || in.Key == "" {
		writeError(w, http.StatusUnprocessableEntity, "Dokploy's address and an API key are required")
		return
	}
	c, err := newDokployClient(in.URL, in.Key)
	if err != nil {
		s.fail(w, err)
		return
	}
	ps, err := c.projects(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ps)
}

// planDokploy reads a request and the project it is about, without what is left out.
func (s *Server) planDokploy(r *http.Request) (in dokployImportRequest, c *dokployClient, plan *ImportPlan, err error) {
	if err := decode(r, &in); err != nil || in.URL == "" || in.Key == "" || in.ProjectID == "" {
		return in, nil, nil, validationError{errors.New("the address of Dokploy, an API key and projectId are required")}
	}
	if c, err = newDokployClient(in.URL, in.Key); err != nil {
		return in, nil, nil, err
	}
	if plan, err = s.dokployPlan(r.Context(), c, in.ProjectID, in.EnvironmentIDs); err != nil {
		return in, nil, nil, err
	}
	s.refuseDomains(plan, s.isInstanceAdmin(r))
	return in, c, plan, plan.leaveOut(in.WithoutServices, in.WithoutDomains)
}

func (s *Server) importDokployPlan(w http.ResponseWriter, r *http.Request) {
	_, _, plan, err := s.planDokploy(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	plan.Domains = s.importDomains(r.Context(), plan)
	plan.hideValues()
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) importDokploy(w http.ResponseWriter, r *http.Request) {
	in, c, plan, err := s.planDokploy(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	wsID, err := s.importWorkspace(r, string(accessMember), in.WorkspaceID)
	if err != nil {
		s.fail(w, err)
		return
	}
	m := &Migration{Source: sourceDokploy, SourceURL: c.base, SourceProjectID: in.ProjectID}
	// Nothing uses the key after the import, and it opens all that its owner can reach: it is not kept.
	res, err := s.importPlanned(r, wsID, plan, m, "", importOptions{Deploy: in.Deploy})
	if err != nil {
		s.fail(w, err)
		return
	}
	res.Plan.hideValues()
	writeJSON(w, http.StatusCreated, res)
}
