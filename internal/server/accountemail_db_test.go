package server

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type emailBench struct {
	*testing.T
	s   *Server
	mux http.Handler
}

const emailBenchPassword = "correct-horse-battery"

func newEmailBench(t *testing.T) *emailBench {
	s := &Server{store: newTestStore(t), log: slog.New(slog.DiscardHandler), loginLimiter: newLimiter(100, time.Minute),
		accountLimiter: newLimiter(100, time.Minute), inviteLimiter: newLimiter(100, time.Minute), cfg: Config{Version: "v-test", PanelDomain: "servera.test"}}
	return &emailBench{t, s, s.routes()}
}

func (b *emailBench) exec(sql string, args ...any) {
	b.Helper()
	if _, err := b.s.store.db.Exec(b.Context(), sql, args...); err != nil {
		b.Fatal(err)
	}
}

func (b *emailBench) user(email string, admin bool) uuid.UUID {
	b.Helper()
	id := uuid.New()
	b.exec(`INSERT INTO users (id,email,name,password_hash,admin) VALUES ($1,$2,'Someone',$3,$4)`, id, email, hashPassword(emailBenchPassword), admin)
	return id
}

func (b *emailBench) session(user uuid.UUID) string {
	b.Helper()
	sess := "session-" + uuid.NewString()
	if err := b.s.store.CreateSession(b.Context(), hashToken(sess), user, time.Now().Add(time.Hour), "test", "127.0.0.1"); err != nil {
		b.Fatal(err)
	}
	return sess
}

func (b *emailBench) call(sess, method, path, body string) *httptest.ResponseRecorder {
	b.Helper()
	req := httptest.NewRequestWithContext(b.Context(), method, "/api/v1"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+req.Host)
	if sess != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: sess})
	}
	rec := httptest.NewRecorder()
	b.mux.ServeHTTP(rec, req)
	return rec
}

func (b *emailBench) change(sess, email string) *httptest.ResponseRecorder {
	b.Helper()
	return b.call(sess, http.MethodPost, "/me/email", `{"email":"`+email+`","password":"`+emailBenchPassword+`"}`)
}

func (b *emailBench) confirm(sess, code string) *httptest.ResponseRecorder {
	b.Helper()
	return b.call(sess, http.MethodPost, "/me/email/confirm", `{"code":"`+code+`"}`)
}

func (b *emailBench) want(what string, rec *httptest.ResponseRecorder, status int, says string) {
	b.Helper()
	if rec.Code != status || !strings.Contains(rec.Body.String(), says) {
		b.Fatalf("%s: %d %s, want %d %q", what, rec.Code, rec.Body, status, says)
	}
}

func (b *emailBench) address(id uuid.UUID, want string) {
	b.Helper()
	if u, err := b.s.store.UserByID(b.Context(), id); err != nil || u.Email != want {
		b.Fatalf("the address is %v, want %s (%v)", u, want, err)
	}
}

// Without an email server an administrator's address changes with the password alone, and nobody else's does:
// nothing proves that it is theirs.
func TestChangeEmailWithoutMail(t *testing.T) {
	t.Parallel()
	b := newEmailBench(t)
	admin, member := b.user("admin@example.com", true), b.user("member@example.com", false)
	sess, other := b.session(admin), b.session(admin)

	b.want("not an address", b.change(sess, "admin"), http.StatusUnprocessableEntity, "valid email")
	b.want("a header in it", b.change(sess, `a@example.com\r\nBcc: b@example.com`), http.StatusUnprocessableEntity, "valid email")
	b.want("the same", b.change(sess, " admin@example.com "), http.StatusUnprocessableEntity, "the address you have")
	b.want("a wrong password", b.call(sess, http.MethodPost, "/me/email", `{"email":"new@example.com","password":"wrong"}`), http.StatusUnprocessableEntity, "password is not right")
	b.want("somebody else's", b.change(sess, "Member@Example.com"), http.StatusConflict, "another account")
	b.address(admin, "admin@example.com")
	b.want("another browser before", b.call(other, http.MethodGet, "/me", ""), http.StatusOK, "")

	b.want("a new one", b.change(sess, " New@example.com "), http.StatusOK, `"codeSent":false`)
	b.address(admin, "New@example.com")
	b.want("this browser", b.call(sess, http.MethodGet, "/me", ""), http.StatusOK, "New@example.com")
	b.want("another browser", b.call(other, http.MethodGet, "/me", ""), http.StatusUnauthorized, "")
	b.want("the new address signs in", b.call("", http.MethodPost, "/auth/login", `{"email":"new@example.com","password":"`+emailBenchPassword+`"}`), http.StatusOK, "")
	b.want("the old one does not", b.call("", http.MethodPost, "/auth/login", `{"email":"admin@example.com","password":"`+emailBenchPassword+`"}`), http.StatusUnauthorized, "")
	var from, to string
	if err := b.s.store.db.QueryRow(t.Context(), `SELECT data->>'from', data->>'to' FROM audit_log WHERE action='auth.email.change' AND actor_id=$1`, admin).Scan(&from, &to); err != nil || from != "admin@example.com" || to != "New@example.com" {
		t.Errorf("logged %q to %q: %v", from, to, err)
	}

	sess = b.session(member)
	b.want("a member", b.change(sess, "me@example.com"), http.StatusConflict, "needs an email server")
	b.want("a member is told before", b.call(sess, http.MethodGet, "/me/security", ""), http.StatusOK, "needs an email server")
	b.address(member, "member@example.com")
}

// The commands on the server name the address an account has now to whoever knows only the one it had.
func TestServerRecoveryNamesTheChangedAddress(t *testing.T) {
	t.Parallel()
	b := newEmailBench(t)
	sess := b.session(b.user("admin@example.com", true))
	for _, email := range []string{"second@example.com", "third@example.com"} {
		b.want("changing it", b.change(sess, email), http.StatusOK, "")
	}
	for name, reset := range map[string]func(string) error{
		"reset-password": func(email string) error { _, err := ResetPassword(t.Context(), b.s.store, email); return err },
		"reset-two-step": func(email string) error { return ResetTwoStep(t.Context(), b.s.store, email) },
	} {
		for email, want := range map[string]string{
			"Admin@example.com":  "no account with the email Admin@example.com: it was changed to third@example.com",
			"nobody@example.com": "no account with the email nobody@example.com",
		} {
			if err := reset(email); err == nil || err.Error() != want {
				t.Errorf("%s: %v, want %s", name, err, want)
			}
		}
	}
	b.want("still signed in", b.call(sess, http.MethodGet, "/me", ""), http.StatusOK, "third@example.com")
}

// With an email server the new address changes nothing until its code comes back, and the old one is told.
func TestChangeEmailWithACode(t *testing.T) {
	t.Parallel()
	b := newEmailBench(t)
	id := b.user("me@example.com", false)
	b.user("taken@example.com", false)
	sess := b.session(id)
	host, port, mail := fakeMailServer(t, "mail-1")
	st := smtpSettings{Host: host, Port: port, Username: "ops", Password: "mail-1", From: "servera@example.com", TLS: "none"}
	if err := b.s.saveSealed(t.Context(), settingSMTP, st); err != nil {
		t.Fatal(err)
	}
	letter := func(to string) string {
		t.Helper()
		select {
		case got := <-mail:
			if !strings.Contains(got, "RCPT TO:<"+to+">") {
				t.Fatalf("not to %s:\n%s", to, got)
			}
			return got
		case <-time.After(10 * time.Second):
			t.Fatalf("nothing for %s", to)
			return ""
		}
	}
	codeRe := regexp.MustCompile(`(?m)^[a-z0-9]{5}-[a-z0-9]{5}$`)
	ask := func(email string) string {
		t.Helper()
		b.want("asking for "+email, b.change(sess, email), http.StatusOK, `"codeSent":true`)
		return codeRe.FindString(letter(email))
	}

	b.want("no change was asked for", b.confirm(sess, "aaaaa-aaaaa"), http.StatusConflict, "expired")

	// That the address has an account is said to whoever reads its mail, and to nobody else.
	b.want("somebody else's", b.confirm(sess, ask("taken@example.com")), http.StatusConflict, "another account")

	first := ask("new@example.com")
	b.address(id, "me@example.com")
	second := ask("new@example.com")
	b.want("an older code", b.confirm(sess, first), http.StatusUnprocessableEntity, "not right")
	b.want("in another account", b.confirm(b.session(b.user("third@example.com", false)), second), http.StatusConflict, "expired")
	b.want("the code", b.confirm(sess, " "+strings.ToUpper(second)), http.StatusNoContent, "")
	b.address(id, "new@example.com")
	if got := letter("me@example.com"); !strings.Contains(got, "new@example.com instead of me@example.com") {
		t.Errorf("the old address was told:\n%s", got)
	}
	b.want("the code again", b.confirm(sess, second), http.StatusConflict, "expired")

	code := ask("guessed@example.com")
	for range emailCodeAttempts {
		b.want("a guess", b.confirm(sess, "aaaaa-aaaaa"), http.StatusUnprocessableEntity, "not right")
	}
	b.want("after too many guesses", b.confirm(sess, code), http.StatusConflict, "expired")

	code = ask("late@example.com")
	b.s.emailChanges.m[id].expires = time.Now().Add(-time.Second)
	b.want("too late", b.confirm(sess, code), http.StatusConflict, "expired")

	code = ask("before@example.com")
	b.want("a new password", b.call(sess, http.MethodPost, "/me/password", `{"current":"`+emailBenchPassword+`","new":"another-long-password"}`), http.StatusNoContent, "")
	b.want("a code from before it", b.confirm(sess, code), http.StatusConflict, "expired")
	b.address(id, "new@example.com")
	b.exec(`UPDATE users SET password_hash=$2 WHERE id=$1`, id, hashPassword(emailBenchPassword))

	// What a provider looks after stays, though it took the account over while the code was on its way.
	code = ask("away@example.com")
	provider := uuid.New()
	b.exec(`INSERT INTO sign_in_providers (id,kind,name,issuer,client_id,client_secret) VALUES ($1,'oidc','Corp','https://idp.example.com','id','')`, provider)
	b.exec(`INSERT INTO scim_users (provider_id,user_id,external_id) VALUES ($1,$2,'')`, provider, id)
	b.want("provisioned meanwhile", b.confirm(sess, code), http.StatusConflict, "manages this account")
	b.want("provisioned", b.change(sess, "away@example.com"), http.StatusConflict, "manages this account")
	b.exec(`DELETE FROM scim_users`)
	b.exec(`INSERT INTO user_identities (provider_id,subject,user_id,email) VALUES ($1,'me',$2,'new@example.com')`, provider, id)
	ask("away@example.com") // a provider that only signs in is no reason
	b.exec(`UPDATE sign_in_providers SET scim_token_hash='x' WHERE id=$1`, provider)
	b.want("signs in through a provider with SCIM", b.change(sess, "away@example.com"), http.StatusConflict, "manages this account")
	b.exec(`DELETE FROM user_identities`)
	b.exec(`UPDATE users SET password_hash='' WHERE id=$1`, id)
	b.want("no password", b.change(sess, "away@example.com"), http.StatusConflict, "no password")
	b.address(id, "new@example.com")

	b.exec(`UPDATE users SET password_hash=$2 WHERE id=$1`, id, hashPassword(emailBenchPassword))
	b.s.inviteLimiter = newLimiter(0, time.Hour)
	b.exec(`UPDATE users SET totp_enabled_at=now() WHERE id=$1`, id)
	b.exec(`INSERT INTO recovery_codes (user_id, code_hash) VALUES ($1,$2)`, id, recoveryHash("aaaaa-aaaaa"))
	withCode := `{"email":"more@example.com","password":"` + emailBenchPassword + `","code":"aaaaa-aaaaa"}`
	b.want("too many", b.call(sess, http.MethodPost, "/me/email", withCode), http.StatusTooManyRequests, "")
	b.s.inviteLimiter = newLimiter(100, time.Hour)
	b.want("the recovery code still works", b.call(sess, http.MethodPost, "/me/email", withCode), http.StatusOK, `"codeSent":true`)
	letter("more@example.com")
	b.exec(`UPDATE users SET totp_enabled_at=NULL WHERE id=$1`, id)
	st.Password = "wrong"
	if err := b.s.saveSealed(t.Context(), settingSMTP, st); err != nil {
		t.Fatal(err)
	}
	b.want("mail that is refused", b.change(sess, "more@example.com"), http.StatusBadGateway, "could not be sent")

	tok, hash := newToken(tokenPrefix)
	if _, err := b.s.store.CreateAPIToken(t.Context(), id, "script", hash, tok[:8]); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/me/email", "/me/email/confirm"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1"+path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		b.mux.ServeHTTP(rec, req)
		b.want("an API token at "+path, rec, http.StatusForbidden, "")
	}
}
