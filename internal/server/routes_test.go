package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// routesOutOfScope answer as a stream (text/event-stream) or a WebSocket, which the document does
// not describe (ADR 0046). The two log routes stream unless asked for JSON (follow=false,
// format=json); that answer may be described with the logs.
var routesOutOfScope = []string{
	"GET /changes",
	"GET /deployments/{deploymentID}/logs",
	"GET /services/{serviceID}/exec",
	"GET /services/{serviceID}/logs",
}

// routesNotDescribedYet are mounted by hand, not yet declared. Each route group that moves to
// declaredRoutes leaves this list.
var routesNotDescribedYet = []string{
	"POST /auth/login",
	"POST /auth/login/two-step",
	"POST /auth/logout",
	"POST /backups/{backupID}/restore",
	"POST /cli/login",
	"GET /cli/login-info",
	"POST /cli/login/approve",
	"GET /cli/login/{deviceCode}",
	"POST /compose/preview",
	"DELETE /domains/{domainID}",
	"POST /domains/{domainID}/check",
	"GET /domains/{domainID}/cloudflare",
	"POST /domains/{domainID}/cloudflare",
	"POST /domains/{domainID}/cloudflare/proxy",
	"POST /domains/{domainID}/cloudflare/revert",
	"GET /git/branches",
	"GET /git/connections",
	"POST /git/connections",
	"DELETE /git/connections/{connectionID}",
	"GET /git/repos",
	"POST /git/{connectionID}/push",
	"DELETE /github",
	"GET /github",
	"GET /github/branches",
	"POST /github/manifest",
	"GET /github/manifest/callback",
	"GET /github/repos",
	"GET /github/setup",
	"POST /image-updates/check",
	"POST /import/railway",
	"POST /import/railway/plan",
	"POST /import/railway/projects",
	"GET /invites/{token}",
	"POST /invites/{token}/accept",
	"GET /me",
	"POST /me/password",
	"GET /me/security",
	"DELETE /me/sessions/{sessionID}",
	"POST /me/two-step/disable",
	"POST /me/two-step/enable",
	"POST /me/two-step/recovery-codes",
	"POST /me/two-step/setup",
	"DELETE /monitors/{monitorID}",
	"PATCH /monitors/{monitorID}",
	"GET /nodes",
	"POST /nodes",
	"DELETE /nodes/{nodeID}",
	"PATCH /nodes/{nodeID}",
	"POST /nodes/{nodeID}/drain",
	"GET /nodes/{nodeID}/metrics",
	"POST /nodes/{nodeID}/token",
	"GET /projects",
	"POST /projects",
	"DELETE /projects/{projectID}",
	"GET /projects/{projectID}",
	"PATCH /projects/{projectID}",
	"POST /projects/{projectID}/arrange",
	"GET /projects/{projectID}/canvas",
	"POST /projects/{projectID}/compose",
	"GET /projects/{projectID}/dashboard",
	"PUT /projects/{projectID}/dashboard",
	"POST /projects/{projectID}/environments",
	"DELETE /projects/{projectID}/environments/{environmentID}",
	"PATCH /projects/{projectID}/environments/{environmentID}",
	"DELETE /projects/{projectID}/favorite",
	"PUT /projects/{projectID}/favorite",
	"GET /projects/{projectID}/image-updates",
	"GET /projects/{projectID}/logs",
	"GET /projects/{projectID}/logs/attributes",
	"GET /projects/{projectID}/logs/histogram",
	"GET /projects/{projectID}/logs/{logID}/context",
	"GET /projects/{projectID}/migration",
	"POST /projects/{projectID}/migration/copy",
	"GET /projects/{projectID}/migration/cutover",
	"POST /projects/{projectID}/migration/cutover",
	"POST /projects/{projectID}/migration/finish",
	"POST /projects/{projectID}/migration/move-back",
	"DELETE /projects/{projectID}/migration/token",
	"POST /projects/{projectID}/move",
	"GET /projects/{projectID}/observability",
	"GET /projects/{projectID}/observability/http-logs",
	"GET /projects/{projectID}/observability/usage",
	"GET /projects/{projectID}/previews",
	"PUT /projects/{projectID}/previews",
	"POST /projects/{projectID}/previews/sync",
	"GET /projects/{projectID}/references",
	"GET /projects/{projectID}/shared-variables",
	"PATCH /projects/{projectID}/shared-variables",
	"POST /projects/{projectID}/stacks/{key}",
	"GET /projects/{projectID}/webhooks",
	"POST /projects/{projectID}/webhooks",
	"DELETE /settings/backup-target",
	"GET /settings/backup-target",
	"PUT /settings/backup-target",
	"DELETE /settings/cloudflare",
	"GET /settings/cloudflare",
	"PUT /settings/cloudflare",
	"GET /settings/control-plane-backups",
	"POST /settings/control-plane-backups",
	"GET /settings/notifications",
	"POST /settings/notifications",
	"DELETE /settings/notifications/{channelID}",
	"PATCH /settings/notifications/{channelID}",
	"POST /settings/notifications/{channelID}/test",
	"GET /settings/recovery-key",
	"PUT /settings/smtp",
	"GET /setup",
	"POST /setup",
	"GET /setup/checklist",
	"PUT /setup/checklist",
	"GET /stacks",
	"GET /stacks/{key}/icon.svg",
	"POST /system/image-gc",
	"GET /system/upgrade",
	"POST /system/upgrade",
	"POST /system/upgrade/nodes",
	"GET /system/version",
	"POST /system/version/check",
	"POST /system/volume-gc",
	"DELETE /tcp-proxies/{proxyID}",
	"PATCH /tcp-proxies/{proxyID}",
	"GET /templates",
	"GET /tokens",
	"POST /tokens",
	"GET /tokens/current",
	"DELETE /tokens/{tokenID}",
	"DELETE /webhooks/{webhookID}",
	"PATCH /webhooks/{webhookID}",
	"GET /webhooks/{webhookID}/deliveries",
	"POST /webhooks/{webhookID}/test",
	"POST /workspaces",
	"DELETE /workspaces/{workspaceID}",
	"PATCH /workspaces/{workspaceID}",
	"PUT /workspaces/{workspaceID}/github",
	"POST /workspaces/{workspaceID}/invites",
	"DELETE /workspaces/{workspaceID}/invites/{inviteID}",
	"DELETE /workspaces/{workspaceID}/logo",
	"GET /workspaces/{workspaceID}/logo",
	"PUT /workspaces/{workspaceID}/logo",
	"GET /workspaces/{workspaceID}/members",
	"DELETE /workspaces/{workspaceID}/members/{userID}",
	"PATCH /workspaces/{workspaceID}/members/{userID}",
}

// TestRoutesDescribed walks the router: every route under /api/v1 is declared and mounted from
// declaredRoutes, or is on one of the lists above.
func TestRoutesDescribed(t *testing.T) {
	listed := map[string]string{}
	for _, k := range routesOutOfScope {
		listed[k] = "routesOutOfScope"
	}
	for _, k := range routesNotDescribedYet {
		listed[k] = "routesNotDescribedYet"
	}
	declared := map[string]bool{}
	for _, rt := range declaredRoutes {
		declared[rt.Method+" "+rt.Path] = true
	}
	mounted := map[string]bool{}
	err := chi.Walk((&Server{}).routes().(chi.Routes), func(method, pattern string, h http.Handler, _ ...func(http.Handler) http.Handler) error {
		path, ok := strings.CutPrefix(pattern, "/api/v1")
		if !ok {
			return nil
		}
		k := method + " " + path
		mounted[k] = true
		_, fromList := h.(declaredHandler)
		switch {
		case declared[k] && !fromList:
			t.Errorf("%s is declared but mounted by hand too: remove its line in routes()", k)
		case !declared[k] && listed[k] == "":
			t.Errorf("%s is neither declared nor listed: declare it in declaredRoutes (ADR 0046)", k)
		case declared[k] && listed[k] != "":
			t.Errorf("%s is declared: take it off %s", k, listed[k])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for k, list := range listed {
		if !mounted[k] {
			t.Errorf("%s is on %s but not mounted", k, list)
		}
	}
	for k := range declared {
		if !mounted[k] {
			t.Errorf("%s is declared but not mounted", k)
		}
	}
}

// TestDeclaredRoutesMatch asks the router for each declared route's path: no other pattern may
// answer it, as it did before the route moved.
func TestDeclaredRoutesMatch(t *testing.T) {
	mux := (&Server{}).routes().(chi.Routes)
	param := regexp.MustCompile(`\{[^}]+\}`)
	for _, rt := range declaredRoutes {
		path := "/api/v1" + param.ReplaceAllString(rt.Path, "01a26bd2-ffac-7a15-a152-50278f2f0265")
		rctx := chi.NewRouteContext()
		if !mux.Match(rctx, rt.Method, path) {
			t.Errorf("%s %s: no route matches", rt.Method, path)
			continue
		}
		if got := rctx.RoutePattern(); got != "/api/v1"+rt.Path {
			t.Errorf("%s %s is answered by %s, not %s", rt.Method, path, got, rt.Path)
		}
	}
}

// Every declared project route must still pass through requireAuth.
func TestDeclaredRoutesRequireAuth(t *testing.T) {
	mux := (&Server{}).routes()
	for _, rt := range declaredRoutes {
		if rt.Access == accessPublic {
			continue
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(rt.Method, "/api/v1"+rt.Path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without credentials: got %d, want 401", rt.Method, rt.Path, rec.Code)
		}
	}
}

// TestDeclaredHandlersTakeTheirRole reads the declared handlers' code: each loads its resource
// with a loader that takes routeAccess(r) as the role. The declaration is the only place
// the role is written. A stricter check of its own
// (authorizeProject with "admin") is named in the route's description.
func TestDeclaredHandlersTakeTheirRole(t *testing.T) {
	loaders := map[string]bool{
		"serviceCtx": true, "projectFromURL": true, "deploymentFromURL": true,
		"dbTarget": true, "standbyTarget": true,
	}
	bodies := map[string]*ast.BlockStmt{}
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv != nil && isServer(fn.Recv.List[0].Type) {
				bodies[fn.Name.Name] = fn.Body
			}
		}
	}
	for _, rt := range declaredRoutes {
		if rt.Access == accessPublic {
			continue
		}
		name := handlerName(rt.Handler)
		body := bodies[name]
		if body == nil {
			t.Errorf("%s: no method %s found", rt.Path, name)
			continue
		}
		checks := 0
		ast.Inspect(body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !loaders[sel.Sel.Name] || len(call.Args) < 2 {
				return true
			}
			checks++
			if role, ok := call.Args[1].(*ast.CallExpr); !ok || !isIdent(role.Fun, "routeAccess") {
				t.Errorf("%s: %s takes its role from routeAccess(r), not %s", name, sel.Sel.Name, fset.Position(call.Args[1].Pos()))
			}
			return true
		})
		if checks == 0 {
			t.Errorf("%s does not pass the declared role to a resource loader", name)
		}
	}
}

func isServer(recv ast.Expr) bool {
	star, ok := recv.(*ast.StarExpr)
	return ok && isIdent(star.X, "Server")
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}
