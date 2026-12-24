package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"rsc.io/qr"
)

// Account security (ADR 0034): two-step sign-in with an authenticator app (TOTP), recovery codes,
// password changes and the account's sessions.

const (
	totpStep    = 30 * time.Second
	totpDigits  = 6
	totpSkew    = 1 // steps of clock drift accepted either way
	minPassword = 12
	// recoveryCodeCount codes are shown once when two-step sign-in is turned on.
	recoveryCodeCount = 10
	challengeTTL      = 5 * time.Minute
	challengeAttempts = 5
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// totpAt is the code for a secret at a 30-second step (RFC 6238 with SHA-1, as every app reads).
func totpAt(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", totpDigits, n%1_000_000)
}

// totpMatch finds the step a code belongs to, within the drift allowed and after the last step
// used, so a code works once. It returns 0 when the code does not match.
func totpMatch(secret []byte, code string, now time.Time, lastStep int64) int64 {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != totpDigits {
		return 0
	}
	cur := now.Unix() / int64(totpStep.Seconds())
	for d := int64(-totpSkew); d <= totpSkew; d++ {
		step := cur + d
		if step <= lastStep {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(totpAt(secret, step)), []byte(code)) == 1 {
			return step
		}
	}
	return 0
}

// recoveryAlphabet has no 0/o, 1/l/i: codes are read off paper.
const recoveryAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

func newRecoveryCode() string {
	b := randomBytes(10)
	out := make([]byte, 0, 11)
	for i, c := range b {
		if i == 5 {
			out = append(out, '-')
		}
		out = append(out, recoveryAlphabet[int(c)%len(recoveryAlphabet)])
	}
	return string(out)
}

// normalizeRecoveryCode reads a code as it may be typed: any case, with or without its dash.
func normalizeRecoveryCode(code string) string {
	code = strings.ToLower(code)
	var b strings.Builder
	for _, r := range code {
		if strings.ContainsRune(recoveryAlphabet, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func recoveryHash(code string) []byte {
	h := sha256.Sum256([]byte(normalizeRecoveryCode(code)))
	return h[:]
}

// qrSVG draws text as a QR code, so the secret never leaves the installation for a QR service.
func qrSVG(text string) (string, error) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", err
	}
	const quiet = 2
	size := c.Size + 2*quiet
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, size, size, size, size)
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; x++ {
			if c.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}

// ---- store ---------------------------------------------------------------------------------------------

func totpAAD(uid uuid.UUID) []byte { return append(uid[:], 't') }

// userTOTP is the account's secret (nil when two-step sign-in is off) and the last step used.
func (s *Store) userTOTP(ctx context.Context, uid uuid.UUID, pending bool) ([]byte, int64, error) {
	col := "totp_secret_enc"
	if pending {
		col = "totp_pending_enc"
	}
	var enc []byte
	var last int64
	if err := s.db.QueryRow(ctx, `SELECT `+col+`, totp_last_step FROM users WHERE id=$1`, uid).Scan(&enc, &last); err != nil {
		return nil, 0, mapErr(err)
	}
	if enc == nil {
		return nil, last, nil
	}
	secret, err := s.box.Open(enc, totpAAD(uid))
	return secret, last, err
}

// useStep records a code's step as used; false when another request used it first.
func (s *Store) useStep(ctx context.Context, uid uuid.UUID, step int64) bool {
	tag, err := s.db.Exec(ctx, `UPDATE users SET totp_last_step=$2 WHERE id=$1 AND totp_last_step < $2`, uid, step)
	return err == nil && tag.RowsAffected() == 1
}

// useRecoveryCode spends a recovery code; false when it is not one of the account's unused codes.
func (s *Store) useRecoveryCode(ctx context.Context, uid uuid.UUID, code string) bool {
	tag, err := s.db.Exec(ctx, `UPDATE recovery_codes SET used_at=now() WHERE user_id=$1 AND code_hash=$2 AND used_at IS NULL`, uid, recoveryHash(code))
	return err == nil && tag.RowsAffected() == 1
}

// replaceRecoveryCodes makes new codes, the old ones stop working, and returns them to show once.
func (s *Store) replaceRecoveryCodes(ctx context.Context, tx pgx.Tx, uid uuid.UUID) ([]string, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM recovery_codes WHERE user_id=$1`, uid); err != nil {
		return nil, err
	}
	codes := make([]string, recoveryCodeCount)
	for i := range codes {
		codes[i] = newRecoveryCode()
		if _, err := tx.Exec(ctx, `INSERT INTO recovery_codes (user_id, code_hash) VALUES ($1, $2)`, uid, recoveryHash(codes[i])); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

// deleteOtherSessions signs the account out everywhere but keep (nil: everywhere).
func (s *Store) deleteOtherSessions(ctx context.Context, uid uuid.UUID, keep []byte) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE user_id=$1 AND ($2::bytea IS NULL OR id_hash <> $2)`, uid, keep)
	return err
}

// ---- sign-in challenges --------------------------------------------------------------------------------

// challenges are the second step of sign-ins whose password was right: in memory, five minutes,
// five attempts. A challenge is not a session, so no route can mistake it for one.
type challenges struct {
	mu sync.Mutex
	m  map[string]*challenge
}

type challenge struct {
	user     uuid.UUID
	expires  time.Time
	attempts int
}

func (c *challenges) issue(uid uuid.UUID) string {
	tok := base64.RawURLEncoding.EncodeToString(randomBytes(24))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*challenge{}
	}
	now := time.Now()
	for k, v := range c.m {
		if now.After(v.expires) {
			delete(c.m, k)
		}
	}
	c.m[tok] = &challenge{user: uid, expires: now.Add(challengeTTL)}
	return tok
}

// attempt returns the challenge's account and counts the attempt; ok is false when it is unknown,
// expired or out of attempts.
func (c *challenges) attempt(tok string) (uuid.UUID, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch, ok := c.m[tok]
	if !ok || time.Now().After(ch.expires) || ch.attempts >= challengeAttempts {
		delete(c.m, tok)
		return uuid.Nil, false
	}
	ch.attempts++
	return ch.user, true
}

func (c *challenges) done(tok string) {
	c.mu.Lock()
	delete(c.m, tok)
	c.mu.Unlock()
}

// ---- sign-in ---------------------------------------------------------------------------------------------

type loginTwoStepRequest struct {
	Challenge string `json:"challenge"`
	Code      string `json:"code"`
}

// loginTwoStep is the second request of a sign-in: the challenge and a code from the app, or a
// recovery code.
func (s *Server) loginTwoStep(w http.ResponseWriter, r *http.Request) {
	var in loginTwoStepRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	ip := s.clientIP(r)
	if !s.loginLimiter.allow(ip) {
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again in a minute")
		return
	}
	uid, ok := s.challenges.attempt(in.Challenge)
	if !ok {
		writeError(w, http.StatusUnauthorized, "the sign-in expired: enter your password again")
		return
	}
	u, err := s.store.UserByID(r.Context(), uid)
	if err != nil {
		s.fail(w, err)
		return
	}
	account := strings.ToLower(u.Email)
	if s.accountLimiter.full(account) {
		writeError(w, http.StatusTooManyRequests, "too many failed sign-ins for this account; try again in 15 minutes")
		return
	}
	via, ok := s.checkSecondStep(r.Context(), uid, in.Code)
	if !ok {
		s.accountLimiter.allow(account)
		writeError(w, http.StatusUnauthorized, "the code is not right: use the current code from your authenticator app, or a recovery code")
		return
	}
	s.challenges.done(in.Challenge)
	s.store.Audit(r.Context(), nil, &u.ID, "user", "auth.login", "user", &u.ID, map[string]string{"ip": ip, "twoStep": via})
	s.startSession(w, r, u.ID)
	writeJSON(w, http.StatusOK, u)
}

// checkSecondStep accepts a current code from the app, once, or an unused recovery code; via says
// which ("app" or "recovery-code").
func (s *Server) checkSecondStep(ctx context.Context, uid uuid.UUID, code string) (string, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if code == "" {
		return "", false
	}
	// Six digits are the app's code; anything else is read as a recovery code.
	if len(code) != totpDigits || strings.Trim(code, "0123456789") != "" {
		return "recovery-code", s.store.useRecoveryCode(ctx, uid, code)
	}
	secret, last, err := s.store.userTOTP(ctx, uid, false)
	if err != nil || secret == nil {
		return "", false
	}
	step := totpMatch(secret, code, time.Now(), last)
	return "app", step != 0 && s.store.useStep(ctx, uid, step)
}

// ---- the account's security ----------------------------------------------------------------------------

// ownerPrincipal refuses requests made with an API token: a token cannot change how its own
// account signs in. A paired app may (ADR 0079): what it changes here either checks the password
// itself or gives nothing away.
func (s *Server) ownerPrincipal(w http.ResponseWriter, r *http.Request) (*Principal, bool) {
	if !s.requireOwner(w, r) {
		return nil, false
	}
	return principal(r.Context()), true
}

// confirmedPrincipal is ownerPrincipal for changes to how the account signs in: a paired app
// confirms the password and second step first (POST /me/confirm).
func (s *Server) confirmedPrincipal(w http.ResponseWriter, r *http.Request) (*Principal, bool) {
	if !s.requireSession(w, r) {
		return nil, false
	}
	return principal(r.Context()), true
}

func currentSessionHash(r *http.Request) []byte {
	if c, err := r.Cookie(sessionCookieName(r)); err == nil {
		return hashToken(c.Value)
	}
	return nil
}

// AccountSession is one place the account is signed in.
type AccountSession struct {
	ID         string    `json:"id"`
	UserAgent  string    `json:"userAgent"`
	IP         string    `json:"ip"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	Current    bool      `json:"current"`
}

// sessionID names a session without revealing its token: the first bytes of its hash.
func sessionID(hash []byte) string { return hex.EncodeToString(hash[:12]) }

type accountSecurity struct {
	Password      bool             `json:"password" description:"Whether the account has a password. One made by an identity provider has none, and no second step here."`
	EmailFixed    string           `json:"emailFixed" description:"Why the account's email address cannot be changed; empty when it can."`
	TwoStep       bool             `json:"twoStep"`
	EnabledAt     *time.Time       `json:"enabledAt"`
	RecoveryCodes int              `json:"recoveryCodesLeft"`
	Sessions      []AccountSession `json:"sessions" nullable:"false"`
	// Providers are the installation's identity providers and whether this account signs in with
	// each: one is connected by signing in with it while signed in here (ADR 0065).
	Providers []AccountProvider `json:"providers" nullable:"false"`
}

type AccountProvider struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind" enum:"oidc,github,saml"`
	Name      string    `json:"name"`
	Connected bool      `json:"connected"`
}

func (s *Server) getAccountSecurity(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownerPrincipal(w, r)
	if !ok {
		return
	}
	out := accountSecurity{Sessions: []AccountSession{}, Providers: []AccountProvider{}}
	ctx := r.Context()
	prows, err := s.store.db.Query(ctx, `SELECT p.id, p.kind, p.name, EXISTS (SELECT 1 FROM user_identities i WHERE i.provider_id=p.id AND i.user_id=$1)
		FROM sign_in_providers p ORDER BY p.created_at`, p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	for prows.Next() {
		var a AccountProvider
		if prows.Scan(&a.ID, &a.Kind, &a.Name, &a.Connected) == nil {
			out.Providers = append(out.Providers, a)
		}
	}
	prows.Close()
	if err := s.store.db.QueryRow(ctx, `SELECT password_hash<>'', totp_enabled_at, (SELECT count(*) FROM recovery_codes WHERE user_id=$1 AND used_at IS NULL)
		FROM users WHERE id=$1`, p.UserID).Scan(&out.Password, &out.EnabledAt, &out.RecoveryCodes); err != nil {
		s.fail(w, err)
		return
	}
	out.TwoStep = out.EnabledAt != nil
	u, err := s.store.UserByID(ctx, p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if out.EmailFixed, _, err = s.emailFixed(ctx, u); err != nil {
		s.fail(w, err)
		return
	}
	cur := currentSessionHash(r)
	rows, err := s.store.db.Query(ctx, `SELECT id_hash, user_agent, ip, created_at, last_seen_at FROM sessions
		WHERE user_id=$1 AND expires_at > now() ORDER BY last_seen_at DESC`, p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var h []byte
		var a AccountSession
		if rows.Scan(&h, &a.UserAgent, &a.IP, &a.CreatedAt, &a.LastSeenAt) == nil {
			a.ID, a.Current = sessionID(h), cur != nil && subtle.ConstantTimeCompare(h, cur) == 1
			out.Sessions = append(out.Sessions, a)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type twoStepSetup struct {
	Account string `json:"account"`
	QR      string `json:"qr" description:"QR code as SVG."`
	Secret  string `json:"secret"`
	URI     string `json:"uri" description:"Authenticator otpauth URI."`
}

// setupTwoStep makes a new secret, kept pending until a code from the app confirms it.
func (s *Server) setupTwoStep(w http.ResponseWriter, r *http.Request) {
	p, ok := s.confirmedPrincipal(w, r)
	if !ok {
		return
	}
	u, err := s.store.UserByID(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if u.TwoStep {
		writeError(w, http.StatusConflict, "two-step sign-in is already on")
		return
	}
	// It would guard nothing, and only a password turns it off again.
	if u.hash == "" {
		writeError(w, http.StatusConflict, "this account signs in through an identity provider, which asks for a second step itself")
		return
	}
	secret := randomBytes(20)
	if _, err := s.store.db.Exec(r.Context(), `UPDATE users SET totp_pending_enc=$2, totp_last_step=0 WHERE id=$1`, u.ID, s.store.box.Seal(secret, totpAAD(u.ID))); err != nil {
		s.fail(w, err)
		return
	}
	issuer := "Servera"
	account := u.Email
	if host := s.panelDomain(); host != "" {
		account = u.Email + " (" + host + ")"
	}
	v := url.Values{"secret": {b32.EncodeToString(secret)}, "issuer": {issuer}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}
	uri := "otpauth://totp/" + url.PathEscape(issuer+":"+account) + "?" + v.Encode()
	svg, err := qrSVG(uri)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, twoStepSetup{Account: account, QR: svg, Secret: b32.EncodeToString(secret), URI: uri})
}

type twoStepCodeRequest struct {
	Code string `json:"code"`
}

type recoveryCodesResponse struct {
	RecoveryCodes []string `json:"recoveryCodes" nullable:"false"`
}

// enableTwoStep confirms the pending secret with a code, turns two-step sign-in on, returns the
// recovery codes (shown once) and signs out the other sessions.
func (s *Server) enableTwoStep(w http.ResponseWriter, r *http.Request) {
	p, ok := s.confirmedPrincipal(w, r)
	if !ok {
		return
	}
	var in twoStepCodeRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	ctx := r.Context()
	secret, last, err := s.store.userTOTP(ctx, p.UserID, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if secret == nil {
		writeError(w, http.StatusConflict, "start the setup first")
		return
	}
	step := totpMatch(secret, in.Code, time.Now(), last)
	if step == 0 {
		writeError(w, http.StatusUnprocessableEntity, "the code is not right: check the app's clock, and enter the code it shows now")
		return
	}
	var codes []string
	err = s.store.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET totp_secret_enc=totp_pending_enc, totp_pending_enc=NULL, totp_last_step=$2,
			totp_enabled_at=now(), updated_at=now() WHERE id=$1`, p.UserID, step); err != nil {
			return err
		}
		var err error
		codes, err = s.store.replaceRecoveryCodes(ctx, tx, p.UserID)
		return err
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	_ = s.store.deleteOtherSessions(ctx, p.UserID, currentSessionHash(r))
	s.store.Audit(ctx, nil, &p.UserID, "user", "auth.two_step.enable", "user", &p.UserID, map[string]string{"ip": s.clientIP(r)})
	writeJSON(w, http.StatusOK, recoveryCodesResponse{RecoveryCodes: codes})
}

// confirmIdentity checks the password and, when two-step sign-in is on, a current code or a
// recovery code: what turning it off or making new recovery codes needs.
func (s *Server) confirmIdentity(w http.ResponseWriter, r *http.Request, uid uuid.UUID, password, code string) bool {
	u, err := s.store.UserByID(r.Context(), uid)
	if err != nil {
		s.fail(w, err)
		return false
	}
	account := strings.ToLower(u.Email)
	if s.accountLimiter.full(account) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts for this account; try again in 15 minutes")
		return false
	}
	if u.hash == "" {
		why := "This account signs in through an identity provider and has no password to confirm this with. An administrator who has one can do it"
		if strings.HasSuffix(r.URL.Path, "/me/confirm") { // the dashboard asks for none for what a paired app confirms
			why = "This account signs in through an identity provider and has no password to confirm this with: open the dashboard for it"
		}
		writeError(w, http.StatusConflict, why)
		return false
	}
	if !checkPassword(u.hash, password) {
		s.accountLimiter.allow(account)
		writeError(w, http.StatusUnprocessableEntity, "the password is not right")
		return false
	}
	if u.TwoStep {
		if _, ok := s.checkSecondStep(r.Context(), uid, code); !ok {
			s.accountLimiter.allow(account)
			writeError(w, http.StatusUnprocessableEntity, "the code is not right: use the current code from your authenticator app, or a recovery code")
			return false
		}
	}
	return true
}

type confirmRequest struct {
	Password string `json:"password"`
	Code     string `json:"code,omitempty" description:"Authenticator or recovery code, required while two-step sign-in is enabled."`
}

type confirmResponse struct {
	Until time.Time `json:"until" description:"When the confirmation lapses: the app asks again after it."`
}

// confirmDevice records that a paired app confirmed the account's password and second step: for
// confirmWindow its token may use the most sensitive settings, as a dashboard session does (ADR 0079).
func (s *Server) confirmDevice(w http.ResponseWriter, r *http.Request) {
	p := principal(r.Context())
	if !p.device() {
		writeError(w, http.StatusForbidden, "only a paired app confirms its password: the dashboard needs no confirmation")
		return
	}
	var in confirmRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if !s.confirmIdentity(w, r, p.UserID, in.Password, in.Code) {
		return
	}
	var at time.Time
	if err := s.store.db.QueryRow(r.Context(), `UPDATE api_tokens SET confirmed_at=now() WHERE id=$1 RETURNING confirmed_at`,
		p.Scope.TokenID).Scan(&at); err != nil {
		s.fail(w, err)
		return
	}
	s.store.Audit(r.Context(), nil, &p.UserID, p.actorKind(), "auth.device.confirm", "api_token", &p.Scope.TokenID, map[string]string{"ip": s.clientIP(r)})
	writeJSON(w, http.StatusOK, confirmResponse{Until: at.Add(confirmWindow)})
}

type disableTwoStepRequest struct {
	Password string `json:"password"`
	Code     string `json:"code,omitempty" description:"Authenticator or recovery code, required while two-step sign-in is enabled."`
}

func (s *Server) disableTwoStep(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownerPrincipal(w, r)
	if !ok {
		return
	}
	var in disableTwoStepRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if !s.confirmIdentity(w, r, p.UserID, in.Password, in.Code) {
		return
	}
	ctx := r.Context()
	if err := s.store.tx(ctx, func(tx pgx.Tx) error { return disableTwoStepFor(ctx, tx, p.UserID) }); err != nil {
		s.fail(w, err)
		return
	}
	_ = s.store.deleteOtherSessions(ctx, p.UserID, currentSessionHash(r))
	s.store.Audit(ctx, nil, &p.UserID, "user", "auth.two_step.disable", "user", &p.UserID, map[string]string{"ip": s.clientIP(r)})
	w.WriteHeader(http.StatusNoContent)
}

func disableTwoStepFor(ctx context.Context, tx pgx.Tx, uid uuid.UUID) error {
	if _, err := tx.Exec(ctx, `UPDATE users SET totp_secret_enc=NULL, totp_pending_enc=NULL, totp_enabled_at=NULL, totp_last_step=0, updated_at=now() WHERE id=$1`, uid); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM recovery_codes WHERE user_id=$1`, uid)
	return err
}

type newRecoveryCodesRequest struct {
	Password string `json:"password"`
	Code     string `json:"code" description:"Authenticator or unused recovery code."`
}

func (s *Server) newRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownerPrincipal(w, r)
	if !ok {
		return
	}
	var in newRecoveryCodesRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	u, err := s.store.UserByID(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !u.TwoStep {
		writeError(w, http.StatusConflict, "two-step sign-in is off")
		return
	}
	if !s.confirmIdentity(w, r, p.UserID, in.Password, in.Code) {
		return
	}
	ctx := r.Context()
	var codes []string
	if err := s.store.tx(ctx, func(tx pgx.Tx) error {
		var err error
		codes, err = s.store.replaceRecoveryCodes(ctx, tx, p.UserID)
		return err
	}); err != nil {
		s.fail(w, err)
		return
	}
	s.store.Audit(ctx, nil, &p.UserID, "user", "auth.recovery_codes.renew", "user", &p.UserID, nil)
	writeJSON(w, http.StatusOK, recoveryCodesResponse{RecoveryCodes: codes})
}

type changePasswordRequest struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

type updateMeRequest struct {
	Name string `json:"name" minLength:"1" maxLength:"80"`
}

// PATCH /me {"name"}: the name the account shows to the people it works with. Only a dashboard
// session changes it, as with the password.
func (s *Server) updateMe(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownerPrincipal(w, r)
	if !ok {
		return
	}
	var in updateMeRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	name, err := givenName(in.Name, personNameMax)
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.store.db.Exec(r.Context(), `UPDATE users SET name=$2, updated_at=now() WHERE id=$1`, p.UserID, name); err != nil {
		s.fail(w, err)
		return
	}
	u, err := s.store.UserByID(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	p, ok := s.confirmedPrincipal(w, r)
	if !ok {
		return
	}
	var in changePasswordRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if len(in.New) < minPassword {
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("the new password needs at least %d characters", minPassword))
		return
	}
	u, err := s.store.UserByID(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	account := strings.ToLower(u.Email)
	if s.accountLimiter.full(account) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts for this account; try again in 15 minutes")
		return
	}
	if !checkPassword(u.hash, in.Current) {
		s.accountLimiter.allow(account)
		writeError(w, http.StatusUnprocessableEntity, "the current password is not right")
		return
	}
	if in.New == in.Current {
		writeError(w, http.StatusUnprocessableEntity, "the new password is the same as the current one")
		return
	}
	ctx := r.Context()
	if _, err := s.store.db.Exec(ctx, `UPDATE users SET password_hash=$2, updated_at=now() WHERE id=$1`, u.ID, hashPassword(in.New)); err != nil {
		s.fail(w, err)
		return
	}
	_ = s.store.deleteOtherSessions(ctx, u.ID, currentSessionHash(r))
	s.store.Audit(ctx, nil, &u.ID, "user", "auth.password.change", "user", &u.ID, map[string]string{"ip": s.clientIP(r)})
	w.WriteHeader(http.StatusNoContent)
}

type accountSessionParams struct {
	SessionID string `path:"sessionID" json:"-" description:"Session ID or others to sign out all other sessions."`
}

// deleteAccountSession signs out one session of the account, or every other one ("others").
func (s *Server) deleteAccountSession(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownerPrincipal(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id := chi.URLParam(r, "sessionID")
	if id == "others" {
		if err := s.store.deleteOtherSessions(ctx, p.UserID, currentSessionHash(r)); err != nil {
			s.fail(w, err)
			return
		}
	} else {
		prefix, err := hex.DecodeString(id)
		if err != nil || len(prefix) != 12 {
			writeError(w, http.StatusNotFound, "no such session")
			return
		}
		tag, err := s.store.db.Exec(ctx, `DELETE FROM sessions WHERE user_id=$1 AND substring(id_hash from 1 for 12)=$2`, p.UserID, prefix)
		if err != nil {
			s.fail(w, err)
			return
		}
		if tag.RowsAffected() == 0 {
			writeError(w, http.StatusNotFound, "no such session")
			return
		}
	}
	s.store.Audit(ctx, nil, &p.UserID, "user", "auth.session.end", "user", &p.UserID, map[string]string{"session": id})
	w.WriteHeader(http.StatusNoContent)
}

// ---- recovery on the server (servera-server account …) ---------------------------------------------------

// takeBack makes a change to an account that someone else may hold, and ends every way into it: its
// passkeys, its sessions and its API tokens, since a token or a passkey made from a stolen session
// would outlive the session. All at once, and the change is to the account's row: a passkey that is
// being added waits for it (addPasskey), and then finds its session gone.
func (st *Store) takeBack(ctx context.Context, uid uuid.UUID, change func(pgx.Tx) error) error {
	return st.tx(ctx, func(tx pgx.Tx) error {
		if err := change(tx); err != nil {
			return err
		}
		for _, way := range []string{"passkeys", "sessions", "api_tokens"} {
			if _, err := tx.Exec(ctx, `DELETE FROM `+way+` WHERE user_id=$1`, uid); err != nil {
				return err
			}
		}
		return nil
	})
}

// noAccount says why the server's commands found no account by its address, and where one had that address
// and changed it, the one it has now: whoever is locked out may not know it.
func (st *Store) noAccount(ctx context.Context, email string, err error) error {
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	var now string
	err = st.db.QueryRow(ctx, `SELECT u.email FROM audit_log a JOIN users u ON u.id=a.actor_id
		WHERE a.action='auth.email.change' AND lower(a.data->>'from')=lower($1) ORDER BY a.created_at DESC LIMIT 1`, email).Scan(&now)
	switch {
	case errors.Is(mapErr(err), ErrNotFound):
		return fmt.Errorf("no account with the email %s", email)
	case err != nil:
		return err
	}
	return fmt.Errorf("no account with the email %s: it was changed to %s", email, now)
}

// ResetPassword gives an account a new random password, removes its passkeys and signs it out
// everywhere; for whoever runs commands on the control plane's server (ADR 0034).
func ResetPassword(ctx context.Context, st *Store, email string) (string, error) {
	u, err := st.UserByEmail(ctx, email)
	if err != nil {
		return "", st.noAccount(ctx, email, err)
	}
	pw := base64.RawURLEncoding.EncodeToString(randomBytes(15))
	hash := hashPassword(pw)
	if err := st.takeBack(ctx, u.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE users SET password_hash=$2, updated_at=now() WHERE id=$1`, u.ID, hash)
		return err
	}); err != nil {
		return "", err
	}
	st.Audit(ctx, nil, nil, "system", "auth.password.reset", "user", &u.ID, map[string]string{"via": "server"})
	return pw, nil
}

// ResetTwoStep turns an account's two-step sign-in off, removes its passkeys, which are second steps
// too and may be on the same lost device (ADR 0111), and signs it out everywhere.
func ResetTwoStep(ctx context.Context, st *Store, email string) error {
	u, err := st.UserByEmail(ctx, email)
	if err != nil {
		return st.noAccount(ctx, email, err)
	}
	keys, err := st.passkeys(ctx, u.ID)
	if err != nil {
		return err
	}
	if !u.TwoStep && len(keys) == 0 {
		return errors.New("two-step sign-in is already off for " + email + ", and it has no passkeys")
	}
	if err := st.takeBack(ctx, u.ID, func(tx pgx.Tx) error { return disableTwoStepFor(ctx, tx, u.ID) }); err != nil {
		return err
	}
	st.Audit(ctx, nil, nil, "system", "auth.two_step.reset", "user", &u.ID, map[string]string{"via": "server"})
	return nil
}
