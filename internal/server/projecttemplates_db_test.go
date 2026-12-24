package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
)

// request asks the API something and expects a status.
func (f *planFixture) request(t *testing.T, tok, method, path string, in, out any, want int) {
	t.Helper()
	raw := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
}

// shop is a project as somebody made it by hand: an app, a worker, a database and a cron job.
func (f *planFixture) shop(t *testing.T) (Project, Environment, map[string]Service) {
	t.Helper()
	ctx := t.Context()
	p, env, err := f.store.CreateProject(ctx, f.ws, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	db, _ := templateByKey("postgres")
	cfg, vars, err := f.s.instantiate(db, "", "postgres", "")
	if err != nil {
		t.Fatal(err)
	}
	vars["DATABASE_PUBLIC_URL"] = "postgresql://postgres:${{POSTGRES_PASSWORD}}@somewhere:1234/app"
	image := func(name string) model.ServiceConfig {
		return model.ServiceConfig{Source: model.SourceConfig{Type: model.SourceImage, Image: name}}
	}
	made := map[string]Service{}
	jwt := strings.Repeat("0a1b", 16)
	job := model.ServiceConfig{Source: model.SourceConfig{Type: model.SourceHTTP, Request: &model.RequestConfig{URL: "https://shop.example.com/tick"}}}
	job.Deploy.CronSchedule = "0 3 * * *"
	for _, ns := range []NewService{
		{Name: "Postgres", Slug: "postgres", Kind: "database", Template: "postgres", Icon: "postgres", Config: cfg, Variables: vars, VolumeMount: db.MountPath},
		{Name: "api", Kind: "app", Config: image("nginx:1.27"), CanvasX: 300, Placed: true, VolumeMount: "/data", MoreVolumes: []string{"/cache"}, Variables: map[string]string{
			"DATABASE_URL":   "${{postgres.DATABASE_URL}}",
			"WRITTEN_OUT":    "postgresql://postgres:" + vars["POSTGRES_PASSWORD"] + "@postgres.servera.internal:5432/app",
			"ELSEWHERE_URL":  "mysql://root:hunter2hunter2@db.example.com/x",
			"JWT_SECRET":     jwt,
			"STRIPE_API_KEY": "sk_live_abcdefgh",
			"SITE_URL":       "https://shop.example.com/start",
			"LOG_LEVEL":      "info",
			"TOKEN_TTL":      "3600",
			"SEALED_NOTE":    "nobody reads this",
		}},
		{Name: "worker", Kind: "app", Config: image("nginx:1.27"), Variables: map[string]string{"JWT_SECRET": jwt, "API": "http://api:3000", "REGION": "${{shared.REGION}}"}},
		{Name: "tick", Kind: "app", Config: job},
	} {
		ns.ProjectID = p.ID
		sv, err := f.store.CreateService(ctx, ns)
		if err != nil {
			t.Fatal(err)
		}
		made[sv.Name] = sv
	}
	id := made["api"].ID
	if err := f.store.UpsertVariablesSealing(ctx, p.ID, env.ID, &id, nil, nil, []string{"SEALED_NOTE"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertVariables(ctx, p.ID, env.ID, nil, map[string]string{"REGION": "eu"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateDomain(ctx, id, env.ID, "shop.example.com", "custom", nil); err != nil {
		t.Fatal(err)
	}
	return p, env, made
}

func (f *planFixture) draft(t *testing.T, p Project, env Environment) templateDraft {
	t.Helper()
	var d templateDraft
	f.request(t, f.owner, http.MethodGet, "/projects/"+p.ID.String()+"/template?environment="+env.ID.String(), nil, &d, http.StatusOK)
	return d
}

// as is the draft, saved with what it suggests.
func (d templateDraft) as(name string, env Environment) saveTemplateRequest {
	in := saveTemplateRequest{EnvironmentID: env.ID, Name: name}
	for _, v := range d.Values {
		for _, at := range v.Places {
			in.Values = append(in.Values, templateChoice{templatePlace: at, Use: v.Suggested})
		}
	}
	return in
}

func TestAProjectIsSavedAndMadeAgain(t *testing.T) {
	f := newPlanFixture(t)
	p, env, was := f.shop(t)
	d := f.draft(t, p, env)

	got := map[string]string{}
	for _, v := range d.Values {
		if v.Secret && v.Value != "" {
			t.Errorf("%v shows its value", v.Places)
		}
		var at []string
		for _, pl := range v.Places {
			at = append(at, pl.name())
		}
		got[strings.Join(at, " ")] = v.Suggested
	}
	for at, use := range map[string]string{
		"postgres.POSTGRES_PASSWORD":       useGenerate,
		"api.JWT_SECRET worker.JWT_SECRET": useGenerate, // they agree on it
		"api.STRIPE_API_KEY":               useAsk,
		"api.ELSEWHERE_URL":                useAsk, // a password in a connection string
		"api.SEALED_NOTE":                  useAsk,
		"api.LOG_LEVEL":                    useKeep,
		"api.TOKEN_TTL":                    useKeep,
		"api.WRITTEN_OUT":                  useKeep, // its password became a reference
		"REGION":                           useKeep,
	} {
		if got[at] != use {
			t.Errorf("%s: %q, want %s", at, got[at], use)
		}
	}
	for _, at := range []string{"api.DATABASE_URL", "postgres.DATABASE_PUBLIC_URL"} {
		if _, there := got[at]; there {
			t.Errorf("%s needs no decision", at)
		}
	}

	project := "/projects/" + p.ID.String()
	in := d.as("Shop", env)
	bad := in
	bad.Values = slices.Clone(in.Values)
	for i := range bad.Values {
		if bad.Values[i].Key == "STRIPE_API_KEY" {
			bad.Values[i].Use = useKeep
		}
	}
	f.request(t, f.owner, http.MethodPost, project+"/template", bad, nil, http.StatusUnprocessableEntity)
	bad.Values = in.Values[1:]
	f.request(t, f.owner, http.MethodPost, project+"/template", bad, nil, http.StatusUnprocessableEntity)

	var saved ProjectTemplate
	f.request(t, f.owner, http.MethodPost, project+"/template", in, &saved, http.StatusCreated)
	f.request(t, f.owner, http.MethodPost, project+"/template", in, nil, http.StatusConflict)
	if len(saved.Asks) != 3 || len(saved.Services) != 4 {
		t.Fatalf("%+v", saved)
	}
	stored, err := f.store.GetProjectTemplate(t.Context(), f.ws, saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(stored.content)
	old := f.values(t, env.ID, was["api"])
	for _, secret := range []string{old["JWT_SECRET"], old["STRIPE_API_KEY"], "hunter2", old["SEALED_NOTE"], f.values(t, env.ID, was["Postgres"])["POSTGRES_PASSWORD"], "shop.example.com"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the template holds %s", secret)
		}
	}

	// Into the project it came from: every name is taken, and nothing of the copy leads to the first.
	use := project + "/templates/" + saved.ID.String()
	f.request(t, f.owner, http.MethodPost, use, nil, nil, http.StatusUnprocessableEntity)
	answers := useTemplateRequest{Answers: map[string]string{"api.STRIPE_API_KEY": "sk_other", "api.ELSEWHERE_URL": "", "api.SEALED_NOTE": "note"}}
	var list []Service
	f.request(t, f.owner, http.MethodPost, use, answers, &list, http.StatusCreated)
	now := map[string]Service{}
	for i, sv := range list {
		now[saved.Services[i].Name] = sv
	}
	api, worker, pg := f.values(t, env.ID, now["api"]), f.values(t, env.ID, now["worker"]), f.values(t, env.ID, now["Postgres"])
	for what, pair := range map[string][2]string{
		"the slug":     {now["api"].Slug, "api-2"},
		"a reference":  {api["DATABASE_URL"], "${{Postgres 2.DATABASE_URL}}"},
		"a connection": {api["WRITTEN_OUT"], "postgresql://postgres:${{Postgres 2.POSTGRES_PASSWORD}}@" + now["Postgres"].Slug + ".servera.internal:5432/app"},
		"an address":   {worker["API"], "http://api-2:3000"},
		"the domain":   {api["SITE_URL"], "https://${{api-2.SERVERA_PUBLIC_DOMAIN}}/start"},
		"an answer":    {api["STRIPE_API_KEY"], "sk_other"},
		"the secret":   {api["JWT_SECRET"], worker["JWT_SECRET"]},
		"the job":      {f.values(t, env.ID, now["tick"])["API_DOMAIN"], "${{api-2.SERVERA_PUBLIC_DOMAIN}}"},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: %q, want %q", what, pair[0], pair[1])
		}
	}
	if api["JWT_SECRET"] == old["JWT_SECRET"] || len(api["JWT_SECRET"]) != 64 || !hexSecret.MatchString(api["JWT_SECRET"]) {
		t.Errorf("the new secret is %q", api["JWT_SECRET"])
	}
	if pw := pg["POSTGRES_PASSWORD"]; len(pw) != 32 || pw == f.values(t, env.ID, was["Postgres"])["POSTGRES_PASSWORD"] {
		t.Errorf("the new password is %q", pw)
	}
	inst, err := f.store.GetInstance(t.Context(), now["tick"].ID, env.ID)
	if err != nil || inst.Config.Source.Request.URL != "https://${{API_DOMAIN}}/tick" {
		t.Errorf("the job asks %+v, %v", inst.Config.Source.Request, err)
	}
	if n := f.count(t, `SELECT count(*) FROM volumes WHERE service_id=$1`, now["api"].ID); n != 2 {
		t.Errorf("%d volumes", n)
	}
	if n := f.count(t, `SELECT count(*) FROM domains WHERE service_id=$1 AND kind='generated'`, now["api"].ID); n != 1 {
		t.Errorf("%d domains", n)
	}
	sealed := map[string]bool{}
	sv := now["api"].ID
	vars, err := f.store.ListVariables(t.Context(), env.ID, &sv, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vars {
		sealed[v.Key] = v.Sealed
	}
	if !sealed["SEALED_NOTE"] || sealed["LOG_LEVEL"] {
		t.Errorf("sealed: %v", sealed)
	}
	// Only what had an address gets one: the worker stays inside also when it answers HTTP.
	for name, open := range map[string]bool{"api": true, "worker": false} {
		if n := f.count(t, `SELECT count(*) FROM service_instances WHERE service_id=$1 AND auto_domain`, now[name].ID); (n == 1) != open {
			t.Errorf("%s may be opened by itself: %d", name, n)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM deployments WHERE service_id = ANY($1)`, []uuid.UUID{now["api"].ID, now["worker"].ID, now["Postgres"].ID, now["tick"].ID}); n != 4 {
		t.Errorf("%d deployments", n)
	}
	if v := f.values(t, env.ID, was["worker"]); v["API"] != "http://api:3000" {
		t.Errorf("the first project's worker now has %q", v["API"])
	}
}

func TestWhoMaySaveAndUseTemplates(t *testing.T) {
	f := newPlanFixture(t)
	p, env, _ := f.shop(t)
	in := f.draft(t, p, env).as("Shop", env)
	member, viewer := f.member(t, "member"), f.member(t, "viewer")
	project, list := "/projects/"+p.ID.String(), "/workspaces/"+f.ws.String()+"/templates"
	f.request(t, member, http.MethodPost, project+"/template", in, nil, http.StatusForbidden)
	f.request(t, member, http.MethodGet, project+"/template?environment="+env.ID.String(), nil, nil, http.StatusForbidden)
	var saved ProjectTemplate
	f.request(t, f.owner, http.MethodPost, project+"/template", in, &saved, http.StatusCreated)

	var seen []ProjectTemplate
	f.request(t, member, http.MethodGet, list, nil, &seen, http.StatusOK)
	if len(seen) != 1 || seen[0].Name != "Shop" {
		t.Fatalf("%+v", seen)
	}
	f.request(t, viewer, http.MethodPost, project+"/templates/"+saved.ID.String(), nil, nil, http.StatusForbidden)

	// A project of another workspace does not find it.
	other, err := f.store.CreateWorkspace(t.Context(), f.user(t, f.owner), "Other")
	if err != nil {
		t.Fatal(err)
	}
	elsewhere, _, err := f.store.CreateProject(t.Context(), other.ID, "Elsewhere", "")
	if err != nil {
		t.Fatal(err)
	}
	f.request(t, f.owner, http.MethodPost, "/projects/"+elsewhere.ID.String()+"/templates/"+saved.ID.String(), nil, nil, http.StatusNotFound)

	// A token for one project has no say in what the workspace shares.
	bot := f.member(t, "admin")
	f.exec(t, `UPDATE api_tokens SET project_ids=$2 WHERE token_hash=$1`, hashToken(bot), []uuid.UUID{p.ID})
	in.Name = "Bot"
	f.request(t, bot, http.MethodGet, project+"/template?environment="+env.ID.String(), nil, nil, http.StatusOK)
	f.request(t, bot, http.MethodPost, project+"/template", in, nil, http.StatusForbidden)
	f.request(t, bot, http.MethodPost, project+"/templates/"+saved.ID.String(), nil, nil, http.StatusForbidden)

	f.request(t, member, http.MethodDelete, list+"/"+saved.ID.String(), nil, nil, http.StatusForbidden)
	f.request(t, f.owner, http.MethodDelete, list+"/"+saved.ID.String(), nil, nil, http.StatusNoContent)
	f.request(t, f.owner, http.MethodDelete, list+"/"+saved.ID.String(), nil, nil, http.StatusNotFound)
}

func TestSecretsKeepTheirForm(t *testing.T) {
	for value, form := range map[string]string{
		strings.Repeat("0f", 32):                              "hex:32",
		"base64:q83vEjRWeJCrze8SNFZ4kKvN7xI0VniQq83vEjRWeJA=": "base64::32",
		"q83vEjRWeJCrze8SNFZ4kKvN7xI0VniQq83vEjRWeJA=":        "base64:32",
		"abcdefghijklmnopqrstuvwx":                            "text:24",
		"short":                                               "text:32",
	} {
		if got := secretForm(value); got != form {
			t.Errorf("%s: %s, want %s", value, got, form)
		}
		if made, err := newSecret(form); err != nil || value != "short" && len(made) != len(value) {
			t.Errorf("%s made %q, %v", form, made, err)
		}
	}
}

// made is a project of services that run an image, with their variables.
func (f *planFixture) made(t *testing.T, name string, list ...NewService) (Project, Environment, map[string]Service) {
	t.Helper()
	p, env, err := f.store.CreateProject(t.Context(), f.ws, name, "")
	if err != nil {
		t.Fatal(err)
	}
	made := map[string]Service{}
	for _, ns := range list {
		ns.ProjectID, ns.Kind = p.ID, "app"
		if ns.Config.Source.Type == "" {
			ns.Config.Source = model.SourceConfig{Type: model.SourceImage, Image: "nginx:1.27"}
		}
		sv, err := f.store.CreateService(t.Context(), ns)
		if err != nil {
			t.Fatal(err)
		}
		made[sv.Slug] = sv
	}
	return p, env, made
}

// again saves an environment as it is suggested and makes it in a project, every asked value being "given".
func (f *planFixture) again(t *testing.T, p Project, env Environment, into Project) []Service {
	t.Helper()
	var saved ProjectTemplate
	f.request(t, f.owner, http.MethodPost, "/projects/"+p.ID.String()+"/template", f.draft(t, p, env).as("T "+into.Name, env), &saved, http.StatusCreated)
	answers := map[string]string{}
	for _, a := range saved.Asks {
		answers[a.ID] = "given"
	}
	var list []Service
	f.request(t, f.owner, http.MethodPost, "/projects/"+into.ID.String()+"/templates/"+saved.ID.String(), useTemplateRequest{Answers: answers}, &list, http.StatusCreated)
	return list
}

func (f *planFixture) config(t *testing.T, sv Service, env Environment) model.ServiceConfig {
	t.Helper()
	inst, err := f.store.GetInstance(t.Context(), sv.ID, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	return inst.Config
}

func TestATemplateKeepsNoSecret(t *testing.T) {
	f := newPlanFixture(t)
	secret := map[string]string{
		"JDBC_URL":       "jdbc:postgresql://db.example.com/app?user=app&password=jdbcvalue",
		"MSSQL":          "Server=db;User Id=sa;Password=adovalue;",
		"LIBPQ":          "host=db user=app password=kvvalue",
		"MYSQL":          "app:govalue@tcp(db.example.com:3306)/app",
		"SMTP_URL":       "smtp://me@example.com:smtpvalue@smtp.example.com:587",
		"CACHE_URL":      "redis://default:ab/value=@cache.example.com:6379",
		"QUEUE_URL":      "amqp://app:p@value@queue.example.com",
		"ADMIN_PASSWORD": "482913",
		"SALT":           "saltvalue",
		"ROOT_URL":       "mysql://root:hunter2hunter2@db.example.com/x",
		"LEGACY_LOGIN":   "root/hunter2hunter2",
	}
	plain := map[string]string{
		"TOKEN_TTL":     "3600",
		"USE_PASSWORD":  "true",
		"PROFILE_URL":   "https://example.com:8080/@user",
		"SITE":          "https://example.com/a:b@c",
		"MONGO":         "mongodb://one:27017,two:27017/app?x=a@b",
		"CONTACT":       "me@example.com",
		"PASSWORD_HINT": "off",
		"LEADS_URL":     "redis://:${{OTHER}}@cache:6379",
		"LEADS":         "host=db password=${{OTHER}} user=app",
	}
	vars := map[string]string{"OTHER": "x"}
	for _, m := range []map[string]string{secret, plain} {
		for k, v := range m {
			vars[k] = v
		}
	}
	p, env, _ := f.made(t, "Secrets", NewService{Name: "api", Variables: vars})
	d := f.draft(t, p, env)
	seen := map[string]templateDraftValue{}
	for _, v := range d.Values {
		for _, at := range v.Places {
			seen[at.Key] = v
		}
	}
	for k := range secret {
		if v := seen[k]; !v.Secret || v.Value != "" || v.Suggested == useKeep {
			t.Errorf("%s is no secret: %+v", k, v)
		}
	}
	for k, value := range plain {
		if v := seen[k]; v.Secret || v.Value != value {
			t.Errorf("%s: %+v", k, v)
		}
	}
	if seen["SALT"].Suggested != useGenerate {
		t.Errorf("a salt is %s", seen["SALT"].Suggested)
	}
}

// A password that is an ordinary word is one only where a password stands.
func TestATemplateOfADatabaseCalledLikeItsPassword(t *testing.T) {
	f := newPlanFixture(t)
	p, env, made := f.made(t, "Word", NewService{Name: "api", Variables: map[string]string{
		"DATABASE_URL": "${{postgres.DATABASE_URL}}", "DB_USER": "postgres", "DB_HOST": "postgres", "DB_PASSWORD": "postgres",
		"WRITTEN": "postgresql://postgres:postgres@postgres:5432/postgres",
	}})
	db, _ := templateByKey("postgres")
	cfg, vars, err := f.s.instantiate(db, "", "postgres", "")
	if err != nil {
		t.Fatal(err)
	}
	vars["POSTGRES_PASSWORD"] = "postgres"
	if _, err := f.store.CreateService(t.Context(), NewService{ProjectID: p.ID, Name: "Postgres", Slug: "postgres", Kind: "database", Template: "postgres", Config: cfg, Variables: vars, VolumeMount: db.MountPath}); err != nil {
		t.Fatal(err)
	}
	var secrets []string
	for _, v := range f.draft(t, p, env).Values {
		if v.Secret {
			secrets = append(secrets, v.Places[0].name())
		}
	}
	if !slices.Equal(secrets, []string{"postgres.POSTGRES_PASSWORD"}) {
		t.Errorf("secrets: %v", secrets)
	}
	list := f.again(t, p, env, p)
	api := f.values(t, env.ID, list[slices.IndexFunc(list, func(sv Service) bool { return sv.Name == "api 2" || sv.Slug == "api-2" })])
	for k, want := range map[string]string{
		"DATABASE_URL": "${{Postgres 2.DATABASE_URL}}", "DB_USER": "postgres", "DB_HOST": "postgres-2", "DB_PASSWORD": "${{Postgres 2.POSTGRES_PASSWORD}}",
		"WRITTEN": "postgresql://postgres:${{Postgres 2.POSTGRES_PASSWORD}}@postgres-2:5432/postgres",
	} {
		if api[k] != want {
			t.Errorf("%s: %q, want %q", k, api[k], want)
		}
	}
	if v := f.values(t, env.ID, made["api"]); v["DB_HOST"] != "postgres" {
		t.Errorf("the first api has %v", v)
	}
}

// What is written out leads to the copy, in settings too, also when a new name is another's old one.
func TestATemplateLeadsToItself(t *testing.T) {
	f := newPlanFixture(t)
	job := model.ServiceConfig{Source: model.SourceConfig{Type: model.SourceHTTP, Request: &model.RequestConfig{
		URL: "http://api:3000/tick", Headers: []string{"Origin: https://shop.example.com"}, Body: `{"from":"https://shop.example.com/${{API_DOMAIN}}"}`}}}
	job.Deploy.CronSchedule = "0 3 * * *"
	web := model.ServiceConfig{}
	web.Deploy.StartCommand = "wait-for api:3000 -- serve"
	old := model.ServiceConfig{}
	old.Networking.Aliases = []string{"old-name", "mine"}
	p, env, made := f.made(t, "From",
		NewService{Name: "api", Config: old},
		NewService{Name: "api-2"},
		NewService{Name: "web", Config: web, Variables: map[string]string{
			"PORT_OF": "http://api:${{api.PORT}}/x", "A": "http://api:3000", "B": "http://api-2:3000", "HOSTS": "api:3000,api-2:3000", "API_HOST": "api", "NOTE": "api", "OLD": "http://old-name:3000", "MINE": "http://mine:3000"}},
		NewService{Name: "tick", Config: job, Variables: map[string]string{"API_DOMAIN": "api.partner.com"}},
		NewService{Name: "alone"})
	d, err := f.store.CreateDomain(t.Context(), made["api"].ID, env.ID, "shop.example.com", "custom", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetDomainProtected(t.Context(), d.ID, true); err != nil {
		t.Fatal(err)
	}
	// It is in another environment alone.
	f.exec(t, `DELETE FROM service_instances WHERE service_id=$1`, made["alone"].ID)

	taken := model.ServiceConfig{}
	taken.Networking.Aliases = []string{"old-name"}
	into, at, _ := f.made(t, "Into", NewService{Name: "api", Config: taken})
	list := f.again(t, p, env, into)
	if len(list) != 4 || list[0].Slug != "api-2" || list[1].Slug != "api-2-2" {
		t.Fatalf("%+v", list)
	}
	v := f.values(t, at.ID, list[2])
	for k, want := range map[string]string{
		"PORT_OF": "http://api-2:${{api-2.PORT}}/x", "A": "http://api-2:3000", "B": "http://api-2-2:3000", "HOSTS": "api-2:3000,api-2-2:3000", "API_HOST": "api-2", "NOTE": "api", "OLD": "http://api-2:3000", "MINE": "http://mine:3000",
	} {
		if v[k] != want {
			t.Errorf("%s: %q, want %q", k, v[k], want)
		}
	}
	if got := f.config(t, list[2], at).Deploy.StartCommand; got != "wait-for api-2:3000 -- serve" {
		t.Errorf("starts with %q", got)
	}
	if got := f.config(t, list[0], at).Networking.Aliases; !slices.Equal(got, []string{"mine"}) {
		t.Errorf("aliases %v", got)
	}
	req := f.config(t, list[3], at).Source.Request
	if req.URL != "http://api-2:3000/tick" || req.Headers[0] != "Origin: https://${{API_DOMAIN_2}}" || req.Body != `{"from":"https://${{API_DOMAIN_2}}/${{API_DOMAIN}}"}` {
		t.Errorf("asks %+v", req)
	}
	if v := f.values(t, at.ID, list[3]); v["API_DOMAIN"] != "api.partner.com" || v["API_DOMAIN_2"] != "${{api-2.SERVERA_PUBLIC_DOMAIN}}" {
		t.Errorf("the job has %v", v)
	}
	if n := f.count(t, `SELECT count(*) FROM domains WHERE service_id=$1 AND protected`, list[0].ID); n != 1 {
		t.Errorf("%d addresses behind sign-in", n)
	}
}

// A project from Railway has names no other project has.
func TestATemplateOfAProjectFromRailway(t *testing.T) {
	f := newPlanFixture(t)
	p, env, _ := f.made(t, "Rail", NewService{Name: "api"}, NewService{Name: "web", Variables: map[string]string{
		"API": "http://${{api.RAILWAY_PRIVATE_DOMAIN}}:3000", "WRITTEN": "http://api.railway.internal:3000", "SELF": "${{RAILWAY_PUBLIC_DOMAIN}}", "SHA": "${{api.RAILWAY_GIT_COMMIT_SHA}}",
	}})
	f.exec(t, `UPDATE projects SET railway_compat=true WHERE id=$1`, p.ID)
	into, at, _ := f.made(t, "New")
	list := f.again(t, p, env, into)
	v := f.values(t, at.ID, list[1])
	for k, want := range map[string]string{
		"API": "http://${{api.SERVERA_PRIVATE_DOMAIN}}:3000", "WRITTEN": "http://api.servera.internal:3000", "SELF": "${{SERVERA_PUBLIC_DOMAIN}}", "SHA": "${{api.RAILWAY_GIT_COMMIT_SHA}}",
	} {
		if v[k] != want {
			t.Errorf("%s: %q, want %q", k, v[k], want)
		}
	}
}
