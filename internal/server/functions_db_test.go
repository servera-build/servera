package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/servera-build/servera/internal/codebundle"
	"github.com/servera-build/servera/internal/model"
)

// A function is made from a runtime's starter, its code is read and written by environment as its
// config's, and its files reach only a node that runs a deployment of them (ADR 0067).
func TestFunctionCode(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	ctx := t.Context()
	owner, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	p, env, err := store.CreateProject(ctx, workspace.ID, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	token, hash := newToken(tokenPrefix)
	if _, err := store.CreateAPIToken(ctx, owner.ID, "test", hash, token[:8]); err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: store, log: slog.New(slog.DiscardHandler)}
	srv.deployer = &deployer{srv: srv, wake: make(chan struct{}, 1)}
	srv.hub = newHub(srv)
	mux := srv.routes()
	call := func(method, path, body, auth string) (int, string) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	api := func(method, path, body string) (int, string) { return call(method, "/api/v1"+path, body, token) }
	q := "?environment=" + env.ID.String()

	// Made from the Python runtime's cron starter: its files, its schedule and the runtime's version.
	code, body := api(http.MethodPost, "/projects/"+p.ID.String()+"/services", `{"source":{"type":"code","runtime":"python"},"starter":"cron"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	var sv Service
	_ = json.Unmarshal([]byte(body), &sv)
	if sv.Name != "function" {
		t.Errorf("name %q", sv.Name)
	}
	inst, _ := store.GetInstance(ctx, sv.ID, env.ID)
	rt, _ := functionRuntime("python")
	if src := inst.Config.Source; src.Type != model.SourceCode || src.RuntimeVersion != rt.Version || src.Bundle == "" ||
		inst.Config.Deploy.CronSchedule != "0 * * * *" {
		t.Fatalf("config: %+v %+v", src, inst.Config.Deploy)
	}
	code, body = api(http.MethodGet, "/services/"+sv.ID.String()+"/code"+q, "")
	var fc FunctionCode
	if err := json.Unmarshal([]byte(body), &fc); err != nil || code != http.StatusOK || len(fc.Files) != 1 || fc.Files[0].Path != "main.py" ||
		!strings.Contains(fc.Files[0].Content, "def scheduled") {
		t.Fatalf("code: %d %s", code, body)
	}
	first := fc.Bundle

	// Writing it saves new files as the config's; the same files are the same hash.
	put := `{"files":[{"path":"main.py","content":"def scheduled():\n    print('hi')\n"},{"path":"requirements.txt","content":"httpx==0.28.1\n"}]}`
	code, body = api(http.MethodPut, "/services/"+sv.ID.String()+"/code"+q, put)
	_ = json.Unmarshal([]byte(body), &fc)
	if code != http.StatusOK || fc.Bundle == first || len(fc.Files) != 2 {
		t.Fatalf("put: %d %s", code, body)
	}
	if inst, _ = store.GetInstance(ctx, sv.ID, env.ID); inst.Config.Source.Bundle != fc.Bundle {
		t.Fatalf("the config names %s, not %s", inst.Config.Source.Bundle, fc.Bundle)
	}
	if _, body2 := api(http.MethodPut, "/services/"+sv.ID.String()+"/code"+q, put); !strings.Contains(body2, fc.Bundle) {
		t.Fatalf("the same files gave another hash: %s", body2)
	}
	// What is not a function's file is refused.
	for _, bad := range []string{
		`{"files":[]}`,
		`{"files":[{"path":"../etc/passwd","content":"x"}]}`,
		`{"files":[{"path":"main.py","content":"` + strings.Repeat("x", codebundle.MaxFileSize+1) + `"}]}`,
		`{"files":[{"path":"main.py","content":"x"}],"runtime":"cobol"}`,
	} {
		if code, body := api(http.MethodPut, "/services/"+sv.ID.String()+"/code"+q, bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%.60s: %d %s", bad, code, body)
		}
	}
	// A service whose source is a repository has no code to write.
	repo, _ := store.CreateService(ctx, NewService{ProjectID: p.ID, Name: "web", Kind: "app",
		Config: model.ServiceConfig{Source: model.SourceConfig{Type: model.SourceRepo, Repo: "https://github.com/acme/web"}}})
	if code, _ := api(http.MethodPut, "/services/"+repo.ID.String()+"/code"+q, put); code != http.StatusUnprocessableEntity {
		t.Errorf("a repository's code was written: %d", code)
	}

	// The files reach a node only while a deployment of them runs on it.
	node, err := store.CreateNode(ctx, "node", hashToken("node-token"), true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.CreateNode(ctx, "other", hashToken("other-token"), true)
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(tok string) int {
		code, _ := call(http.MethodGet, "/api/agent/bundles/"+fc.Bundle, "", tok)
		return code
	}
	if c := fetch("node-token"); c != http.StatusNotFound {
		t.Fatalf("files served with no deployment: %d", c)
	}
	d := Deployment{ServiceID: sv.ID, EnvironmentID: env.ID, Trigger: "manual", Config: inst.Config}
	if err := store.CreateDeployment(ctx, &d); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDeploymentNode(ctx, d.ID, node.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDeploymentBuilt(ctx, d.ID, "servera/function-python:dev", DeploymentSource{Runtime: "python", Bundle: fc.Bundle}); err != nil {
		t.Fatal(err)
	}
	if c := fetch("node-token"); c != http.StatusOK {
		t.Fatalf("the deployment's node could not fetch its files: %d", c)
	}
	if c := fetch("other-token"); c != http.StatusNotFound {
		t.Fatalf("another node fetched the files: %d", c)
	}
	if c := fetch("nobody"); c != http.StatusUnauthorized {
		t.Fatalf("no token: %d", c)
	}
}

// A push to the branch of a function whose files are a folder of a repository deploys it, as it
// does a repository's service; one whose files are its own is not followed (ADR 0067).
func TestPushDeploysRepositoryFunction(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	ctx := t.Context()
	_, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	p, env, err := store.CreateProject(ctx, workspace.ID, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: store, log: slog.New(slog.DiscardHandler)}
	for _, tc := range []struct {
		name string
		src  model.SourceConfig
		want error
	}{
		{"hooks", model.SourceConfig{Type: model.SourceCode, Runtime: "bun", Repo: "acme/fns", Branch: "main", RootDir: "hooks", AutoDeploy: true}, nil},
		{"inline", model.SourceConfig{Type: model.SourceCode, Runtime: "bun", Bundle: "abc", AutoDeploy: true}, errStalePush},
	} {
		sv, err := store.CreateService(ctx, NewService{ProjectID: p.ID, Name: tc.name, Kind: "app"})
		if err != nil {
			t.Fatal(err)
		}
		cfg := model.ServiceConfig{Source: tc.src}
		if err := store.UpdateInstanceConfig(ctx, sv.ID, env.ID, cfg); err != nil {
			t.Fatal(err)
		}
		d := Deployment{ServiceID: sv.ID, EnvironmentID: env.ID, Trigger: "push",
			Config: model.ServiceConfig{Source: model.SourceConfig{Repo: "acme/fns", Branch: "main"}},
			Source: DeploymentSource{Repo: "acme/fns", Branch: "main", Commit: "4f3c418511b7c3f2fa0569d105c9e28933115612"}}
		if err := srv.createPushDeployment(ctx, &d); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
		if tc.want == nil && (d.ID == uuid.Nil || d.Config.Source.RootDir != "hooks") {
			t.Errorf("%s: deployment %+v", tc.name, d)
		}
	}
}
