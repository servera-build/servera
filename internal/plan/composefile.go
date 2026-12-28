package plan

import (
	"context"
	"path"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/model"
)

var composeNames = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

var composeBuilds = regexp.MustCompile(`(?m)^\s+["']?build["']?:`)

// composeFile is the path of a folder's Compose file, "" for none.
func composeFile(t *Tree, dir string) string {
	if f := t.First(dir, composeNames...); f != "" {
		return join(dir, f)
	}
	return ""
}

// compose makes the plan from a Compose file, when the file is how the project runs: a service in it
// is built from the folder, or there is nothing else here to run. A file that only starts the
// databases of an app on the developer's computer is a hint, not the plan.
func (p *Plan) compose(t *Tree, root string, o Options) bool {
	file := composeFile(t, root)
	if file == "" {
		return false
	}
	builds := composeBuilds.MatchString(t.Text(file))
	if !builds && len((&Plan{Name: p.Name}).find(t, root)) > 0 {
		return false
	}
	opts := o.Compose
	if opts.Slug == nil {
		opts.Slug = model.Slugify
	}
	c, err := compose.Parse(context.Background(), []byte(t.Text(file)), nil, opts)
	if err != nil {
		if !builds && len((&Plan{Name: p.Name}).find(t, root)) > 0 {
			return false
		}
		p.unclear(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
		p.Compose = file
		return true
	}
	p.Kind, p.Compose = KindCompose, file
	p.fromCompose(c, t, root)
	p.envFiles(t, root, c)
	return true
}

// CodeMounts are the directories a Compose file lays over what it builds, so that a change of the
// code shows at once: by service, their paths in the container. The image has that code itself, and
// a volume there would hide it.
func (p *Plan) CodeMounts() map[string][]string { return p.code }

// codeMounts finds them for one service, and the empty volumes that hide installed packages below.
func codeMounts(t *Tree, root string, s compose.Service) (out []string) {
	if s.Build == nil {
		return nil
	}
	for _, v := range s.Volumes {
		dir := path.Join(root, v.Source)
		if dir == "." {
			dir = ""
		}
		switch {
		case v.Bind && !strings.HasPrefix(v.Source, "/") && !strings.HasPrefix(v.Source, "..") && (dir == root || within(path.Join(root, s.Build.Context), dir) || t.HasDir(dir) && hasCode(t, dir)):
			out = append(out, v.Path)
		case v.Source == "" && FolderLeft(path.Base(v.Path)) != "":
			out = append(out, v.Path)
		}
	}
	return out
}

// within reports whether dir lies in parent or is it.
func within(dir, parent string) bool {
	if dir == "." {
		dir = ""
	}
	return dir == parent || parent == "" || strings.HasPrefix(dir, parent+"/")
}

func hasCode(t *Tree, dir string) bool {
	return slices.ContainsFunc(t.Under(dir), func(f string) bool { return sourceExts[path.Ext(f)] })
}

// lost are the lines of a Compose file that matter to whoever only wants the app to run, of all
// that Servera does not carry.
var lost = regexp.MustCompile(`^(?:the Docker socket|file |privileged|devices|secrets and configs|(?:read-only )?volume |extends: |pre_start|x-servera\.)`)

func composeNotes(s compose.Service) (out []string) {
	for _, n := range s.NotCarried {
		what, isFile := strings.CutPrefix(n.What, "file ")
		volume, readOnly := strings.CutPrefix(n.What, compose.ReadOnlyVolume(""))
		switch {
		case !lost.MatchString(n.What):
		case readOnly:
			out = append(out, s.Name+" can write to the volume "+volume+", which the Compose file only lets it read: "+n.Why+".")
		case isFile && s.Managed && matches([]string{"*.sql", "*.sh", "*.js"}, what):
			out = append(out, strings.TrimPrefix(what, "./")+" is not run in "+s.Name+". Run it there once, when it is online.")
		case isFile && s.Managed:
			out = append(out, strings.TrimPrefix(what, "./")+" is not used by "+s.Name+".")
		default:
			out = append(out, s.Name+" does without "+n.What+": "+n.Why+".")
		}
	}
	if s.Build != nil && forWriting.MatchString(s.StartCommand) {
		out = append(out, "The Compose file starts "+s.Name+" with "+strings.TrimPrefix(s.StartCommand, "exec ")+", which is made for writing it, not for serving it.")
	}
	return out
}

var forWriting = regexp.MustCompile(`\b(?:run dev|yarn dev|pnpm dev|nodemon|--reload|runserver|vite(?: --host\S*)?$|next dev|ng serve)\b`)

// fromCompose fills the plan with what a Compose file becomes.
func (p *Plan) fromCompose(c *compose.Plan, t *Tree, root string) {
	p.Apps, p.Databases, p.Variables, p.code = []App{}, []Database{}, []Variable{}, map[string][]string{}
	names := map[string]string{}
	for _, s := range c.Services {
		if s.Managed && s.Database != "" {
			name := databaseNames[s.Database]
			if name == "" {
				name = s.Name
			}
			p.Databases = append(p.Databases, Database{Kind: s.Database, Name: name, Version: s.Version, Apps: []string{}})
			names[s.Name] = name
			continue
		}
		name := s.Name
		if s.Title != "" {
			name = s.Title
		}
		a := App{Name: name, Stack: "Image", Image: s.Image, Port: s.Port, Start: s.StartCommand, Answers: s.Public == "domain", dev: s.Port}
		if s.Build != nil {
			dir := path.Join(root, s.Build.Context)
			if dir == "." {
				dir = ""
			}
			a.Stack, a.Builder, a.Dir, a.RootDir, a.Dockerfile = "Dockerfile", "dockerfile", dir, dir, s.Build.Dockerfile
			if dir != "" && !t.HasDir(dir) {
				p.note(file(p.Compose) + " builds " + s.Name + " from " + s.Build.Context + ", which is not in this folder.")
			}
		}
		code := codeMounts(t, root, s)
		if len(code) > 0 {
			p.code[s.Name] = code
		}
		for _, v := range s.Volumes {
			if a.Volume == "" && !slices.Contains(code, v.Path) {
				a.Volume = v.Path
			}
		}
		p.Apps = append(p.Apps, a)
	}
	for _, s := range c.Services {
		for _, n := range composeNotes(s) {
			p.note(n)
		}
		for _, u := range s.Uses {
			for i := range p.Databases {
				if d := &p.Databases[i]; names[u] == d.Name && !slices.Contains(d.Apps, s.Name) && names[s.Name] == "" {
					d.Apps = append(d.Apps, s.Name)
				}
			}
		}
	}
	for _, n := range c.Notes {
		if lost.MatchString(n) {
			p.note(n)
		}
	}
	for _, v := range c.Variables {
		if given.MatchString(v.Name) {
			continue
		}
		out := Variable{Name: v.Name, Apps: v.UsedBy, Secret: v.Secret || hides(v.Name), File: p.Compose, From: FromFolder, Value: v.Default}
		// Beside one of the apps, a variable may be the address of the one that uses it.
		d, _, ok := Variable{}, "", false
		if len(p.Apps) > 0 {
			me := max(0, slices.IndexFunc(p.Apps, func(a App) bool { return slices.Contains(v.UsedBy, a.Name) }))
			d, _, ok = decide(envLine{Key: v.Name, Value: v.Default}, me, p.Apps, "")
		}
		switch {
		case ok && d.From == FromAddress && !strings.Contains(d.Value, "{wsurl}"):
			out.From, out.Of, out.Value, out.Secret = FromAddress, d.Of, d.Value, false
		case v.Required && v.Default == "":
			switch {
			case ok && d.From == FromSecret:
				out.From, out.Value = FromSecret, "hex:32"
			case !provider.MatchString(v.Name) && strings.Contains(strings.ToLower(v.Name), "passw"):
				out.From, out.Value = FromSecret, "hex:16" // the password of a database made here
			default:
				out.From, out.Value = FromPerson, ""
			}
		}
		p.Variables = append(p.Variables, out)
	}
	slices.SortStableFunc(p.Variables, func(a, b Variable) int { return rank(a) - rank(b) })
}

// envFiles reads the env_file lines of a Compose file: the import leaves those files out, but here
// they are in the folder, by name if not by value.
func (p *Plan) envFiles(t *Tree, root string, c *compose.Plan) {
	var raw struct {
		Services map[string]struct {
			EnvFile any `yaml:"env_file"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal([]byte(t.Text(p.Compose)), &raw) != nil {
		return
	}
	for _, s := range c.Services {
		var files []string
		switch v := raw.Services[s.Name].EnvFile.(type) {
		case string:
			files = []string{v}
		case []any:
			for _, e := range v {
				switch e := e.(type) {
				case string:
					files = append(files, e)
				case map[string]any:
					if f, ok := e["path"].(string); ok {
						files = append(files, f)
					}
				}
			}
		}
		if len(files) == 0 || s.Managed {
			continue
		}
		i := slices.IndexFunc(p.Apps, func(a App) bool { return a.Name == s.Name || a.Name == s.Title && s.Title != "" })
		if i < 0 {
			continue
		}
		generic := ""
		for _, d := range p.Databases {
			if d.Kind != Redis && generic == "" {
				generic = d.Kind
			}
		}
		for _, f := range files {
			for _, l := range written(t, dirOf(path.Join(root, f))) {
				if _, set := s.Variables[l.Key]; set || l.Off {
					continue
				}
				v, kind, ok := p.settle(l, i, generic)
				if !ok {
					continue
				}
				if v.From == FromDatabase {
					at := slices.IndexFunc(p.Databases, func(d Database) bool { return d.Kind == kind || databaseNames[d.Kind] == databaseNames[kind] })
					if at < 0 {
						continue // a database the file does not have: not ours to add
					}
					d := &p.Databases[at]
					if v.Of = d.Name; !slices.Contains(d.Apps, p.Apps[i].Name) {
						d.Apps = append(d.Apps, p.Apps[i].Name)
					}
				}
				p.add(v, p.Apps[i].Name)
			}
		}
	}
	slices.SortStableFunc(p.Variables, func(a, b Variable) int { return rank(a) - rank(b) })
}

func file(p string) string { return path.Base(p) }
