package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// The release: line of a Procfile runs before the version it came with, and with that version only.
func TestReleaseLineOfAProcfile(t *testing.T) {
	f := newBuildServerFixture(t)
	var built protocol.BuildResult
	var ran []string
	exit := 0
	fakeAgent(t, f.s, f.home, func(kind string, payload json.RawMessage) (any, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch kind {
		case protocol.RequestBuild:
			var req protocol.BuildRequest
			_ = json.Unmarshal(payload, &req)
			res := built
			res.Image, res.OwnStart = req.Image, req.StartCommand != ""
			return res, nil
		case protocol.RequestExec:
			var req protocol.ExecRequest
			_ = json.Unmarshal(payload, &req)
			ran = append(ran, strings.Join(req.Command, " "))
			return protocol.ExecResult{ExitCode: exit}, nil
		}
		return struct{}{}, nil
	})
	var source model.SourceConfig
	deploy := func(src DeploymentSource, change func(*model.DeployConfig)) (Deployment, string) {
		t.Helper()
		// With a schedule it is active once its image and its pre-deploy command are through.
		cfg := model.ServiceConfig{Source: source, Deploy: model.DeployConfig{CronSchedule: "0 0 1 1 *"}}
		if change != nil {
			change(&cfg.Deploy)
		}
		dep := Deployment{ServiceID: f.app.ID, EnvironmentID: f.env.ID, Trigger: "manual", Config: cfg, Source: src}
		if err := f.store.CreateDeployment(context.Background(), &dep); err != nil {
			t.Fatal(err)
		}
		if err := f.store.SetDeploymentStatus(t.Context(), dep.ID, StatusBuilding, ""); err != nil {
			t.Fatal(err)
		}
		f.set(func() { ran = nil })
		dep = f.run(t, f.now(t, dep))
		f.mu.Lock()
		defer f.mu.Unlock()
		return dep, strings.Join(ran, ", ")
	}
	upload := func() DeploymentSource { return DeploymentSource{Upload: ids.New().String(), Message: "v"} }

	built.Release = "migrate one"
	first, commands := deploy(upload(), nil)
	if first.Status != StatusActive || commands != "migrate one" || first.Source.Release != "migrate one" {
		t.Fatalf("%s (%s), ran %q, kept %q", first.Status, first.StatusDetail, commands, first.Source.Release)
	}
	if log := f.log(t, first); !strings.Contains(log, "Running pre-deploy command from the Procfile: migrate one") {
		t.Errorf("log:\n%s", log)
	}

	// From a repository, whose source is written anew once it is built.
	source = model.SourceConfig{Type: model.SourceRepo, Repo: "https://git.example.com/shop/api"}
	built.Commit, built.AuthorEmail = strings.Repeat("a", 40), "1+ada@users.noreply.github.com"
	if dep, commands := deploy(DeploymentSource{}, nil); commands != "migrate one" || dep.Source.Release != "migrate one" || dep.Source.Commit != built.Commit {
		t.Errorf("from a repository: %s (%s), ran %q, kept %+v", dep.Status, dep.StatusDetail, commands, dep.Source)
	}
	source = model.SourceConfig{}

	built.Release = "migrate two"
	if dep, commands := deploy(upload(), func(d *model.DeployConfig) { d.PreDeployCommand = "my own" }); commands != "my own" || !strings.Contains(f.log(t, dep), "Running pre-deploy command: my own") {
		t.Errorf("with a command of its own it ran %q; log:\n%s", commands, f.log(t, dep))
	}
	// A worker made from the same source.
	if dep, commands := deploy(upload(), func(d *model.DeployConfig) { d.StartCommand = "work" }); dep.Status != StatusActive || commands != "" || dep.Source.Release != "" ||
		!strings.Contains(f.log(t, dep), "The release: line of the Procfile is not run") {
		t.Errorf("with a start command of its own: %s, ran %q, kept %q; log:\n%s", dep.Status, commands, dep.Source.Release, f.log(t, dep))
	}
	if dep, commands := deploy(upload(), func(d *model.DeployConfig) { d.StartCommand, d.PreDeployCommand = "work", "my own" }); commands != "my own" || strings.Contains(f.log(t, dep), "Procfile") {
		t.Errorf("with both of its own it ran %q; log:\n%s", commands, f.log(t, dep))
	}
	// railway.json in the source is the service's own word too.
	built.CodeConfig = &model.CodeConfig{File: "railway.json"}
	built.CodeConfig.Deploy.PreDeployCommand = "of the file"
	if _, commands := deploy(upload(), nil); commands != "of the file" {
		t.Errorf("with railway.json it ran %q", commands)
	}
	built.CodeConfig = nil

	// The first version's image again: nothing is built, and its own line runs.
	if again, commands := deploy(sameImageSource(first), nil); again.Image != first.Image || commands != "migrate one" || again.Source.Release != "migrate one" {
		t.Errorf("the same image again: %s, ran %q, kept %q", again.Image, commands, again.Source.Release)
	}

	// An agent from before this sends no line, whatever the version that is repeated had.
	built.Release = ""
	src := sameImageSource(first)
	src.ReuseOf = ""
	if dep, commands := deploy(src, nil); dep.Status != StatusActive || commands != "" || dep.Source.Release != "" {
		t.Errorf("without a line: %s, ran %q, kept %q", dep.Status, commands, dep.Source.Release)
	}

	built.Release, exit = "migrate three", 1
	if dep, _ := deploy(upload(), nil); dep.Status != StatusFailed || !strings.HasPrefix(dep.StatusDetail, "pre-deploy command exited with code 1") {
		t.Errorf("a line that fails: %s, %s", dep.Status, dep.StatusDetail)
	}
}
