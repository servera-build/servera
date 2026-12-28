package cli

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// templateShop is an installation with a saved template, Shop, and a built-in one, n8n. It keeps what it is sent.
func templateShop(t *testing.T) *map[string]map[string]any {
	t.Helper()
	got := &map[string]map[string]any{}
	installation(t, func(method, path string, body map[string]any) (int, string) {
		if method != http.MethodGet {
			(*got)[method+" "+path] = body
		}
		switch method + " " + path {
		case "GET /me":
			return 200, `{"workspaces":[{"id":"w1","name":"Acme"},{"id":"w2","name":"Not mine to list"}]}`
		case "GET /projects/p1":
			return 200, `{"project":{"id":"p1","workspaceId":"w1"},"environments":[{"id":"e1","name":"production"}]}`
		case "GET /stacks":
			return 200, `[{"key":"n8n","name":"n8n","description":"Workflows","category":"Automation"}]`
		case "GET /templates":
			return 200, `[{"key":"postgres","name":"PostgreSQL"}]`
		case "GET /workspaces/w1/templates":
			return 200, `[{"id":"t1","name":"Shop","description":"","services":[{"name":"api"},{"name":"worker"}],"asks":[{"id":"api.STRIPE_API_KEY","key":"STRIPE_API_KEY","secret":true,"for":["api"]}],"notes":["web and worker share the volume uploads."]},
				{"id":"t2","name":"n8n","description":"ours","services":[],"asks":[]}]`
		case "GET /workspaces/w2/templates":
			return 403, `{"error":"forbidden"}`
		case "POST /projects/p1/templates/t1", "POST /projects/p1/stacks/n8n":
			return 201, `[{"id":"s8","name":"api"},{"id":"s9","name":"worker"}]`
		case "GET /projects/p1/template":
			return 200, `{"values":[{"places":[{"service":"api","key":"JWT_SECRET"},{"service":"worker","key":"JWT_SECRET"}],"secret":true,"suggested":"generate"},
				{"places":[{"service":"api","key":"NOTE"}],"value":"hello","suggested":"keep"},{"places":[{"service":"","key":"REGION"}],"value":"eu","suggested":"keep"}],"notes":["web and worker share the volume uploads."]}`
		case "POST /projects/p1/template":
			return 201, `{"id":"t3","name":"Mine","services":[],"asks":[],"notes":["web and worker share the volume uploads."]}`
		case "DELETE /workspaces/w1/templates/t1":
			return 204, ``
		}
		return shop(method, path, body)
	})
	return got
}

func TestSavedTemplatesInTheCLI(t *testing.T) {
	got := templateShop(t)
	out, err := said(t, "templates")
	for _, want := range []string{"api, worker", "servera add -t Shop", "servera add -t t2", "servera add -t n8n", "servera add -d postgres"} {
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("templates: %v, no %q in\n%s", err, want, out)
		}
	}

	if _, err := said(t, "add", "-t", "shop"); err == nil || !strings.Contains(err.Error(), "Shop asks for api.STRIPE_API_KEY") {
		t.Errorf("without its answer: %v", err)
	}
	if _, err := said(t, "add", "-t", "shop", "-v", "STRIPE_API_KEY=a", "-v", "STRIPE_KEY=b"); err == nil || !strings.Contains(err.Error(), "does not ask for STRIPE_KEY") {
		t.Errorf("an answer it did not ask for: %v", err)
	}
	if len(*got) != 0 {
		t.Fatalf("something was made: %v", *got)
	}
	for _, given := range []string{"STRIPE_API_KEY=sk=1", "api.STRIPE_API_KEY=sk=1"} {
		clear(*got)
		out, err := said(t, "add", "-t", "shop", "-v", given)
		if raw, _ := json.Marshal((*got)["POST /projects/p1/templates/t1"]); err != nil || !strings.Contains(out, "worker") || string(raw) != `{"answers":{"api.STRIPE_API_KEY":"sk=1"}}` {
			t.Errorf("%s: %v, sent %s\n%s", given, err, raw, out)
		}
	}
	clear(*got)
	if _, err := said(t, "add", "-t", "n8n"); err != nil || (*got)["POST /projects/p1/stacks/n8n"] == nil {
		t.Errorf("the built-in template goes first: %v, %v", err, *got)
	}

	clear(*got)
	if _, err := said(t, "templates", "save", "Mine", "-y", "--ask", "api.NOTE", "--ask", "NOPE"); err == nil || !strings.Contains(err.Error(), "NOPE") || len(*got) != 0 {
		t.Errorf("a variable that is not there: %v, %v", err, *got)
	}
	if _, err := said(t, "templates", "save", "Mine"); err == nil || len(*got) != 0 {
		t.Errorf("saved without a yes: %v", err)
	}
	_, err = said(t, "templates", "save", "Mine", "-y", "--ask", "NOTE")
	raw, _ := json.Marshal((*got)["POST /projects/p1/template"])
	if want := `{"description":"","environmentId":"e1","name":"Mine","values":[{"key":"JWT_SECRET","service":"api","use":"generate"},{"key":"JWT_SECRET","service":"worker","use":"generate"},{"key":"NOTE","service":"api","use":"ask"},{"key":"REGION","service":"","use":"keep"}]}`; err != nil || string(raw) != want {
		t.Errorf("save: %v\n got %s\nwant %s", err, raw, want)
	}

	if _, err := said(t, "templates", "delete", "Shop"); err == nil || (*got)["DELETE /workspaces/w1/templates/t1"] != nil {
		t.Errorf("deleted without a yes: %v", err)
	}
	clear(*got)
	if _, err := said(t, "templates", "delete", "Shop", "-y"); err != nil || len(*got) != 1 {
		t.Errorf("delete: %v, %v", err, *got)
	}
}

func TestSavedTemplatesForAgents(t *testing.T) {
	got := templateShop(t)
	call := agentCall(t)
	text := func(tool string, args map[string]any) (string, bool) {
		res := call(tool, args)
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	if out, bad := text("describe-template", map[string]any{"template": "shop"}); bad || !strings.Contains(out, `"kind": "saved"`) || !strings.Contains(out, "api.STRIPE_API_KEY") {
		t.Errorf("describe: %s", out)
	}
	if out, bad := text("deploy-template", map[string]any{"template": "Shop"}); !bad || !strings.Contains(out, "ask the person") {
		t.Errorf("without its answer: %s", out)
	}
	if out, bad := text("save-template", map[string]any{"dryRun": true, "values": map[string]string{"NOTE": "ask"}}); bad || !strings.Contains(out, `"use": "ask"`) || len(*got) != 0 {
		t.Errorf("dry run: %s, sent %v", out, *got)
	}
	if out, bad := text("save-template", map[string]any{"values": map[string]string{"NOTE": "forget"}}); !bad || len(*got) != 0 {
		t.Errorf("no such choice: %s", out)
	}
	if out, bad := text("deploy-template", map[string]any{"template": "Shop", "answers": map[string]string{"api.STRIPE_API_KEY": ""}}); bad || (*got)["POST /projects/p1/templates/t1"] == nil {
		t.Errorf("deploy: %s", out)
	}
	if out, bad := text("save-template", map[string]any{}); bad || (*got)["POST /projects/p1/template"]["name"] != "shop" {
		t.Errorf("save: %s", out)
	}
	if out, bad := text("delete-template", map[string]any{"template": "t1"}); bad {
		t.Errorf("delete: %s", out)
	}
}

// Everything that finds a template takes a built-in one before a saved one of its name.
func TestABuiltinTemplateGoesBeforeASavedOne(t *testing.T) {
	got := templateShop(t)
	call := agentCall(t)
	text := func(tool string, args map[string]any) (string, bool) {
		res := call(tool, args)
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	for ref, want := range map[string]string{"N8N": `"kind": "app"`, "t2": `"description": "ours"`, "postgresql": `"kind": "database"`, "Shop": `"key": "t1"`} {
		if out, bad := text("describe-template", map[string]any{"template": ref}); bad || !strings.Contains(out, want) {
			t.Errorf("describe %s: no %s in %s", ref, want, out)
		}
	}
	for _, ref := range []string{"n8n", "postgres"} {
		if out, bad := text("deploy-template", map[string]any{"template": ref, "answers": map[string]string{"api.X": "sk"}}); !bad || !strings.Contains(out, "takes no answers") || len(*got) != 0 {
			t.Errorf("%s with answers: %s, sent %v", ref, out, *got)
		}
	}
	if out, bad := text("deploy-template", map[string]any{"template": "n8n"}); bad || (*got)["POST /projects/p1/stacks/n8n"] == nil {
		t.Errorf("deploy: %s", out)
	}
}

func TestSavedTemplatesThatATokenCannotRead(t *testing.T) {
	sent := installation(t, func(method, path string, body map[string]any) (int, string) {
		switch method + " " + path {
		case "GET /me":
			return 200, `{"workspaces":[{"id":"w1","name":"Acme"}]}`
		case "GET /projects/p1":
			return 200, `{"project":{"id":"p1","workspaceId":"w1"},"environments":[{"id":"e1","name":"production"}]}`
		case "GET /stacks", "GET /templates":
			return 200, `[{"key":"postgres","name":"PostgreSQL"}]`
		case "GET /workspaces/w1/templates":
			return 403, `{"error":"forbidden"}`
		}
		return shop(method, path, body)
	})
	for _, args := range [][]string{{"add", "-t", "Shop"}, {"templates", "delete", "Shop", "-y"}} {
		if _, err := said(t, args...); err == nil || !strings.Contains(err.Error(), "read with this token") {
			t.Errorf("%v: %v", args, err)
		}
	}
	call := agentCall(t)
	for _, tool := range []string{"describe-template", "deploy-template"} {
		if res := call(tool, map[string]any{"template": "Shop"}); !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "read with this token") {
			t.Errorf("%s: %v", tool, res.Content[0])
		}
	}
	if len(*sent) != 0 {
		t.Errorf("sent %v", *sent)
	}
	if out, err := said(t, "templates"); err != nil || !strings.Contains(out, "postgres") {
		t.Errorf("the list goes without them: %v\n%s", err, out)
	}
}

func TestAnswersGoToTheValueTheyName(t *testing.T) {
	shared := templateAsk{ID: "API_KEY", Key: "API_KEY"}
	own := templateAsk{ID: "api.API_KEY", Key: "API_KEY"}
	worker := templateAsk{ID: "worker.API_KEY", Key: "API_KEY"}
	for _, c := range []struct {
		asks    []templateAsk
		given   map[string]string
		want    map[string]string
		missing string
	}{
		{[]templateAsk{shared, own}, map[string]string{"API_KEY": "x"}, map[string]string{"API_KEY": "x"}, "api.API_KEY"},
		{[]templateAsk{own, shared}, map[string]string{"API_KEY": "x", "api.API_KEY": "y"}, map[string]string{"API_KEY": "x", "api.API_KEY": "y"}, ""},
		{[]templateAsk{own, worker}, map[string]string{"API_KEY": "x"}, map[string]string{"api.API_KEY": "x", "worker.API_KEY": "x"}, ""},
	} {
		answers, missing, err := savedTemplate{Asks: c.asks}.answers(c.given)
		if err != nil || !maps.Equal(answers, c.want) || asked(missing) != c.missing {
			t.Errorf("%v: %v, missing %q, %v", c.given, answers, asked(missing), err)
		}
	}
}

func TestTemplatesOfSeveralWorkspaces(t *testing.T) {
	installation(t, func(method, path string, body map[string]any) (int, string) {
		switch method + " " + path {
		case "GET /me":
			return 200, `{"workspaces":[{"id":"w1","name":"Acme"},{"id":"w2","name":"Agency"}]}`
		case "GET /projects/p1":
			return 200, `{"project":{"id":"p1","workspaceId":"w1"},"environments":[{"id":"e1","name":"production"}]}`
		case "GET /stacks", "GET /templates":
			return 200, `[]`
		case "GET /workspaces/w1/templates":
			return 200, `[{"id":"t1","name":"Shop","services":[],"asks":[]}]`
		case "GET /workspaces/w2/templates":
			return 200, `[{"id":"t9","name":"Blog","services":[],"asks":[]}]`
		}
		return shop(method, path, body)
	})
	if out, err := said(t, "templates"); err != nil || !strings.Contains(out, "Your Templates · Acme") || !strings.Contains(out, "Your Templates · Agency") {
		t.Errorf("templates: %v\n%s", err, out)
	}
	if out, err := said(t, "templates", "--json"); err != nil || !strings.Contains(out, `"workspace": "Agency"`) {
		t.Errorf("templates --json: %v\n%s", err, out)
	}
	if out, err := said(t, "add", "-t", "list"); err != nil || !strings.Contains(out, "Shop") || strings.Contains(out, "Blog") {
		t.Errorf("add -t list has what can be added here: %v\n%s", err, out)
	}
}

func TestOneSecretHasOneRule(t *testing.T) {
	got := templateShop(t)
	_, err := said(t, "templates", "save", "Mine", "-y", "--ask", "api.JWT_SECRET", "--generate", "worker.JWT_SECRET")
	if err == nil || !strings.Contains(err.Error(), "api.JWT_SECRET and worker.JWT_SECRET hold the same secret") || len(*got) != 0 {
		t.Errorf("two rules for one secret: %v, sent %v", err, *got)
	}
	for _, args := range [][]string{{"--ask", "api.JWT_SECRET", "--ask", "worker.JWT_SECRET"}, {"--ask", "api.JWT_SECRET", "--generate", "JWT_SECRET"}, {"--generate", "JWT_SECRET", "--ask", "worker.JWT_SECRET"}} {
		clear(*got)
		_, err := said(t, append([]string{"templates", "save", "Mine", "-y"}, args...)...)
		if raw, _ := json.Marshal((*got)["POST /projects/p1/template"]["values"]); err != nil || strings.Count(string(raw), `"use":"ask"`) != 2 {
			t.Errorf("%v: %v, sent %s", args, err, raw)
		}
	}
}

func TestSaveShowsTheValuesBeforeItAsksAlsoForJSON(t *testing.T) {
	got := templateShop(t)
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = f
	out, err := said(t, "templates", "save", "Mine", "--json")
	os.Stderr = was
	_, _ = f.Seek(0, io.SeekStart)
	shown, _ := io.ReadAll(f)
	if err == nil || len(*got) != 0 || strings.Contains(out, "NOTE") || !strings.Contains(string(shown), "api.NOTE") || !strings.Contains(string(shown), "hello") {
		t.Errorf("%v, sent %v\nstdout %s\nstderr %s", err, *got, out, shown)
	}
}

// A template cannot carry that services share a volume. Whoever saves or uses one is told.
func TestTemplatesSayWhatTheyCannotCarry(t *testing.T) {
	templateShop(t)
	const note = "web and worker share the volume uploads."
	for _, args := range [][]string{{"templates", "save", "Mine", "-y"}, {"templates", "save", "Mine", "-y", "--json"}, {"add", "-t", "shop", "-v", "STRIPE_API_KEY=a"}} {
		stderr := onStderr(t)
		if _, err := said(t, args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
		if told := stderr(); strings.Count(told, note) != 1 {
			t.Errorf("%v: said %q", args, told)
		}
	}
	call := agentCall(t)
	for tool, args := range map[string]map[string]any{
		"describe-template": {"template": "shop"},
		"deploy-template":   {"template": "Shop", "answers": map[string]string{"api.STRIPE_API_KEY": ""}},
		"save-template":     {},
	} {
		if out := call(tool, args).Content[0].(*mcp.TextContent).Text; !strings.Contains(out, note) {
			t.Errorf("%s: %s", tool, out)
		}
	}
	if out := call("save-template", map[string]any{"dryRun": true}).Content[0].(*mcp.TextContent).Text; !strings.Contains(out, note) || !strings.Contains(out, "JWT_SECRET") {
		t.Errorf("dry run: %s", out)
	}
}
