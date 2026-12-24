package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// provenBench is an installation with two workspaces of different people, "Theirs" and "Ours". The admin of
// Theirs makes an account for somebody's address with the link their own invitation gave them.
type provenBench struct {
	*emailBench
	idp            *fakeIdP
	prov           SignInProvider
	theirs, ours   uuid.UUID
	admin, invited string // their sessions
	account        uuid.UUID
}

const victim = "person@example.com"

func newProvenBench(t *testing.T) *provenBench {
	b := &provenBench{emailBench: newEmailBench(t), idp: newFakeIdP(t)}
	t.Cleanup(b.idp.Close)
	b.s.cfg.PublicURL = "http://servera.test"
	b.s.github = newGHClient(b.s)
	b.s.deployer = &deployer{srv: b.s, wake: make(chan struct{}, 1)}
	first := b.user("first@example.com", true)
	workspace := func(owner uuid.UUID, name string) uuid.UUID {
		ws, err := b.s.store.CreateWorkspace(t.Context(), owner, name)
		if err != nil {
			t.Fatal(err)
		}
		return ws.ID
	}
	admin := b.user("admin@example.com", false)
	b.theirs, b.ours = workspace(admin, "Theirs"), workspace(first, "Ours")
	b.admin = b.session(admin)
	b.prov = SignInProvider{ID: uuid.New(), Kind: "oidc", Name: "Acme ID", Issuer: b.idp.URL, ClientID: "servera", JoinRole: "member", AllowedDomains: []string{},
		GroupMappings: []GroupMapping{{Group: "Engineering", WorkspaceID: b.ours, Role: "member"}}}
	if err := b.s.store.SaveSignInProvider(t.Context(), b.prov, "secret"); err != nil {
		t.Fatal(err)
	}

	b.invited = b.join(b.invite(b.admin, b.theirs))
	u, err := b.s.store.UserByEmail(t.Context(), victim)
	if err != nil {
		t.Fatal(err)
	}
	b.account = u.ID
	return b
}

// invite invites the address and returns the link's secret that the inviter gets.
func (b *provenBench) invite(sess string, ws uuid.UUID) string {
	b.Helper()
	rec := b.call(sess, http.MethodPost, "/workspaces/"+ws.String()+"/invites", `{"email":"`+victim+`","role":"member"}`)
	var out createInviteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusCreated {
		b.Fatalf("invite: %d %s", rec.Code, rec.Body)
	}
	return out.Token
}

// join makes the account with a link, and returns its session.
func (b *provenBench) join(tok string) string {
	b.Helper()
	rec := b.call("", http.MethodPost, "/invites/"+tok+"/accept", `{"name":"Person","password":"`+emailBenchPassword+`"}`)
	b.want("joining", rec, http.StatusCreated, "")
	return cookieOf(rec, sessionCookie)
}

func cookieOf(rec *httptest.ResponseRecorder, name string) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

func (b *provenBench) invitations(sess string) []MyInvitation {
	b.Helper()
	rec := b.call(sess, http.MethodGet, "/me", "")
	var me meResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil || rec.Code != http.StatusOK {
		b.Fatalf("me: %d %s", rec.Code, rec.Body)
	}
	return me.Invitations
}

// through signs in with the provider, which vouches for the address; as somebody signed in when sess is one.
func (b *provenBench) through(sess string) (to, session string) {
	b.Helper()
	rec := b.call("", http.MethodGet, "/auth/sso/"+b.prov.ID.String()+"/start?redirect=/projects", "")
	auth, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || rec.Code != http.StatusFound {
		b.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	b.idp.mu.Lock()
	b.idp.nonce, b.idp.claims = auth.Query().Get("nonce"), map[string]any{"sub": "p1", "email": victim, "email_verified": true}
	b.idp.mu.Unlock()
	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/api/v1/auth/sso/callback?code=c&state="+url.QueryEscape(auth.Query().Get("state")), nil)
	for _, c := range rec.Result().Cookies() {
		req.AddCookie(c)
	}
	if sess != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: sess})
	}
	rec = httptest.NewRecorder()
	b.mux.ServeHTTP(rec, req)
	return rec.Header().Get("Location"), cookieOf(rec, sessionCookie)
}

func (b *provenBench) member(ws uuid.UUID) bool {
	_, err := b.s.store.WorkspaceRole(b.Context(), b.account, ws)
	return err == nil
}

// Whoever makes an invitation has its link, so an account made with it is not known to be the address's
// owner's: another workspace's invitation for the address needs its own link.
func TestInvitersLinkProvesNoAddress(t *testing.T) {
	t.Parallel()
	b := newProvenBench(t)
	first := b.session(b.id("first@example.com"))
	tok := b.invite(first, b.ours)
	if invs := b.invitations(b.invited); len(invs) != 0 {
		t.Errorf("it is told of %+v", invs)
	}
	var id uuid.UUID
	if err := b.s.store.db.QueryRow(t.Context(), `SELECT id FROM workspace_invites WHERE workspace_id=$1`, b.ours).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"accept", "decline"} {
		b.want(what, b.call(b.invited, http.MethodPost, "/me/invites/"+id.String()+"/"+what, ""), http.StatusNotFound, "")
	}
	if b.member(b.ours) {
		t.Fatal("it is in the other workspace")
	}
	b.want("with its link", b.call(b.invited, http.MethodPost, "/invites/"+tok+"/accept", ""), http.StatusOK, "")
	if !b.member(b.ours) {
		t.Error("the link did not join")
	}
}

func (b *emailBench) id(email string) uuid.UUID {
	b.Helper()
	u, err := b.s.store.UserByEmail(b.Context(), email)
	if err != nil {
		b.Fatal(err)
	}
	return u.ID
}

// The link in the invitation's email proves the address, for a new account and for one that is there.
func TestMailedLinkProvesTheAddress(t *testing.T) {
	t.Parallel()
	b := newProvenBench(t)
	host, port, mail := fakeMailServer(t, "")
	if err := b.s.saveSealed(t.Context(), settingSMTP, smtpSettings{Host: host, Port: port, From: "servera@example.com", TLS: "none"}); err != nil {
		t.Fatal(err)
	}
	link := regexp.MustCompile(`/invite/([\w-]+)`)
	mailed := func(ws uuid.UUID, by string) string {
		t.Helper()
		b.invite(by, ws)
		select {
		case letter := <-mail:
			if m := link.FindStringSubmatch(letter); m != nil {
				return m[1]
			}
			t.Fatalf("no link:\n%s", letter)
		case <-time.After(10 * time.Second):
			t.Fatal("no letter")
		}
		return ""
	}
	first := b.session(b.id("first@example.com"))
	third, err := b.s.store.CreateWorkspace(t.Context(), b.id("first@example.com"), "Third")
	if err != nil {
		t.Fatal(err)
	}

	tok := mailed(b.ours, first)
	mailed(third.ID, first)
	if len(b.invitations(b.invited)) != 0 {
		t.Error("told of them before the address is proven")
	}
	b.want("the mailed link", b.call(b.invited, http.MethodPost, "/invites/"+tok+"/accept", ""), http.StatusOK, "")
	if invs := b.invitations(b.invited); len(invs) != 1 || invs[0].Workspace != "Third" {
		t.Errorf("then it is told of %+v", invs)
	}

	b.exec(`DELETE FROM users WHERE id=$1`, b.account)
	sess := b.join(mailed(b.theirs, b.admin))
	if invs := b.invitations(sess); len(invs) != 1 || invs[0].Workspace != "Third" {
		t.Errorf("a new account is told of %+v", invs)
	}
}

// A provider's sign-in never shares an account that somebody else may have made for the address.
func TestProviderSharesNoUnprovenAccount(t *testing.T) {
	t.Parallel()
	b := newProvenBench(t)
	b.invite(b.session(b.id("first@example.com")), b.ours)
	if to, sess := b.through(""); sess != "" || !strings.Contains(to, "with+a+password+first") {
		t.Fatalf("signed in to %s", to)
	}
	if b.member(b.ours) {
		t.Fatal("it joined the other workspace")
	}
	// Its owner connects the provider signed in, and from then on it is proven.
	if to, _ := b.through(b.invited); to != "/projects" {
		t.Fatalf("connecting: %s", to)
	}
	if invs := b.invitations(b.invited); len(invs) != 1 {
		t.Errorf("then it is told of %+v", invs)
	}
	if to, sess := b.through(""); sess == "" || !b.member(b.ours) {
		t.Errorf("then the provider signs in: %s, joined %v", to, b.member(b.ours))
	}
}

// Where only providers sign in, there is no password to connect it with: the account becomes its owner's alone.
func TestProviderTakesAnUnprovenAccountBack(t *testing.T) {
	t.Parallel()
	b := newProvenBench(t)
	if err := b.s.store.SetSetting(t.Context(), signInPolicySetting, signInPolicy{ProvidersOnly: true}); err != nil {
		t.Fatal(err)
	}
	tok, hash := newToken(tokenPrefix)
	if _, err := b.s.store.CreateAPIToken(t.Context(), b.account, "kept", hash, tok[:8]); err != nil {
		t.Fatal(err)
	}
	if to, sess := b.through(""); sess == "" {
		t.Fatalf("not signed in: %s", to)
	}
	b.want("the session before", b.call(b.invited, http.MethodGet, "/me", ""), http.StatusUnauthorized, "")
	if _, _, err := b.s.store.APITokenScope(t.Context(), hashToken(tok)); err == nil {
		t.Error("a token from before still works")
	}
	if u, err := b.s.store.UserByID(t.Context(), b.account); err != nil || u.hash != "" || !u.addressProven() {
		t.Errorf("the account: %+v %v", u, err)
	}
}

// A provider's groups give an unproven account nothing until its owner has signed in with the provider.
func TestGroupsWaitForAProvenAddress(t *testing.T) {
	t.Parallel()
	b := newProvenBench(t)
	group := uuid.New()
	b.exec(`INSERT INTO scim_groups (id,provider_id,display_name,external_id) VALUES ($1,$2,'Engineering','')`, group, b.prov.ID)
	if err := b.s.setGroupMembers(t.Context(), b.prov, group, []uuid.UUID{b.account}, nil); err != nil {
		t.Fatal(err)
	}
	if b.member(b.ours) {
		t.Fatal("the group gave its workspace")
	}
	b.through(b.invited)
	// The provider sends no groups with the sign-in: those it keeps over SCIM count.
	if _, sess := b.through(""); sess == "" || !b.member(b.ours) {
		t.Error("the group gives nothing after signing in")
	}
}
