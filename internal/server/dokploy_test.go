package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
)

const dokployKey = "a-dokploy-key"

// fakeDokploy answers as Dokploy does, with the project of scripts/testdata/dokploy.json.
func fakeDokploy(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../scripts/testdata/dokploy.json")
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[strings.TrimSuffix(strings.TrimPrefix(r.URL.RequestURI(), "/api/"), "?")]
		switch {
		case r.Method != http.MethodGet:
			t.Errorf("%s %s: Dokploy is only read", r.Method, r.URL)
		case r.Header.Get("X-Api-Key") != dokployKey:
			w.WriteHeader(http.StatusUnauthorized)
		case !ok:
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write(answer)
		}
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

func dokployServer() *Server {
	return &Server{log: slog.New(slog.DiscardHandler), registry: newRegistryClient(&http.Client{Transport: noNetwork{}})}
}

func TestDokployPlan(t *testing.T) {
	t.Parallel()
	c, err := newDokployClient(fakeDokploy(t), dokployKey)
	if err != nil {
		t.Fatal(err)
	}
	ps, err := c.projects(t.Context())
	if err != nil || len(ps) != 1 || ps[0].Name != "Shop" || ps[0].Services != 13 || len(ps[0].Environments) != 2 {
		t.Fatalf("projects: %+v %v", ps, err)
	}
	plan, err := dokployServer().dokployPlan(t.Context(), c, "proj-shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Environments) != 2 || plan.Environments[0].Name != "production" {
		t.Fatalf("production leads: %+v", plan.Environments)
	}
	all := map[string]ImportServicePlan{}
	var names []string
	for _, ep := range plan.Environments {
		for _, sp := range ep.Services {
			all[sp.Name] = sp
			names = append(names, ep.Name+"/"+sp.Name)
		}
	}
	// The stack's Postgres finds its name taken; the web of staging is a service of its own.
	if want := []string{"production/api", "production/docs", "production/landing", "production/web", "production/postgres", "production/orders",
		"production/events", "production/cache", "production/postgres-production", "production/umami",
		"production/admin", "production/mailer", "production/outside", "production/queue", "staging/web-staging"}; !slices.Equal(names, want) {
		t.Errorf("services\n got %v\nwant %v", names, want)
	}
	warns := func(name, part string) {
		t.Helper()
		if !strings.Contains(strings.Join(all[name].Warnings, "\n"), part) {
			t.Errorf("%s does not say %q: %q", name, part, all[name].Warnings)
		}
	}

	web := all["web"]
	src := web.Config.Source
	if src.Repo != "acme/shop" || src.Branch != "main" || src.RootDir != "apps/web" || !slices.Equal(src.WatchPaths, []string{"apps/web/**"}) || !src.AutoDeploy {
		t.Errorf("web's source: %+v", src)
	}
	if d := web.Config.Deploy; d.Replicas != 2 || d.Resources.MemoryMB != 512 || d.Resources.CPUs != 0.5 {
		t.Errorf("web's deploy settings: %+v", d)
	}
	if want := map[string]string{
		"DATABASE_URL": "postgresql://shop:pg-secret@shop-postgres-a1b2c3:5432/shop",
		"API_URL":      "http://shop-api-q7w8e9:4000", "LOG_LEVEL": "info", "SENTRY_DSN": "https://key@sentry.example.com/1",
		"GREETING": "hello # world", "SHORT": "abc", "COPY": "${{GREETING}}", "PUBLIC_URL": "https://shop-web-k3x9a1-1-2-3-4.sslip.io/x",
		"COMMIT": "info-1", "NPM_TOKEN": "npm-secret", // of the build
	}; !maps.Equal(web.vars, want) {
		t.Errorf("web's variables: %v", web.vars)
	}
	warns("web", "GONE, STRIPE")
	if !slices.Equal(web.CustomDomains, []string{"shop.example.test"}) || !web.GenerateURL || web.DomainPort != 3000 {
		t.Errorf("web's domains: %v %v %d", web.CustomDomains, web.GenerateURL, web.DomainPort)
	}
	if web.VolumeMount != "/app/uploads" || !slices.Equal(web.MoreVolumes, []string{"/app/cache"}) {
		t.Errorf("web's volumes: %q %v", web.VolumeMount, web.MoreVolumes)
	}
	for _, part := range []string{"shop.example.test/old", "docker.sock", "/app/config.json", "user name and password", "Nixpacks", "for both here: SHORT", "gets them too: NPM_TOKEN", "or cannot be a variable: VAULTED"} {
		warns("web", part)
	}
	if !slices.Equal(web.Uses, []string{"app-api", "pg-main"}) {
		t.Errorf("web uses %v", web.Uses)
	}
	if v := all["web-staging"]; v.vars["LOG_LEVEL"] != "debug" || v.Config.Source.Branch != "develop" {
		t.Errorf("staging's web: %v %+v", v.vars, v.Config.Source)
	}

	api := all["api"]
	if api.Config.Source.Image != "ghcr.io/acme/api:1.4" || api.Config.Deploy.StartCommand != "node server.js --port 4000" || api.Config.Networking.Port != 4000 ||
		!slices.Equal(api.Config.Networking.Aliases, []string{"shop-api-q7w8e9"}) {
		t.Errorf("api: %+v", api.Config)
	}
	for _, part := range []string{"acme-bot", "Port 2223 gets", "Port 5353 is not public", "Swarm"} {
		warns("api", part)
	}
	if !slices.Equal(api.TCPProxyPorts, []int{22}) || !slices.Equal(all["postgres"].TCPProxyPorts, []int{5432}) || len(all["orders"].TCPProxyPorts) > 0 ||
		!slices.Equal(all["umami"].TCPProxyPorts, []int{25, 9090}) || strings.Contains(strings.Join(all["umami"].Warnings, " "), "one port per service") {
		t.Errorf("public: %v, %v, %v, umami says %q", api.TCPProxyPorts, all["postgres"].TCPProxyPorts, all["umami"].TCPProxyPorts, all["umami"].Warnings)
	}
	if d := all["docs"].Config; d.Source.Repo != "https://gitlab.example.test/acme/team/docs.git" || d.Source.AutoDeploy || d.Build != (model.BuildConfig{Builder: model.BuilderStatic, StaticDir: "dist", SPAFallback: true}) {
		t.Errorf("docs: %+v", d)
	}
	warns("landing", "uploaded")

	for name, want := range map[string]struct{ template, key, value, becomes string }{
		"postgres":            {"postgres", "DATABASE_URL", "postgresql://shop:${{postgres.POSTGRES_PASSWORD}}@${{postgres.SERVERA_PRIVATE_DOMAIN}}:5432/shop", "PostgreSQL 17"},
		"postgres-production": {"postgres", "POSTGRES_PASSWORD", "stats-secret", "PostgreSQL 17"},
		"cache":               {"redis", "REDIS_PASSWORD", "redis-secret", ""},
		"orders":              {"mysql", "MYSQL_ROOT_PASSWORD", "mysql-root", "MySQL 8.4"},
		"events":              {"mongo", "MONGO_INITDB_ROOT_PASSWORD", "mongo-secret", ""},
	} {
		sp := all[name]
		if sp.Kind != "database" || sp.Template != want.template || sp.vars[want.key] != want.value || sp.DataCopy || want.becomes != "" && sp.Becomes != want.becomes {
			t.Errorf("%s: %s %s, %s=%q, becomes %q, copies %v", name, sp.Kind, sp.Template, want.key, sp.vars[want.key], sp.Becomes, sp.DataCopy)
		}
	}
	if v := all["postgres"].vars; v["POSTGRES_PASSWORD"] != "pg-secret" || v["POSTGRES_USER"] != "shop" || v["POSTGRES_INITDB_ARGS"] != "--locale=en_US.UTF-8 --encoding=UTF8" {
		t.Errorf("postgres: %v", v)
	}
	if d := all["postgres"].Config.Deploy; d.Resources != (model.Resources{CPUs: 0.5, MemoryMB: 1024}) || d.ShmSizeMB != 256 {
		t.Errorf("postgres may use %+v, %d MB shared", d.Resources, d.ShmSizeMB)
	}
	warns("postgres", "Port 5433")
	warns("web", "schedules stay on Dokploy: nightly-report, clean-up")
	warns("umami", "schedules stay on Dokploy: vacuum")
	warns("events", "replica set")

	umami := all["umami"]
	if umami.vars["LOG_LEVEL"] != "info" || umami.vars["STACK"] != "shop-stats-p4q5r6" || umami.vars["UNSET"] != "" ||
		!strings.Contains(umami.vars["DATABASE_URL"], "${{postgres-production.") || strings.Contains(umami.vars["DATABASE_URL"], "stats-secret") {
		t.Errorf("umami's variables: %v", umami.vars)
	}
	if !slices.Equal(umami.CustomDomains, []string{"stats.example.test"}) || umami.DomainPort != 3000 || umami.VolumeMount != "/files" {
		t.Errorf("umami: %+v", umami)
	}
	// A Compose file kept in a repository: what it builds is connected to it.
	admin, mailer := all["admin"], all["mailer"]
	if src, b := admin.Config.Source, admin.Config.Build; src.Repo != "https://git.example.test/shop/tools.git" || src.Branch != "main" || src.RootDir != "admin" ||
		!src.AutoDeploy || b.Builder != model.BuilderDockerfile || b.DockerfilePath != "docker/Dockerfile" {
		t.Errorf("admin is built from %+v, %+v", src, b)
	}
	// Its .env, its build arguments, and its own environment.
	for key, want := range map[string]string{"API_HOST": "api.example.test", "SENTRY_KEY": "made-up-sentry", "NODE_ENV": "production", "API_URL": "https://api.example.test", "APP_NAME": "shop-tools-u8"} {
		if admin.vars[key] != want {
			t.Errorf("admin's %s is %q, want %q", key, admin.vars[key], want)
		}
	}
	if !slices.Equal(admin.CustomDomains, []string{"admin.example.test"}) || admin.DomainPort != 8080 {
		t.Errorf("admin: %v on %d", admin.CustomDomains, admin.DomainPort)
	}
	if len(admin.Warnings) != 1 || !strings.Contains(admin.Warnings[0], "stage run") {
		t.Errorf("admin says %q", admin.Warnings)
	}
	if mailer.Config.Source.RootDir != "" || mailer.Config.Source.Repo == "" || mailer.VolumeMount != "/spool" || len(mailer.Warnings) != 0 || mailer.vars["API_HOST"] != "" {
		t.Errorf("mailer: %+v", mailer)
	}
	if all["queue"].Kind != "database" || all["outside"].Config.Source.Repo != "" {
		t.Errorf("queue %s, outside %+v", all["queue"].Kind, all["outside"].Config.Source)
	}
	warns("outside", "not in the repository")
	notes := strings.Join(plan.Environments[0].Notes, "\n")
	for _, part := range []string{"edge does not come over", "monitoring does not come over", "NOWHERE has no value",
		"stats: its schedule gone does not come over", "did not give the schedules of landing:"} {
		if !strings.Contains(notes, part) {
			t.Errorf("the notes do not say %q: %s", part, notes)
		}
	}

	// The preview holds no secret.
	out, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"pg-secret", "redis-secret", "mysql-secret", "mongo-secret", "stats-secret", "made-up", dokployKey} {
		if strings.Contains(string(out), secret) {
			t.Errorf("the plan shows %s", secret)
		}
	}
}

// A variable's value can end up anywhere in a Compose file. The service gets it, and the preview its name.
func TestDokployPlanHidesValues(t *testing.T) {
	t.Parallel()
	p := &dkPlanner{s: dokployServer(), slugs: map[string]bool{}}
	stack := func(file string) ([]ImportServicePlan, []string) {
		return p.compose(t.Context(), "c", dkService{Name: "stack", AppName: "stack-1", SourceType: "raw", ComposeFile: file,
			Env: "SECRET=it's-a-secret\nMEMORY=512m\nPORT=8080"}, "production", nil)
	}
	const file = `volumes: {files: }
services:
  app:
    image: nginx
    entrypoint: [run, --password, "${SECRET}"]
    working_dir: /${SECRET}
    ports: ["8080:80"]
    volumes: ["/srv/${SECRET}:/data", "/srv/plain:/plain", "files:/files/${SECRET}"]
`
	for name, file := range map[string]string{"names in place of values": file, "a file that needs its values": file + "    expose: [\"${PORT}\"]\n    mem_limit: ${MEMORY}\n"} {
		services, notes := stack(file)
		if len(services) != 1 || !strings.Contains(services[0].Config.Deploy.StartCommand, "a-secret") {
			t.Fatalf("%s: the service does not get the value: %+v %v", name, services, notes)
		}
		plan := &ImportPlan{Environments: []*ImportEnvPlan{{Services: services, Notes: notes}}}
		plan.writeChecklists()
		plan.hideValues()
		out, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), "a-secret") {
			t.Errorf("%s: %s", name, out)
		}
		if sp := plan.Environments[0].Services[0]; name == "names in place of values" && (sp.Config.Deploy.StartCommand != "exec run --password ${SECRET}" || !strings.Contains(sp.Warnings[0], "/srv/${SECRET}") ||
			!strings.Contains(strings.Join(plan.Environments[0].Checklist, " "), "/files/${SECRET}")) {
			t.Errorf("shown as %q, %q", sp.Config.Deploy.StartCommand, sp.Warnings)
		}
	}
	if services, notes := stack("services: {app: {image: nginx, mem_limit: \"${SECRET}\"}}"); len(services) != 0 || strings.Contains(strings.Join(notes, " "), "a-secret") {
		t.Errorf("a value that does not fit: %v %q", services, notes)
	}
}

// The address is typed, and what answers there is not trusted.
func TestDokployClient(t *testing.T) {
	t.Parallel()
	for address, want := range map[string]string{
		"dokploy.example.com": "https://dokploy.example.com", " https://dokploy.example.com/dashboard/projects ": "https://dokploy.example.com",
		"http://10.0.0.5:3000": "http://10.0.0.5:3000", "http://203.0.113.7:3000": "", "http://dokploy.example.com": "",
		"https://me:secret@dokploy.example.com": "", "ftp://dokploy.example.com": "", "": "",
	} {
		c, err := newDokployClient(address, "k")
		if got := ""; err == nil {
			if got = c.base; got != want {
				t.Errorf("%q is %q, want %q", address, got, want)
			}
		} else if want != "" {
			t.Errorf("%q: %v", address, err)
		}
	}
	// The dashboard shows how to give Dokploy a domain where it reads these words.
	if _, err := newDokployClient("http://203.0.113.7:3000", "k"); err == nil || !strings.Contains(err.Error(), "a domain with HTTPS") {
		t.Errorf("plain HTTP: %v", err)
	}
	// A public name that leads into the private network is refused when it is called.
	if c, _ := newDokployClient("https://dokploy.example.com", "k"); c.http != dokployGuardedHTTP {
		t.Error("a public address is not guarded")
	}

	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a redirect was followed") }))
	defer other.Close()
	for name, tc := range map[string]struct {
		answer http.HandlerFunc
		says   string
	}{
		"redirect": {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) }, "leads to another one"},
		"refused":  {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }, "does not accept"},
		"error": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"a secret answer"}`)
		}, "500"},
		"not Dokploy": {func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>a secret answer</html>") }, "not answer like"},
		"too large": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `"`+strings.Repeat("a", dokployAnswer)+`"`)
		}, "larger than 8 MiB"},
	} {
		ts := httptest.NewServer(tc.answer)
		c, err := newDokployClient(ts.URL, dokployKey)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.projects(t.Context())
		if err == nil || !strings.Contains(err.Error(), tc.says) || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), dokployKey) {
			t.Errorf("%s: %v", name, err)
		}
		ts.Close()
	}
}

func TestDokployEnv(t *testing.T) {
	t.Parallel()
	got := dkEnv("A=1\r\nexport B = two words \n# C=no\nD=\"x\\ny \\\"q\\\"\"\nE='a\nb'\nF=\nG=p#w\nH=\"p#w\" # why\nI.J=k\n")
	want := map[string]string{"A": "1", "B": "two words", "D": "x\ny \\\"q\\\"", "E": "a\nb", "F": "", "G": "p", "H": "p#w", "I.J": "k"}
	if !maps.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// Over the API: only an administrator of the installation may start it; what is made is what the plan
// says; the key is not kept; copying and switching are refused.
func TestImportDokploy(t *testing.T) {
	t.Parallel()
	address := fakeDokploy(t)
	store := newTestStore(t)
	ctx := t.Context()
	owner, ws, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	srv := dokployServer()
	srv.store = store
	srv.deployer = &deployer{srv: srv, wake: make(chan struct{}, 1)}
	srv.hub = newHub(srv)
	mux := srv.routes()
	tokenFor := func(user uuid.UUID) string {
		token, hash := newToken(tokenPrefix)
		if _, err := store.CreateAPIToken(ctx, user, "test", hash, token[:8]); err != nil {
			t.Fatal(err)
		}
		return token
	}
	call := func(token, method, path, body string, into any) int {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), dokployKey) {
			t.Errorf("%s answers with the key", path)
		}
		if into != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
				t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
			}
		}
		return rec.Code
	}
	body := `{"url":"` + address + `","key":"` + dokployKey + `"`

	// An administrator of the workspace who does not run the installation.
	other := ids.New()
	if _, err := store.db.Exec(ctx, `INSERT INTO users (id,email,name,password_hash) VALUES ($1,'member@example.com','Member','unused')`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(ctx, `INSERT INTO workspace_members (workspace_id,user_id,role) VALUES ($1,$2,'admin')`, ws.ID, other); err != nil {
		t.Fatal(err)
	}
	theirs, mine := tokenFor(other), tokenFor(owner.ID)
	for path, b := range map[string]string{"/import/dokploy/projects": body + `}`, "/import/dokploy/plan": body + `,"projectId":"proj-shop"}`, "/import/dokploy": body + `,"projectId":"proj-shop"}`} {
		if code := call(theirs, http.MethodPost, path, b, nil); code != http.StatusForbidden {
			t.Errorf("%s for a member: %d", path, code)
		}
	}

	var res ImportResult
	if code := call(mine, http.MethodPost, "/import/dokploy", body+`,"projectId":"proj-shop","deploy":false,"withoutServices":["app-docs"]}`, &res); code != http.StatusCreated {
		t.Fatalf("import: %d", code)
	}
	if res.Project.RailwayCompat || len(res.Environments) != 2 {
		t.Errorf("project: %+v", res.Project)
	}
	services, err := store.ListServices(ctx, res.Project.ID)
	if err != nil {
		t.Fatal(err)
	}
	in := map[string][]string{} // the environments of each service
	bySlug := map[string]Service{}
	for _, sv := range services {
		bySlug[sv.Slug] = sv
		for _, env := range res.Environments {
			if _, err := store.GetInstance(ctx, sv.ID, env.ID); err == nil {
				in[sv.Slug] = append(in[sv.Slug], env.Name)
			}
		}
	}
	if len(services) != 14 || !slices.Equal(in["web"], []string{"production"}) || !slices.Equal(in["web-staging"], []string{"staging"}) {
		t.Errorf("%d services: %v", len(services), in)
	}
	vols, err := store.ServiceVolumes(ctx, bySlug["web"].ID, res.Environments[0].ID)
	if err != nil || len(vols) != 2 {
		t.Errorf("web's volumes: %+v %v", vols, err)
	}
	env, warnings, err := srv.ResolvedEnv(ctx, res.Project.ID, res.Environments[0].ID, bySlug["web"].ID, nil)
	if err != nil || len(warnings) > 0 || env["COPY"] != "hello # world" || strings.Contains(env["PUBLIC_URL"], "sslip.io") {
		t.Errorf("web starts with %v (%v, %v)", env, warnings, err)
	}
	if env, warnings, err = srv.ResolvedEnv(ctx, res.Project.ID, res.Environments[0].ID, bySlug["umami"].ID, nil); err != nil || len(warnings) > 0 || !strings.Contains(env["DATABASE_URL"], "umami:stats-secret@postgres-production:5432/umami") {
		t.Errorf("umami starts with %v (%v, %v)", env, warnings, err)
	}

	proxies, err := store.EnvironmentTCPProxies(ctx, res.Environments[0].ID)
	if err != nil || len(proxies) != 4 {
		t.Errorf("TCP proxies: %+v %v", proxies, err)
	}

	move := "/projects/" + res.Project.ID.String() + "/migration"
	var m Migration
	if code := call(mine, http.MethodGet, move, "", &m); code != http.StatusOK || m.Source != sourceDokploy || m.SourceURL != address || m.HasToken || m.RailwayProjectID != "" || m.SourceProjectID != "proj-shop" {
		t.Errorf("the move: %d %+v", code, m)
	}
	// What the copy of the data looks for on Dokploy's server (ADR 0123).
	found := map[string]string{}
	for _, ms := range m.Environments[0].Services {
		found[ms.Name] = strings.Join(append([]string{ms.Container, ms.Engine}, ms.Volumes...), " ")
	}
	if found["web"] != "shop-web-k3x9a1  /app/uploads /app/cache" || found["postgres-production"] != "shop-stats-p4q5r6/postgres postgres" || found["cache"] != "shop-cache-d4e5f6 redis" {
		t.Errorf("copied from %q", found)
	}
	kept, err := store.ProjectMigration(ctx, res.Project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if key, err := store.MigrationToken(ctx, kept); err != nil || key != "" {
		t.Errorf("the key was kept: %v", err)
	}
	at := "?environment=" + res.Environments[0].ID.String()
	for _, tc := range [][2]string{{http.MethodPost, "/copy"}, {http.MethodGet, "/cutover"}, {http.MethodPost, "/cutover"}, {http.MethodPost, "/move-back"}} {
		if code := call(mine, tc[0], move+tc[1]+at, "{}", nil); code != http.StatusConflict {
			t.Errorf("%s: %d, want it refused", tc[1], code)
		}
	}
	if code := call(mine, http.MethodPost, move+"/finish", "", &m); code != http.StatusOK || m.HasToken || m.FinishedAt == nil {
		t.Errorf("finish: %d %+v", code, m)
	}
}

// A port that a Compose file binds to the server itself was never public, and is not opened by moving.
func TestDokployKeepsLocalPortsPrivate(t *testing.T) {
	t.Parallel()
	p := &dkPlanner{s: dokployServer(), slugs: map[string]bool{}}
	services, notes := p.compose(t.Context(), "c", dkService{Name: "stack", AppName: "stack-1", SourceType: "raw", Env: "BIND=127.0.0.1", ComposeFile: `services:
  db: {image: "postgres:17", ports: ["127.0.0.1:5432:5432"]}
  admin: {image: adminer, ports: ["${BIND}:8081:8080"]}
  cache: {image: "redis:8.2", ports: ["[::1]:6379:6379"]}
  both: {image: nginx, ports: ["127.0.0.1:80:80", "80:80"]}
  web: {image: nginx, ports: ["127.0.0.1:3000:3000"]}
`, Domains: []dkDomain{{Host: "shop.example.test", Port: 3000, ServiceName: "web"}}}, "production", nil)
	if len(services) != 5 {
		t.Fatalf("%d services: %v", len(services), notes)
	}
	for _, sp := range services {
		var open []int
		if sp.Name == "both" {
			open = []int{80}
		}
		if !slices.Equal(sp.TCPProxyPorts, open) {
			t.Errorf("%s opens %v, want %v", sp.Name, sp.TCPProxyPorts, open)
		}
		said := strings.Join(sp.Warnings, "\n")
		if private := sp.Name != "both" && sp.Name != "web"; strings.Contains(said, "stays private here") != private || strings.Contains(said, "local port") || strings.Contains(said, "127.0.0.1") {
			t.Errorf("%s says %q", sp.Name, sp.Warnings)
		}
	}
}

// A name as long as a slug still gets one of its own in every environment, in a Compose file too.
func TestDokployLongNames(t *testing.T) {
	t.Parallel()
	p := &dkPlanner{s: dokployServer(), slugs: map[string]bool{}}
	const long = "customer-portal-background-worker-for-invoices-eu-west"
	seen := map[string]bool{}
	take := func(name, end string) {
		t.Helper()
		slug := model.Slugify(name)
		if seen[slug] || len(slug) > 48 || !strings.HasSuffix(slug, end) {
			t.Errorf("%q is %q, want one of its own that ends in %q", name, slug, end)
		}
		seen[slug], p.slugs[slug] = true, true
	}
	for _, tc := range [][2]string{{"production", ""}, {"staging", "-staging"}, {"staging", "-staging-2"},
		{"A preview of the new checkout", "-a-preview-of-the-new"}, {"A preview of the new checkout", "-a-preview-of-the-new-2"}} {
		take(p.name(long, tc[0]), tc[1])
	}
	stack := dkService{Name: "stack", SourceType: "raw", ComposeFile: "services: {" + long + ": {image: nginx}}"}
	for _, end := range []string{"-staging-3", "-staging-4"} {
		services, notes := p.compose(t.Context(), "c", stack, "staging", nil)
		if len(services) != 1 {
			t.Fatalf("%d services: %v", len(services), notes)
		}
		take(services[0].Name, end)
	}
	if got := p.name("web", "Staging"); got != "web" {
		t.Errorf("a free name became %q", got)
	}
}

// A path starts at the top of the repository, and a folder that starts with a dot keeps it.
func TestDokployFolders(t *testing.T) {
	t.Parallel()
	for from, want := range map[string]string{
		"": "", ".": "", "/": "", "./": "", "/dist": "dist", "./docker/Dockerfile": "docker/Dockerfile", "apps/web/": "apps/web",
		".docker/Dockerfile": ".docker/Dockerfile", "/.vitepress/dist": ".vitepress/dist", "../out": "../out",
	} {
		file, static := ImportServicePlan{}, ImportServicePlan{}
		dkService{BuildType: "dockerfile", Dockerfile: from}.build(&file)
		dkService{BuildType: "static", PublishDir: from}.build(&static)
		if file.Config.Build.DockerfilePath != want || static.Config.Build.StaticDir != want {
			t.Errorf("%q: Dockerfile %q, folder %q, want %q", from, file.Config.Build.DockerfilePath, static.Config.Build.StaticDir, want)
		}
	}
}
