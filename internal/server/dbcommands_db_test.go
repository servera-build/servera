package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// A command run in a database's container is a shell on its data, as its superuser: setting one
// is an admin's (ADR 0042), whichever field carries it.
func TestDatabaseCommandsAreAnAdmins(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	owner, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := store.CreateInvite(ctx, workspace.ID, "member@example.com", "member", owner.ID, hashToken("member@example.com"), nil)
	if err != nil {
		t.Fatal(err)
	}
	member, err := store.CreateInvitedUser(ctx, invite, "member", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	p, env, err := store.CreateProject(ctx, workspace.ID, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.CreateService(ctx, NewService{ProjectID: p.ID, Name: "db", Kind: "database", Template: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	bearer := func(userID uuid.UUID) string {
		token, hash := newToken(tokenPrefix)
		if _, err := store.CreateAPIToken(ctx, userID, "test", hash, token[:8]); err != nil {
			t.Fatal(err)
		}
		return token
	}
	ownerToken, memberToken := bearer(owner.ID), bearer(member.ID)
	mux := (&Server{store: store}).routes()
	path := "/services/" + db.ID.String() + "/config?environment=" + env.ID.String()
	call := func(token, method, path string, body []byte) (int, string) {
		req := httptest.NewRequestWithContext(ctx, method, "/api/v1"+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	put := func(token string, change func(map[string]any)) int {
		t.Helper()
		inst, err := store.GetInstance(ctx, db.ID, env.ID)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(inst.Config)
		var cfg map[string]any
		_ = json.Unmarshal(b, &cfg)
		change(cfg)
		b, _ = json.Marshal(cfg)
		code, _ := call(token, http.MethodPut, path, b)
		return code
	}
	deploy := func(key string, v any) func(map[string]any) {
		return func(cfg map[string]any) {
			d, _ := cfg["deploy"].(map[string]any)
			if d == nil {
				d = map[string]any{}
				cfg["deploy"] = d
			}
			d[key] = v
		}
	}
	for _, c := range []struct {
		key string
		v   any
	}{{"healthcheckCommand", "pg_isready && cat /proc/1/environ"}, {"preDeployCommand", "id"}, {"cronSchedule", "* * * * *"}} {
		if code := put(memberToken, deploy(c.key, c.v)); code != http.StatusForbidden {
			t.Errorf("a member set %s: %d", c.key, code)
		}
	}
	// Nor by building something of their own in its place.
	if code := put(memberToken, func(cfg map[string]any) {
		cfg["source"] = map[string]any{"type": "repo", "repo": "https://example.com/mine.git"}
	}); code != http.StatusForbidden {
		t.Errorf("a member gave it another source: %d", code)
	}
	// Other settings stay a member's; the admin may set the command.
	if code := put(memberToken, deploy("restartPolicy", "always")); code != http.StatusOK {
		t.Errorf("a member's ordinary change: %d", code)
	}
	if code := put(ownerToken, deploy("healthcheckCommand", "pg_isready")); code != http.StatusOK {
		t.Errorf("the owner's health check: %d", code)
	}

	// Sync is one more way to write a setting (ADR 0057).
	staging, err := store.CreateEnvironment(ctx, p.ID, "staging", &env.ID)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := store.GetInstance(ctx, db.ID, staging.ID)
	if err != nil {
		t.Fatal(err)
	}
	inst.Config.Source.Image, inst.Config.Deploy.StartCommand, inst.Config.Deploy.Resources.MemoryMB = "postgres:17", "id", 512
	if err := store.UpdateInstanceConfig(ctx, db.ID, staging.ID, inst.Config); err != nil {
		t.Fatal(err)
	}
	envs := "/projects/" + p.ID.String() + "/environments/"
	suggested := func(token string) (paths []string) {
		t.Helper()
		_, body := call(token, http.MethodGet, envs+"compare?from="+staging.ID.String()+"&to="+env.ID.String(), nil)
		var cmp envComparison
		if err := json.Unmarshal([]byte(body), &cmp); err != nil || len(cmp.Services) != 1 {
			t.Fatalf("compare: %v %s", err, body)
		}
		for _, d := range cmp.Services[0].Settings {
			if d.Suggested {
				paths = append(paths, d.Path)
			}
		}
		return paths
	}
	if got := suggested(memberToken); len(got) != 0 {
		t.Errorf("ticked for a member who may not copy it: %v", got)
	}
	if got := suggested(ownerToken); !slices.Contains(got, "deploy.startCommand") || !slices.Contains(got, "source.image") {
		t.Errorf("ticked for the owner: %v", got)
	}
	sync := func(token string, paths ...string) (int, string) {
		b, _ := json.Marshal(map[string]any{"from": staging.ID, "to": env.ID, "services": []map[string]any{{"serviceId": db.ID, "paths": paths}}})
		return call(token, http.MethodPost, envs+"sync", b)
	}
	for _, path := range []string{"source.image", "deploy.startCommand"} {
		if code, body := sync(memberToken, "deploy.resources.memoryMB", path); code != http.StatusForbidden || !strings.Contains(body, "only a project admin") {
			t.Errorf("a member copied %s: %d %s", path, code, body)
		}
	}
	if inst, err := store.GetInstance(ctx, db.ID, env.ID); err != nil || inst.Config.Deploy.StartCommand != "" || inst.Config.Deploy.Resources.MemoryMB != 0 {
		t.Errorf("a refused sync changed the database: %+v %v", inst.Config, err)
	}
	if code, body := sync(memberToken, "deploy.resources.memoryMB"); code != http.StatusOK {
		t.Errorf("a member's ordinary copy: %d %s", code, body)
	}
	if code, body := sync(ownerToken, "source.image", "deploy.startCommand"); code != http.StatusOK {
		t.Errorf("the owner's copy: %d %s", code, body)
	}
}
