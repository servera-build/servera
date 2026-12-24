package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// The registries a workspace keeps: admins add and change them, members only see them, and the
// token never comes back.
func TestRegistryCredentialsRoutes(t *testing.T) {
	t.Parallel()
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
	bearer := func(userID uuid.UUID) string {
		t.Helper()
		token, hash := newToken(tokenPrefix)
		if _, err := store.CreateAPIToken(ctx, userID, "test", hash, token[:8]); err != nil {
			t.Fatal(err)
		}
		return token
	}
	ownerToken, memberToken := bearer(owner.ID), bearer(member.ID)
	mux := (&Server{store: store}).routes()
	call := func(token, method, path string, body any) (int, string) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequestWithContext(ctx, method, "/api/v1/workspaces/"+workspace.ID.String()+path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	add := map[string]any{"registry": "https://GHCR.io/Acme", "username": "acme-bot", "password": "ghp_secret-token", "skipCheck": true}
	if code, _ := call(memberToken, http.MethodPost, "/registries", add); code != http.StatusForbidden {
		t.Fatalf("a member added credentials: %d", code)
	}
	code, body := call(ownerToken, http.MethodPost, "/registries", add)
	if code != http.StatusOK || strings.Contains(body, "ghp_secret-token") || !strings.Contains(body, `"registry":"ghcr.io/acme"`) {
		t.Fatalf("add: %d %s", code, body)
	}
	var saved saveRegistryResponse
	_ = json.Unmarshal([]byte(body), &saved)
	if code, body := call(ownerToken, http.MethodPost, "/registries", add); code != http.StatusConflict {
		t.Fatalf("the same registry twice: %d %s", code, body)
	}

	code, body = call(memberToken, http.MethodGet, "/registries", nil)
	if code != http.StatusOK || !strings.Contains(body, "acme-bot") || strings.Contains(body, "ghp_secret-token") {
		t.Fatalf("a member's list: %d %s", code, body)
	}

	// An empty token keeps the saved one; the username changes.
	id := saved.Registry.ID.String()
	if code, body := call(ownerToken, http.MethodPatch, "/registries/"+id, map[string]any{"username": "acme-ci", "skipCheck": true}); code != http.StatusOK {
		t.Fatalf("change: %d %s", code, body)
	}
	got, err := store.GetRegistryCredential(ctx, workspace.ID, saved.Registry.ID)
	if err != nil || got.Username != "acme-ci" || got.secret != "ghp_secret-token" {
		t.Fatalf("after the change: %+v, %v", got, err)
	}

	if code, _ := call(memberToken, http.MethodDelete, "/registries/"+id, nil); code != http.StatusForbidden {
		t.Fatalf("a member deleted credentials: %d", code)
	}
	if code, _ := call(ownerToken, http.MethodDelete, "/registries/"+id, nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if code, body := call(ownerToken, http.MethodGet, "/registries", nil); code != http.StatusOK || !strings.Contains(body, `"registries":[]`) {
		t.Fatalf("after delete: %d %s", code, body)
	}
}
