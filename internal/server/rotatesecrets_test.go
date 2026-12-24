package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sealers are the functions that seal something with the installation's key, and where it goes. A
// value that is not in the database, or in a column that rotatesecrets.go leaves out, cannot be opened
// once the key is replaced.
var sealers = map[string][]string{
	"saveSealed":             {"settings"},
	"startHomeMove":          {"settings"},
	"CreateEnvironment":      {"variables.value_enc"},
	"CreateService":          {"variables.value_enc"},
	"upsertVariables":        {"variables.value_enc"},
	"PointVariables":         {"variables.value_enc"},
	"followNames":            {"variables.value_enc", "deployments.vars_enc"},
	"SetDeploymentEnv":       {"deployments.env_enc"},
	"SetDeploymentVariables": {"deployments.vars_enc"},
	"CreateWebhook":          {"webhooks.url_enc", "webhooks.secret_enc"},
	"UpdateWebhook":          {"webhooks.url_enc"},
	"sealHeaders":            {"webhooks.headers_enc"},
	"SaveChannel":            {"notification_channels.config_enc"},
	"setChannelConfig":       {"notification_channels.config_enc"},
	"savePhoneSubscription":  {"device_notifications.grant_enc"},
	"CreateBucketInstance":   {"bucket_instances.secret_enc"},
	"SetBucketKey":           {"bucket_instances.secret_enc"},
	"CreateMigration":        {"migrations.token_enc"},
	"setupTwoStep":           {"users.totp_pending_enc", "users.totp_secret_enc"}, // a code moves it from one to the other
	"CreateGitConnection":    {"git_connections.token_enc"},
	"SetGitToken":            {"git_connections.token_enc"},
	"saveGitHook":            {"git_hooks.secret_enc"},
	"SaveRegistryCredential": {"registry_credentials.secret_enc"},
	"SaveSignInProvider":     {"sign_in_providers.client_secret"},
	"CreatePlan":             {"plans.sealed"},
	"SaveProjectTemplate":    {"project_templates.content_enc"},
	"sealEdgeToken":          {"elsewhere"}, // a visitor's cookie: without a valid one the dashboard gives a new one
	"sealForPhone":           {"elsewhere"}, // with the phone's key
}

// Whoever seals something in a new place learns here that replacing the key has to know it.
func TestEverySealerIsKnown(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	unsealed := map[string]bool{}
	known := map[string]bool{"settings": true, "elsewhere": true}
	for _, c := range sealedColumns {
		known[c.table+"."+c.column], unsealed[c.table+"."+c.column] = true, true
	}
	seen := map[string]bool{}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") || f.Name() == "rotatesecrets.go" {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range parsed.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Seal" {
					seen[fn.Name.Name] = true
					if _, ok := sealers[fn.Name.Name]; !ok {
						t.Errorf("%s in %s seals something: say where in sealers, and add its column to sealedColumns (rotatesecrets.go), or it is lost when the installation's key is replaced", fn.Name.Name, f.Name())
					}
				}
				return true
			})
		}
	}
	for fn, places := range sealers {
		if !seen[fn] {
			t.Errorf("%s seals nothing any more: take it out of sealers", fn)
		}
		for _, p := range places {
			delete(unsealed, p)
			if !known[p] {
				t.Errorf("%s seals %s, which sealedColumns does not have", fn, p)
			}
		}
	}
	for p := range unsealed {
		t.Errorf("nothing seals %s: take it out of sealedColumns, or add who does to sealers", p)
	}
}

// The key is used in this package and handed over by the command; nowhere else is anything sealed.
func TestTheKeyStaysHere(t *testing.T) {
	for _, dir := range []string{"../../cmd", "../../internal"} {
		if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, i := range parsed.Imports {
				if strings.HasSuffix(i.Path.Value, `/internal/secretbox"`) && filepath.Dir(path) != "../../internal/server" && filepath.Dir(path) != "../../cmd/servera-server" {
					t.Errorf("%s uses the installation's key: rotatesecrets.go has to know what it seals", path)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// Every setting that is sealed is a secret somebody has to know about once the key was read: the
// installation's own, or one that rotatesecrets.go names among what is left to replace.
func TestEverySealedSettingIsNamed(t *testing.T) {
	own := map[string]bool{"settingBackupIdentity": true} // rotate-secrets.sh speaks of the recovery key
	source, err := os.ReadFile("rotatesecrets.go")
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "saveSealed" {
				return true
			}
			seen++
			key, ok := call.Args[1].(*ast.Ident)
			if !ok {
				t.Errorf("%s: saveSealed with a key that is no constant", f)
			} else if !own[key.Name] && !strings.Contains(string(source), "key='` + "+key.Name+" + `'") {
				t.Errorf("%s seals %s: name it in SecretsFromElsewhere or SecretsThatStay (rotatesecrets.go), so that whoever replaces the secrets knows what is left", f, key.Name)
			}
			return true
		})
	}
	if seen == 0 {
		t.Error("nothing calls saveSealed any more")
	}
}
