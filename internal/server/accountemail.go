package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// The address an account signs in with. Open invitations for it join without their link, and an identity
// provider that vouches for it signs in to the account (ADR 0043, 0065): so where there is an email server
// it is proven with a code. Without one there is nothing to prove it with, and only an administrator of the
// installation, who decides about both anyway, may change their own.

const (
	emailCodeTTL      = 15 * time.Minute
	emailCodeAttempts = 5

	tooManyEmails = "too many emails this hour; try again later"
)

// emailChanges are the new addresses that wait for their code, one for each account: in memory, as a
// sign-in's second step is.
type emailChanges struct {
	mu sync.Mutex
	m  map[uuid.UUID]*emailChange
}

type emailChange struct {
	email    string
	hash     string // of the password it was asked for with: another one since then ends it
	code     []byte
	expires  time.Time
	attempts int
}

func (c *emailChanges) begin(uid uuid.UUID, hash, email string) string {
	code := newRecoveryCode()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[uuid.UUID]*emailChange{}
	}
	c.m[uid] = &emailChange{email: email, hash: hash, code: recoveryHash(code), expires: time.Now().Add(emailCodeTTL)}
	return code
}

// confirm returns the address the code proves, once. waiting is false when there is none left to prove.
func (c *emailChanges) confirm(uid uuid.UUID, hash, code string) (email string, waiting bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.m[uid]
	if ch == nil || ch.hash != hash || time.Now().After(ch.expires) || ch.attempts >= emailCodeAttempts {
		delete(c.m, uid)
		return "", false
	}
	ch.attempts++
	if subtle.ConstantTimeCompare(ch.code, recoveryHash(code)) != 1 {
		return "", true
	}
	delete(c.m, uid)
	return ch.email, true
}

// emailFixed says why the account's address cannot be changed; empty when it can. The email server is
// nil when there is none.
func (s *Server) emailFixed(ctx context.Context, u *User) (why string, mail *smtpSettings, err error) {
	var st smtpSettings
	ok, err := s.loadSealed(ctx, settingSMTP, &st)
	if err != nil {
		return "", nil, err
	}
	if ok {
		mail = &st
	}
	var managed bool
	// Signing in through a provider with SCIM is enough: it finds the account by this address once it lists it.
	if err := s.store.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM scim_users WHERE user_id=$1)
		OR EXISTS (SELECT 1 FROM user_identities i JOIN sign_in_providers p ON p.id=i.provider_id WHERE i.user_id=$1 AND p.scim_token_hash IS NOT NULL)`, u.ID).Scan(&managed); err != nil {
		return "", nil, err
	}
	switch {
	case u.hash == "":
		why = "This account signs in through an identity provider and has no password to confirm this with."
	case managed:
		// Its provider reaches it by its address's domain: with another one, it could not deactivate it.
		why = "An identity provider manages this account and knows it by its address."
	case mail == nil && !u.Admin:
		why = "Changing your address needs an email server, which this installation does not have."
	}
	return why, mail, nil
}

type changeEmailRequest struct {
	Email    string `json:"email" maxLength:"254"`
	Password string `json:"password"`
	Code     string `json:"code,omitempty" description:"Authenticator or recovery code, required while two-step sign-in is enabled."`
}

type changeEmailResponse struct {
	CodeSent bool `json:"codeSent" description:"Whether a code was mailed to the new address, which changes once POST /me/email/confirm has it. False when the address has changed already."`
}

// changeEmail takes the new address and the password, and mails the address a code when there is an email
// server. Whether another account has it is then said only to whoever proves it: anybody else would learn
// who has an account.
func (s *Server) changeEmail(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownerPrincipal(w, r)
	if !ok {
		return
	}
	var in changeEmailRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	in.Email = strings.TrimSpace(in.Email)
	if !emailRe.MatchString(in.Email) || len(in.Email) > 254 {
		writeError(w, http.StatusUnprocessableEntity, "enter a valid email address")
		return
	}
	ctx := r.Context()
	u, err := s.store.UserByID(ctx, p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if in.Email == u.Email {
		writeError(w, http.StatusUnprocessableEntity, "this is the address you have")
		return
	}
	why, mail, err := s.emailFixed(ctx, u)
	if err != nil {
		s.fail(w, err)
		return
	}
	if why != "" {
		writeError(w, http.StatusConflict, why)
		return
	}
	if mail != nil && s.inviteLimiter.full(u.ID.String()) { // before the two-step code is spent
		writeError(w, http.StatusTooManyRequests, tooManyEmails)
		return
	}
	if !s.confirmIdentity(w, r, u.ID, in.Password, in.Code) {
		return
	}
	if mail == nil {
		if s.setEmail(w, r, u, in.Email, false) {
			writeJSON(w, http.StatusOK, changeEmailResponse{})
		}
		return
	}
	if !s.inviteLimiter.allow(u.ID.String()) {
		writeError(w, http.StatusTooManyRequests, tooManyEmails)
		return
	}
	code := s.emailChanges.begin(u.ID, u.hash, in.Email)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body := fmt.Sprintf("Enter this code in Servera to sign in with %s from now on. It works for 15 minutes:\n\n%s\n\nIf you did not ask for it, ignore this email.\n\n%s\n", in.Email, code, s.publicURL())
	if err := sendMail(ctx, *mail, in.Email, "[Servera] Confirm your email address", body); err != nil {
		s.log.Warn("email confirmation not mailed", "user", u.ID, "err", err)
		writeError(w, http.StatusBadGateway, "the code could not be sent: "+explainChannelError("email", err.Error()).Summary)
		return
	}
	writeJSON(w, http.StatusOK, changeEmailResponse{CodeSent: true})
}

type confirmEmailRequest struct {
	Code string `json:"code" description:"The code mailed to the new address."`
}

func (s *Server) confirmEmail(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownerPrincipal(w, r)
	if !ok {
		return
	}
	var in confirmEmailRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	u, err := s.store.UserByID(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	email, waiting := s.emailChanges.confirm(u.ID, u.hash, in.Code)
	if !waiting {
		writeError(w, http.StatusConflict, "the code expired: start again to get a new one")
		return
	}
	if email == "" {
		writeError(w, http.StatusUnprocessableEntity, "the code is not right: use the one in the newest email")
		return
	}
	if s.setEmail(w, r, u, email, true) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// setEmail changes the address, signs out the other sessions as a new password does, and tells the old
// address. proven is whether its code came back. False when it has answered why not.
func (s *Server) setEmail(w http.ResponseWriter, r *http.Request, u *User, email string, proven bool) bool {
	ctx := r.Context()
	why, mail, err := s.emailFixed(ctx, u) // again: a provider may have taken the account over since the code was sent
	if err != nil {
		s.fail(w, err)
		return false
	}
	if why != "" {
		writeError(w, http.StatusConflict, why)
		return false
	}
	_, err = s.store.db.Exec(ctx, `UPDATE users SET email=$2, email_proven=$3, updated_at=now() WHERE id=$1`, u.ID, email, proven)
	if errors.Is(mapErr(err), ErrConflict) {
		writeError(w, http.StatusConflict, "another account has this address")
		return false
	}
	if err != nil {
		s.fail(w, err)
		return false
	}
	_ = s.store.deleteOtherSessions(ctx, u.ID, currentSessionHash(r))
	s.store.Audit(ctx, nil, &u.ID, "user", "auth.email.change", "user", &u.ID, map[string]string{"ip": s.clientIP(r), "from": u.Email, "to": email})
	if mail != nil && !strings.EqualFold(u.Email, email) {
		body := fmt.Sprintf("Your Servera account now signs in with %s instead of %s.\n\nIf this was not you, tell the installation's administrator at once.\n\n%s\n", email, u.Email, s.publicURL())
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := sendMail(ctx, *mail, u.Email, "[Servera] Your email address was changed", body); err != nil {
				s.log.Warn("old address not told of the new one", "user", u.ID, "err", err)
			}
		}()
	}
	return true
}
