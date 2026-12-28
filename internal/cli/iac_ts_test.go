package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTS(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "servera.ts")
}

func TestEvalServeraTS(t *testing.T) {
	path := writeTS(t, map[string]string{
		"shared.ts": `export const region = (env: string) => env === "production" ? "eu" : "dev";`,
		"servera.ts": `
import { defineConfig, service, postgres, shared, secret } from "servera/config";
import { region } from "./shared";

export default defineConfig(({ environment }) => {
  const db = postgres({ backup: { schedule: "0 3 * * *", retentionDays: 30 }, tcpProxy: environment === "production" });
  const api = service("api", {
    source: { repo: "acme/api", branch: environment === "production" ? "main" : "develop" },
    deploy: { replicas: environment === "production" ? 3 : 1, healthcheckPath: "/health" },
    variables: { DATABASE_URL: db.ref("DATABASE_URL"), REGION: region(environment), LOG: shared("LOG_LEVEL"), STRIPE: secret("TEST_STRIPE_KEY") },
    domains: ["generated", { hostname: "api.example.com", port: 8080 }],
    volumes: ["/data"],
  });
  return { project: "shop", sharedVariables: { LOG_LEVEL: "info" }, services: [db, api] };
});`,
	})
	t.Setenv("TEST_STRIPE_KEY", "sk_test_123")
	doc, err := evalServeraTS(path, "production")
	if err != nil {
		t.Fatal(err)
	}
	if doc.Project != "shop" || doc.Environment != "production" || doc.SharedVariables["LOG_LEVEL"] != "info" {
		t.Fatalf("doc header: %+v", doc)
	}
	db, api := doc.Services["Postgres"], doc.Services["api"]
	if db.Template != "postgres" || len(db.TCPProxies) != 1 || db.TCPProxies[0] != 5432 {
		t.Fatalf("db: %+v", db)
	}
	src := api.Config["source"].(map[string]any)
	if src["type"] != "repo" || src["branch"] != "main" || api.Config["deploy"].(map[string]any)["replicas"] != float64(3) {
		t.Fatalf("api config: %+v", api.Config)
	}
	v := api.Variables
	if v["DATABASE_URL"] != "${{Postgres.DATABASE_URL}}" || v["REGION"] != "eu" || v["LOG"] != "${{shared.LOG_LEVEL}}" || v["STRIPE"] != "sk_test_123" {
		t.Fatalf("variables: %+v", v)
	}
	if len(api.Domains) != 2 || !api.Domains[0].Generated || api.Domains[1].Hostname != "api.example.com" || api.Domains[1].Port != 8080 {
		t.Fatalf("domains: %+v", api.Domains)
	}

	staging, err := evalServeraTS(path, "staging")
	if err != nil {
		t.Fatal(err)
	}
	if staging.Services["api"].Config["source"].(map[string]any)["branch"] != "develop" || len(staging.Services["Postgres"].TCPProxies) != 0 {
		t.Fatalf("staging differs wrongly: %+v", staging.Services)
	}
}

// The file is imported by its name beside the entry, never by its whole path: one on Windows begins
// with a drive letter (C:\), which reads as the name of a package, and those are refused.
func TestServeraTSEntryImportsALocalFile(t *testing.T) {
	path := writeTS(t, map[string]string{"servera.ts": ""})
	entry := serveraTSEntry(path)
	if !strings.HasPrefix(entry, `import config from "./servera.ts";`) {
		t.Errorf("the entry of %s does not import ./servera.ts:\n%s", path, entry)
	}
}

func TestEvalServeraTSErrors(t *testing.T) {
	cases := map[string]string{
		"unknown option": `import { defineConfig, service } from "servera/config";
export default defineConfig({ project: "p", services: [service("a", { replica: 2 } as any)] });`,
		"missing secret": `import { defineConfig, service, secret } from "servera/config";
export default defineConfig({ project: "p", services: [service("a", { variables: { K: secret("SURELY_NOT_SET_42") } })] });`,
		"no file system": `import { readFileSync } from "fs";
export default { project: readFileSync("/etc/hostname", "utf8"), services: [] };`,
		"too slow": `while (true) {}
export default { project: "p", services: [] };`,
		"duplicate": `import { defineConfig, service } from "servera/config";
export default defineConfig({ project: "p", services: [service("a"), service("a")] });`,
		"syntax": `export default {`,
		"two sources": `import { defineConfig, service } from "servera/config";
export default defineConfig({ project: "p", services: [service("a", { source: { image: "nginx", request: { url: "https://a.dev" } } as any })] });`,
		"unknown source key": `import { defineConfig, service } from "servera/config";
export default defineConfig({ project: "p", services: [service("a", { source: { repo: "x/y", brunch: "main" } as any })] });`,
		"unknown domain key": `import { defineConfig, service } from "servera/config";
export default defineConfig({ project: "p", services: [service("a", { domains: ["generated", { hostname: "a.example.com", protected: true } as any] })] });`,
		"a newer format": `import { defineConfig } from "servera/config";
export default defineConfig({ project: "p", format: 2, services: [] } as any);`,
		"a kind": `import { defineConfig, service } from "servera/config";
export default defineConfig({ project: "p", services: [service("a", { source: { type: "image", image: "nginx" } as any })] });`,
		"a function": `import { defineConfig, service } from "servera/config";
export default defineConfig({ project: "p", services: [service("fn", { source: { bundle: "0", repo: "x/y", runtime: "node" } as any })] });`,
	}
	want := map[string]string{"unknown option": "a.replica is not a key this CLI knows",
		"unknown source key": "a.source.brunch is not a key this CLI knows. Did you mean branch? A newer one may know it: run servera upgrade",
		"unknown domain key": "a.domains[1].protected is not a key this CLI knows. There are hostname, generated, port.",
		"a newer format":     "format is not a key this CLI knows",
		"a kind":             "a.source.type is not needed in servera.ts",
		"a function":         "fn.source.runtime is a function's, and servera.ts does not describe functions yet: leave the service out (apply keeps it as it is), or use servera.json. A newer CLI may describe them: run servera upgrade",
		"missing secret":     "SURELY_NOT_SET_42", "no file system": "fs",
		"too slow": "longer than 5s", "duplicate": "defined twice", "syntax": "servera.ts", "two sources": `"request" beside "image"`}
	for name, src := range cases {
		_, err := evalServeraTS(writeTS(t, map[string]string{"servera.ts": src}), "production")
		if err == nil || !strings.Contains(err.Error(), want[name]) {
			t.Errorf("%s: got %v, want error containing %q", name, err, want[name])
		}
	}
}

func TestGenerateServeraTSRoundTrip(t *testing.T) {
	doc := iacDoc{Project: "shop", Environment: "production", SharedVariables: map[string]string{"LOG_LEVEL": "info"},
		Services: map[string]iacService{
			"Postgres": {Template: "postgres", Config: map[string]any{"backup": map[string]any{"schedule": "0 3 * * *", "retentionDays": float64(30)}},
				Volumes: []string{"/var/lib/postgresql"}, TCPProxies: []int{5432}},
			"web-api": {Config: map[string]any{"source": map[string]any{"type": "repo", "repo": "acme/api", "branch": "main", "autoDeploy": true},
				"deploy": map[string]any{"replicas": float64(2)}},
				Variables: map[string]string{"DATABASE_URL": "${{Postgres.DATABASE_URL}}", "LOG": "${{shared.LOG_LEVEL}}", "MIXED": "x-${{Postgres.PGHOST}}", "Q": `a"b`},
				Domains:   []iacDomain{{Generated: true}, {Hostname: "api.example.com", Port: 8080}}},
			"checked": {Config: map[string]any{"source": map[string]any{"type": "repo", "repo": "acme/docs", "autoDeploy": false, "waitForCI": true}}},
			"class": {Config: map[string]any{"source": map[string]any{"type": "image", "image": "nginx:1.27",
				"autoUpdate": map[string]any{"days": []any{float64(0), float64(6)}, "startHour": float64(2), "endHour": float64(5)}}}},
			"ping": {Config: map[string]any{"source": map[string]any{"type": "http", "request": map[string]any{"url": "https://example.com/${{PATH_KEY}}", "headers": []any{"X-Key: a"}, "retries": float64(3)}},
				"deploy": map[string]any{"cronSchedule": "0 * * * *"}}},
			"uploaded": {Config: map[string]any{"deploy": map[string]any{"replicas": float64(1)}}},
		}}
	src := generateServeraTS(doc, nil)
	if out := os.Getenv("SERVERA_DUMP_TS"); out != "" { // for type-checking with tsc
		_ = os.WriteFile(out, []byte(src), 0o644)
	}
	for _, want := range []string{`postgresService.ref("DATABASE_URL")`, `shared("LOG_LEVEL")`, `tcpProxy: true`, `"generated"`, `const classService = service("class"`, "autoDeploy: true"} {
		if !strings.Contains(src, want) {
			t.Errorf("generated code lacks %s:\n%s", want, src)
		}
	}
	got, err := evalServeraTS(writeTS(t, map[string]string{"servera.ts": src}), "production")
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	a, _ := json.Marshal(normalize(doc))
	b, _ := json.Marshal(normalize(got))
	if string(a) != string(b) {
		t.Fatalf("round trip differs:\nwant %s\ngot  %s\n%s", a, b, src)
	}
}

// What a source of another type left in the settings is not written: the file would be read as that type.
func TestGenerateServeraTSWritesOneSource(t *testing.T) {
	left := func(kind string) iacService {
		return iacService{Config: map[string]any{"source": map[string]any{"type": kind, "autoDeploy": false, "image": "nginx:1.27", "repo": "acme/api", "branch": "main",
			"waitForCI": true, "autoUpdate": map[string]any{"startHour": 2, "endHour": 5}, "request": map[string]any{"url": "https://example.com"}}}}
	}
	src := generateServeraTS(iacDoc{Project: "shop", Services: map[string]iacService{"http": left("http"), "image": left("image"), "repo": left("repo")}}, nil)
	got, err := evalServeraTS(writeTS(t, map[string]string{"servera.ts": src}), "production")
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	for kind, s := range got.Services {
		if read, _ := s.Config["source"].(map[string]any); read["type"] != kind {
			t.Errorf("%s is read as %v\n%s", kind, read, src)
		}
	}
	if strings.Count(src, "autoDeploy") != 1 || strings.Count(src, "waitForCI") != 1 || strings.Count(src, "autoUpdate") != 1 {
		t.Errorf("a source has settings of another type:\n%s", src)
	}
}

// Read as service(), a function from a repository would become a build of it and a bucket an empty app.
func TestGenerateServeraTSLeavesOutWhatItCannotSay(t *testing.T) {
	src := generateServeraTS(iacDoc{Project: "shop", Services: map[string]iacService{
		"fn":       {Config: map[string]any{"source": map[string]any{"type": "code", "runtime": "node", "repo": "acme/fn", "bundle": "0"}}},
		"written":  {Config: map[string]any{"source": map[string]any{"type": "code", "runtime": "bun", "bundle": "0"}}},
		"Files\nx": {Template: "bucket", Config: map[string]any{}, Volumes: []string{"/data"}},
		"web": {Config: map[string]any{"source": map[string]any{"type": "image", "image": "nginx:1.27"}},
			Variables: map[string]string{"BUCKET": "${{fn.URL}}"}},
	}}, []string{"web also uses a\nb's volume"})
	for _, want := range []string{"  // web also uses a b's volume\n", `// "fn": a function, not`, `// "written": a function, not`, `// "Files\nx": a bucket, not`, `"${{fn.URL}}"`, "services: [web]"} {
		if !strings.Contains(src, want) {
			t.Errorf("the file lacks %s:\n%s", want, src)
		}
	}
	got, err := evalServeraTS(writeTS(t, map[string]string{"servera.ts": src}), "production")
	if err != nil || len(got.Services) != 1 {
		t.Errorf("%v, %v\n%s", got.Services, err, src)
	}
}

// Earlier versions wrote autoDeploy beside an image; such files are in people's repositories.
func TestServeraTSReadsWhatPullWroteBefore(t *testing.T) {
	doc, err := evalServeraTS(writeTS(t, map[string]string{"servera.ts": `
import { defineConfig, service } from "servera/config";
export default defineConfig(({ environment }) => {
  const web = service("web", {
    source: {
      autoDeploy: false,
      image: "nginx:1.27",
    },
  });

  return {
    project: "shop",
    services: [web],
  };
});`}), "production")
	if src, _ := doc.Services["web"].Config["source"].(map[string]any); err != nil || src["type"] != "image" || len(src) != 2 {
		t.Errorf("read as %v, %v", src, err)
	}
}

// A Postgres database's version and extensions (ADR 0027): the version goes with its creation, the
// extensions into its configuration, sorted; they are refused on other services.
func TestServeraTSPostgresExtensions(t *testing.T) {
	path := writeTS(t, map[string]string{"servera.ts": `
import { defineConfig, postgres } from "servera/config";
export default defineConfig({ project: "shop", services: [postgres({ version: "17", extensions: ["vector", "pg_cron"] })] });`})
	doc, err := evalServeraTS(path, "production")
	if err != nil {
		t.Fatal(err)
	}
	db := doc.Services["Postgres"]
	exts, _ := json.Marshal(db.Config["database"])
	if db.Version != "17" || string(exts) != `{"extensions":["pg_cron","vector"]}` {
		t.Fatalf("db: version %q, database %s", db.Version, exts)
	}
	bad := writeTS(t, map[string]string{"servera.ts": `
import { defineConfig, redis } from "servera/config";
export default defineConfig({ project: "shop", services: [redis({ extensions: ["vector"] })] });`})
	if _, err := evalServeraTS(bad, "production"); err == nil || !strings.Contains(err.Error(), "extensions are for Postgres") {
		t.Fatalf("redis with extensions: %v", err)
	}
	cache := writeTS(t, map[string]string{"servera.ts": `
import { defineConfig, redis } from "servera/config";
export default defineConfig({ project: "shop", services: [redis({ version: "8" })] });`})
	if doc, err := evalServeraTS(cache, "production"); err != nil || doc.Services["Redis"].Version != "8" {
		t.Fatalf("redis with a version: %v", err)
	}
	old := writeTS(t, map[string]string{"servera.ts": `
import { defineConfig, redis } from "servera/config";
export default defineConfig({ project: "shop", services: [redis({ version: "7" })] });`})
	if _, err := evalServeraTS(old, "production"); err == nil || !strings.Contains(err.Error(), "choose 9, 8") {
		t.Fatalf("redis with an unknown version: %v", err)
	}
}

// A sealed variable is neither set nor pruned by a config file: its value cannot be compared, and
// the file must not undo it (ADR 0051).
func TestVarDiffLeavesSealedVariables(t *testing.T) {
	cur := map[string]string{"PLAIN": "a", "OLD": "x"}
	sealed := map[string]bool{"API_KEY": true}
	set, remove := varDiff(cur, map[string]string{"PLAIN": "b", "API_KEY": "from-file"}, sealed, true)
	if len(set) != 1 || set["PLAIN"] != "b" {
		t.Errorf("set %v", set)
	}
	if len(remove) != 1 || remove[0] != "OLD" {
		t.Errorf("remove %v", remove)
	}
}

// What the guide shows and `config init` begins with is a file this CLI reads.
func TestTheGuidesServeraTSIsRead(t *testing.T) {
	guide, err := os.ReadFile("../../docs/guides/config-as-code.md")
	if err != nil {
		t.Fatal(err)
	}
	_, example, _ := strings.Cut(string(guide), "```ts\n")
	example, _, _ = strings.Cut(example, "```")
	t.Setenv("STRIPE_SECRET_KEY", "sk_test_123")
	for name, src := range map[string]string{"the guide's": example, "the starter": starterServeraTS} {
		if doc, err := evalServeraTS(writeTS(t, map[string]string{"servera.ts": src}), "production"); err != nil || len(doc.Services) < 2 {
			t.Errorf("%s: %v, %v", name, doc.Services, err)
		}
	}
}
