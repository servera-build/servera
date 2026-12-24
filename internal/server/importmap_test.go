package server

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/model"
)

// Railway builds with the Dockerfile named by RAILWAY_DOCKERFILE_PATH even when the service's
// builder setting says Railpack; the import has to do the same.
func TestMapRailwayServiceDockerfilePathVariable(t *testing.T) {
	var rs rwService
	raw := `{"source":{"repo":"o/r","branch":"main"},"build":{"builder":"RAILPACK"},
		"variables":{"RAILWAY_DOCKERFILE_PATH":{"value":"/deploy/relay/Dockerfile"}}}`
	if err := json.Unmarshal([]byte(raw), &rs); err != nil {
		t.Fatal(err)
	}
	sp := mapRailwayService("relay", rs)
	if sp.Config.Build.Builder != model.BuilderDockerfile || sp.Config.Build.DockerfilePath != "deploy/relay/Dockerfile" {
		t.Fatalf("build = %+v, want the Dockerfile from the variable", sp.Config.Build)
	}

	// An explicit Dockerfile path in the settings wins over the variable.
	raw = `{"source":{"repo":"o/r"},"build":{"builder":"DOCKERFILE","dockerfilePath":"Dockerfile.prod"},
		"variables":{"RAILWAY_DOCKERFILE_PATH":{"value":"other/Dockerfile"}}}`
	rs = rwService{}
	if err := json.Unmarshal([]byte(raw), &rs); err != nil {
		t.Fatal(err)
	}
	if sp := mapRailwayService("api", rs); sp.Config.Build.DockerfilePath != "Dockerfile.prod" {
		t.Fatalf("dockerfile = %q, want the setting", sp.Config.Build.DockerfilePath)
	}
}

// A Railway private name that differs from the service's slug becomes an alias, so apps that
// call "precious-elegance.railway.internal" still reach the service.
func TestMapRailwayServicePrivateNameAlias(t *testing.T) {
	var rs rwService
	raw := `{"source":{"repo":"o/r"},"networking":{"privateNetworkEndpoint":"precious-elegance"}}`
	if err := json.Unmarshal([]byte(raw), &rs); err != nil {
		t.Fatal(err)
	}
	sp := mapRailwayService("Acme - MCP", rs)
	if got := sp.Config.Networking.Aliases; len(got) != 1 || got[0] != "precious-elegance" {
		t.Fatalf("aliases = %v", got)
	}
	if err := sp.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	want := []string{"acme-mcp", "acme-mcp.servera.internal", "acme-mcp.railway.internal",
		"precious-elegance", "precious-elegance.servera.internal", "precious-elegance.railway.internal"}
	if got := serviceAliases("acme-mcp", sp.Config.Networking.Aliases, true); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("serviceAliases = %v", got)
	}
}

// The plan says whose data the import can copy, and what it runs here: every database, and no app.
func TestMapRailwayServiceDatabase(t *testing.T) {
	for image, want := range map[string][2]string{
		"ghcr.io/railwayapp-templates/postgres-ssl:16": {"postgres", "PostgreSQL 18"},
		"mysql:8":         {"mysql", "MySQL 8.4"},
		"mariadb:11":      {"mariadb", "MariaDB 11.8"},
		"redis:7":         {"redis", "Redis 8.2"},
		"valkey/valkey:8": {"valkey", "Redis (Valkey) 9"},
		"mongo:7":         {"mongo", "MongoDB 7.0"},
		"nginx:1":         {"", ""},
	} {
		var rs rwService
		if err := json.Unmarshal([]byte(`{"source":{"image":"`+image+`"}}`), &rs); err != nil {
			t.Fatal(err)
		}
		if sp := mapRailwayService("svc", rs); sp.Template != want[0] || sp.Becomes != want[1] || sp.DataCopy != (want[0] != "") {
			t.Errorf("%s: template %q, becomes %q, dataCopy %v", image, sp.Template, sp.Becomes, sp.DataCopy)
		}
	}
}

// Railway answers a token it does not take with 401, or with 200 and an error; a person reads the same.
func TestRailwayRefusesToken(t *testing.T) {
	answer := func(status int, body string) error {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		defer ts.Close()
		t.Setenv("SERVERA_RAILWAY_API_URL", ts.URL)
		_, err := (&Server{}).railwayProjects(t.Context(), "token")
		return err
	}
	for _, err := range []error{answer(401, ""), answer(200, `{"errors":[{"message":"Not Authorized"}],"data":null}`)} {
		if err == nil || err.Error() != errRailwayToken.Error() {
			t.Errorf("a refused token: %v", err)
		}
	}
	if err := answer(502, "<html>"); err == nil || err.Error() != "Railway did not answer: 502 Bad Gateway" {
		t.Errorf("a broken Railway: %v", err)
	}
	t.Setenv("SERVERA_RAILWAY_API_URL", "http://127.0.0.1:1")
	if _, err := (&Server{}).railwayProjects(t.Context(), "token"); err == nil || strings.Contains(err.Error(), "127.0.0.1:1\"") || !strings.HasPrefix(err.Error(), "Railway did not answer: ") {
		t.Errorf("no Railway: %v", err)
	}
}

// A Railway function, a service on its function image with its file base64 in the start command,
// becomes a Bun function with that file; a start command that is not one stays an image service.
func TestMapRailwayFunction(t *testing.T) {
	code := "export default { fetch() { return new Response(\"hi\") } }\n"
	enc := base64.StdEncoding.EncodeToString([]byte(code))
	var rs rwService
	if err := json.Unmarshal([]byte(`{"source":{"image":"ghcr.io/railwayapp/function-bun:1.4.0"},
		"build":{"builder":"NIXPACKS"},"deploy":{"startCommand":"./run.sh `+enc+`","cronSchedule":"0 2 * * *"}}`), &rs); err != nil {
		t.Fatal(err)
	}
	sp := mapRailwayService("hello", rs)
	if src := sp.Config.Source; src.Type != model.SourceCode || src.Runtime != model.RuntimeBun || len(sp.functionFiles) != 1 ||
		sp.functionFiles[0].Path != "index.ts" || sp.functionFiles[0].Content != code {
		t.Fatalf("source %+v, files %+v", src, sp.functionFiles)
	}
	if sp.Config.Deploy.StartCommand != "" || sp.Config.Build.Builder != "" || sp.Config.Deploy.CronSchedule != "0 2 * * *" {
		t.Fatalf("deploy %+v, build %+v", sp.Config.Deploy, sp.Config.Build)
	}
	if err := json.Unmarshal([]byte(`{"source":{"image":"ghcr.io/railwayapp/function-bun:1.4.0"},"deploy":{"startCommand":"bun run index.ts"}}`), &rs); err != nil {
		t.Fatal(err)
	}
	if sp := mapRailwayService("raw", rs); sp.Config.Source.Type != model.SourceImage {
		t.Fatalf("an undecodable function became %+v", sp.Config.Source)
	}
}

// Variables that name a Railway-generated domain point at the Servera service after the import;
// custom domains stay as they are.
func TestPointAtServera(t *testing.T) {
	s := &Server{cfg: Config{BaseDomain: "apps.example.com", PublicURL: "https://servera.example.com"}}
	p := Project{Slug: "shop"}
	ep := &ImportEnvPlan{shared: map[string]string{"API": "https://api-production-ec57.up.railway.app"}, Services: []ImportServicePlan{
		{SourceID: "a", GenerateURL: true, oldHosts: []string{"api-production-ec57.up.railway.app"},
			vars: map[string]string{"CORS_ORIGIN": "https://web-production-b2.up.railway.app,https://shop.example.com"}},
		{SourceID: "w", GenerateURL: true, oldHosts: []string{"web-production-b2.up.railway.app"},
			vars: map[string]string{"VITE_API_URL": "https://api-production-ec57.up.railway.app", "OTHER": "https://other.up.railway.app"}},
	}}
	svcs := map[string]Service{"a": {Slug: "api"}, "w": {Slug: "web"}}
	s.pointAtServera(p, Environment{Slug: "production"}, true, ep, func(id string) Service { return svcs[id] })
	if got := ep.Services[1].vars["VITE_API_URL"]; got != "https://api-shop.apps.example.com" {
		t.Fatalf("VITE_API_URL = %q", got)
	}
	if got := ep.Services[0].vars["CORS_ORIGIN"]; got != "https://web-shop.apps.example.com,https://shop.example.com" {
		t.Fatalf("CORS_ORIGIN = %q", got)
	}
	if got := ep.Services[1].vars["OTHER"]; got != "https://other.up.railway.app" {
		t.Fatalf("a domain of no imported service changed: %q", got)
	}
	if ep.shared["API"] != "https://api-shop.apps.example.com" || !slices.Equal(ep.Services[1].Repointed, []string{"VITE_API_URL"}) {
		t.Fatalf("shared = %q, repointed = %v", ep.shared["API"], ep.Services[1].Repointed)
	}

	// Served over plain HTTP (local development), the scheme follows.
	s.cfg.PublicURL = "http://servera.localhost"
	ep.Services[1].vars["VITE_API_URL"] = "https://api-production-ec57.up.railway.app"
	s.pointAtServera(p, Environment{Slug: "production"}, true, ep, func(id string) Service { return svcs[id] })
	if got := ep.Services[1].vars["VITE_API_URL"]; got != "http://api-shop.apps.example.com" {
		t.Fatalf("over HTTP: %q", got)
	}
}

// fakeRailway answers the importer's two queries for one project.
func fakeRailway(t *testing.T, project string, configs map[string]string) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if strings.Contains(in.Query, "config(") {
			_, _ = io.WriteString(w, `{"data":{"environment":{"config":`+configs[in.Variables["id"]]+`}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"project":`+project+`}}`)
	}))
	t.Cleanup(ts.Close)
	t.Setenv("SERVERA_RAILWAY_API_URL", ts.URL)
}

// What a person leaves out stays on Railway: the service in every environment, its domains and its
// lines in the checklist with it; a domain alone leaves its service. The plan says who used what.
func TestImportPlanLeaveOut(t *testing.T) {
	fakeRailway(t, `{"id":"p","name":"Shop",
		"environments":{"edges":[{"node":{"id":"s","name":"staging"}},{"node":{"id":"e","name":"production"}}]},
		"services":{"edges":[{"node":{"id":"web","name":"web"}},{"node":{"id":"api","name":"api"}},{"node":{"id":"db","name":"Postgres"}}]}}`,
		map[string]string{
			"e": `{"sharedVariables":{"DB":{"value":"${{Postgres.DATABASE_URL}}"}},"services":{
				"web":{"source":{"repo":"acme/web"},"networking":{"customDomains":{"shop.example.com":{},"www.example.com":{}}},
					"variables":{"API":{"value":"http://api.railway.internal:3000"}}},
				"api":{"source":{"image":"acme/api:1"},"variables":{"DATABASE_URL":{"value":"${{shared.DB}}"}}},
				"db":{"source":{"image":"postgres:16"}}}}`,
			"s": `{"services":{"web":{"source":{"repo":"acme/web"}},"db":{"source":{"image":"postgres:16"}}}}`,
		})
	s := &Server{}
	build := func() *ImportPlan {
		t.Helper()
		plan, err := s.buildImportPlan(t.Context(), "token", "p", nil)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	names := func(ep *ImportEnvPlan) string {
		var out []string
		for _, sp := range ep.Services {
			out = append(out, sp.Name+strings.Join(sp.CustomDomains, "+"))
		}
		return strings.Join(out, ",")
	}

	plan := build()
	main := plan.Environments[0]
	if main.Name != "production" || names(main) != "Postgres,api,webshop.example.com+www.example.com" {
		t.Fatalf("the plan: %s: %s", main.Name, names(main))
	}
	if uses := [2][]string{main.Services[1].Uses, main.Services[2].Uses}; !slices.Equal(uses[0], []string{"db"}) || !slices.Equal(uses[1], []string{"api"}) {
		t.Fatalf("api and web use %v", uses)
	}
	if len(main.Checklist) != 1 || len(plan.Checklist) != 1 {
		t.Fatalf("checklists %v, %v", main.Checklist, plan.Checklist)
	}

	if err := plan.leaveOut([]string{"db"}, []string{"www.example.com"}); err != nil {
		t.Fatal(err)
	}
	if got := names(main) + " " + names(plan.Environments[1]); got != "api,webshop.example.com web" {
		t.Fatalf("without the database and a domain: %s", got)
	}
	if len(main.Checklist) != 0 || len(plan.Checklist) != 1 {
		t.Fatalf("checklists %v, %v", main.Checklist, plan.Checklist)
	}

	if err := build().leaveOut([]string{"db", "api", "web"}, nil); err == nil {
		t.Fatal("a plan without services was accepted")
	}
	if err := (&ImportPlan{Environments: []*ImportEnvPlan{{}}}).leaveOut(nil, nil); err != nil {
		t.Fatalf("an empty Railway project, nothing left out: %v", err)
	}
}
