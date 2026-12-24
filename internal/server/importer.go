package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/codebundle"
	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/model"
)

// Railway importer.
//
// Reads a Railway project through Railway's public GraphQL API with a token the user
// provides (never stored) and recreates it in Servera: services with their source, build,
// deploy and networking settings, variables with their ${{…}} references intact, shared
// variables, custom domains, volumes and databases (mapped to Servera's templates, keeping
// their passwords so connection strings stay valid).
//
// It only reads from Railway, unless the user opts in to copying database data (copyData): then a
// temporary TCP proxy is added to each Railway database and removed after the copy
// (importdata.go). The report lists what still needs a human: volume files, DNS changes, and
// settings Servera does not support yet.

const railwayAPI = "https://backboard.railway.com/graphql/v2"

// railwayEndpoint is Railway's API, or SERVERA_RAILWAY_API_URL: a test hook that points the
// importer at a fake Railway (scripts/import-test.sh).
func railwayEndpoint() string {
	if u := os.Getenv("SERVERA_RAILWAY_API_URL"); u != "" {
		return u
	}
	return railwayAPI
}

type railwayClient struct {
	token string
	http  *http.Client
}

var errRailwayToken = errors.New("Railway does not accept this token")

func (c *railwayClient) query(ctx context.Context, q string, vars map[string]any, out any) error {
	body, _ := json.Marshal(map[string]any{"query": q, "variables": vars})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, railwayEndpoint(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "servera-importer")
	resp, err := c.http.Do(req)
	if err != nil {
		if ue := (*url.Error)(nil); errors.As(err, &ue) {
			err = ue.Err // without the address and the method, which say nothing to a person
		}
		return validationError{fmt.Errorf("Railway did not answer: %w", err)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return validationError{fmt.Errorf("Railway did not answer: %w", err)}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return validationError{errRailwayToken}
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return validationError{fmt.Errorf("Railway did not answer: %s", resp.Status)}
	}
	if len(env.Errors) > 0 {
		// A token it does not know, or one of a project instead of an account, is answered with 200.
		if strings.EqualFold(env.Errors[0].Message, "Not Authorized") {
			return validationError{errRailwayToken}
		}
		return validationError{fmt.Errorf("Railway says: %s", env.Errors[0].Message)}
	}
	return json.Unmarshal(env.Data, out)
}

// ---- Railway shapes (only what we read) -------------------------------------------------

type rwProject struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Environments struct {
		Edges []struct {
			Node struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"node"`
		} `json:"edges"`
	} `json:"environments"`
	Services struct {
		Edges []struct {
			Node struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Icon string `json:"icon"`
			} `json:"node"`
		} `json:"edges"`
	} `json:"services"`
}

type rwVar struct {
	Value string `json:"value"`
}

type rwEnvConfig struct {
	Services        map[string]rwService `json:"services"`
	SharedVariables map[string]rwVar     `json:"sharedVariables"`
}

type rwService struct {
	Source *struct {
		Repo          string `json:"repo"`
		Branch        string `json:"branch"`
		RootDirectory string `json:"rootDirectory"`
		Image         string `json:"image"`
	} `json:"source"`
	Build struct {
		Builder        string   `json:"builder"`
		BuildCommand   string   `json:"buildCommand"`
		DockerfilePath string   `json:"dockerfilePath"`
		WatchPatterns  []string `json:"watchPatterns"`
	} `json:"build"`
	Deploy struct {
		StartCommand            string          `json:"startCommand"`
		PreDeployCommand        json.RawMessage `json:"preDeployCommand"`
		HealthcheckPath         string          `json:"healthcheckPath"`
		HealthcheckTimeout      int             `json:"healthcheckTimeout"`
		RestartPolicyType       string          `json:"restartPolicyType"`
		RestartPolicyMaxRetries int             `json:"restartPolicyMaxRetries"`
		CronSchedule            string          `json:"cronSchedule"`
		SleepApplication        bool            `json:"sleepApplication"`
		// RegistryCredentials: Railway gives out the username, never the password (ADR 0050).
		RegistryCredentials *struct {
			Username string `json:"username"`
		} `json:"registryCredentials"`
		DrainingSeconds   int                       `json:"drainingSeconds"`
		OverlapSeconds    *int                      `json:"overlapSeconds"`
		NumReplicas       int                       `json:"numReplicas"`
		MultiRegionConfig map[string]map[string]int `json:"multiRegionConfig"`
	} `json:"deploy"`
	Networking struct {
		ServiceDomains map[string]struct {
			Port int `json:"port"`
		} `json:"serviceDomains"`
		CustomDomains map[string]struct {
			Port int `json:"port"`
		} `json:"customDomains"`
		TCPProxies             map[string]any `json:"tcpProxies"`
		PrivateNetworkEndpoint string         `json:"privateNetworkEndpoint"`
	} `json:"networking"`
	Variables    map[string]rwVar `json:"variables"`
	VolumeMounts map[string]struct {
		MountPath string `json:"mountPath"`
	} `json:"volumeMounts"`
}

// ---- plan ----------------------------------------------------------------------------------

// ImportPlan is what the importer will create, without secret values: one entry per environment, the
// main one (production, else the first) first. A reader makes it from what its platform's API answers;
// everything after that is the same wherever the project comes from.
type ImportPlan struct {
	Source       string           `json:"source" enum:"railway,dokploy"`
	ProjectName  string           `json:"projectName"`
	Environments []*ImportEnvPlan `json:"environments" nullable:"false"`
	Checklist    []string         `json:"checklist" nullable:"false"`
	// Domains are the custom domains, with where their DNS points now (only in the preview).
	Domains []ImportDomain `json:"domains"`
}

// ImportDomain is a custom domain in the preview: where it points now, and whether Servera can
// switch it later through Cloudflare. The import itself never changes DNS.
type ImportDomain struct {
	Hostname    string `json:"hostname"`
	Service     string `json:"service"`
	Environment string `json:"environment"`
	State       string `json:"state" enum:"unchecked,local,missing,elsewhere,proxied,ready,live,error"`
	Provider    string `json:"provider,omitempty"`
	DNSHost     string `json:"dnsHost,omitempty"`
	// Cloudflare: the connected Cloudflare token can edit its zone.
	Cloudflare bool `json:"cloudflare"`
	Taken      bool `json:"taken" description:"A service here has this domain already, so it cannot come over."`
}

// ImportEnvPlan is one Railway environment. Railway lets a service live in some environments
// only, and each environment configures it separately (its own branch, variables, domains).
type ImportEnvPlan struct {
	SourceID        string              `json:"sourceId" description:"Its ID where it comes from."`
	RailwayID       string              `json:"railwayId,omitempty" description:"The same as sourceId, for a project from Railway."`
	Name            string              `json:"name"`
	Services        []ImportServicePlan `json:"services" nullable:"false"`
	SharedVariables []string            `json:"sharedVariables" nullable:"false"`
	Checklist       []string            `json:"checklist" nullable:"false"`
	Notes           []string            `json:"notes,omitempty" description:"What of the environment does not come over, where no service in the plan can say it."`

	shared map[string]string
}

type ImportServicePlan struct {
	SourceID      string              `json:"sourceId" description:"Its ID where it comes from."`
	RailwayID     string              `json:"railwayId,omitempty" description:"The same as sourceId, for a project from Railway."`
	Name          string              `json:"name"`
	Kind          string              `json:"kind"` // app | database
	Template      string              `json:"template,omitempty"`
	Becomes       string              `json:"becomes,omitempty" description:"What a database runs here, such as PostgreSQL 18."`
	Config        model.ServiceConfig `json:"config"`
	Variables     []string            `json:"variables" nullable:"false"` // names only
	CustomDomains []string            `json:"customDomains" nullable:"false"`
	GenerateURL   bool                `json:"generateDomain"`
	DomainPort    int                 `json:"domainPort,omitempty"`
	VolumeMount   string              `json:"volumeMount,omitempty"`
	MoreVolumes   []string            `json:"moreVolumes,omitempty" description:"Mount paths of further volumes."`
	TCPProxyPorts []int               `json:"tcpProxyPorts,omitempty"` // application ports
	DataCopy      bool                `json:"dataCopy" description:"Whether copyData brings this service's data along."`
	Uses          []string            `json:"uses,omitempty" description:"Source IDs of the services this one's variables lead to."`
	Warnings      []string            `json:"warnings" nullable:"false"`
	Repointed     []string            `json:"repointed,omitempty" description:"Variables that named a *.up.railway.app address and name the service here now; only after the import."`

	vars map[string]string
	// functionFiles are a Railway function's code (ADR 0067), stored when the import is applied.
	functionFiles []codebundle.File
	// oldHosts are the domains the service was given where it comes from (*.up.railway.app): they
	// disappear with it, so variables that name them are pointed at the Servera domain on import.
	oldHosts []string
	// shown is the service as the preview shows it, where a variable's value is part of its settings
	// (a Compose file's command: --password ${PASSWORD}): with the variable's name in its place.
	shown *ImportServicePlan
	// container is what the source calls what it runs, where its data is copied from there (MigrationService).
	container string
}

type railwayProject struct {
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Services     int                  `json:"services"`
	Environments []railwayEnvironment `json:"environments" nullable:"false"`
}

type railwayEnvironment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *Server) railwayProjects(ctx context.Context, token string) ([]railwayProject, error) {
	c := &railwayClient{token: token, http: &http.Client{Timeout: 60 * time.Second}}
	var out struct {
		Projects struct {
			Edges []struct {
				Node rwProject `json:"node"`
			} `json:"edges"`
		} `json:"projects"`
	}
	err := c.query(ctx, `{ projects { edges { node { id name description
		environments { edges { node { id name } } } services { edges { node { id name } } } } } } }`, nil, &out)
	if err != nil {
		return nil, err
	}
	res := make([]railwayProject, 0, len(out.Projects.Edges))
	for _, e := range out.Projects.Edges {
		envs := make([]railwayEnvironment, 0, len(e.Node.Environments.Edges))
		for _, en := range e.Node.Environments.Edges {
			envs = append(envs, railwayEnvironment{ID: en.Node.ID, Name: en.Node.Name})
		}
		res = append(res, railwayProject{ID: e.Node.ID, Name: e.Node.Name, Services: len(e.Node.Services.Edges), Environments: envs})
	}
	return res, nil
}

// buildImportPlan reads the chosen Railway environments (all of them when none is named) and
// maps each one.
func (s *Server) buildImportPlan(ctx context.Context, token, projectID string, envIDs []string) (*ImportPlan, error) {
	c := &railwayClient{token: token, http: &http.Client{Timeout: 60 * time.Second}}
	var pr struct {
		Project rwProject `json:"project"`
	}
	if err := c.query(ctx, `query($id:String!){ project(id:$id){ id name description
		environments { edges { node { id name } } } services { edges { node { id name icon } } } } }`,
		map[string]any{"id": projectID}, &pr); err != nil {
		return nil, err
	}
	type env struct{ id, name string }
	var envs []env
	for _, e := range pr.Project.Environments.Edges {
		if len(envIDs) == 0 || slices.Contains(envIDs, e.Node.ID) {
			envs = append(envs, env{e.Node.ID, e.Node.Name})
		}
	}
	if len(envs) == 0 {
		return nil, validationError{errors.New("environment not found in the Railway project")}
	}
	// The main environment leads: it becomes the project's first environment.
	sort.SliceStable(envs, func(i, j int) bool { return envs[i].name == "production" && envs[j].name != "production" })

	names := map[string]string{}
	for _, e := range pr.Project.Services.Edges {
		names[e.Node.ID] = e.Node.Name
	}
	plan := &ImportPlan{Source: sourceRailway, ProjectName: pr.Project.Name, Environments: []*ImportEnvPlan{}}
	for _, e := range envs {
		ep, err := planEnvironment(ctx, c, names, e.id, e.name)
		if err != nil {
			return nil, err
		}
		plan.Environments = append(plan.Environments, ep)
	}
	plan.writeChecklists()
	return plan, nil
}

// writeChecklists says what is left for a person to do, for the plan as it is now.
func (p *ImportPlan) writeChecklists() {
	repos := false
	for _, ep := range p.Environments {
		ep.Checklist = []string{}
		for _, sp := range ep.Services {
			repos = repos || sp.Config.Source.Type == model.SourceRepo
			if sp.Kind == "database" {
				how := "(or let the importer do it); the switch copies it once more."
				if p.Source == sourceDokploy {
					how = "with the command on the project's map: it starts empty here."
				}
				ep.Checklist = append(ep.Checklist, fmt.Sprintf("Copy the data of %q %s", sp.Name, how))
			} else if sp.VolumeMount != "" {
				how := ""
				if p.Source == sourceDokploy {
					how = " with the command on the project's map"
				}
				ep.Checklist = append(ep.Checklist, fmt.Sprintf("Copy the volume contents of %q (%s)%s.", sp.Name, strings.Join(append([]string{sp.VolumeMount}, sp.MoreVolumes...), ", "), how))
			}
		}
	}
	p.Checklist = []string{}
	if repos {
		p.Checklist = append(p.Checklist, "Connect GitHub in Settings → Sources before the first build of a private repository.")
	}
}

// refuseDomains takes the custom domains out of the plan that could not be added to a service by hand
// either, and says so on the service. What Railway's API answers is not trusted: the person importing
// chooses the project, and with it every name in it.
func (s *Server) refuseDomains(p *ImportPlan, admin bool) {
	for _, ep := range p.Environments {
		for i := range ep.Services {
			sp := &ep.Services[i]
			kept := []string{}
			for _, host := range sp.CustomDomains {
				name := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
				if _, why := s.refusesDomain(name, true, admin); why != "" {
					sp.Warnings = append(sp.Warnings, host+" does not come over: "+why)
				} else if !slices.Contains(kept, name) {
					kept = append(kept, name)
				}
			}
			sp.CustomDomains = kept
		}
	}
}

// leaveOut takes services (by source ID, in every environment) and custom domains (by hostname)
// out of the plan: they stay where they are.
func (p *ImportPlan) leaveOut(services, domains []string) error {
	if len(services) == 0 && len(domains) == 0 {
		return nil
	}
	left := 0
	for _, ep := range p.Environments {
		ep.Services = slices.DeleteFunc(ep.Services, func(sp ImportServicePlan) bool { return slices.Contains(services, sp.SourceID) })
		for i := range ep.Services {
			sp := &ep.Services[i]
			sp.CustomDomains = slices.DeleteFunc(sp.CustomDomains, func(h string) bool {
				return slices.ContainsFunc(domains, func(d string) bool { return strings.EqualFold(d, h) })
			})
		}
		left += len(ep.Services)
	}
	if left == 0 {
		return validationError{errors.New("choose at least one service to import")}
	}
	p.writeChecklists()
	return nil
}

// planEnvironment reads one Railway environment's configuration and maps its services.
func planEnvironment(ctx context.Context, c *railwayClient, names map[string]string, envID, envName string) (*ImportEnvPlan, error) {
	var ec struct {
		Environment struct {
			Config rwEnvConfig `json:"config"`
		} `json:"environment"`
	}
	if err := c.query(ctx, `query($id:String!){ environment(id:$id){ config(decryptVariables:true) } }`,
		map[string]any{"id": envID}, &ec); err != nil {
		return nil, err
	}
	ep := &ImportEnvPlan{SourceID: envID, RailwayID: envID, Name: envName, Services: []ImportServicePlan{}, SharedVariables: []string{},
		shared: map[string]string{}}
	for k, v := range ec.Environment.Config.SharedVariables {
		ep.shared[k] = v.Value
		ep.SharedVariables = append(ep.SharedVariables, k)
	}
	sort.Strings(ep.SharedVariables)

	ids := make([]string, 0, len(ec.Environment.Config.Services))
	for id := range ec.Environment.Config.Services {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return names[ids[i]] < names[ids[j]] })
	for _, id := range ids {
		sp := mapRailwayService(names[id], ec.Environment.Config.Services[id])
		sp.SourceID, sp.RailwayID = id, id
		ep.Services = append(ep.Services, sp)
	}
	ep.connect()
	return ep, nil
}

// connect finds what each service uses, as the canvas will draw it, so that leaving a database out
// can say whom it leaves without one.
func (ep *ImportEnvPlan) connect() {
	svcs := make([]Service, len(ep.Services))
	var vars []Variable
	for k, v := range ep.shared {
		vars = append(vars, Variable{Key: k, Value: v})
	}
	at := map[uuid.UUID]int{}
	for i, sp := range ep.Services {
		svcs[i] = Service{ID: uuid.New(), Name: sp.Name, Slug: model.Slugify(sp.Name)}
		at[svcs[i].ID] = i
		for k, v := range sp.vars {
			vars = append(vars, Variable{ServiceID: &svcs[i].ID, Key: k, Value: v})
		}
	}
	for _, c := range serviceConnections(svcs, vars) {
		from, to := &ep.Services[at[c.From]], ep.Services[at[c.To]]
		from.Uses = append(from.Uses, to.SourceID)
	}
	for i := range ep.Services {
		sort.Strings(ep.Services[i].Uses)
	}
}

// Railway's own variables that must not be copied (Servera provides or ignores them).
var railwayInternalVars = map[string]bool{
	"RAILWAY_DEPLOYMENT_DRAINING_SECONDS": true, "RAILWAY_DEPLOYMENT_OVERLAP_SECONDS": true,
	"SSL_CERT_DAYS": true, "RAILWAY_RUN_UID": true, "RAILWAY_SHM_SIZE_BYTES": true,
}

func detectTemplate(image string) string {
	img := strings.ToLower(image)
	switch {
	case strings.Contains(img, "postgres"):
		return "postgres"
	case strings.Contains(img, "valkey"):
		return "valkey"
	case strings.Contains(img, "redis"):
		return "redis" // Redis itself, as Railway runs it: its data loads on the same series
	case strings.Contains(img, "mariadb"):
		return "mariadb" // its own template: MySQL cannot open MariaDB's data, nor the reverse
	case strings.Contains(img, "mysql"):
		return "mysql"
	case strings.Contains(img, "mongo"):
		return "mongo"
	}
	return ""
}

func mapRailwayService(name string, rs rwService) ImportServicePlan {
	sp := ImportServicePlan{Name: name, Kind: "app", vars: map[string]string{}, Warnings: []string{}, CustomDomains: []string{}, Variables: []string{}}
	for k, v := range rs.Variables {
		if railwayInternalVars[k] {
			continue
		}
		sp.vars[k] = v.Value
	}

	if code, ok := railwayFunctionCode(rs); ok {
		// A Railway function: one Bun file, carried in its start command (ADR 0067).
		sp.Config.Source = model.SourceConfig{Type: model.SourceCode, Runtime: model.RuntimeBun}
		sp.functionFiles = []codebundle.File{{Path: "index.ts", Content: code}}
	} else if rs.Source != nil && rs.Source.Image != "" {
		if t := detectTemplate(rs.Source.Image); t != "" {
			tpl, _ := templateByKey(t)
			sp.Kind, sp.Template, sp.Config = "database", tpl.Key, tpl.config()
			sp.VolumeMount = tpl.MountPath
			sp.DataCopy = dbengine.Of(tpl.Key).ImportFromURL
			// Keep credentials so existing connection strings stay valid, but use Servera's
			// data directory layout.
			delete(sp.vars, "PGDATA")
			if t == "postgres" {
				// Servera's image (set in applyImport), with the collation Railway's databases use,
				// so the app sorts as it did (ADR 0027).
				sp.vars["PGDATA"] = "/var/lib/postgresql/" + pgLatest + "/docker"
				sp.vars["POSTGRES_INITDB_ARGS"] = "--locale=en_US.UTF-8 --encoding=UTF8"
			}
			if t == "valkey" || t == "redis" {
				if _, ok := sp.vars["REDIS_PASSWORD"]; !ok {
					sp.Warnings = append(sp.Warnings, "Its password was not found: set REDIS_PASSWORD before the first deploy")
				}
			}
			if t == "postgres" {
				sp.Becomes = "PostgreSQL " + pgLatest
			} else {
				_, v, _ := strings.Cut(tpl.Image, ":")
				sp.Becomes = tpl.Name + " " + strings.TrimSuffix(v, "-alpine")
			}
			if t == "mysql" || t == "mariadb" || t == "mongo" {
				// The same series as on Railway: a newer one can drop what apps use (MySQL 9
				// removed MD5() and SHA1()); upgrading later is one checked step.
				v := importSeries(tpl, rs.Source.Image)
				sp.Config.Source.Image = t + ":" + v
				sp.Becomes = tpl.Name + " " + v
			}
			if t == "redis" {
				// The same series: the copy replicates, and a server loads only what the same or an
				// older version wrote.
				v := importSeries(tpl, rs.Source.Image)
				sp.Config.Source.Image = redisImage(v)
				sp.Becomes = tpl.Name + " " + v
			}
		} else {
			sp.Config.Source = model.SourceConfig{Type: model.SourceImage, Image: rs.Source.Image}
		}
	} else if rs.Source != nil && rs.Source.Repo != "" {
		sp.Config.Source = model.SourceConfig{Type: model.SourceRepo, Repo: rs.Source.Repo, Branch: rs.Source.Branch,
			RootDir: strings.Trim(rs.Source.RootDirectory, "/"), AutoDeploy: true}
		for _, w := range rs.Build.WatchPatterns {
			sp.Config.Source.WatchPaths = append(sp.Config.Source.WatchPaths, w)
		}
	} else {
		sp.Warnings = append(sp.Warnings, "Uploaded with railway up: connect a repository after the import")
	}

	if sp.Kind == "app" {
		switch strings.ToUpper(rs.Build.Builder) {
		case "DOCKERFILE":
			sp.Config.Build.Builder = model.BuilderDockerfile
		case "NIXPACKS":
			sp.Config.Build.Builder = model.BuilderRailpack
			sp.Warnings = append(sp.Warnings, "Builds with Railpack instead of Nixpacks: check the first build")
		case "RAILPACK", "":
			sp.Config.Build.Builder = model.BuilderRailpack
		default:
			sp.Warnings = append(sp.Warnings, "Builds with Railpack instead of "+rs.Build.Builder+": check the first build")
		}
		sp.Config.Build.DockerfilePath = strings.TrimPrefix(rs.Build.DockerfilePath, "/")
		// Railway also takes a Dockerfile from the RAILWAY_DOCKERFILE_PATH variable, which wins over
		// the builder setting (the service's settings can say Railpack while every build uses it).
		if p := strings.TrimSpace(sp.vars["RAILWAY_DOCKERFILE_PATH"]); p != "" && !strings.Contains(p, "${{") && sp.Config.Build.DockerfilePath == "" {
			sp.Config.Build.Builder = model.BuilderDockerfile
			sp.Config.Build.DockerfilePath = strings.TrimPrefix(p, "/")
		}
		sp.Config.Build.BuildCommand = rs.Build.BuildCommand

		d := rs.Deploy
		sp.Config.Deploy.StartCommand = d.StartCommand
		sp.Config.Deploy.PreDeployCommand = preDeploy(d.PreDeployCommand)
		sp.Config.Deploy.HealthcheckPath = d.HealthcheckPath
		sp.Config.Deploy.HealthcheckTimeout = d.HealthcheckTimeout
		sp.Config.Deploy.CronSchedule = d.CronSchedule
		sp.Config.Deploy.DrainSeconds = d.DrainingSeconds
		sp.Config.Deploy.OverlapSeconds = d.OverlapSeconds
		switch strings.ToUpper(d.RestartPolicyType) {
		case "ALWAYS":
			sp.Config.Deploy.RestartPolicy = model.RestartAlways
		case "NEVER":
			sp.Config.Deploy.RestartPolicy = model.RestartNever
		default:
			sp.Config.Deploy.RestartPolicy = model.RestartOnFailure
		}
		sp.Config.Deploy.MaxRestarts = d.RestartPolicyMaxRetries
		replicas := d.NumReplicas
		for _, r := range d.MultiRegionConfig {
			replicas += r["numReplicas"]
		}
		if replicas > 1 {
			sp.Config.Deploy.Replicas = replicas
		}
		if len(d.MultiRegionConfig) > 1 {
			sp.Warnings = append(sp.Warnings, "Runs in one place, not in several regions")
		}
		if c := d.RegistryCredentials; c != nil && c.Username != "" && sp.Config.Source.Type == model.SourceImage {
			// Railway does not give out the password.
			sp.Warnings = append(sp.Warnings, fmt.Sprintf("Its image is private: sign in to the registry as %s in Settings → Sources first", c.Username))
		}
		if sp.Config.Source.Type == model.SourceCode {
			// The start command was the code; a function has no build.
			sp.Config.Build, sp.Config.Deploy.StartCommand = model.BuildConfig{}, ""
		}
		if d.SleepApplication {
			sp.Warnings = append(sp.Warnings, "Does not sleep when idle: it runs all the time")
		}
		for vol, m := range rs.VolumeMounts {
			_ = vol
			sp.VolumeMount = m.MountPath
		}
	}

	for host, dm := range rs.Networking.CustomDomains {
		sp.CustomDomains = append(sp.CustomDomains, host)
		if dm.Port > 0 {
			sp.DomainPort = dm.Port
		}
	}
	sort.Strings(sp.CustomDomains)
	for host, dm := range rs.Networking.ServiceDomains {
		sp.GenerateURL = true
		sp.oldHosts = append(sp.oldHosts, strings.ToLower(host))
		if dm.Port > 0 && sp.DomainPort == 0 {
			sp.DomainPort = dm.Port
		}
	}
	for k := range rs.Networking.TCPProxies {
		if port, err := strconv.Atoi(k); err == nil && port > 0 && port <= 65535 {
			sp.TCPProxyPorts = append(sp.TCPProxyPorts, port)
		}
	}
	sort.Ints(sp.TCPProxyPorts)
	if len(sp.TCPProxyPorts) > 0 {
		// The *_PUBLIC_URL variables follow by themselves.
		sp.Warnings = append(sp.Warnings, "Gets a new public host and port: update what connects from outside")
	}
	// Railway's private name can differ from the name (a generated "precious-elegance", or
	// "acmeapi" for "@acme/api"); keep it as an alias so apps that call the service by it
	// still reach it.
	if ep := strings.ToLower(rs.Networking.PrivateNetworkEndpoint); ep != "" && ep != model.Slugify(name) {
		if model.ReservedName(ep) {
			sp.Warnings = append(sp.Warnings, "Its private name "+ep+" is one Servera itself uses: update what calls it by that name")
		} else {
			sp.Config.Networking.Aliases = append(sp.Config.Networking.Aliases, ep)
		}
	}
	for k := range sp.vars {
		sp.Variables = append(sp.Variables, k)
	}
	sort.Strings(sp.Variables)
	return sp
}

func preDeploy(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return strings.Join(list, " && ")
	}
	var one string
	_ = json.Unmarshal(raw, &one)
	return one
}

// ---- apply ---------------------------------------------------------------------------------

type ImportResult struct {
	Project Project `json:"project"`
	// Environment is the main one; Environments are all, in the plan's order.
	Environment  Environment   `json:"environment"`
	Environments []Environment `json:"environments" nullable:"false"`
	Plan         ImportPlan    `json:"plan"`
	Deployed     []string      `json:"deployed"` // "service (environment)" queued for deployment
	// CopyingData names the databases whose data is being copied from Railway in the
	// background; progress is in each one's deployment log.
	CopyingData []string `json:"copyingData"`

	services map[string]Service // by source ID
}

// deployImported queues a deployment of every service present in an environment: databases
// and buckets first, so apps find them on their first start (apps restart until their database
// answers anyway).
func (s *Server) deployImported(ctx context.Context, projectID uuid.UUID, env Environment, uid uuid.UUID, label bool) []string {
	svcs, err := s.store.ListServices(ctx, projectID)
	if err != nil {
		return nil
	}
	sort.SliceStable(svcs, func(i, j int) bool { return svcs[i].Kind != "app" && svcs[j].Kind == "app" })
	var out []string
	for _, sv := range svcs {
		if _, err := s.store.GetInstance(ctx, sv.ID, env.ID); err != nil {
			continue // not in this environment
		}
		if _, err := s.enqueueDeployment(ctx, sv.ID, env.ID, "import", &uid); err != nil {
			s.log.Warn("import: deploy", "service", sv.Name, "env", env.Name, "err", err)
			continue
		}
		if label {
			out = append(out, sv.Name+" ("+env.Name+")")
		} else {
			out = append(out, sv.Name)
		}
	}
	return out
}

func (s *Server) applyImport(ctx context.Context, workspaceID uuid.UUID, plan *ImportPlan) (*ImportResult, error) {
	if len(plan.Environments) == 0 {
		return nil, validationError{errors.New("nothing to import")}
	}
	names := make([]string, 0, len(plan.Environments))
	for _, ep := range plan.Environments {
		names = append(names, ep.Name)
	}
	p, main, err := s.store.CreateProject(ctx, workspaceID, plan.ProjectName, "Imported from "+sourceNames[plan.Source]+" ("+strings.Join(names, ", ")+")")
	if err != nil {
		return nil, err
	}
	if plan.Source == sourceRailway {
		// Its apps keep the RAILWAY_* variables and .railway.internal names they use (ADR 0068).
		if err := s.store.SetProjectRailwayCompat(ctx, p.ID, true); err != nil {
			return nil, err
		}
		p.RailwayCompat = true
	}
	if plan.Environments[0].Name != main.Name {
		if main, err = s.store.RenameEnvironment(ctx, main.ID, plan.Environments[0].Name, true); err != nil {
			return nil, err
		}
	}
	envs := []Environment{main}
	for _, ep := range plan.Environments[1:] {
		e, err := s.store.CreateEnvironment(ctx, p.ID, ep.Name, nil)
		if err != nil {
			return nil, fmt.Errorf("create environment %s: %w", ep.Name, err)
		}
		envs = append(envs, e)
	}

	// One Servera service per service of the source, wherever it appears; created in every
	// environment, then configured per environment and removed from those it is not in.
	type entry struct {
		sv   Service
		plan ImportServicePlan
	}
	services := map[string]*entry{}
	var order []string
	for _, ep := range plan.Environments {
		for _, sp := range ep.Services {
			if _, ok := services[sp.SourceID]; !ok {
				services[sp.SourceID] = &entry{plan: sp}
				order = append(order, sp.SourceID)
			}
		}
	}
	layout := importLayout(plan)
	for _, id := range order {
		sp := services[id].plan
		if sp.Template == "postgres" && sp.Config.Source.Image == "" {
			sp.Config.Source.Image = s.postgresImage(pgLatest)
		}
		if sp.Config.Source.Type == model.SourceCode {
			if err := s.newFunctionSource(ctx, &sp.Config.Source, sp.functionFiles, ""); err != nil {
				return nil, fmt.Errorf("the function %s: %w", sp.Name, err)
			}
		}
		ns := NewService{ProjectID: p.ID, Name: sp.Name, Kind: sp.Kind, Template: sp.Template, Config: sp.Config,
			CanvasX: layout[id][0], CanvasY: layout[id][1], Private: true} // importInstance gives the addresses it had
		if sp.Kind == "database" {
			t, _ := templateByKey(sp.Template)
			ns.Icon, ns.VolumeMount = t.Icon, t.MountPath
		} else if sp.VolumeMount != "" {
			ns.VolumeMount, ns.MoreVolumes = sp.VolumeMount, sp.MoreVolumes
		}
		sv, err := s.store.CreateService(ctx, ns)
		if err != nil {
			return nil, fmt.Errorf("create service %s: %w", sp.Name, err)
		}
		services[id].sv = sv
	}

	for ei, ep := range plan.Environments {
		env := envs[ei]
		s.pointAtServera(p, env, ei == 0, ep, func(id string) Service { return services[id].sv })
		if len(ep.shared) > 0 {
			if err := s.store.UpsertVariables(ctx, p.ID, env.ID, nil, ep.shared, nil); err != nil {
				return nil, err
			}
		}
		present := map[string]bool{}
		for i := range ep.Services {
			sp := &ep.Services[i]
			present[sp.SourceID] = true
			sv := services[sp.SourceID].sv
			if err := s.importInstance(ctx, p, env, ei == 0, sv, sp); err != nil {
				return nil, err
			}
		}
		for _, id := range order {
			if !present[id] {
				if err := s.store.RemoveInstance(ctx, services[id].sv.ID, env.ID); err != nil {
					return nil, fmt.Errorf("remove %s from %s: %w", services[id].sv.Name, env.Name, err)
				}
			}
		}
	}
	// Every imported service exists in the environments it belongs to: each node where an
	// environment has a network gets their addresses now, before deployImported queues anything
	// (see announceService), so services placed on different nodes find each other by name at
	// their first start.
	s.announceService(ctx)
	res := &ImportResult{Project: p, Environment: main, Environments: envs, Plan: *plan, services: map[string]Service{}}
	for id, e := range services {
		res.services[id] = e.sv
	}
	return res, nil
}

// importLayout places the imported cards so their connections read top to bottom. Railway's API
// does not expose its own card positions; the connections it draws come from the same variable
// references, so the picture matches. Every environment's references count.
func importLayout(plan *ImportPlan) map[string][2]float64 {
	ids := map[string]uuid.UUID{}
	var nodes []layoutNode
	var svcs []Service
	var vars []Variable
	for _, ep := range plan.Environments {
		for _, sp := range ep.Services {
			id, ok := ids[sp.SourceID]
			if !ok {
				id = uuid.New()
				ids[sp.SourceID] = id
				nodes = append(nodes, layoutNode{ID: sp.SourceID, Name: sp.Name, Database: sp.Kind == "database"})
				svcs = append(svcs, Service{ID: id, Name: sp.Name, Slug: model.Slugify(sp.Name)})
			}
			for k, v := range sp.vars {
				vars = append(vars, Variable{ServiceID: &id, Key: ep.Name + "/" + k, Value: v})
			}
		}
	}
	byID := map[uuid.UUID]string{}
	for rid, id := range ids {
		byID[id] = rid
	}
	var edges [][2]string
	for _, c := range serviceConnections(svcs, vars) {
		edges = append(edges, [2]string{byID[c.From], byID[c.To]})
	}
	return layeredLayout(nodes, edges)
}

// importInstance configures one service in one environment: its settings (each Railway
// environment has its own, e.g. a different branch), variables, domains and TCP proxies.
func (s *Server) importInstance(ctx context.Context, p Project, env Environment, main bool, sv Service, sp *ImportServicePlan) error {
	cfg := sp.Config
	if sp.Template == "postgres" && cfg.Source.Image == "" {
		cfg.Source.Image = s.postgresImage(pgLatest)
	}
	if cfg.Networking.Port == 0 && sp.DomainPort > 0 {
		cfg.Networking.Port = sp.DomainPort
	}
	if sp.VolumeMount != "" {
		cfg = withVolumeBackups(cfg, sv.Kind) // as CreateService did: the plan's settings replace those
	}
	if err := s.store.UpdateInstanceConfig(ctx, sv.ID, env.ID, cfg); err != nil {
		return err
	}
	if len(sp.vars) > 0 {
		if err := s.store.UpsertVariables(ctx, p.ID, env.ID, &sv.ID, sp.vars, nil); err != nil {
			return err
		}
	}
	var port *int
	if sp.DomainPort > 0 {
		port = &sp.DomainPort
	}
	for _, host := range sp.CustomDomains {
		if _, err := s.store.CreateDomain(ctx, sv.ID, env.ID, host, "custom", port); err != nil {
			why := err.Error()
			if errors.Is(err, ErrConflict) {
				why = "another service here has it"
			}
			sp.Warnings = append(sp.Warnings, host+" did not come over: "+why)
		}
	}
	lo, hi := s.tcpProxyRange()
	for _, tp := range sp.TCPProxyPorts {
		if s.tunnelEnabled() {
			sp.Warnings = append(sp.Warnings, fmt.Sprintf("Port %d is not public: this installation's Cloudflare tunnel carries HTTP only", tp))
			continue
		}
		if s.private() {
			sp.Warnings = append(sp.Warnings, fmt.Sprintf("Port %d is not public: this installation is private, and a TCP proxy needs a server with a public address", tp))
			continue
		}
		// What opens a database to the internet waits for a person, on its own (ADR 0108).
		if principal(ctx).asks() && (sv.Kind == "database" || compose.IsDatabaseImage(cfg.Source.Image)) {
			sp.Warnings = append(sp.Warnings, fmt.Sprintf("TCP proxy for port %d: not created, opening a database to the internet needs a person's yes: create it when you need it", tp))
			continue
		}
		if _, err := s.store.CreateTCPProxy(ctx, sv.ID, env.ID, tp, lo, hi); err != nil {
			sp.Warnings = append(sp.Warnings, fmt.Sprintf("Port %d is not public: %v", tp, err))
		}
	}
	if sp.GenerateURL {
		if _, err := s.store.CreateDomain(ctx, sv.ID, env.ID, s.importedHost(p, env, main, sv), "generated", port); err != nil {
			sp.Warnings = append(sp.Warnings, "It got no address: "+err.Error())
		}
	}
	return nil
}

// importedHost is the generated domain an imported service gets in an environment.
func (s *Server) importedHost(p Project, env Environment, main bool, sv Service) string {
	return s.generatedHost(context.Background(), sv, p, env, main)
}

// generatedHost is a service's generated domain in an environment: <service>-<project>, with
// -<environment> outside the main one. A service named as its project (a project made from one
// repository) gets <project> alone, unless another service already has that name. The project is
// called by its present name (hostSlug). It gives the same answer before and after the domain is
// created.
func (s *Server) generatedHost(ctx context.Context, sv Service, p Project, env Environment, main bool) string {
	label := func(name string) string {
		if !main {
			name += "-" + env.Slug
		}
		if len(name) > 63 {
			name = strings.Trim(name[:63], "-")
		}
		return name + "." + s.baseDomain()
	}
	taken := func(host string) bool { return s.store != nil && s.store.HostnameTakenByOther(ctx, host, sv.ID) }
	project := s.hostSlug(ctx, p)
	if sv.Slug == p.Slug || sv.Slug == project {
		if short := label(project); !s.names().own(short) && !s.names().reserved(short) && !taken(short) {
			return short
		}
	}
	long := label(sv.Slug + "-" + project)
	if s.names().own(long) {
		// The dashboard's own name, or the one it is moving to: never a service's.
		long = label(sv.Slug + "-" + project + "-app")
	}
	// A project that was renamed may have given it away before this one had its name.
	for i := 2; i < 10 && taken(long); i++ {
		long = label(fmt.Sprintf("%s-%s-%d", sv.Slug, project, i))
	}
	return long
}

var numbered = regexp.MustCompile(`-\d+$`)

// hostSlug is what a project is called in the addresses made for it: its present name, so that one
// that was renamed does not show its first name to visitors. The slug it was made with stays where
// the name is no longer free: another project was made with it, or its own slug is that name with a
// number (names are handed out by the slug across every workspace, ADR 0042). It stays too where the
// name has no letter an address can carry: Slugify calls every such one "service".
func (s *Server) hostSlug(ctx context.Context, p Project) string {
	name := model.Slugify(p.Name)
	nameless := name == "service" && !strings.Contains(strings.ToLower(p.Name), name)
	if nameless || name == p.Slug || name == numbered.ReplaceAllString(p.Slug, "") {
		return p.Slug
	}
	if s.store != nil && s.store.ProjectSlugTaken(ctx, name, p.ID) {
		return p.Slug
	}
	return name
}

// pointAtServera rewrites variables that name a domain a service in the same environment was given where
// it comes from (VITE_API_URL=https://api-production-1a2b.up.railway.app, a CORS list) to that
// service's Servera domain. Those addresses stop working when the project there is removed, and until
// then they send the Servera copy's traffic to the old one. Custom domains are left alone: they
// move with DNS. When the dashboard is served over plain HTTP (local development), so are the
// generated domains, and the scheme follows.
func (s *Server) pointAtServera(p Project, env Environment, main bool, ep *ImportEnvPlan, service func(sourceID string) Service) {
	hosts := map[string]string{}
	for _, sp := range ep.Services {
		if !sp.GenerateURL {
			continue
		}
		to := s.importedHost(p, env, main, service(sp.SourceID))
		for _, h := range sp.oldHosts {
			hosts[h] = to
		}
	}
	if len(hosts) == 0 {
		return
	}
	plainHTTP := strings.HasPrefix(s.cfg.PublicURL, "http://")
	rewrite := func(v string) (string, bool) {
		out := v
		for from, to := range hosts {
			if plainHTTP {
				out = strings.ReplaceAll(out, "https://"+from, "http://"+to)
			}
			out = strings.ReplaceAll(out, from, to)
		}
		return out, out != v
	}
	for k, v := range ep.shared {
		ep.shared[k], _ = rewrite(v)
	}
	for i := range ep.Services {
		sp := &ep.Services[i]
		for k, v := range sp.vars {
			if nv, ok := rewrite(v); ok {
				sp.vars[k] = nv
				sp.Repointed = append(sp.Repointed, k)
			}
		}
		sort.Strings(sp.Repointed)
	}
}

// ---- handlers ------------------------------------------------------------------------------

type railwayProjectsRequest struct {
	Token     string `json:"token"`
	ProjectID string `json:"projectId,omitempty"`
	importOptions
}

type importRequest struct {
	Token     string `json:"token"`
	ProjectID string `json:"projectId"`
	importOptions
}

// importOptions also decodes options on the listing and preview routes for older callers
// that send the same body to every step of the import.
type importOptions struct {
	// EnvironmentIDs picks the Railway environments to import; empty means all of them.
	EnvironmentIDs []string `json:"environmentIds,omitempty"`
	// EnvironmentID is the older single-environment form, still accepted.
	EnvironmentID string `json:"environmentId,omitempty"`
	// Deploy deploys every imported service right away, databases first (default true).
	Deploy *bool `json:"deploy,omitempty"`
	// WorkspaceID is where the project is created; empty means the user's first workspace.
	WorkspaceID uuid.UUID `json:"workspaceId,omitempty"`
	// CopyData also copies database data (Postgres, MySQL, MongoDB, Redis) from Railway, through a temporary TCP
	// proxy that Servera opens on Railway and removes afterwards (opt-in: it changes the
	// Railway project for a few minutes).
	CopyData bool `json:"copyData,omitempty"`
	// WithoutServices and WithoutDomains stay on Railway as they are.
	WithoutServices []string `json:"withoutServices,omitempty" description:"Railway IDs of services to leave out."`
	WithoutDomains  []string `json:"withoutDomains,omitempty" description:"Custom domains to leave out."`
}

func (in importRequest) environments() []string {
	if len(in.EnvironmentIDs) > 0 {
		return in.EnvironmentIDs
	}
	if in.EnvironmentID != "" {
		return []string{in.EnvironmentID}
	}
	return nil
}

func (s *Server) importRailwayProjects(w http.ResponseWriter, r *http.Request) {
	if principal(r.Context()).Scope.restricted() {
		writeError(w, http.StatusForbidden, "a restricted token cannot import projects")
		return
	}
	var in railwayProjectsRequest
	if err := decode(r, &in); err != nil || in.Token == "" {
		writeError(w, http.StatusUnprocessableEntity, "a Railway API token is required")
		return
	}
	ps, err := s.railwayProjects(r.Context(), in.Token)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ps)
}

func (s *Server) importRailwayPlan(w http.ResponseWriter, r *http.Request) {
	if principal(r.Context()).Scope.restricted() {
		writeError(w, http.StatusForbidden, "a restricted token cannot import projects")
		return
	}
	var in importRequest
	if err := decode(r, &in); err != nil || in.Token == "" || in.ProjectID == "" {
		writeError(w, http.StatusUnprocessableEntity, "token and projectId are required")
		return
	}
	plan, err := s.buildImportPlan(r.Context(), in.Token, in.ProjectID, in.environments())
	if err == nil {
		s.refuseDomains(plan, s.isInstanceAdmin(r))
		err = plan.leaveOut(in.WithoutServices, in.WithoutDomains)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	plan.Domains = s.importDomains(r.Context(), plan)
	writeJSON(w, http.StatusOK, plan)
}

// importDomains checks where each custom domain of the plan points now, side by side.
func (s *Server) importDomains(ctx context.Context, plan *ImportPlan) []ImportDomain {
	out := []ImportDomain{}
	for _, ep := range plan.Environments {
		for _, sp := range ep.Services {
			for _, host := range sp.CustomDomains {
				out = append(out, ImportDomain{Hostname: host, Service: sp.Name, Environment: ep.Name})
			}
		}
	}
	if len(out) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var zones []cfZone
	if c, err := s.cloudflare(ctx); err == nil && c != nil {
		zones, _ = s.cloudflareZones(ctx, c)
	}
	taken, _ := s.store.DomainHostnames(ctx)
	checker := s.newDomainChecker(ctx)
	var wg sync.WaitGroup
	for i := range out {
		out[i].Taken = slices.Contains(taken, strings.ToLower(out[i].Hostname))
		wg.Add(1)
		go func(d *ImportDomain) {
			defer wg.Done()
			res := checker.check(ctx, d.Hostname)
			d.State, d.Provider, d.DNSHost = res.State, res.Provider, res.DNSHost
			_, d.Cloudflare = zoneFor(zones, d.Hostname)
		}(&out[i])
	}
	wg.Wait()
	return out
}

func (s *Server) importRailway(w http.ResponseWriter, r *http.Request) {
	var in importRequest
	if err := decode(r, &in); err != nil || in.Token == "" || in.ProjectID == "" {
		writeError(w, http.StatusUnprocessableEntity, "token and projectId are required")
		return
	}
	if principal(r.Context()).Scope.restricted() {
		writeError(w, http.StatusForbidden, "a restricted token cannot import projects")
		return
	}
	wsID, err := s.importWorkspace(r, routeAccess(r), in.WorkspaceID)
	if err != nil {
		s.fail(w, err)
		return
	}
	plan, err := s.buildImportPlan(r.Context(), in.Token, in.ProjectID, in.environments())
	if err == nil {
		s.refuseDomains(plan, s.isInstanceAdmin(r))
		err = plan.leaveOut(in.WithoutServices, in.WithoutDomains)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	m := &Migration{Source: sourceRailway, SourceProjectID: in.ProjectID}
	res, err := s.importPlanned(r, wsID, plan, m, in.Token, in.importOptions)
	if err != nil {
		s.fail(w, err)
		return
	}
	if in.CopyData {
		res.CopyingData = s.startImportDataCopy(in.Token, m)
	}
	writeJSON(w, http.StatusCreated, res)
}

// importWorkspace is where an import makes its project: the workspace asked for (the dashboard's
// current one), else the user's first. It takes the given role in it.
func (s *Server) importWorkspace(r *http.Request, access string, asked uuid.UUID) (uuid.UUID, error) {
	uid := principal(r.Context()).UserID
	if asked == uuid.Nil {
		wss, err := s.store.UserWorkspaces(r.Context(), uid)
		if err != nil || len(wss) == 0 {
			return uuid.Nil, errForbidden
		}
		asked = wss[0].ID
	}
	if role, err := s.store.WorkspaceRole(r.Context(), uid, asked); err != nil || !can(role, access) {
		return uuid.Nil, errForbidden
	}
	return asked, nil
}

// importPlanned makes what a plan says, deploys it unless told not to, and keeps the move with the
// project: m says where it comes from, and token is what reads it there, sealed for the later steps
// (ADR 0025). Finishing the move drops it.
func (s *Server) importPlanned(r *http.Request, wsID uuid.UUID, plan *ImportPlan, m *Migration, token string, in importOptions) (*ImportResult, error) {
	uid := principal(r.Context()).UserID
	res, err := s.applyImport(r.Context(), wsID, plan)
	if err != nil {
		return nil, err
	}
	s.audit(r, &res.Project.ID, "project.import."+m.Source, "project", &res.Project.ID, map[string]string{m.Source + "Project": m.SourceProjectID})
	if in.Deploy == nil || *in.Deploy || in.CopyData {
		for _, env := range res.Environments {
			res.Deployed = append(res.Deployed, s.deployImported(r.Context(), res.Project.ID, env, uid, len(res.Environments) > 1)...)
		}
	}
	m.record(plan, res, uid)
	if err := s.store.CreateMigration(r.Context(), m, token); err != nil {
		s.log.Warn("import: record the move", "project", res.Project.ID, "err", err)
	}
	return res, nil
}

// record notes which environment and service of the source each imported one came from.
func (m *Migration) record(plan *ImportPlan, res *ImportResult, uid uuid.UUID) {
	m.ProjectID, m.SourceProjectName, m.createdBy = res.Project.ID, plan.ProjectName, &uid
	m.Environments = []MigrationEnv{}
	for ei, ep := range plan.Environments {
		if ei >= len(res.Environments) {
			break
		}
		me := MigrationEnv{SourceID: ep.SourceID, RailwayID: ep.RailwayID, Name: ep.Name, EnvironmentID: res.Environments[ei].ID,
			Services: []MigrationService{}, Copies: []MigrationCopy{}}
		for _, sp := range ep.Services {
			sv, ok := res.services[sp.SourceID]
			if !ok {
				continue
			}
			ms := MigrationService{SourceID: sp.SourceID, RailwayID: sp.RailwayID, ServiceID: sv.ID, Name: sv.Name, Kind: sp.Kind}
			if sp.DataCopy {
				ms.Engine = engineOf(sp.Template)
			}
			if ms.Container = sp.container; ms.Container != "" {
				if sp.Kind == "database" {
					ms.Engine = engineOf(sp.Template)
				} else if sp.VolumeMount != "" {
					for _, at := range append([]string{sp.VolumeMount}, sp.MoreVolumes...) {
						ms.Volumes = append(ms.Volumes, path.Clean(at))
					}
				}
			}
			me.Services = append(me.Services, ms)
		}
		m.Environments = append(m.Environments, me)
	}
}

var pgTag = regexp.MustCompile(`(?:^|-)pg(\d+)`)

// importSeries is the offered version of a database template nearest to an image's tag:
// the newest of the same major (mysql:8 is 8.4, mariadb:10.6 is 10.11), else the oldest offered
// for an older major and the newest for a newer one or a tag without a version.
func importSeries(t Template, image string) string {
	tag := ""
	image = strings.SplitN(image, "@", 2)[0] // a digest is not the tag
	if i := strings.LastIndex(image, ":"); i >= 0 && !strings.Contains(image[i:], "/") {
		tag = image[i+1:]
	}
	if t.Key == "postgres" {
		// An extension's image says its own version first, if any: pgvector:0.8.0-pg17, timescaledb-ha:pg16.
		if m := pgTag.FindStringSubmatch(tag); m != nil {
			tag = m[1]
		}
	}
	major := func(v string) int {
		if i := strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
			v = v[:i] // 7 of 7-jammy
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return -1
		}
		return n
	}
	want := major(tag)
	if want < 0 {
		return t.Versions[0]
	}
	// The same series (8.12 for 8.12.1), else the newest of the same major: data never moves to
	// an older server.
	for _, v := range t.Versions {
		if tag == v || strings.HasPrefix(tag, v+".") || strings.HasPrefix(tag, v+"-") {
			return v
		}
	}
	best := ""
	for _, v := range t.Versions {
		if major(v) == want && (best == "" || versionBefore(best, v)) {
			best = v
		}
	}
	if best != "" {
		return best
	}
	// An older series than any offered: the oldest offered that is newer (the smallest step up).
	for _, v := range t.Versions {
		if want < major(v) && (best == "" || versionBefore(v, best)) {
			best = v
		}
	}
	if best != "" {
		return best
	}
	return t.Versions[0]
}

// railwayFunctionCode is a Railway function's source: a service on Railway's function runtime image
// whose start command is "./run.sh <base64 of the file>", as Railway's CLI writes it.
func railwayFunctionCode(rs rwService) (string, bool) {
	if rs.Source == nil || !strings.HasPrefix(rs.Source.Image, "ghcr.io/railwayapp/function") {
		return "", false
	}
	enc, ok := strings.CutPrefix(rs.Deploy.StartCommand, "./run.sh ")
	enc = strings.TrimSpace(enc)
	if !ok || enc == "" || strings.Contains(enc, " ") {
		return "", false
	}
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}
