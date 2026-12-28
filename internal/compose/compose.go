// Package compose turns a Docker Compose file into a plan of Servera services (ADR 0038): what
// each Compose service becomes, what it connects to, and what is not carried over. It has no side
// effects; the server creates what a plan says.
package compose

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"

	"github.com/servera-build/servera/internal/netguard"
)

// MaxSize is the largest Compose file accepted, and MaxServices the most services it may have.
const (
	MaxSize     = 256 << 10
	MaxServices = 40
)

// Plan is what a Compose file becomes.
type Plan struct {
	Services []Service `json:"services" nullable:"false"`
	// Variables are the file's ${VAR}s: each needs a value unless it has a default.
	Variables []Variable `json:"variables" nullable:"false"`
	// Skipped are services that are not imported, and why (a profile).
	Skipped []Skipped `json:"skipped,omitempty"`
	// Notes are about the file as a whole (custom networks, top-level secrets, x-servera keys).
	Notes []string `json:"notes,omitempty"`
}

// Variable is one ${VAR} of the file.
type Variable struct {
	Name     string   `json:"name"`
	Default  string   `json:"default,omitempty"`
	Required bool     `json:"required"`         // ${VAR:?…}, or no default at all
	Secret   bool     `json:"secret,omitempty"` // its name says it holds a secret
	UsedBy   []string `json:"usedBy" nullable:"false"`
}

type Skipped struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Service is what one Compose service becomes.
type Service struct {
	Name  string `json:"name"`            // its Compose name
	Title string `json:"title,omitempty"` // the name its card shows, from x-servera.name
	Slug  string `json:"slug"`            // its Servera slug: its name on the private network
	Image string `json:"image"`           // empty when it is built
	Build *Build `json:"build,omitempty"`
	// Database is the template a managed database would use ("postgres", "mysql", "mariadb",
	// "redis", "valkey", "mongo"), with Version, or Bucket for an S3 server that becomes a bucket
	// (ADR 0080); Managed is whether it does by default.
	Database string `json:"database,omitempty"`
	Version  string `json:"version,omitempty"`
	Managed  bool   `json:"managed"`
	// Settings are the server settings (name=value) a managed Postgres starts with: the -c options
	// of the file's command.
	Settings []string `json:"settings,omitempty"`
	// Port is the port the service listens on (0: unknown, PORT is injected); Published are the
	// container ports the file published to the host, and Local those it bound only to addresses that
	// nobody outside reaches (127.0.0.1, a private network): nothing asked to open them.
	Port      int   `json:"port,omitempty"`
	Published []int `json:"published,omitempty"`
	Local     []int `json:"-"`
	// Public is how it is reached from outside by default: "domain", "tcp" or "" (private).
	Public    string            `json:"public" enum:"domain,tcp,"`
	Volumes   []Volume          `json:"volumes,omitempty"`
	Variables map[string]string `json:"variables" nullable:"false"`
	// Rewrites are variables changed so they keep working against a managed database.
	Rewrites []Rewrite `json:"rewrites,omitempty"`
	// Entrypoint and Command are the file's; StartCommand is what Servera runs, filled in by the
	// server once it knows the image's own entrypoint when only Command is set.
	Entrypoint      []string `json:"entrypoint,omitempty"`
	Command         []string `json:"command,omitempty"`
	StartCommand    string   `json:"startCommand,omitempty"`
	NeedsEntrypoint bool     `json:"-"`
	// StartArgs are what StartCommand says, for a file that writes it as a list: they run without a shell.
	StartArgs       []string `json:"startArgs,omitempty"`
	listed          bool
	HealthcheckPath string  `json:"healthcheckPath,omitempty"`
	Replicas        int     `json:"replicas,omitempty"`
	CPUs            float64 `json:"cpus,omitempty"`
	MemoryMB        int     `json:"memoryMB,omitempty"`
	Restart         string  `json:"restart,omitempty"`
	DrainSeconds    int     `json:"drainSeconds,omitempty"`
	// User, WorkingDir and ShmSizeMB are the file's user, working_dir and shm_size (ADR 0081).
	User       string `json:"user,omitempty"`
	WorkingDir string `json:"workingDir,omitempty"`
	ShmSizeMB  int    `json:"shmSizeMB,omitempty"`
	// Uses are the services this one reaches, by their names in its variables or depends_on.
	Uses []string `json:"uses,omitempty"`
	// NotCarried lists what the file says that Servera does not do, and what to do instead.
	NotCarried []Note `json:"notCarried,omitempty"`
}

type Build struct {
	Context    string `json:"context"`
	Dockerfile string `json:"dockerfile,omitempty"`
	// Args, Target and Inline are for an importer that connects the repository itself: the build
	// arguments (nil: one without a value), the stage, and that the Dockerfile is in the Compose file.
	Args   map[string]*string `json:"-"`
	Target string             `json:"-"`
	Inline bool               `json:"-"`
}

type Volume struct {
	Path   string `json:"path"`
	Source string `json:"source,omitempty"` // the named volume or bind-mounted directory it was
	Bind   bool   `json:"bind,omitempty"`   // it was a directory of the host: it starts empty
	// SharedWith is the service, by its Compose name, whose volume this is: both mount one (ADR 0138).
	SharedWith string `json:"sharedWith,omitempty"`
	OwnerPath  string `json:"-"` // where that service mounts it

	readOnly, folder bool // mounted with :ro; only a folder of the volume (subpath)
}

type Rewrite struct {
	Variable string `json:"variable"`
	From     string `json:"from"`
	To       string `json:"to"`
	Why      string `json:"why"`
}

type Note struct {
	What string `json:"what"`
	Why  string `json:"why"`

	dotEnv bool // an env_file that names .env and nothing else
}

// Options say what the planner may rely on.
type Options struct {
	// Offered lists the versions a database template offers, newest first.
	Offered func(template string) []string
	// Slug gives a Compose service its Servera slug (unique in the project).
	Slug func(name string) string
	// Unmanaged names database services to keep as plain containers.
	Unmanaged map[string]bool
	// Buckets says object storage is enabled: an S3 server can become a bucket (ADR 0080).
	Buckets bool
	// DotEnv is what the .env beside the file holds, when it is known: a service whose env_file is .env
	// gets it, under its own environment.
	DotEnv map[string]string
}

// Placeholder stands for a variable that has no value yet.
func Placeholder(name string) string { return "${" + name + "}" }

// ErrInvalid wraps what is wrong with the file itself.
var ErrInvalid = errors.New("this is not a valid Compose file")

// yamlProblem says what the YAML parser found, without its "yaml: " prefix and on one line.
func yamlProblem(err error) string {
	msg := strings.TrimPrefix(err.Error(), "yaml: ")
	msg = strings.TrimPrefix(msg, "unmarshal errors:\n")
	return strings.Join(strings.Fields(strings.ReplaceAll(msg, "\n", "; ")), " ")
}

var secretName = regexp.MustCompile(`(?i)(password|passwd|_pass$|^pass$|secret|token|_key$|^key$|apikey|api_key|private)`)

// SecretName says whether a variable of this name holds a secret.
func SecretName(name string) bool { return secretName.MatchString(name) }

// Parse plans content with values for its variables.
func Parse(ctx context.Context, content []byte, values map[string]string, opts Options) (*Plan, error) {
	if len(content) > MaxSize {
		return nil, fmt.Errorf("%w: larger than %d KiB", ErrInvalid, MaxSize>>10)
	}
	src, err := readSource(content)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, problem(err))
	}
	var raw map[string]any
	if len(src.docs) > 0 {
		raw = src.docs[0]
	}
	if _, ok := raw["services"].(map[string]any); !ok {
		return nil, fmt.Errorf("%w: it has no services", ErrInvalid)
	}
	vars := template.ExtractVariables(raw, template.DefaultPattern)
	if len(vars) > maxVariables {
		return nil, fmt.Errorf("%w: it has %d variables, at most %d", ErrInvalid, len(vars), maxVariables)
	}
	env := types.Mapping{}
	for k, v := range values {
		env[k] = v
	}
	// A variable without a value is shown as itself (${NAME}) while planning, so the preview says
	// where it goes; one in a place that must be a number (a port) is planned as empty instead.
	missing := []string{}
	for name := range vars {
		if ownVariables[name] {
			env[name] = token(name) // the service's own value, filled in below
		}
	}
	for name, v := range vars {
		if _, ok := env[name]; !ok && v.DefaultValue == "" {
			missing = append(missing, name)
			env[name] = token(name) // not ${NAME} itself: Compose would read it as a variable again
		}
	}
	project, left, err := src.load(ctx, env)
	if err != nil && len(missing) > 0 {
		before := problem(err)
		for _, name := range missing {
			env[name] = ""
		}
		if project, left, err = src.load(ctx, env); err != nil {
			if problem(err) == before { // the same whatever they hold: a mistake in the file itself
				return nil, fmt.Errorf("%w: %s", ErrInvalid, before)
			}
			sort.Strings(missing)
			return nil, fmt.Errorf("%w: %s (it needs %s)", ErrInvalid, problem(err), strings.Join(missing, ", "))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, problem(err))
	}
	if len(project.Services) > MaxServices {
		return nil, fmt.Errorf("%w: %d services, at most %d", ErrInvalid, len(project.Services), MaxServices)
	}

	plan := &Plan{Services: []Service{}, Variables: []Variable{}}
	names := make([]string, 0, len(project.Services))
	for name := range project.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	for name, s := range project.DisabledServices {
		plan.Skipped = append(plan.Skipped, Skipped{Name: name, Reason: "behind the profile " + strings.Join(s.Profiles, ", ") + ", which docker compose up leaves out too"})
	}
	sort.Slice(plan.Skipped, func(i, j int) bool { return plan.Skipped[i].Name < plan.Skipped[j].Name })

	for _, name := range names {
		plan.Services = append(plan.Services, planService(name, project.Services[name], left[name], src.lists[name], opts))
	}
	connect(plan, project)
	renameHosts(plan)
	shareVolumes(plan)
	adaptToDatabases(plan)
	adaptToBuckets(plan, opts)
	plan.KeepOwners() // a client that only creates the bucket is gone
	plan.Variables = variables(raw, vars)
	plan.Notes = fileNotes(project)
	if raw["include"] != nil {
		plan.Notes = append(plan.Notes, "The files this one includes are not imported: put their services into this one.")
	}
	for _, name := range missing {
		plan.replace(token(name), Placeholder(name))
	}
	for name := range ownVariables {
		plan.replace(token(name), "${{"+name+"}}")
	}
	return plan, nil
}

// ownVariables are the variables Servera gives every service itself: ${SERVERA_PUBLIC_DOMAIN} in
// a file becomes a reference to the service's own domain, for apps that need their own URL.
var ownVariables = map[string]bool{"SERVERA_PUBLIC_DOMAIN": true, "SERVERA_PRIVATE_DOMAIN": true}

// token stands for a variable without a value while the file is loaded.
func token(name string) string { return "__servera_variable_" + name + "__" }

// Replace swaps old for new in every text of the plan that came from the file.
func (p *Plan) Replace(old, new string) { p.replace(old, new) }

func (p *Plan) replace(old, new string) {
	r := func(s string) string { return strings.ReplaceAll(s, old, new) }
	for i := range p.Services {
		sv := &p.Services[i]
		for k, v := range sv.Variables {
			sv.Variables[k] = r(v)
		}
		for j := range sv.Rewrites {
			sv.Rewrites[j].From, sv.Rewrites[j].To = r(sv.Rewrites[j].From), r(sv.Rewrites[j].To)
		}
		for j := range sv.Command {
			sv.Command[j] = r(sv.Command[j])
		}
		for j := range sv.Entrypoint {
			sv.Entrypoint[j] = r(sv.Entrypoint[j])
		}
		for j := range sv.StartArgs {
			sv.StartArgs[j] = r(sv.StartArgs[j])
		}
		for j := range sv.Volumes {
			v := &sv.Volumes[j]
			v.Path, v.Source, v.OwnerPath = r(v.Path), r(v.Source), r(v.OwnerPath)
		}
		for j := range sv.NotCarried {
			sv.NotCarried[j].What, sv.NotCarried[j].Why = r(sv.NotCarried[j].What), r(sv.NotCarried[j].Why)
		}
		sv.HealthcheckPath, sv.User, sv.WorkingDir = r(sv.HealthcheckPath), r(sv.User), r(sv.WorkingDir)
		if sv.Build != nil {
			sv.Build.Context, sv.Build.Dockerfile, sv.Build.Target = r(sv.Build.Context), r(sv.Build.Dockerfile), r(sv.Build.Target)
			for _, v := range sv.Build.Args {
				if v != nil {
					*v = r(*v)
				}
			}
		}
		sv.StartCommand, sv.Image = r(sv.StartCommand), r(sv.Image)
	}
}

// variables lists the file's ${VAR}s with the services that use them.
func variables(raw map[string]any, vars map[string]template.Variable) []Variable {
	usedBy := map[string][]string{}
	if svcs, ok := raw["services"].(map[string]any); ok {
		for sname, s := range svcs {
			for name := range template.ExtractVariables(map[string]any{"s": s}, template.DefaultPattern) {
				usedBy[name] = append(usedBy[name], sname)
			}
		}
	}
	out := []Variable{}
	for name, v := range vars {
		if ownVariables[name] {
			continue
		}
		used := append([]string{}, usedBy[name]...)
		sort.Strings(used)
		out = append(out, Variable{Name: name, Default: v.DefaultValue, Required: v.Required || v.DefaultValue == "",
			Secret: secretName.MatchString(name), UsedBy: used})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ---- one service -----------------------------------------------------------------------------

// nonHTTP are ports whose protocol is not HTTP: a published one is offered a TCP proxy, not a domain.
var nonHTTP = map[int]bool{21: true, 22: true, 25: true, 53: true, 110: true, 143: true, 465: true, 587: true,
	1025: true, 2525: true, 2049: true, 3478: true, 5222: true, 6380: true, 7687: true, 9092: true, 9093: true, 50051: true,
	993: true, 1433: true, 1883: true, 3306: true, 4222: true, 5432: true, 5672: true, 6379: true, 8883: true,
	9042: true, 11211: true, 25565: true, 27017: true}

func planService(name string, s types.ServiceConfig, left []Note, listed bool, opts Options) Service {
	sv := Service{Name: name, Image: s.Image, listed: listed, Variables: map[string]string{}, Public: ""}
	sv.Slug = name
	if opts.Slug != nil {
		sv.Slug = opts.Slug(name)
	}
	note := func(what, why string) { sv.NotCarried = append(sv.NotCarried, Note{What: what, Why: why}) }
	if x, ok := s.Extensions["x-servera"].(map[string]any); ok {
		if t, ok := x["name"].(string); ok {
			sv.Title = strings.TrimSpace(t)
		}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if k != "name" {
				note("x-servera."+k, notKnown)
			}
		}
	}

	if s.Build != nil {
		sv.Image = ""
		sv.Build = &Build{Context: s.Build.Context, Dockerfile: s.Build.Dockerfile, Args: s.Build.Args, Target: s.Build.Target, Inline: s.Build.DockerfileInline != ""}
		note("build: "+s.Build.Context, "the build context is not part of the file: connect the service to its repository (root directory "+
			s.Build.Context+") after the import")
	}
	if i := slices.IndexFunc(left, func(n Note) bool { return n.dotEnv }); i >= 0 && opts.DotEnv != nil {
		left = slices.Delete(slices.Clone(left), i, i+1)
		maps.Copy(sv.Variables, opts.DotEnv)
	}
	for k, v := range s.Environment {
		if v != nil {
			sv.Variables[k] = *v
		} else {
			sv.Variables[k] = ""
		}
	}
	sv.NotCarried = append(sv.NotCarried, left...)

	// Ports: the first published HTTP port gets a domain; Servera gives a service one port.
	var exposed, local []int
	for _, p := range s.Ports {
		if p.Protocol == "udp" {
			note(fmt.Sprintf("port %d/udp", p.Target), "Servera forwards TCP only")
			continue
		}
		switch {
		case p.Published == "":
		case localAddress(p.HostIP):
			local = append(local, int(p.Target))
		default:
			sv.Published = append(sv.Published, int(p.Target))
		}
		exposed = append(exposed, int(p.Target))
	}
	for _, e := range s.Expose {
		if n, err := strconv.Atoi(strings.SplitN(e, "/", 2)[0]); err == nil {
			exposed = append(exposed, n)
		}
	}
	for _, p := range local {
		if !slices.Contains(sv.Published, p) && !slices.Contains(sv.Local, p) {
			sv.Local = append(sv.Local, p)
		}
	}
	switch sv.Port = mainPort(sv.Published); {
	case sv.Port == 0:
		if sv.Port = mainPort(sv.Local); sv.Port == 0 && len(exposed) > 0 {
			sv.Port = exposed[0]
		}
	case nonHTTP[sv.Port]:
		sv.Public = "tcp"
	default:
		sv.Public = "domain"
	}
	for _, p := range sv.Published {
		if p != sv.Port {
			note(fmt.Sprintf("port %d", p), "Servera publishes one port per service: add a TCP proxy for it, or a second service")
		}
	}

	for _, v := range s.Volumes {
		switch v.Type {
		case types.VolumeTypeVolume:
			sv.Volumes = append(sv.Volumes, Volume{Path: v.Target, Source: v.Source, readOnly: v.ReadOnly, folder: v.Volume != nil && v.Volume.Subpath != ""})
		case types.VolumeTypeBind:
			src := v.Source
			switch {
			case strings.HasSuffix(src, "docker.sock"):
				note("the Docker socket", "a service on Servera does not control Docker on its server")
			case src == "/etc/localtime" || src == "/etc/timezone":
				note(src, "a service has its own clock: set TZ to give it a time zone")
			case OfTheHost(src):
				note("host directory "+src, "a host's directories are not given to services")
			case LooksLikeFile(src) || LooksLikeFile(v.Target):
				note("file "+src, "files are not part of the import: put "+path.Base(v.Target)+" in the image, or its contents in a variable")
			case strings.HasPrefix(src, "/"):
				note("host directory "+src, "a host's directories are not given to services; "+v.Target+" gets a volume instead")
				sv.Volumes = append(sv.Volumes, Volume{Path: v.Target, Source: src, Bind: true})
			default:
				sv.Volumes = append(sv.Volumes, Volume{Path: v.Target, Source: src, Bind: true})
			}
		case types.VolumeTypeTmpfs:
			// a scratch directory in memory: the container's own filesystem serves the same purpose
		default:
			note(v.Type+" volume "+v.Target, "not supported")
		}
	}

	if s.User != "" && !userRe.MatchString(s.User) {
		note("user: "+s.User, "a user is a name or UID with an optional :group; the image's own user runs it")
	} else {
		sv.User = s.User
	}
	if s.WorkingDir != "" && !strings.HasPrefix(s.WorkingDir, "/") {
		note("working_dir: "+s.WorkingDir, "the working directory must be an absolute path; the image's own is used")
	} else {
		sv.WorkingDir = s.WorkingDir
	}
	if s.ShmSize > 0 {
		sv.ShmSizeMB = min(int((s.ShmSize+(1<<20)-1)>>20), 16384) // whole megabytes, rounded up
	}
	sv.Entrypoint, sv.Command = s.Entrypoint, s.Command
	emptied := s.Entrypoint != nil && strings.Join(s.Entrypoint, "") == ""
	switch {
	case len(s.Entrypoint) > 0 && !emptied:
		sv.Start(append(append([]string{}, s.Entrypoint...), s.Command...))
	case len(s.Command) > 0 && emptied:
		sv.Start(s.Command) // Docker runs it without the image's own entrypoint then
	case len(s.Command) > 0:
		sv.NeedsEntrypoint = true // the server reads the image's entrypoint and runs it with these
	}
	if hc := s.HealthCheck; hc != nil && !hc.Disable && len(hc.Test) > 0 {
		if p := healthPath(hc.Test, sv.Port); p != "" {
			sv.HealthcheckPath = p
		} else if hc.Test[0] != "NONE" {
			note("healthcheck", "the deployment waits for the port instead; a health command can be set in Settings → Running afterwards")
		}
	}
	if s.Deploy != nil {
		if s.Deploy.Replicas != nil {
			sv.Replicas = *s.Deploy.Replicas
		}
		if l := s.Deploy.Resources.Limits; l != nil {
			sv.CPUs = float64(l.NanoCPUs)
			sv.MemoryMB = int(int64(l.MemoryBytes) >> 20)
		}
	}
	if s.Scale != nil && sv.Replicas == 0 {
		sv.Replicas = *s.Scale
	}
	if sv.CPUs == 0 && s.CPUS > 0 {
		sv.CPUs = float64(s.CPUS)
	}
	if sv.MemoryMB == 0 && s.MemLimit > 0 {
		sv.MemoryMB = int(int64(s.MemLimit) >> 20)
	}
	switch {
	case s.Restart == "no":
		sv.Restart = "never"
	case s.Restart == "always" || s.Restart == "unless-stopped":
		sv.Restart = "always"
	case strings.HasPrefix(s.Restart, "on-failure"):
		sv.Restart = "on-failure"
	}
	if s.StopGracePeriod != nil {
		sv.DrainSeconds = int(int64(*s.StopGracePeriod) / 1e9)
	}
	for dep := range s.DependsOn {
		sv.Uses = append(sv.Uses, dep)
	}
	for _, l := range s.Links {
		sv.Uses = append(sv.Uses, strings.SplitN(l, ":", 2)[0])
	}

	unsupported(&sv, s, note)
	sv.Database, sv.Version = databaseOf(s.Image, opts)
	sv.Managed = sv.Database != "" && sv.Build == nil && !opts.Unmanaged[name]
	if sv.Managed && sv.Public == "domain" {
		sv.Public = ""
	}
	if sv.Managed && sv.Public == "tcp" {
		sv.Public = "" // a published database port is a convenience for a laptop; offered, not opened
	}
	if !sv.Managed {
		if emptied && len(s.Command) == 0 {
			// Docker runs the image's CMD alone then, which only the image knows.
			note("an empty entrypoint", "without a command beside it, the image's own entrypoint still runs; write the command too, and it runs alone")
		}
		for _, p := range sv.Local {
			note(LocalPort(p), "only its own server or private network reached it: it stays private, and a domain or a TCP proxy opens it")
		}
	}
	return sv
}

// LocalPort names a port of Service.Local in what does not come over.
func LocalPort(port int) string { return fmt.Sprintf("local port %d", port) }

// mainPort is the one of several ports a service gets: the first that can be HTTP, else the first.
func mainPort(ports []int) int {
	if i := slices.IndexFunc(ports, func(p int) bool { return !nonHTTP[p] }); i >= 0 {
		return ports[i]
	}
	if len(ports) > 0 {
		return ports[0]
	}
	return 0
}

// localAddress says whether a port bound to this address of the server is out of reach from the internet.
func localAddress(host string) bool {
	if host == "" {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err != nil || !ip.Unmap().IsUnspecified() && netguard.Blocked(ip)
}

// unsupported notes the settings Servera does not carry over.
func unsupported(sv *Service, s types.ServiceConfig, note func(what, why string)) {
	if s.ContainerName != "" {
		note("container_name", "the service is reached by its name, "+sv.Slug)
	}
	if s.NetworkMode != "" {
		note("network_mode: "+s.NetworkMode, "services share the project's private network")
	}
	if s.Privileged {
		note("privileged", "services do not run privileged")
	}
	if len(s.CapAdd) > 0 {
		note("cap_add: "+strings.Join(s.CapAdd, ", "), "services run with Docker's default capabilities")
	}
	if len(s.Devices) > 0 || len(s.Gpus) > 0 {
		note("devices", "host devices and GPUs are not given to services")
	}
	if len(s.Sysctls) > 0 || len(s.Ulimits) > 0 {
		note("sysctls and ulimits", "services run with the server's defaults")
	}
	if len(s.ExtraHosts) > 0 || len(s.DNS) > 0 {
		note("extra_hosts and dns", "names resolve through the private network")
	}
	if len(s.Secrets) > 0 || len(s.Configs) > 0 {
		note("secrets and configs", "they are files: put their values in variables")
	}
	if s.Platform != "" {
		note("platform: "+s.Platform, "the image for the server's own platform is pulled")
	}
	for k := range s.Labels {
		if strings.HasPrefix(k, "traefik.") || strings.HasPrefix(k, "caddy") {
			note("routing labels", "Servera's edge routes by the service's domain")
			break
		}
	}
	if len(s.VolumesFrom) > 0 {
		note("volumes_from", "each service lists its own volumes: name the volume in both services to share it")
	}
}

// userRe is what Servera takes as a user (model.userRe): a name or UID, with an optional :group.
var userRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,31})?$`)

// OfTheHost says whether a path on the server is of its running system: an empty volume in its
// place would only hide what a service has there itself.
func OfTheHost(p string) bool {
	p = path.Clean(p)
	for _, d := range []string{"/proc", "/sys", "/dev", "/run", "/var/run"} {
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return p == "/"
}

// hostFiles are files of a server whose names do not say that they are.
var hostFiles = map[string]bool{"/etc/passwd": true, "/etc/group": true, "/etc/shadow": true, "/etc/hosts": true,
	"/etc/hostname": true, "/etc/machine-id": true, "/etc/os-release": true}

// LooksLikeFile says whether a bind mount's path names a file, not a directory.
func LooksLikeFile(p string) bool {
	base := path.Base(strings.TrimSuffix(p, "/"))
	if strings.HasPrefix(base, ".") && !strings.Contains(base[1:], ".") {
		return base == ".env" || base == ".htpasswd"
	}
	ext := path.Ext(base)
	// conf.d, docker-entrypoint-initdb.d: directories by convention
	return hostFiles[p] || ext != "" && ext != ".d" && len(ext) <= 6 && !strings.ContainsAny(ext, "0123456789")
}

// healthPath reads the path of an HTTP healthcheck against the service itself.
var healthURL = regexp.MustCompile(`https?://(?:localhost|127\.0\.0\.1|0\.0\.0\.0)(?::(\d+))?(/[^\s"']*)`)

func healthPath(test []string, port int) string {
	m := healthURL.FindStringSubmatch(strings.Join(test, " "))
	if m == nil {
		return ""
	}
	if m[1] != "" && port != 0 && m[1] != strconv.Itoa(port) {
		return ""
	}
	return m[2]
}

// shellJoin quotes args for sh -c.
func ShellJoin(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		if a != "" && !strings.ContainsAny(a, " \t\n'\"\\$`!*?[]{}()<>|&;#~") {
			out[i] = a
			continue
		}
		out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}

// ShellCommand is the start command that runs args in a shell, in its place.
func ShellCommand(args []string) string { return "exec " + ShellJoin(args) }

// Listed says whether the file writes what the service runs as a list, or not at all: no shell runs it then.
func (sv Service) Listed() bool { return sv.listed }

// Start sets what the service runs: args as they are when the file writes them as a list, and else in a
// shell, as Servera has always run them.
func (sv *Service) Start(args []string) {
	sv.StartCommand, sv.StartArgs = ShellCommand(args), nil
	if sv.listed {
		sv.StartArgs = slices.Clone(args)
	}
}

// ---- databases -------------------------------------------------------------------------------

// databaseImages are the official images a managed database replaces, by repository.
var databaseImages = map[string]string{
	"postgres": "postgres", "library/postgres": "postgres", "postgis/postgis": "postgres", "pgvector/pgvector": "postgres",
	"timescale/timescaledb": "postgres",
	"mysql":                 "mysql", "library/mysql": "mysql",
	"mariadb": "mariadb", "library/mariadb": "mariadb",
	"redis": "redis", "library/redis": "redis", "redis/redis-stack-server": "redis", "redis/redis-stack": "redis",
	"valkey/valkey": "valkey", "valkey/valkey-bundle": "valkey",
	"mongo": "mongo", "library/mongo": "mongo",
}

var (
	// Not the digits that a commit or an ID begins with.
	leadingVersion = regexp.MustCompile(`^v?(\d+)(?:\.(\d+))?(?:[.\-+_]|beta|rc|$)`)
	pgTag          = regexp.MustCompile(`(?:^|-)pg(\d+)`)
)

// databaseOf names the template and version a database image becomes.
func databaseOf(image string, opts Options) (string, string) {
	if image == "" || opts.Offered == nil {
		return "", ""
	}
	ref, _ := cutTag(image)
	tpl, ok := databaseImages[strings.TrimPrefix(strings.TrimPrefix(ref, "docker.io/"), "index.docker.io/")]
	if !ok {
		return "", ""
	}
	return tpl, Series(image, opts.Offered(tpl))
}

func cutTag(image string) (ref, tag string) {
	ref, _, _ = strings.Cut(image, "@") // a digest is not the tag
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i], ref[i+1:]
	}
	return ref, ""
}

// ImageVersion is the version of the database in an image, as far as its tag says: "17", "8.12", or "" for
// one like latest or alpine.
func ImageVersion(image string) string {
	ref, tag := cutTag(image)
	// A PostgreSQL extension's image counts its own versions, and the server's after them: 0.8.0-pg17.
	if m := pgTag.FindStringSubmatch(tag); m != nil {
		return m[1]
	}
	m := leadingVersion.FindStringSubmatch(tag)
	if m == nil || strings.Contains(ref, "pgvector") || strings.Contains(ref, "timescale") {
		return ""
	}
	if m[2] == "" {
		return m[1]
	}
	return m[1] + "." + m[2]
}

// Series is the offered version that a database image becomes: the one its tag names, else the newest of the
// same major (redis:8 is 8.12), else the nearest newer one, else the newest of all, which is also what a tag
// without a version means. Data follows from the image, and no server is sure to read what a newer one wrote.
// The order they are offered in says nothing here: the first is the default of a new database.
func Series(image string, offered []string) string {
	want := ImageVersion(image)
	major, _, _ := strings.Cut(want, ".")
	var same, newer, newest string
	for _, v := range offered {
		if v == want || v == major {
			return v
		}
		if strings.HasPrefix(v, major+".") && (same == "" || versionLess(same, v)) {
			same = v
		}
		if versionLess(want, v) && (newer == "" || versionLess(v, newer)) {
			newer = v
		}
		if newest == "" || versionLess(newest, v) {
			newest = v
		}
	}
	if want == "" {
		return newest
	}
	return cmp.Or(same, newer, newest)
}

func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// credentials are, per template, the variables whose values other services copy: a copied value
// becomes a reference to the database's own.
var credentials = map[string][]string{
	"postgres": {"POSTGRES_PASSWORD"},
	"mysql":    {"MYSQL_ROOT_PASSWORD", "MYSQL_PASSWORD", "MARIADB_ROOT_PASSWORD", "MARIADB_PASSWORD"},
	"mariadb":  {"MYSQL_ROOT_PASSWORD", "MYSQL_PASSWORD", "MARIADB_ROOT_PASSWORD", "MARIADB_PASSWORD"},
	"mongo":    {"MONGO_INITDB_ROOT_PASSWORD"},
	"valkey":   {"REDIS_PASSWORD"},
	"redis":    {"REDIS_PASSWORD"},
}

// redisPassword reads a Redis password from a command line (--requirepass x).
func redisPassword(command []string) string {
	for i, a := range command {
		if a == "--requirepass" && i+1 < len(command) {
			return command[i+1]
		}
		if strings.HasPrefix(a, "--requirepass=") {
			return strings.TrimPrefix(a, "--requirepass=")
		}
	}
	return ""
}

// adaptToDatabases makes the other services keep working against managed databases: a copied
// credential becomes a reference, and a Redis URL without a password gets the database's.
func adaptToDatabases(plan *Plan) {
	for i := range plan.Services {
		db := &plan.Services[i]
		if !db.Managed {
			continue
		}
		if isRedis(db.Database) {
			if pw := redisPassword(append(append([]string{}, db.Entrypoint...), db.Command...)); pw != "" {
				db.Variables["REDIS_PASSWORD"] = pw
			}
			db.Entrypoint, db.Command, db.StartCommand, db.StartArgs, db.NeedsEntrypoint = nil, nil, "", nil, false
		} else if len(db.Command) > 0 || len(db.Entrypoint) > 0 {
			settings, ok := postgresSettings(db.Database, db.Entrypoint, db.Command)
			if ok {
				db.Settings = settings
			} else {
				db.NotCarried = append(db.NotCarried, Note{What: "command: " + ShellJoin(append(append([]string{}, db.Entrypoint...), db.Command...)),
					Why: "a managed database runs with Servera's own settings; set server options in its Settings afterwards"})
			}
			db.Entrypoint, db.Command, db.StartCommand, db.StartArgs, db.NeedsEntrypoint = nil, nil, "", nil, false
		}
		for _, v := range db.Volumes {
			if v.Bind {
				db.NotCarried = append(db.NotCarried, Note{What: "directory " + v.Source,
					Why: "a managed database starts from its own empty data; run init scripts from the database browser's Query tab, or restore a dump"})
			}
		}
		db.User, db.WorkingDir = "", "" // the managed image's own; its shared memory is kept
		db.Volumes = nil                // the template's own volume path takes the data
		db.HealthcheckPath = ""
		for j := range plan.Services {
			app := &plan.Services[j]
			if j == i {
				continue
			}
			for k, v := range app.Variables {
				nv := v
				for _, cred := range credentials[db.Database] {
					secret := db.Variables[cred]
					if secret == "" {
						continue
					}
					to := "${{" + db.Slug + "." + canonicalCredential(db.Database, cred) + "}}"
					switch {
					case nv == secret && secretName.MatchString(k):
						// the whole value, in a variable that says it is a password (not a user or
						// database name that happens to be the same word)
						nv = to
					default:
						nv = withURLPassword(nv, secret, to)
					}
				}
				if isRedis(db.Database) {
					nv = withRedisPassword(nv, db)
				} else {
					nv = withCredentials(nv, db)
				}
				if nv != v {
					app.Variables[k] = nv
					app.Rewrites = append(app.Rewrites, Rewrite{Variable: k, From: v, To: nv,
						Why: "follows " + db.Slug + "'s credentials"})
				}
			}
			addPasswordSiblings(app, db)
		}
	}
}

// postgresSetting is a server setting a managed Postgres takes from a file: a lowercase name and a
// plain value, so it goes into the start command as it is.
var postgresSetting = regexp.MustCompile(`^[a-z_][a-z0-9_.]*=[A-Za-z0-9_.:/+-]+$`)

// postgresSettings reads a Postgres command made only of -c options (postgres -c a=1 -c b=2): the
// settings, and whether that is all it says.
func postgresSettings(tpl string, entrypoint, command []string) ([]string, bool) {
	if tpl != "postgres" || len(entrypoint) > 0 {
		return nil, false
	}
	args := command
	if len(args) > 0 && (args[0] == "postgres" || args[0] == "docker-entrypoint.sh") {
		args = args[1:]
	}
	if len(args) > 0 && args[0] == "postgres" {
		args = args[1:]
	}
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-c" && i+1 < len(args):
			i++
			a = args[i]
		case strings.HasPrefix(a, "-c") && len(a) > 2:
			a = a[2:]
		case strings.HasPrefix(a, "--") && strings.Contains(a, "="):
			k, v, _ := strings.Cut(a[2:], "=")
			a = strings.ReplaceAll(k, "-", "_") + "=" + v
		default:
			return nil, false
		}
		if !postgresSetting.MatchString(a) {
			return nil, false
		}
		out = append(out, a)
	}
	return out, len(out) > 0
}

// withURLPassword puts to in place of a URL's password that is secret.
func withURLPassword(v, secret, to string) string {
	u, err := url.Parse(v)
	if err != nil || u.User == nil || u.Scheme == "" {
		return v
	}
	if pw, ok := u.User.Password(); !ok || pw != secret {
		return v
	}
	prefix := u.Scheme + "://" + u.User.Username() + ":"
	if !strings.HasPrefix(v, prefix+url.UserPassword("", secret).String()[1:]+"@") && !strings.HasPrefix(v, prefix+secret+"@") {
		return v
	}
	rest := v[strings.Index(v, "@"):]
	return prefix + to + rest
}

// passwordOf is, per template, the variable a managed database keeps its password in.
var passwordOf = map[string]string{"postgres": "POSTGRES_PASSWORD", "mysql": "MYSQL_ROOT_PASSWORD",
	"mariadb": "MYSQL_ROOT_PASSWORD", "valkey": "REDIS_PASSWORD", "redis": "REDIS_PASSWORD", "mongo": "MONGO_INITDB_ROOT_PASSWORD"}

// isRedis says whether a template is Redis or Valkey: the same protocol and credentials.
func isRedis(template string) bool { return template == "valkey" || template == "redis" }

// addPasswordSiblings gives an app that names db by a host variable (QUEUE_BULL_REDIS_HOST=redis)
// the password beside it (QUEUE_BULL_REDIS_PASSWORD) when the file had none: the database let
// clients in without one, and a managed database never does.
func addPasswordSiblings(app, db *Service) {
	for k, v := range app.Variables {
		if v != db.Name && v != db.Slug {
			continue
		}
		base, ok := strings.CutSuffix(k, "_HOST")
		if !ok {
			base, ok = strings.CutSuffix(k, "_HOSTNAME")
		}
		if !ok {
			continue
		}
		pw := base + "_PASSWORD"
		if _, has := app.Variables[pw]; has {
			continue
		}
		if _, has := app.Variables[base+"_PASS"]; has {
			continue
		}
		ref := "${{" + db.Slug + "." + passwordOf[db.Database] + "}}"
		app.Variables[pw] = ref
		app.Rewrites = append(app.Rewrites, Rewrite{Variable: pw, From: "", To: ref,
			Why: "added: " + db.Slug + " always has a password, and " + k + " connects to it"})
	}
}

// canonicalCredential is the variable a managed database keeps a credential in: MariaDB's image
// reads MYSQL_ and MARIADB_ names alike, and Servera's templates use the MySQL ones.
func canonicalCredential(tpl, key string) string {
	if tpl == "mysql" || tpl == "mariadb" {
		return strings.Replace(key, "MARIADB_", "MYSQL_", 1)
	}
	return key
}

// withRedisPassword gives a redis:// URL to db that has no password the database's.
func withRedisPassword(v string, db *Service) string {
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() != db.Name && u.Hostname() != db.Slug {
		return v
	}
	if _, ok := u.User.Password(); ok {
		return v
	}
	user := "default"
	if u.User != nil && u.User.Username() != "" {
		user = u.User.Username()
	}
	rest := strings.TrimPrefix(v, u.Scheme+"://")
	if i := strings.Index(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	return u.Scheme + "://" + user + ":${{" + db.Slug + ".REDIS_PASSWORD}}@" + rest
}

// urlCredentials are, per template, the URL schemes a client uses and the variables of the
// managed database's user and password.
var urlCredentials = map[string]struct {
	schemes        []string
	user, password string
}{
	"postgres": {[]string{"postgres", "postgresql"}, "POSTGRES_USER", "POSTGRES_PASSWORD"},
	"mysql":    {[]string{"mysql", "mysql2", "mariadb"}, "", "MYSQL_ROOT_PASSWORD"},
	"mariadb":  {[]string{"mysql", "mysql2", "mariadb"}, "", "MYSQL_ROOT_PASSWORD"},
	"mongo":    {[]string{"mongodb"}, "MONGO_INITDB_ROOT_USERNAME", "MONGO_INITDB_ROOT_PASSWORD"},
}

// withCredentials gives a URL to db without a password (the file let clients in without one)
// the managed database's user and password, which it always has.
func withCredentials(v string, db *Service) string {
	c, ok := urlCredentials[db.Database]
	if !ok {
		return v
	}
	u, err := url.Parse(v)
	if err != nil || !slices.Contains(c.schemes, u.Scheme) || u.Hostname() != db.Name && u.Hostname() != db.Slug {
		return v
	}
	if _, ok := u.User.Password(); ok {
		return v
	}
	user := ""
	if u.User != nil {
		user = u.User.Username()
	}
	if user == "" {
		switch {
		case c.user != "":
			user = "${{" + db.Slug + "." + c.user + "}}"
		default:
			user = "root"
		}
	}
	rest := strings.TrimPrefix(v, u.Scheme+"://")
	if i := strings.Index(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	out := u.Scheme + "://" + user + ":${{" + db.Slug + "." + c.password + "}}@" + rest
	if db.Database == "mongo" && !strings.Contains(out, "authSource=") {
		sep := "?"
		if strings.Contains(out, "?") {
			sep = "&"
		}
		if !strings.Contains(rest, "/") {
			out += "/"
		}
		out += sep + "authSource=admin"
	}
	return out
}

// ---- connections and volumes -------------------------------------------------------------------

// connect fills Uses from the other services' names in each service's variables.
func connect(plan *Plan, project *types.Project) {
	for i := range plan.Services {
		sv := &plan.Services[i]
		for _, other := range plan.Services {
			if other.Name == sv.Name || slices.Contains(sv.Uses, other.Name) {
				continue
			}
			for k, v := range sv.Variables {
				if namesHost(k, v, other.Name) {
					sv.Uses = append(sv.Uses, other.Name)
					break
				}
			}
		}
		// depends_on may name a service left out by a profile
		sv.Uses = slices.DeleteFunc(sv.Uses, func(n string) bool { _, ok := project.Services[n]; return !ok })
		sort.Strings(sv.Uses)
		sv.Uses = slices.Compact(sv.Uses)
	}
}

// hostRe matches name as a host in a variable's value.
func hostRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^A-Za-z0-9_.-])` + regexp.QuoteMeta(name) + `([:/]|$|[^A-Za-z0-9_.-])`)
}

// hostKey names a variable that holds a host by itself (DB_HOST=db).
var hostKey = regexp.MustCompile(`(?i)(host|addr|server|endpoint|broker|upstream|_url$|_uri$|dsn)`)

// HoldsHost says whether a variable's name is that of one that holds a host by itself.
func HoldsHost(key string) bool { return hostKey.MatchString(key) }

// namesHost says whether a variable k=v reaches the service called name: in a URL, as host:port,
// or as the whole value of a variable that holds a host. A database named like a service (wordpress)
// is not a connection.
func namesHost(k, v, name string) bool {
	if !strings.Contains(v, name) || !hostRe(name).MatchString(v) {
		return false
	}
	if v == name {
		return hostKey.MatchString(k)
	}
	return strings.Contains(v, "://") || regexp.MustCompile(`(^|[^A-Za-z0-9_.-])`+regexp.QuoteMeta(name)+`:\d`).MatchString(v) ||
		hostKey.MatchString(k) && strings.HasPrefix(v, name)
}

// What follows a name that is not a host: the rest of a URL's scheme (redis://, mysql+pymysql://,
// jdbc:mysql:loadbalance://), or that of a key (api=http://api:8000, "api": in JSON, or PHP's
// mysql:host=mysql).
var schemeRest, keyRest = regexp.MustCompile(`^(\+[A-Za-z0-9.+-]+)?(:[A-Za-z][A-Za-z0-9.+-]*)*://`), regexp.MustCompile(`^(=|"\s*:|:[A-Za-z_]+=)`)

// What follows a name that is one: its port, or parameters right after it (db:1433;user=sa for SQL
// Server, redis:6379,password=x in .NET).
var portRest, paramsRest = regexp.MustCompile(`^:\d`), regexp.MustCompile(`^(:\d+)?[;,][A-Za-z ]+=`)

const (
	blanks   = " \t\r\n\"'"   // end a URL
	loginEnd = "/?#" + blanks // end the part of a URL that holds the login and the host
)

// renameHost puts slug where re finds a service's name as a host in v. The name can also be the URL's
// scheme (redis://redis:6379), its user or password, its path (the database) or a parameter that
// holds no host (?user=postgres): those stay. It reads v once, as an imported file can hold a long one.
func renameHost(re *regexp.Regexp, v, slug string) string {
	var out strings.Builder
	// Of the part of v read so far: does it have parameters, and since the last scheme, is the login
	// over, and was there a comma?
	var params, scheme, over, comma bool
	read, last := 0, 0
	next := map[string]int{} // where one of these characters comes next
	find := func(chars string, from int) int {
		if at, ok := next[chars]; !ok || at < from {
			next[chars] = len(v)
			if i := strings.IndexAny(v[from:], chars); i >= 0 {
				next[chars] = from + i
			}
		}
		return next[chars]
	}
	for from := 0; ; {
		m := re.FindStringSubmatchIndex(v[from:])
		if m == nil {
			return out.String() + v[last:]
		}
		start, end := from+m[3], from+m[4]
		from = end // what ends this name may begin the next one: postgres@postgres
		for ; read < start; read++ {
			switch c := v[read]; {
			case strings.HasPrefix(v[read:], "://"):
				scheme, over, comma = true, false, false
				read += len("://") - 1
			case c == ',':
				comma = true
			case c == '@' || strings.IndexByte(loginEnd, c) >= 0:
				over = true
				params = params || c == '?'
			case c == ';':
				params = true
			}
		}
		rest := v[end:min(end+100, len(v))]
		isKey := keyRest.MatchString(rest) || schemeRest.MatchString(rest)
		path := strings.HasSuffix(v[:start], "/") && (!strings.HasSuffix(v[:start], "//") || strings.HasSuffix(v[:start], "///"))
		// user:password@host, after a scheme or alone (mysql:pw@tcp(…)). A list has an @ too:
		// 1@a:9093,2@b:9093. After a scheme, a comma is taken for a part of the password.
		at := find("@", end)
		login := !over && at < find(loginEnd, end) && !paramsRest.MatchString(rest) && (scheme || !comma && find(",", end) > at)
		if isKey || path || login || params && otherParam(v[:start]) && !portRest.MatchString(rest) {
			continue
		}
		out.WriteString(v[last:start] + slug)
		last = end
	}
}

// otherParam says whether before ends with a URL parameter whose value is no host: ?user=, or
// ;user= in SQL Server's.
func otherParam(before string) bool {
	before, ok := strings.CutSuffix(before, "=")
	if !ok {
		return false
	}
	i := strings.LastIndexAny(before, "?&;="+blanks)
	return i >= 0 && strings.IndexByte("?&;", before[i]) >= 0 && !hostKey.MatchString(before[i+1:])
}

// renameHosts follows a service whose slug is not its Compose name (my_app is my-app on Servera)
// in the other services' variables.
func renameHosts(plan *Plan) {
	for _, target := range plan.Services {
		if target.Slug == target.Name {
			continue
		}
		re := hostRe(target.Name)
		for i := range plan.Services {
			sv := &plan.Services[i]
			if sv.Name == target.Name {
				continue
			}
			for k, v := range sv.Variables {
				if !namesHost(k, v, target.Name) {
					continue
				}
				nv := renameHost(re, v, target.Slug)
				if nv != v {
					sv.Variables[k] = nv
					sv.Rewrites = append(sv.Rewrites, Rewrite{Variable: k, From: v, To: nv, Why: target.Name + " is named " + target.Slug + " on Servera"})
				}
			}
		}
	}
}

// mount is one line of a service's volumes.
type mount struct {
	sv *Service
	v  *Volume
}

// shareVolumes makes a named volume that several services mount one volume (ADR 0138). It belongs to the
// first that writes to it. One that cannot share it gets a volume of its own, and a note that says so.
func shareVolumes(plan *Plan) {
	var sources []string
	mounts := map[string][]mount{}
	for i := range plan.Services {
		sv := &plan.Services[i]
		for j := range sv.Volumes {
			v := &sv.Volumes[j]
			if v.Bind || v.Source == "" {
				continue
			}
			if mounts[v.Source] == nil {
				sources = append(sources, v.Source)
			}
			mounts[v.Source] = append(mounts[v.Source], mount{sv, v})
		}
	}
	for _, source := range sources {
		if len(mounts[source]) > 1 {
			share(source, mounts[source])
		}
	}
}

// share decides about one volume and all that mount it.
func share(source string, all []mount) {
	var owner, database *mount
	for i := range all {
		m := &all[i]
		switch {
		case keepsItsVolumes(m.sv):
			if database == nil {
				database = m
			}
		case !m.v.folder && (owner == nil || owner.v.readOnly && !m.v.readOnly):
			owner = m
		}
	}
	note := func(m mount, with, why string) {
		m.sv.NotCarried = append(m.sv.NotCarried, Note{What: "volume " + source + " shared with " + with, Why: why})
	}
	first := &all[0]
	if owner != nil {
		first = owner
	}
	users := []*Service{first.sv}
	for _, m := range all {
		if database != nil && m.sv != database.sv {
			note(m, database.sv.Name, database.sv.Name+" keeps its data in it, and that is not shared: nothing of it is at "+m.v.Path)
		}
		if m.v == first.v || keepsItsVolumes(m.sv) || owner == nil && database != nil {
			continue
		}
		why := ""
		switch {
		case m.v.folder:
			why = "a service gets the whole of a shared volume, not a folder of it"
		case slices.Contains(users, m.sv):
			why = "a service mounts a shared volume at one path"
		case !m.sv.takesShared(m.v):
			why = "a shared volume cannot be inside another volume of the service, or around one"
		default:
			m.v.SharedWith, m.v.OwnerPath = owner.sv.Name, owner.v.Path
			users = append(users, m.sv)
			continue
		}
		note(m, first.sv.Name, why+": this one gets its own at "+m.v.Path)
	}
	for _, m := range all {
		if len(users) > 1 && m.v.readOnly && (m.v == owner.v || m.v.SharedWith != "") {
			m.sv.NotCarried = append(m.sv.NotCarried, Note{What: ReadOnlyVolume(source), Why: "every service that uses a shared volume can write to it"})
		}
	}
}

// ReadOnlyVolume names a shared volume that was mounted with :ro, in what does not come over.
func ReadOnlyVolume(source string) string { return "read-only volume " + source }

// keepsItsVolumes says whether a service's volumes are never shared: those of a database and of an S3
// server, also where it stays a plain container.
func keepsItsVolumes(sv *Service) bool {
	_, s3 := s3Images[repository(sv.Image)]
	return sv.Database != "" || IsDatabaseImage(sv.Image) || s3
}

// takesShared says whether a shared volume can be mounted at v's path, beside the service's others.
func (s *Service) takesShared(v *Volume) bool {
	at := path.Clean(v.Path)
	if !path.IsAbs(at) || at == "/" {
		return false
	}
	for i := range s.Volumes {
		other := path.Clean(s.Volumes[i].Path)
		if &s.Volumes[i] != v && (other == at || strings.HasPrefix(at, other+"/") || strings.HasPrefix(other, at+"/")) {
			return false
		}
	}
	return true
}

// KeepOwners gives a shared volume whose service is not in the plan any more to the next one that uses it.
func (p *Plan) KeepOwners() {
	for i := range p.Services {
		for j := range p.Services[i].Volumes {
			v := &p.Services[i].Volumes[j]
			if v.SharedWith == "" || p.has(v.SharedWith, v.OwnerPath) {
				continue
			}
			gone := v.SharedWith
			v.SharedWith, v.OwnerPath = "", ""
			for k := range p.Services {
				for l := range p.Services[k].Volumes {
					if o := &p.Services[k].Volumes[l]; o.SharedWith == gone && o.Source == v.Source {
						o.SharedWith, o.OwnerPath = p.Services[i].Name, v.Path
					}
				}
			}
		}
	}
}

// has says whether a service of the plan has a volume of its own at a path.
func (p *Plan) has(service, at string) bool {
	return slices.ContainsFunc(p.Services, func(sv Service) bool {
		return sv.Name == service && slices.ContainsFunc(sv.Volumes, func(v Volume) bool { return v.Path == at && v.SharedWith == "" })
	})
}

// notKnown is why an x-servera key stays behind: x-servera is where a later Servera says more, and what it
// says may matter, such as who can open an app.
const notKnown = "this Servera does not know it; a newer one may"

// catalogKeys are what a template says in x-servera at the top of its file (stackMeta in internal/server). An
// import has no use for them and loses nothing.
var catalogKeys = []string{"name", "description", "category", "website", "license", "icon", "signIn", "retired"}

func fileNotes(project *types.Project) []string {
	var notes []string
	custom := 0
	for name, n := range project.Networks {
		if name != "default" && !n.External {
			custom++
		}
	}
	if custom > 0 {
		notes = append(notes, "Networks: every service joins the project's one private network, where each is reached by its name.")
	}
	if len(project.Secrets) > 0 || len(project.Configs) > 0 {
		notes = append(notes, "Secrets and configs are files on the host: put their values in variables.")
	}
	x, _ := project.Extensions["x-servera"].(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(x)) {
		switch {
		case k == "extension":
			notes = append(notes, "x-servera.extension: this file is an extension's. Install it under Extensions.")
		case !slices.Contains(catalogKeys, k):
			notes = append(notes, "x-servera."+k+": "+notKnown+".")
		}
	}
	return notes
}
