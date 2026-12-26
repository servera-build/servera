package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/railwayapp/railpack/core"
	rpapp "github.com/railwayapp/railpack/core/app"
	"github.com/railwayapp/railpack/core/logger"
	"github.com/railwayapp/railpack/core/providers/node"
	"github.com/railwayapp/railpack/core/providers/staticfile"

	"github.com/servera-build/servera/internal/model"
)

// appProcfile is the Procfile of an app that Railpack builds.
type appProcfile struct {
	path, text string
	release    string               // the command of its release: line
	processes  []model.ProcfileLine // the other lines
}

func readAppProcfile(appDir string) appProcfile {
	p := appProcfile{path: filepath.Join(appDir, "Procfile")}
	text, err := os.ReadFile(p.path)
	if err != nil {
		return appProcfile{}
	}
	p.text = string(text)
	for _, l := range model.ReadProcfile(p.text) {
		if l.Name == "release" {
			p.release = l.Command
		} else {
			p.processes = append(p.processes, l)
		}
	}
	return p
}

// hideRelease takes the release: line out of the file while Railpack plans the build: where there is no
// web: and no worker:, Railpack starts the app with the first line, whatever it is. restore puts the file
// back, as the image gets it.
func (p appProcfile) hideRelease() (restore func() error, err error) {
	if p.release == "" {
		return func() error { return nil }, nil
	}
	var rest strings.Builder
	for _, l := range p.processes {
		rest.WriteString(l.Name + ": " + l.Command + "\n")
	}
	return func() error { return os.WriteFile(p.path, []byte(p.text), 0o644) }, os.WriteFile(p.path, []byte(rest.String()), 0o644)
}

// leftOut tells of a release: line that is not run where the Procfile does not count.
func (p appProcfile) leftOut(where string, logf LogFunc) {
	if p.release != "" {
		logf("system", "The release: line of the Procfile is not run "+where+". A pre-deploy command in the service's settings is")
	}
}

// ownStart says whether something else than the Procfile decides how the app starts: the service's start
// command, its variables or a railpack.json. set is what they say together. A start command that is the
// web: line is no other: a dropped folder has it in its settings.
func (p appProcfile) ownStart(set string) bool {
	return set != "" && !slices.Contains(p.processes, model.ProcfileLine{Name: "web", Command: set})
}

// startSet is the start command Railpack was given, in whichever way.
func startSet(app *rpapp.App, env *rpapp.Environment, opts *core.GenerateBuildPlanOptions) (string, error) {
	cfg, err := core.GetConfig(app, env, opts, logger.NewLogger())
	if err != nil || cfg.Deploy == nil {
		return "", err
	}
	return cfg.Deploy.StartCmd, nil
}

// servesFiles says whether the image is Railpack's web server with the files of a static site: it has nothing
// a command of the app's could run with. What was detected does not say it: a web: line or a railpack.json
// can make something else of the app.
func servesFiles(res *core.BuildResult) bool {
	start := res.Plan.Deploy.StartCmd
	return slices.ContainsFunc([]string{staticfile.CaddyfilePath, node.DefaultCaddyfilePath}, func(file string) bool {
		return strings.HasPrefix(start, "caddy run --config "+file+" --adapter caddyfile")
	})
}
