package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// The audit log reads back a workspace's entries to its admins, newest first and a page at a time,
// with the names of what they touched, and never another workspace's (ADR 0054).
func TestAuditLog(t *testing.T) {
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
	other := uuid.New() // another workspace's entries
	p, _, err := store.CreateProject(ctx, workspace.ID, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := store.CreateService(ctx, NewService{ProjectID: p.ID, Name: "api", Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		store.Audit(ctx, &workspace.ID, &owner.ID, "user", "service.update", "service", &sv.ID, map[string]any{"i": i})
	}
	store.Audit(ctx, &workspace.ID, &member.ID, "user", "domain.create", "domain", nil, map[string]string{"hostname": "shop.example.com"})
	store.Audit(ctx, &other, &owner.ID, "user", "service.delete", "service", nil, nil)
	store.Audit(ctx, nil, &owner.ID, "user", "node.update", "node", nil, nil)

	bearer := func(id uuid.UUID) string {
		token, hash := newToken(tokenPrefix)
		if _, err := store.CreateAPIToken(ctx, id, "test", hash, token[:8]); err != nil {
			t.Fatal(err)
		}
		return token
	}
	ownerToken, memberToken := bearer(owner.ID), bearer(member.ID)
	mux := (&Server{store: store}).routes()
	get := func(token, query string) (int, auditLogResponse) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/workspaces/"+workspace.ID.String()+"/audit-log"+query, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out auditLogResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if code, _ := get(memberToken, ""); code != http.StatusForbidden {
		t.Fatalf("a member read the audit log: %d", code)
	}
	code, first := get(ownerToken, "")
	if code != http.StatusOK || len(first.Entries) != auditPage || first.Next == "" || len(first.Actors) != 2 {
		t.Fatalf("first page: %d, %d entries, next %q, %d actors", code, len(first.Entries), first.Next, len(first.Actors))
	}
	if e := first.Entries[0]; e.Action != "domain.create" || e.TargetName != "shop.example.com" || e.Actor.Email != "member@example.com" {
		t.Errorf("newest entry: %+v", e)
	}
	if e := first.Entries[1]; e.TargetName != "api" || e.Project != "Shop" {
		t.Errorf("a service's entry: %+v", e)
	}
	_, second := get(ownerToken, "?before="+first.Next)
	if len(second.Entries) != 11 || second.Next != "" || second.Actors != nil {
		t.Fatalf("second page: %d entries, next %q", len(second.Entries), second.Next)
	}
	seen := map[uuid.UUID]bool{}
	for _, e := range append(first.Entries, second.Entries...) {
		if seen[e.ID] || e.Action == "service.delete" || e.Action == "node.update" {
			t.Fatalf("entry %s (%s) twice, or not this workspace's", e.ID, e.Action)
		}
		seen[e.ID] = true
	}
	if _, f := get(ownerToken, "?category=domain"); len(f.Entries) != 1 {
		t.Errorf("category domain: %d entries", len(f.Entries))
	}
	// Several at once; an underscore is a letter of a name, not a wildcard.
	store.Audit(ctx, &workspace.ID, &member.ID, "user", "tcp_proxy.create", "tcp_proxy", nil, nil)
	if code, f := get(ownerToken, "?category=domain,tcp_proxy,tcp"); code != http.StatusOK || len(f.Entries) != 2 {
		t.Errorf("categories domain and tcp_proxy: %d, %d entries", code, len(f.Entries))
	}
	if _, f := get(ownerToken, "?category=dom,tcp-proxy"); len(f.Entries) != 0 {
		t.Errorf("part of a category matched %d entries", len(f.Entries))
	}
	if _, f := get(ownerToken, fmt.Sprintf("?actor=%s", member.ID)); len(f.Entries) != 2 {
		t.Errorf("by the member: %d entries", len(f.Entries))
	}
	// The installation's own entries are its administrator's to read.
	if _, f := get(ownerToken, "?installation=true&category=node"); len(f.Entries) != 1 {
		t.Errorf("installation entries for its administrator: %d", len(f.Entries))
	}
}

// An entry says which token or app it was made with and whom it was about, also once the token is
// revoked and the person has left.
func TestAuditLogNames(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	ctx := t.Context()
	owner, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	join := func(email, name string) uuid.UUID {
		t.Helper()
		invite, err := store.CreateInvite(ctx, workspace.ID, email, "member", owner.ID, hashToken(email), nil)
		if err != nil {
			t.Fatal(err)
		}
		u, err := store.CreateInvitedUser(ctx, invite, name, "unused-password-hash")
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	leaver := join("leaver@example.com", "Leaver")
	waiting, err := store.CreateInvite(ctx, workspace.ID, "waiting@example.com", "viewer", owner.ID, hashToken("waiting"), nil)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := store.CreateProject(ctx, workspace.ID, "Shop", "")
	if err != nil {
		t.Fatal(err)
	}
	agentTok, agentHash := newToken(tokenPrefix)
	agent, err := store.CreateScopedToken(ctx, owner.ID, "Agent on laptop", agentHash, agentTok[:8], nil, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	code := pairingCode()
	if err := store.createDevicePairing(ctx, owner.ID, hashToken(code), nil); err != nil {
		t.Fatal(err)
	}
	phoneTok, phoneHash := newToken(tokenPrefix)
	if _, _, err := store.pairDevice(ctx, hashToken(code), phoneHash, phoneTok[:8], "Phone", "iPhone"); err != nil {
		t.Fatal(err)
	}
	mux := (&Server{store: store}).routes()
	call := func(method, path, tok, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		return rec
	}
	ws := "/workspaces/" + workspace.ID.String()
	call(http.MethodPatch, "/projects/"+p.ID.String(), agentTok, `{"name":"Store"}`)
	call(http.MethodDelete, ws+"/members/"+leaver.String(), agentTok, "")
	call(http.MethodDelete, ws+"/invites/"+waiting.ID.String(), phoneTok, "")
	call(http.MethodDelete, "/tokens/"+agent.String(), phoneTok, "")

	var log auditLogResponse
	if err := json.Unmarshal(call(http.MethodGet, ws+"/audit-log?installation=true", phoneTok, "").Body.Bytes(), &log); err != nil {
		t.Fatal(err)
	}
	type said struct{ kind, token, target, person string }
	want := map[string]said{
		"project.update":          {"token", "Agent on laptop", "Store", ""},
		"workspace.member.remove": {"token", "Agent on laptop", workspace.Name, "Leaver"},
		"workspace.invite.revoke": {"device", "Phone", workspace.Name, "waiting@example.com"},
		"token.revoke":            {"device", "Phone", "Agent on laptop", ""},
	}
	for _, e := range log.Entries {
		w, ok := want[e.Action]
		if !ok {
			continue
		}
		delete(want, e.Action)
		if got := (said{e.Actor.Kind, e.Actor.Token, e.TargetName, e.Person}); got != w {
			t.Errorf("%s: %+v, want %+v", e.Action, got, w)
		}
		if e.Actor.TokenID == nil {
			t.Errorf("%s: no token id", e.Action)
		}
	}
	if len(want) > 0 {
		t.Errorf("missing from the log: %v", want)
	}
}
