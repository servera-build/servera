package server

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/servera-build/servera/internal/compose"
	catalogfiles "github.com/servera-build/servera/templates"
)

// Every template loads and carries over completely (ADR 0040): what it says, it creates.
func TestTemplates(t *testing.T) {
	list, errs := loadedStacks()
	for _, err := range errs {
		t.Error(err)
	}
	dirs, _ := fs.ReadDir(catalogfiles.Files, ".")
	if len(list) != len(dirs) || len(list) == 0 {
		t.Fatalf("%d templates loaded of %d directories", len(list), len(dirs))
	}
	icons := map[string]string{}
	for _, st := range list {
		if st.Name == "" || st.Description == "" || st.Category == "" || st.License == "" || !strings.HasPrefix(st.Website, "https://") {
			t.Errorf("%s: x-servera needs name, description, category, license and an https website", st.Key)
		}
		if (st.Mark.Color == "") == !st.Mark.Full || st.Mark.Color != "" && st.Mark.Full {
			t.Errorf("%s: the icon is a colour (color) or a full-colour logo (full: true)", st.Key)
		}
		if other, ok := icons[st.Icon]; ok {
			t.Errorf("%s: icon id %q is %s's too", st.Key, st.Icon, other)
		}
		icons[st.Icon] = st.Key
		if !stackKey.MatchString(st.Key) {
			t.Errorf("%s: a key is lowercase letters, digits and dashes", st.Key)
		}
		checkIcon(t, st.Key)

		plan, err := compose.Parse(context.Background(), []byte(st.content), nil, compose.Options{Offered: offeredVersions, Buckets: true})
		if err != nil {
			t.Errorf("%s: %v", st.Key, err)
			continue
		}
		if len(plan.Notes) > 0 || len(plan.Skipped) > 0 {
			t.Errorf("%s: not carried over: %v %v", st.Key, plan.Notes, plan.Skipped)
		}
		for _, v := range plan.Variables {
			if v.Default == "" && !v.Secret {
				t.Errorf("%s: ${%s} has no default, so it would be generated, but its name does not say it is a secret", st.Key, v.Name)
			}
		}
		apps := 0
		for _, sv := range plan.Services {
			if len(sv.NotCarried) > 0 {
				t.Errorf("%s/%s: not carried over: %v", st.Key, sv.Name, sv.NotCarried)
			}
			if sv.Database != "" && !sv.Managed {
				t.Errorf("%s/%s: %s is not a database Servera manages", st.Key, sv.Name, sv.Image)
			}
			if sv.Database == compose.Bucket {
				continue
			}
			if sv.Managed {
				// A database offered in one version (MongoDB) has no Versions, so the file's tag picks none.
				tpl, _ := templateByKey(sv.Database)
				offered := sv.Version == ""
				if len(tpl.Versions) > 0 {
					offered = slices.Contains(tpl.Versions, sv.Version)
				}
				if !offered {
					t.Errorf("%s/%s: %s %s is not offered (%v)", st.Key, sv.Name, sv.Database, sv.Version, tpl.Versions)
				}
				continue
			}
			apps++
			if sv.Image == "" || sv.Build != nil {
				t.Errorf("%s/%s: a template's app runs an image", st.Key, sv.Name)
			}
		}
		if apps == 0 || !st.Services[0].Domain || st.Services[0].Port == 0 {
			t.Errorf("%s: the first app publishes an HTTP port, for its domain", st.Key)
		}
		// Every secret is new each time.
		a, _ := stackSecrets(context.Background(), st)
		b, _ := stackSecrets(context.Background(), st)
		for k, v := range a {
			if len(v) != 32 || v == b[k] {
				t.Errorf("%s: %s is not a new 32-character secret", st.Key, k)
			}
		}
	}
}

// unsafeSVG finds what an icon must not have: it is served from the dashboard's origin.
var unsafeSVG = regexp.MustCompile(`(?i)<script|\son[a-z]+\s*=|<foreignobject|javascript:|(href|src)\s*=\s*["']?\s*(https?:|//|data:)|@import|url\(\s*["']?(https?:|//)`)

func checkIcon(t *testing.T, key string) {
	t.Helper()
	svg, err := fs.ReadFile(catalogfiles.Files, key+"/icon.svg")
	if err != nil {
		t.Errorf("%s: icon.svg: %v", key, err)
		return
	}
	if !strings.Contains(string(svg), "<svg") || len(svg) > 64<<10 {
		t.Errorf("%s: icon.svg is an SVG of at most 64 KiB", key)
	}
	if m := unsafeSVG.FindString(string(svg)); m != "" {
		t.Errorf("%s: icon.svg has %q; an icon is plain shapes", key, m)
	}
}

func TestUnsafeSVG(t *testing.T) {
	for _, bad := range []string{`<svg><script>x</script></svg>`, `<svg onload="x()">`, `<svg><a href="https://x">`,
		`<svg><image href="data:image/png;base64,AA"/>`, `<svg><style>@import url(//x)</style>`, `<svg><foreignObject/>`} {
		if !unsafeSVG.MatchString(bad) {
			t.Errorf("not caught: %s", bad)
		}
	}
	if unsafeSVG.MatchString(`<svg xmlns="http://www.w3.org/2000/svg" style="isolation:isolate"><path d="M0 0"/></svg>`) {
		t.Error("a plain SVG is refused")
	}
}

func TestStackIcon(t *testing.T) {
	s := &Server{}
	r := chi.NewRouter()
	r.Get("/stacks/{key}/icon.svg", s.stackIcon)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stacks/n8n/icon.svg", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("n8n's icon: %d %v", rec.Code, rec.Header())
	}
	for _, bad := range []string{"/stacks/..%2ftemplates.go/icon.svg", "/stacks/none/icon.svg"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, bad, nil))
		if rec.Code == 200 {
			t.Errorf("%s answered 200", bad)
		}
	}
}

// A retired template leaves the list unless asked for, keeping its mark for the services made from it.
func TestRetiredTemplates(t *testing.T) {
	s := &Server{}
	keysOf := func(url string) []string {
		rec := httptest.NewRecorder()
		s.listStacks(rec, httptest.NewRequest(http.MethodGet, url, nil))
		var list []Stack
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, st := range list {
			keys = append(keys, st.Key)
		}
		return keys
	}
	if slices.Contains(keysOf("/stacks"), "flowise") {
		t.Error("the retired Flowise template is offered")
	}
	if !slices.Contains(keysOf("/stacks?retired=true"), "flowise") {
		t.Error("the retired Flowise template is missing where its mark is looked up")
	}
}

// The Overview of a template's app shows who to sign in as the first time, so what the template says
// of it is on that app, and a template that makes an account says so.
func TestTemplatesSaySignIn(t *testing.T) {
	account := regexp.MustCompile(`(ADMIN|ROOT|SUPERUSER|INITIALLOGIN)\w*PASS`)
	list, _ := loadedStacks()
	for _, st := range list {
		plan, err := planStack(context.Background(), st, nil)
		if err != nil {
			t.Fatal(err)
		}
		if st.SignIn == nil {
			for _, sv := range plan.Services {
				for k := range sv.Variables {
					if !sv.Managed && account.MatchString(k) {
						t.Errorf("%s/%s: %s looks like an account's password; name it under signIn", st.Key, sv.Name, k)
					}
				}
			}
			continue
		}
		app := plan.Services[slices.IndexFunc(plan.Services, func(s compose.Service) bool { return s.Name == st.Services[0].Ref })]
		if app.Variables[st.SignIn.PasswordVariable] == "" {
			t.Errorf("%s: the app people open (%s) has no variable %q for its password", st.Key, app.Name, st.SignIn.PasswordVariable)
		}
		if v := st.SignIn.UserVariable; v != "" && app.Variables[v] == "" {
			t.Errorf("%s: the app people open (%s) has no variable %q for its user", st.Key, app.Name, v)
		}
		if p := st.SignIn.Path; p != "" && !strings.HasPrefix(p, "/") {
			t.Errorf("%s: the path %q starts with a slash", st.Key, p)
		}
	}
}

func TestFirstSignIn(t *testing.T) {
	for _, tc := range []struct {
		name, icon string
		vars       map[string]string
		want       bool
	}{
		{"has its password", "umami", map[string]string{"UMAMI_ADMIN_PASSWORD": "x"}, true},
		{"its password was taken away", "umami", map[string]string{}, false},
		{"another service of the template", "chatwoot", map[string]string{"RAILS_ENV": "production"}, false},
		{"its user was taken away", "chatwoot", map[string]string{"CHATWOOT_ADMIN_PASSWORD": "x"}, false},
		{"a template without an account", "n8n", map[string]string{"UMAMI_ADMIN_PASSWORD": "x"}, false},
		{"not from a template", "", map[string]string{"ADMIN_PASSWORD": "x"}, false},
	} {
		if got := firstSignIn(tc.icon, tc.vars); (got != nil) != tc.want {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
}

// What the first templates created before ADR 0040 they still create: the same databases, the
// same apps, and the connections and own URL references that were Servera references before.
func TestTemplatesKeepTheirWiring(t *testing.T) {
	want := map[string]map[string]string{
		"n8n":       {"DB_POSTGRESDB_PASSWORD": "${{postgres.POSTGRES_PASSWORD}}", "N8N_HOST": "${{SERVERA_PUBLIC_DOMAIN}}"},
		"umami":     {"DATABASE_URL": "postgresql://umami:${{postgres.POSTGRES_PASSWORD}}@postgres:5432/umami"},
		"metabase":  {"MB_DB_PASS": "${{postgres.POSTGRES_PASSWORD}}", "MB_SITE_URL": "https://${{SERVERA_PUBLIC_DOMAIN}}"},
		"gitea":     {"GITEA__database__PASSWD": "${{postgres.POSTGRES_PASSWORD}}"},
		"ghost":     {"database__connection__password": "${{mysql.MYSQL_ROOT_PASSWORD}}"},
		"directus":  {"DB_CONNECTION_STRING": "postgresql://directus:${{postgres.POSTGRES_PASSWORD}}@postgres:5432/directus"},
		"budibase":  {"LANG": "C.UTF-8"},
		"glitchtip": {"VALKEY_URL": "redis://default:${{redis.REDIS_PASSWORD}}@redis:6379/0"},
	}
	for key, vars := range want {
		st, ok := stackByKey(key)
		if !ok {
			t.Errorf("%s is missing", key)
			continue
		}
		plan, err := planStack(context.Background(), st, nil)
		if err != nil {
			t.Fatal(err)
		}
		app := plan.Services[slices.IndexFunc(plan.Services, func(s compose.Service) bool { return !s.Managed })]
		for k, v := range vars {
			if app.Variables[k] != v {
				t.Errorf("%s: %s = %q, want %q", key, k, app.Variables[k], v)
			}
		}
	}
	st, _ := stackByKey("glitchtip")
	plan, _ := planStack(context.Background(), st, nil)
	for _, sv := range plan.Services {
		if sv.Database == "postgres" && !slices.Equal(sv.Settings, []string{"max_locks_per_transaction=512"}) {
			t.Errorf("GlitchTip's Postgres settings: %v", sv.Settings)
		}
	}
	if st, _ := stackByKey("uptime-kuma"); st.Icon != "uptimekuma" || st.Services[0].Name != "Uptime Kuma" {
		t.Errorf("Uptime Kuma keeps its stored icon name and card name: %+v", st)
	}
}
