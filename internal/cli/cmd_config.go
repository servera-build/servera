package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

// Infrastructure as code: `servera config pull` writes an environment to servera.json,
// `plan` shows what applying the file would change, `apply` makes the changes.
//
// The file is a desired state for the things it mentions. Applying never deletes services or
// volumes, and removes variables, domains and TCP proxies only with --prune, so a partial or
// outdated file cannot destroy data. Variable values are written by pull only with
// --with-variables, because the file usually goes into Git.

type iacDoc struct {
	Schema          string                `json:"$schema,omitempty"`
	Project         string                `json:"project"`
	Environment     string                `json:"environment"`
	SharedVariables map[string]string     `json:"sharedVariables,omitempty"`
	Services        map[string]iacService `json:"services"`
}

type iacService struct {
	Template string `json:"template,omitempty"`
	Version  string `json:"version,omitempty"` // a new Postgres database's major

	Config     map[string]any    `json:"config,omitempty"`
	Variables  map[string]string `json:"variables,omitempty"`
	Domains    []iacDomain       `json:"domains,omitempty"`
	Volumes    []string          `json:"volumes,omitempty"`
	TCPProxies []int             `json:"tcpProxies,omitempty"`
}

type iacDomain struct {
	Hostname  string `json:"hostname,omitempty"`
	Generated bool   `json:"generated,omitempty"`
	Port      int    `json:"port,omitempty"`
}

// liveService is the current state of one service, as needed for planning.
type liveService struct {
	id, name, template string
	config             map[string]any
	variables          map[string]string // raw values
	sealed             map[string]bool   // sealed variables: neither pulled nor changed by a file (ADR 0051)
	domains            []map[string]any
	volumes            []string
	shared             []sharedVolume // those of them that belong to another service
	tcp                []tcpProxy
}

// sharedVolume is another service's volume that a service uses too (ADR 0138).
type sharedVolume struct{ name, path, owner string }

type liveEnv struct {
	tg           *target
	shared       map[string]string
	sharedSealed map[string]bool
	services     map[string]*liveService // by lower-case name
}

func loadLive(ctx context.Context, tg *target, withVars bool) (*liveEnv, error) {
	var canvas struct {
		Services []struct {
			Service Service          `json:"service"`
			Config  map[string]any   `json:"config"`
			Domains []map[string]any `json:"domains"`
			Volumes []map[string]any `json:"volumes"`
		} `json:"services"`
	}
	if err := tg.client.Do(ctx, http.MethodGet, "/projects/"+tg.project.ID+"/canvas"+tg.envQ(), nil, &canvas); err != nil {
		return nil, err
	}
	live := &liveEnv{tg: tg, shared: map[string]string{}, sharedSealed: map[string]bool{}, services: map[string]*liveService{}}
	if withVars {
		var sv struct {
			Variables []struct {
				Key, Value string
				Sealed     bool
			} `json:"variables"`
		}
		if err := tg.client.Do(ctx, http.MethodGet, "/projects/"+tg.project.ID+"/shared-variables"+tg.envQ(), nil, &sv); err != nil {
			return nil, err
		}
		for _, v := range sv.Variables {
			if v.Sealed {
				live.sharedSealed[v.Key] = true
				continue
			}
			live.shared[v.Key] = v.Value
		}
	}
	names := map[string]string{}
	for _, c := range canvas.Services {
		names[c.Service.ID] = c.Service.Name
	}
	for _, c := range canvas.Services {
		ls := &liveService{id: c.Service.ID, name: c.Service.Name, template: c.Service.Template, config: c.Config, domains: c.Domains,
			variables: map[string]string{}, sealed: map[string]bool{}}
		for _, v := range c.Volumes {
			at := fmt.Sprint(v["mountPath"])
			ls.volumes = append(ls.volumes, at)
			if owner, _ := v["serviceId"].(string); owner != "" && owner != c.Service.ID {
				ls.shared = append(ls.shared, sharedVolume{fmt.Sprint(v["name"]), at, names[owner]})
			}
		}
		if err := tg.client.Do(ctx, http.MethodGet, "/services/"+c.Service.ID+"/tcp-proxies"+tg.envQ(), nil, &ls.tcp); err != nil {
			return nil, err
		}
		if withVars {
			var vr variablesResponse
			if err := tg.client.Do(ctx, http.MethodGet, "/services/"+c.Service.ID+"/variables"+tg.envQ(), nil, &vr); err != nil {
				return nil, err
			}
			for _, v := range vr.Variables {
				if v.Sealed {
					ls.sealed[v.Key] = true
					continue
				}
				ls.variables[v.Key] = v.Value
			}
		}
		live.services[strings.ToLower(c.Service.Name)] = ls
	}
	return live, nil
}

// notShared says which volumes a file leaves out, because it cannot say that two services share one.
// Listed as the service's own, it would get an empty one of its own elsewhere.
func (l *liveEnv) notShared() []string {
	var out []string
	for _, s := range l.services {
		for _, v := range s.shared {
			out = append(out, fmt.Sprintf("%s also uses %s's volume %s, at %s. That is not in the file; apply keeps it as it is. In another environment, add it there: servera volume add -s %s --volume %s --mount-path %s",
				s.name, v.owner, v.name, v.path, quoted(s.name), quoted(v.name), quoted(v.path)))
		}
	}
	sort.Strings(out)
	return out
}

func (l *liveEnv) toDoc(withVars bool) iacDoc {
	doc := iacDoc{Project: l.tg.project.Name, Environment: l.tg.env.Name, Services: map[string]iacService{}}
	if withVars && len(l.shared) > 0 {
		doc.SharedVariables = l.shared
	}
	for _, s := range l.services {
		own := slices.DeleteFunc(slices.Clone(s.volumes), func(at string) bool {
			return slices.ContainsFunc(s.shared, func(v sharedVolume) bool { return v.path == at })
		})
		is := iacService{Template: s.template, Config: s.config, Volumes: own}
		if s.template != "" {
			is.Config = map[string]any{}
			for _, k := range []string{"deploy", "backup"} { // the template manages source and build
				if v, ok := s.config[k]; ok {
					is.Config[k] = v
				}
			}
		}
		if withVars && len(s.variables) > 0 {
			is.Variables = s.variables
		}
		for _, d := range s.domains {
			dd := iacDomain{}
			if d["kind"] == "generated" {
				dd.Generated = true
			} else {
				dd.Hostname = fmt.Sprint(d["hostname"])
			}
			if p, ok := d["targetPort"].(float64); ok {
				dd.Port = int(p)
			}
			is.Domains = append(is.Domains, dd)
		}
		for _, p := range s.tcp {
			is.TCPProxies = append(is.TCPProxies, p.ApplicationPort)
		}
		doc.Services[s.name] = is
	}
	return doc
}

// ---- planning ---------------------------------------------------------------------------------

type iacAction struct {
	Service string `json:"service,omitempty"`
	Kind    string `json:"kind"` // create-service, update-config, set-variables, remove-variables, add-domain, …
	Detail  string `json:"detail"`
	apply   func(ctx context.Context) error
	deploy  bool // the service must be redeployed afterwards
	source  bool // and from its source: what it deployed last is not what the file says any more
}

// iacDeploy is a service that is deployed once the actions are done.
type iacDeploy struct {
	Service    string `json:"service"`
	FromSource bool   `json:"fromSource"`
	created    bool
}

// iacPlan is what `config plan --json` prints.
type iacPlan struct {
	Project     string      `json:"project"`
	Environment string      `json:"environment"`
	Actions     []iacAction `json:"actions"`
	Deploys     []iacDeploy `json:"deploys"`
}

// deploysOf is what the actions deploy, each service once and in the plan's order.
func deploysOf(actions []iacAction) []iacDeploy {
	out := []iacDeploy{}
	for _, a := range actions {
		if !a.deploy {
			continue
		}
		i := slices.IndexFunc(out, func(d iacDeploy) bool { return d.Service == a.Service })
		if i < 0 {
			i = len(out)
			out = append(out, iacDeploy{Service: a.Service})
		}
		out[i].created = out[i].created || a.Kind == "create-service"
		out[i].FromSource = out[i].FromSource || a.source
	}
	return out
}

// redeploysOf is what the actions deploy of the services that are there already. A new one is among the
// actions, and without a source it is not deployed.
func redeploysOf(actions []iacAction) []iacDeploy {
	return slices.DeleteFunc(deploysOf(actions), func(d iacDeploy) bool { return d.created })
}

// needsSource says whether changed settings ask for another image or another build. A redeploy repeats the
// source of the deployment before it, so only a deployment from the source brings them. sourceType is what
// the service is made from with the change.
func needsSource(changed []string, sourceType any) bool {
	return slices.ContainsFunc(changed, func(path string) bool {
		section, key, _ := strings.Cut(path, ".")
		key, _, _ = strings.Cut(key, ".")
		switch section {
		case "source":
			// Not what says when it deploys by itself.
			return !slices.Contains([]string{"autoDeploy", "autoUpdate", "waitForCI", "watchPaths"}, key)
		case "build":
			// An image and a function are not built; without a source it is what `servera up` sent. Where
			// it is built makes no other image.
			return key != "buildServer" && (sourceType == "repo" || sourceType == "" || sourceType == nil)
		}
		return false
	})
}

// ownWhenEmpty are the settings where an empty value is not the same as none: left out, they are on or
// have a default.
var ownWhenEmpty = []string{"deploy.pageCheck", "deploy.overlapSeconds", "backup.pitr"}

// unset says whether a value is as good as left out: the server leaves such ones out of the settings it gives.
func unset(path string, v any) bool {
	if list, ok := v.([]any); ok {
		return len(list) == 0
	}
	return v == nil || (v == "" || v == false || v == 0.0) && !slices.Contains(ownWhenEmpty, path)
}

func diffKeys(prefix string, a, b any, out *[]string) {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			diffKeys(p, am[k], bm[k], out)
		}
		return
	}
	if !reflect.DeepEqual(a, b) && !(unset(prefix, a) && unset(prefix, b)) {
		*out = append(*out, prefix)
	}
}

// fileTemplate is the template a file names. Its "redis" is Redis itself, as pull writes it: only where a
// person asks for a database by its name (templateKey) does that mean Valkey.
func fileTemplate(name string) string {
	if strings.EqualFold(name, "redis") {
		return "redis"
	}
	return templateKey(name)
}

// normalize round-trips a value through JSON so maps from the file and the API compare equal.
func normalize(v any) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

// plan is what turns the live environment into the file. What the file asks for and no apply can do is an
// error here, before anything is changed.
func plan(ctx context.Context, live *liveEnv, doc iacDoc, prune bool) ([]iacAction, error) {
	tg := live.tg
	actions := []iacAction{} // never nil: a script reads them
	var never []error
	names := make([]string, 0, len(doc.Services))
	for n := range doc.Services {
		names = append(names, n)
	}
	sort.Strings(names)

	// Shared variables.
	if doc.SharedVariables != nil {
		set, remove := varDiff(live.shared, doc.SharedVariables, live.sharedSealed, prune)
		if len(set) > 0 {
			actions = append(actions, iacAction{Kind: "set-shared-variables", Detail: strings.Join(sortedKeys(set), ", "), apply: func(ctx context.Context) error {
				return tg.client.Do(ctx, http.MethodPatch, "/projects/"+tg.project.ID+"/shared-variables"+tg.envQ(), map[string]any{"set": set}, nil)
			}})
		}
		if len(remove) > 0 {
			actions = append(actions, iacAction{Kind: "remove-shared-variables", Detail: strings.Join(remove, ", "), apply: func(ctx context.Context) error {
				return tg.client.Do(ctx, http.MethodPatch, "/projects/"+tg.project.ID+"/shared-variables"+tg.envQ(), map[string]any{"remove": remove}, nil)
			}})
		}
	}

	for _, name := range names {
		want := doc.Services[name]
		cur, exists := live.services[strings.ToLower(name)]
		svcID := func() string { return live.services[strings.ToLower(name)].id }
		if !exists {
			body := map[string]any{"name": name, "deploy": false}
			detail := "empty service"
			if want.Template != "" {
				body["template"], detail = fileTemplate(want.Template), "template "+want.Template
				if want.Version != "" {
					body["version"], detail = want.Version, detail+" "+want.Version
				}
			} else if src, ok := want.Config["source"].(map[string]any); ok {
				body["source"] = src
				detail = sourceDetail(src)
				if src["type"] == "http" {
					// The server makes no request without its schedule: that one cannot follow with the settings.
					deploy, _ := want.Config["deploy"].(map[string]any)
					body["cronSchedule"] = deploy["cronSchedule"]
				}
			}
			n := name
			actions = append(actions, iacAction{Service: name, Kind: "create-service", Detail: detail, deploy: true, source: true, apply: func(ctx context.Context) error {
				var sv Service
				if err := tg.client.Do(ctx, http.MethodPost, "/projects/"+tg.project.ID+"/services", body, &sv); err != nil {
					return err
				}
				live.services[strings.ToLower(n)] = &liveService{id: sv.ID, name: sv.Name, template: sv.Template, variables: map[string]string{}}
				return nil
			}})
			cur = &liveService{name: name, config: map[string]any{}, variables: map[string]string{}}
			if want.Template != "" && len(want.Volumes) > 0 {
				// The template makes the service with its volume.
				var templates []struct{ Key, MountPath string }
				if err := tg.client.Do(ctx, http.MethodGet, "/templates", nil, &templates); err != nil {
					return nil, err
				}
				for _, t := range templates {
					if t.Key == fileTemplate(want.Template) {
						cur.volumes = []string{t.MountPath}
					}
				}
			}
		}

		// Configuration: the file is a merge patch over the live configuration.
		if len(want.Config) > 0 {
			patch := startsDeploying(cur.config, want.Config)
			merged := normalize(mergeSettings(normalize(cur.config), normalize(patch)))
			var changed []string
			diffKeys("", normalize(cur.config), merged, &changed)
			if !exists || len(changed) > 0 {
				detail := strings.Join(changed, ", ")
				if !exists {
					detail = "initial settings"
				}
				src, _ := merged.(map[string]any)["source"].(map[string]any)
				actions = append(actions, iacAction{Service: name, Kind: "update-config", Detail: detail, deploy: true, source: needsSource(changed, src["type"]), apply: func(ctx context.Context) error {
					_, err := tg.client.changeConfig(ctx, svcID(), tg.envQ(), normalize(patch))
					return err
				}})
			}
		}

		// Variables.
		if want.Variables != nil {
			set, remove := varDiff(cur.variables, want.Variables, cur.sealed, prune)
			if len(set) > 0 {
				actions = append(actions, iacAction{Service: name, Kind: "set-variables", Detail: strings.Join(sortedKeys(set), ", "), deploy: true, apply: func(ctx context.Context) error {
					return tg.client.Do(ctx, http.MethodPatch, "/services/"+svcID()+"/variables"+tg.envQ(), map[string]any{"set": set}, nil)
				}})
			}
			if len(remove) > 0 {
				actions = append(actions, iacAction{Service: name, Kind: "remove-variables", Detail: strings.Join(remove, ", "), deploy: true, apply: func(ctx context.Context) error {
					return tg.client.Do(ctx, http.MethodPatch, "/services/"+svcID()+"/variables"+tg.envQ(), map[string]any{"remove": remove}, nil)
				}})
			}
		}

		// Domains.
		hasGenerated := false
		liveHosts := map[string]string{}
		for _, d := range cur.domains {
			if d["kind"] == "generated" {
				hasGenerated = true
			} else {
				liveHosts[strings.ToLower(fmt.Sprint(d["hostname"]))] = fmt.Sprint(d["id"])
			}
		}
		wantHosts := map[string]bool{}
		for _, d := range want.Domains {
			body := map[string]any{}
			if d.Port > 0 {
				body["targetPort"] = d.Port
			}
			switch {
			case d.Generated && !hasGenerated:
				actions = append(actions, iacAction{Service: name, Kind: "add-domain", Detail: "generated domain", apply: func(ctx context.Context) error {
					return tg.client.Do(ctx, http.MethodPost, "/services/"+svcID()+"/domains"+tg.envQ(), body, nil)
				}})
			case d.Hostname != "":
				h := strings.ToLower(d.Hostname)
				wantHosts[h] = true
				if _, ok := liveHosts[h]; !ok {
					body["hostname"] = h
					actions = append(actions, iacAction{Service: name, Kind: "add-domain", Detail: h, apply: func(ctx context.Context) error {
						return tg.client.Do(ctx, http.MethodPost, "/services/"+svcID()+"/domains"+tg.envQ(), body, nil)
					}})
				}
			}
		}
		if prune && want.Domains != nil {
			for h, id := range liveHosts {
				if !wantHosts[h] {
					id := id
					actions = append(actions, iacAction{Service: name, Kind: "remove-domain", Detail: h, apply: func(ctx context.Context) error {
						return tg.client.Do(ctx, http.MethodDelete, "/domains/"+id, nil, nil)
					}})
				}
			}
		}

		// Volumes are only ever added, and only to a service without one.
		var missing []string
		for _, mnt := range want.Volumes {
			if !slices.Contains(cur.volumes, mnt) && !slices.Contains(missing, mnt) {
				missing = append(missing, mnt)
			}
		}
		switch {
		case len(missing) == 0:
		case len(cur.volumes) > 0:
			never = append(never, fmt.Errorf("%s: its volume is at %s, and apply neither moves it nor adds another: take %s out of its volumes", name, strings.Join(cur.volumes, ", "), strings.Join(missing, ", ")))
		case len(missing) > 1:
			never = append(never, fmt.Errorf("%s: apply gives a service one volume, and the file lists %s: keep one of them", name, strings.Join(missing, ", ")))
		default:
			actions = append(actions, iacAction{Service: name, Kind: "add-volume", Detail: missing[0], deploy: true, apply: func(ctx context.Context) error {
				return tg.client.Do(ctx, http.MethodPost, "/services/"+svcID()+"/volumes"+tg.envQ(), map[string]string{"mountPath": missing[0]}, nil)
			}})
		}

		// TCP proxies.
		livePorts := map[int]string{}
		for _, p := range cur.tcp {
			livePorts[p.ApplicationPort] = p.ID
		}
		wantPorts := map[int]bool{}
		for _, port := range want.TCPProxies {
			wantPorts[port] = true
			if _, ok := livePorts[port]; !ok {
				p := port
				actions = append(actions, iacAction{Service: name, Kind: "add-tcp-proxy", Detail: fmt.Sprintf("port %d", p), apply: func(ctx context.Context) error {
					return tg.client.Do(ctx, http.MethodPost, "/services/"+svcID()+"/tcp-proxies"+tg.envQ(), map[string]int{"applicationPort": p}, nil)
				}})
			}
		}
		if prune && want.TCPProxies != nil {
			for port, id := range livePorts {
				if !wantPorts[port] {
					id := id
					actions = append(actions, iacAction{Service: name, Kind: "remove-tcp-proxy", Detail: fmt.Sprintf("port %d", port), apply: func(ctx context.Context) error {
						return tg.client.Do(ctx, http.MethodDelete, "/tcp-proxies/"+id, nil, nil)
					}})
				}
			}
		}
	}
	return actions, errors.Join(never...)
}

// startsDeploying is the file's settings, with automatic deploys on where they give a service its repository
// and do not say. The server turns them on only for a service it creates with one.
func startsDeploying(live, file map[string]any) any {
	src, ok := file["source"].(map[string]any)
	if _, said := src["autoDeploy"]; !ok || said {
		return file
	}
	was, _ := live["source"].(map[string]any)
	is, _ := mergePatch(normalize(was), normalize(src)).(map[string]any)
	if fromRepo(was) || !fromRepo(is) {
		return file
	}
	return mergePatch(normalize(file), normalize(map[string]any{"source": map[string]any{"autoDeploy": true}}))
}

// fromRepo says whether a source follows a repository, as a function's can too (model.SourceConfig.FromRepo).
func fromRepo(src map[string]any) bool {
	repo, _ := src["repo"].(string)
	return src["type"] == "repo" || src["type"] == "code" && repo != ""
}

// sourceDetail is what a plan says a new service comes from.
func sourceDetail(src map[string]any) string {
	from, _ := src["repo"].(string)
	if from == "" {
		from, _ = src["image"].(string)
	}
	if req, ok := src["request"].(map[string]any); ok && src["type"] == "http" {
		address, _ := req["url"].(string)
		return "request to " + openURL(address) // a plan is often printed in a CI log
	}
	return strings.TrimSpace(fmt.Sprintf("%v source %s", src["type"], from))
}

// varDiff is what turns cur into want. A sealed variable is left as it is either way: its value
// cannot be read to compare, and a file must not undo it (ADR 0051); it is set in the dashboard.
func varDiff(cur, want map[string]string, sealed map[string]bool, prune bool) (map[string]string, []string) {
	set := map[string]string{}
	for k, v := range want {
		if sealed[k] {
			continue
		}
		if old, ok := cur[k]; !ok || old != v {
			set[k] = v
		}
	}
	var remove []string
	if prune {
		for k := range cur {
			if _, ok := want[k]; !ok {
				remove = append(remove, k)
			}
		}
		sort.Strings(remove)
	}
	return set, remove
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- commands ---------------------------------------------------------------------------------

// defaultConfigFile prefers servera.ts over servera.json in the current directory.
func defaultConfigFile() string {
	if _, err := os.Stat("servera.ts"); err == nil {
		return "servera.ts"
	}
	return "servera.json"
}

// envNameFor is the environment a servera.ts is evaluated for: the flag, else the
// directory's link, else production.
func envNameFor(t targetFlags) string {
	if t.environment != "" {
		return t.environment
	}
	if cfg, err := LoadConfig(); err == nil {
		wd, _ := os.Getwd()
		if l, _, ok := cfg.LinkFor(wd); ok && l.EnvironmentName != "" {
			return l.EnvironmentName
		}
	}
	return "production"
}

func readDoc(file string, t targetFlags) (iacDoc, error) {
	if strings.HasSuffix(file, ".ts") {
		return evalServeraTS(file, envNameFor(t))
	}
	var doc iacDoc
	raw, err := os.ReadFile(file)
	if err != nil {
		return doc, err
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return doc, fmt.Errorf("%s: %w", file, err)
	}
	var all any
	_ = json.Unmarshal(raw, &all)
	if unknown := unknownIn(all, reflect.TypeFor[iacDoc](), ""); unknown != "" {
		return doc, fmt.Errorf("%s: %s", file, unknown)
	}
	if doc.Services == nil {
		doc.Services = map[string]iacService{}
	}
	return doc, nil
}

func configTarget(ctx context.Context, t targetFlags, doc *iacDoc) (*target, error) {
	if doc != nil {
		if t.project == "" {
			t.project = doc.Project
		}
		if t.environment == "" {
			t.environment = doc.Environment
		}
	}
	return resolve(ctx, t, false)
}

func printPlan(actions []iacAction, live *liveEnv, doc iacDoc) {
	if len(actions) == 0 {
		fmt.Println(green("No changes. The environment matches the file."))
	}
	for _, a := range actions {
		sym := yell("~")
		switch {
		case strings.HasPrefix(a.Kind, "create") || strings.HasPrefix(a.Kind, "add") || strings.HasPrefix(a.Kind, "set"):
			sym = green("+")
		case strings.HasPrefix(a.Kind, "remove"):
			sym = red("-")
		}
		if strings.HasPrefix(a.Kind, "update") || a.Kind == "set-variables" || a.Kind == "set-shared-variables" {
			sym = yell("~")
		}
		svc := a.Service
		if svc == "" {
			svc = "(shared)"
		}
		fmt.Printf("%s %-14s %-22s %s\n", sym, svc, a.Kind, dim(a.Detail))
	}
	for _, s := range live.services {
		if _, ok := doc.Services[s.name]; !ok {
			found := false
			for n := range doc.Services {
				found = found || strings.EqualFold(n, s.name)
			}
			if !found {
				fmt.Printf("%s %-14s %s\n", dim("="), s.name, dim("not in the file (kept; apply never deletes services)"))
			}
		}
	}
}

// printDeploys says how an apply deploys the services that are there already.
func printDeploys(actions []iacAction) {
	for _, d := range redeploysOf(actions) {
		how := "redeployed with its current code"
		if d.FromSource {
			how = "deployed from its source"
		}
		fmt.Printf("%s %-14s %s\n", cyan("↻"), d.Service, dim(how))
	}
}

func configCmd() *cobra.Command {
	var t targetFlags
	var file string
	var withVars, prune, yes, noDeploy, asJSON, typesOnly bool
	var format string
	c := &cobra.Command{Use: "config", Short: "Infrastructure as code: servera.ts or servera.json (init, pull, plan, apply)"}
	pull := &cobra.Command{Use: "pull", Short: "Write the environment's services and settings to servera.json (or servera.ts)", RunE: func(cmd *cobra.Command, _ []string) error {
		tg, err := configTarget(cmd.Context(), t, nil)
		if err != nil {
			return err
		}
		live, err := loadLive(cmd.Context(), tg, withVars)
		if err != nil {
			return err
		}
		if file == "" {
			file = "servera.json"
			if format == "ts" {
				file = "servera.ts"
			}
		}
		if format == "" && strings.HasSuffix(file, ".ts") {
			format = "ts"
		}
		doc := live.toDoc(withVars)
		written := len(doc.Services)
		raw, _ := json.MarshalIndent(doc, "", "  ")
		if format == "ts" {
			raw = []byte(strings.TrimSuffix(generateServeraTS(doc, live.notShared()), "\n"))
			for _, s := range doc.Services {
				if notInTS(s) != "" {
					written--
				}
			}
		}
		for _, note := range live.notShared() {
			fmt.Fprintln(os.Stderr, yell(note))
		}
		if file == "-" {
			fmt.Println(string(raw))
			return nil
		}
		if err := os.WriteFile(file, append(raw, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Printf("Wrote %s (%d services)\n", file, written)
		if withVars {
			fmt.Fprintln(os.Stderr, yell("The file contains variable values; do not commit secrets."))
		}
		return nil
	}}
	pull.Flags().BoolVar(&withVars, "with-variables", false, "Include raw variable values (may contain secrets)")
	pull.Flags().StringVar(&format, "format", "", "json or ts (default: from the file name)")
	init := &cobra.Command{Use: "init", Short: "Create servera.ts (from the linked environment, if any) and its type definitions", RunE: func(cmd *cobra.Command, _ []string) error {
		if err := os.WriteFile("servera-env.d.ts", []byte(sdkTypes), 0o644); err != nil {
			return err
		}
		fmt.Println("Wrote servera-env.d.ts (types for editors)")
		if typesOnly {
			return nil
		}
		if _, err := os.Stat("servera.ts"); err == nil {
			return errors.New("servera.ts already exists; use `servera config pull --format ts -f other.ts` to compare")
		}
		src := starterServeraTS
		if tg, err := configTarget(cmd.Context(), t, nil); err == nil {
			if live, err := loadLive(cmd.Context(), tg, false); err == nil && len(live.services) > 0 {
				src = generateServeraTS(live.toDoc(false), live.notShared())
			}
		}
		if err := os.WriteFile("servera.ts", []byte(src), 0o644); err != nil {
			return err
		}
		fmt.Println("Wrote servera.ts. Next: servera config plan")
		return nil
	}}
	init.Flags().BoolVar(&typesOnly, "types-only", false, "Only (re)write servera-env.d.ts")
	addTargetFlags(init, &t, false)
	planCmd := &cobra.Command{Use: "plan", Short: "Show what `config apply` would change", RunE: func(cmd *cobra.Command, _ []string) error {
		if file == "" {
			file = defaultConfigFile()
		}
		doc, err := readDoc(file, t)
		if err != nil {
			return err
		}
		tg, err := configTarget(cmd.Context(), t, &doc)
		if err != nil {
			return err
		}
		live, err := loadLive(cmd.Context(), tg, true)
		if err != nil {
			return err
		}
		actions, err := plan(cmd.Context(), live, doc, prune)
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(iacPlan{Project: tg.project.Name, Environment: tg.env.Name, Actions: actions, Deploys: redeploysOf(actions)})
		}
		fmt.Printf("Plan for %s/%s from %s:\n", bold(tg.project.Name), tg.env.Name, file)
		printPlan(actions, live, doc)
		printDeploys(actions)
		return nil
	}}
	apply := &cobra.Command{Use: "apply", Short: "Apply servera.json to the environment", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx := cmd.Context()
		if file == "" {
			file = defaultConfigFile()
		}
		doc, err := readDoc(file, t)
		if err != nil {
			return err
		}
		tg, err := configTarget(ctx, t, &doc)
		if err != nil {
			return err
		}
		live, err := loadLive(ctx, tg, true)
		if err != nil {
			return err
		}
		actions, err := plan(ctx, live, doc, prune)
		if err != nil {
			return err
		}
		fmt.Printf("Applying %s to %s/%s:\n", file, bold(tg.project.Name), tg.env.Name)
		printPlan(actions, live, doc)
		if len(actions) == 0 {
			return nil
		}
		if !noDeploy {
			printDeploys(actions)
		}
		if err := confirm(fmt.Sprintf("Apply %d change(s)?", len(actions)), yes); err != nil {
			return err
		}
		for _, a := range actions {
			if err := a.apply(ctx); err != nil {
				return fmt.Errorf("%s %s (%s): %w", a.Kind, a.Service, a.Detail, err)
			}
			fmt.Printf("%s %s %s\n", green("✔"), a.Kind, a.Service)
		}
		if noDeploy {
			return nil
		}
		for _, deploy := range deploysOf(actions) {
			name := deploy.Service
			ls := live.services[strings.ToLower(name)]
			st := &target{cfg: tg.cfg, client: tg.client, project: tg.project, env: tg.env, service: &CanvasService{Service: Service{ID: ls.id, Name: ls.name}}}
			var d *Deployment
			if !deploy.FromSource {
				if d, err = redeployLatest(ctx, st); err != nil {
					return fmt.Errorf("redeploy %s: %w", name, err)
				}
			}
			if d == nil {
				// Never deployed, or another image or build: deploy from its source, if it has one.
				var nd Deployment
				if err := tg.client.Do(ctx, http.MethodPost, "/services/"+ls.id+"/deployments"+tg.envQ(), nil, &nd); err != nil {
					var ae *APIError
					var now struct{ Source struct{ Type string } }
					if errors.As(err, &ae) && ae.Status == http.StatusUnprocessableEntity &&
						tg.client.Do(ctx, http.MethodGet, "/services/"+ls.id+"/config"+tg.envQ(), nil, &now) == nil && now.Source.Type == "" {
						fmt.Printf("%s %s has no source yet; deploy it with `servera up`\n", dim("·"), name)
						continue
					}
					return fmt.Errorf("deploy %s: %w", name, err)
				}
			}
			fmt.Printf("%s deploying %s\n", cyan("↻"), name)
		}
		return nil
	}}
	apply.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	apply.Flags().BoolVar(&noDeploy, "no-deploy", false, "Change settings only; deploy later")
	planCmd.Flags().BoolVar(&asJSON, "json", false, "Output the plan as JSON")
	for _, sc := range []*cobra.Command{planCmd, apply} {
		sc.Flags().BoolVar(&prune, "prune", false, "Also remove variables, domains and TCP proxies that are not in the file (never services or volumes)")
	}
	for _, sc := range []*cobra.Command{pull, planCmd, apply} {
		addTargetFlags(sc, &t, false)
		sc.Flags().StringVarP(&file, "file", "f", "", "servera.ts or servera.json (default: whichever exists, servera.ts first; - for stdout with pull)")
	}
	c.AddCommand(init, pull, planCmd, apply)
	return c
}

const starterServeraTS = `// Servera configuration: servera config plan / servera config apply
// Docs: docs/guides/config-as-code.md. Types: servera-env.d.ts.
import { defineConfig, postgres, service } from "servera/config";

export default defineConfig(({ environment }) => {
  const db = postgres();
  const web = service("web", {
    source: { repo: "owner/repo", branch: "main" },
    deploy: { replicas: environment === "production" ? 2 : 1, healthcheckPath: "/" },
    variables: { DATABASE_URL: db.ref("DATABASE_URL") },
    domains: ["generated"],
  });

  return {
    project: "my-project",
    services: [db, web],
  };
});
`
