package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/railwayapp/railpack/core"
	rpapp "github.com/railwayapp/railpack/core/app"
)

// Railpack itself says here how the app starts, so that one that reads a Procfile in another way is noticed.
func TestAppProcfile(t *testing.T) {
	if testing.Short() {
		t.Skip("resolves Node's version like a real build")
	}
	const web, release = "web: node web.js\n", "release: node migrate.js\n"
	startVar := map[string]string{"RAILPACK_START_CMD": "node other.js"}
	for name, tc := range map[string]struct {
		procfile string
		railpack string
		vite     bool
		plain    bool // no language, but files a static site would have
		env      map[string]string
		start    string // the service's start command
		starts   string
		own      bool
		files    bool // a static site
	}{
		"beside web":               {procfile: release + web, starts: "node web.js"},
		"beside a worker":          {procfile: release + "worker: node worker.js\n", starts: "node worker.js"},
		"before another process":   {procfile: release + "clock: node clock.js\n", starts: "node clock.js"},
		"alone":                    {procfile: release, starts: "npm run start"},
		"alone, static site":       {procfile: release, env: map[string]string{"RAILPACK_SPA_OUTPUT_DIR": "dist"}, starts: "caddy run --config /Caddyfile --adapter caddyfile 2>&1", files: true},
		"alone, Vite":              {procfile: release, vite: true, starts: "caddy run --config /Caddyfile --adapter caddyfile 2>&1", files: true},
		"alone, own start command": {procfile: release, start: "node other.js", starts: "node other.js", own: true},
		"alone, own variable":      {procfile: release, env: startVar, starts: "node other.js", own: true},
		"own start command":        {procfile: release + web, start: "node other.js", starts: "node other.js", own: true},
		"own variable":             {procfile: release + web, env: startVar, starts: "node other.js", own: true},
		"railpack.json":            {procfile: release + web, railpack: `{"deploy":{"startCommand":"node other.js"}}`, starts: "node other.js", own: true},
		"alone, railpack.json":     {procfile: release, railpack: `{"deploy":{"startCommand":"node other.js"}}`, starts: "node other.js", own: true},
		"worker in railpack.json":  {procfile: release + web + "worker: node worker.js\n", railpack: `{"deploy":{"startCommand":"node worker.js"}}`, starts: "node worker.js", own: true},
		"web in the settings":      {procfile: release + web, start: "node web.js", starts: "node web.js"},
		"no language, beside web":  {procfile: release + "web: ./server serve\n", plain: true, starts: "./server serve"},
		"no language, alone":       {procfile: release, plain: true, starts: "caddy run --config Caddyfile --adapter caddyfile 2>&1", files: true},
		"static by railpack.json":  {procfile: release, railpack: `{"provider":"staticfile"}`, starts: "caddy run --config Caddyfile --adapter caddyfile 2>&1", files: true},
		"worker in the settings":   {procfile: release + web + "worker: node worker.js\n", start: "node worker.js", starts: "node worker.js", own: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{"package.json": `{"name":"x","scripts":{"start":"node server.js"}}`, "server.js": "", "Procfile": tc.procfile}
			if tc.railpack != "" {
				files["railpack.json"] = tc.railpack
			}
			if tc.plain || tc.railpack == `{"provider":"staticfile"}` {
				files["index.html"] = ""
			}
			if tc.plain {
				delete(files, "package.json")
				delete(files, "server.js")
				files["server"] = ""
			}
			if tc.vite {
				files["package.json"] = `{"name":"x","scripts":{"build":"vite build"},"devDependencies":{"vite":"8"}}`
				files["vite.config.js"] = "export default {}"
			}
			for f, text := range files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			app, err := rpapp.NewApp(dir)
			if err != nil {
				t.Fatal(err)
			}
			p := readAppProcfile(dir)
			restore, err := p.hideRelease()
			if err != nil {
				t.Fatal(err)
			}
			env := map[string]string{}
			for k, v := range tc.env {
				env[k] = v
			}
			res, err := core.GenerateBuildPlan(app, rpapp.NewEnvironment(&env), &core.GenerateBuildPlanOptions{StartCommand: tc.start})
			if err != nil || !res.Success {
				t.Fatalf("railpack: %v %+v", err, res)
			}
			if err := restore(); err != nil {
				t.Fatal(err)
			}
			if text, _ := os.ReadFile(filepath.Join(dir, "Procfile")); string(text) != tc.procfile {
				t.Errorf("the image gets another Procfile: %q", text)
			}
			start := res.Plan.Deploy.StartCmd
			if got := servesFiles(res); got != tc.files {
				t.Errorf("a static site: %t, want %t (%v)", got, tc.files, res.Metadata)
			}
			set, err := startSet(app, rpapp.NewEnvironment(&env), &core.GenerateBuildPlanOptions{StartCommand: tc.start})
			if err != nil {
				t.Fatal(err)
			}
			if own := p.ownStart(set); p.release != "node migrate.js" || start != tc.starts || own != tc.own {
				t.Errorf("release %q, starts with %q (own %t), want %q (own %t)", p.release, start, own, tc.starts, tc.own)
			}
		})
	}
	if p := readAppProcfile(t.TempDir()); p.release != "" {
		t.Errorf("without a Procfile: %+v", p)
	}
}

func TestReleaseLeftOut(t *testing.T) {
	var said []string
	logf := func(_, line string) { said = append(said, line) }
	appProcfile{}.leftOut("for a static site", logf)
	if len(said) != 0 {
		t.Errorf("without a line: %q", said)
	}
	appProcfile{release: "migrate"}.leftOut("for a static site", logf)
	if want := "The release: line of the Procfile is not run for a static site. A pre-deploy command in the service's settings is"; len(said) != 1 || said[0] != want {
		t.Errorf("said %q", said)
	}
}
