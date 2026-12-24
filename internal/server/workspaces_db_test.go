package server

import (
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestWorkspaceMemberRemoval(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	ctx := t.Context()
	owner, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	addMember := func(role string) *User {
		t.Helper()
		email := role + "@example.com"
		invite, err := store.CreateInvite(ctx, workspace.ID, email, role, owner.ID, hashToken(email), nil)
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.CreateInvitedUser(ctx, invite, role, "unused-password-hash")
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	admin, viewer := addMember("admin"), addMember("viewer")
	mux := (&Server{store: store}).routes()
	for _, tc := range []struct {
		name          string
		actor, target uuid.UUID
		status        int
	}{
		{"viewer cannot remove another member", viewer.ID, admin.ID, http.StatusForbidden},
		{"admin cannot remove an owner", admin.ID, owner.ID, http.StatusForbidden},
		{"viewer can leave", viewer.ID, viewer.ID, http.StatusNoContent},
		{"last owner cannot leave", owner.ID, owner.ID, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, hash := newToken(tokenPrefix)
			if _, err := store.CreateAPIToken(ctx, tc.actor, tc.name, hash, token[:8]); err != nil {
				t.Fatal(err)
			}
			path := "/api/v1/workspaces/" + workspace.ID.String() + "/members/" + tc.target.String()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, path, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Errorf("DELETE returned %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
		})
	}
}

// An invitation whose email could not be sent says why in plain words, and the list of people goes on
// saying that it reached nobody until a new link is made.
func TestInviteNotMailed(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	owner, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatal(err)
	}
	tok, hash := newToken(tokenPrefix)
	if _, err := store.CreateAPIToken(ctx, owner.ID, "test", hash, tok[:8]); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: store, log: slog.New(slog.DiscardHandler), inviteLimiter: newLimiter(100, time.Hour), cfg: Config{PanelDomain: "servera.test"}}
	mux := s.routes()
	call := func(method, path, body string, into any) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, "/api/v1/workspaces/"+workspace.ID.String()+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code >= 300 || json.Unmarshal(rec.Body.Bytes(), into) != nil {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
	}
	invite := func() (out createInviteResponse, waiting []Invite) {
		t.Helper()
		call(http.MethodPost, "/invites", `{"email":"new@example.com","role":"member"}`, &out)
		var people workspaceMembersResponse
		call(http.MethodGet, "/members", "", &people)
		return out, people.Invites
	}

	// Nothing listens on a port that was just closed.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if err := s.saveSealed(ctx, settingSMTP, smtpSettings{Host: "127.0.0.1", Port: port, From: "servera@example.com", TLS: "none"}); err != nil {
		t.Fatal(err)
	}
	out, waiting := invite()
	if out.Emailed || out.EmailError == nil || *out.EmailError != "Nothing answers at the email server's address" || !out.Invite.NotMailed || out.Token == "" {
		t.Errorf("not mailed: %+v", out)
	}
	if len(waiting) != 1 || !waiting[0].NotMailed {
		t.Errorf("the list: %+v", waiting)
	}

	host, up, mail := fakeMailServer(t, "")
	if err := s.saveSealed(ctx, settingSMTP, smtpSettings{Host: host, Port: up, From: "servera@example.com", TLS: "none"}); err != nil {
		t.Fatal(err)
	}
	if out, waiting = invite(); !out.Emailed || out.EmailError != nil || len(waiting) != 1 || waiting[0].NotMailed {
		t.Errorf("mailed: %+v, %+v", out, waiting)
	}
	// The letter's link is its own: whoever makes the invitation does not have it.
	if letter := <-mail; !strings.Contains(letter, "/invite/") || strings.Contains(letter, out.Token) {
		t.Errorf("the letter: %s", letter)
	}
}
