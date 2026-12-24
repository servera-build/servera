package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/words"
)

// ---- sign-in through an identity provider (ADR 0065) ----------------------------------------
//
// People sign in with an OpenID Connect provider the installation's administrator adds (Google,
// Microsoft Entra, Okta, Keycloak, Authentik, GitLab…) or with GitHub, through the installation's
// GitHub App. The browser goes to the provider and comes back with a code; Servera exchanges it,
// checks the identity token (signature, issuer, audience, expiry, nonce; PKCE guards the code) and
// takes the person's address only when the provider says it checked it. The trip is bound to the
// browser that started it, so nobody can sign someone else into their own account.
//
// An identity is linked to an account once and found by the provider's own id after that. A new
// person gets an account only with an invitation for their address, or when the provider lets
// people of an allowed domain join a workspace. Sessions started this way last a day: after that
// the provider is asked again, so someone the provider shut out is out of Servera within a day.

// ssoSessionTTL is how long a session started through a provider lasts, however active it is.
const ssoSessionTTL = 24 * time.Hour

// SignInProvider is an identity provider people sign in with.
type SignInProvider struct {
	ID   uuid.UUID `json:"id"`
	Kind string    `json:"kind" enum:"oidc,github,saml"`
	// Name is what the button says: Continue with <name>.
	Name   string `json:"name"`
	Issuer string `json:"issuer,omitempty" description:"The provider's OpenID Connect issuer, e.g. https://accounts.google.com."`
	// ClientID and the secret are what the provider gave Servera; the secret is never shown again.
	ClientID  string `json:"clientId,omitempty"`
	HasSecret bool   `json:"hasSecret"`
	secret    string
	// AllowedDomains, when set, are the only email domains that may sign in this way.
	AllowedDomains []string `json:"allowedDomains" nullable:"false"`
	// TrustEmail takes the provider's address as checked when it does not say so (Microsoft Entra
	// does not); off, such an identity can sign in only once linked.
	TrustEmail bool `json:"trustEmail"`
	// JoinWorkspaceID lets someone of an allowed domain without an invitation join this workspace,
	// with JoinRole. Without it only invited people get an account.
	JoinWorkspaceID *uuid.UUID `json:"joinWorkspaceId,omitempty"`
	JoinRole        string     `json:"joinRole" enum:"viewer,member,admin"`
	// GroupsClaim is the claim (OpenID) or attribute (SAML) carrying a person's groups; empty is
	// "groups". GroupMappings give each group a workspace and a role (ADR 0073).
	GroupsClaim   string         `json:"groupsClaim"`
	GroupMappings []GroupMapping `json:"groupMappings" nullable:"false"`
	// RequireGroup lets in only people in one of the mapped groups.
	RequireGroup bool `json:"requireGroup"`
	// SAMLMetadataURL is where the identity provider's metadata was fetched from; HasSAMLMetadata
	// says Servera has it.
	SAMLMetadataURL string `json:"samlMetadataUrl,omitempty"`
	HasSAMLMetadata bool   `json:"hasSamlMetadata"`
	samlMetadata    string
	// SCIM says the provider has a SCIM token (ADR 0073); the token is shown once, when made.
	SCIM      bool      `json:"scim"`
	CreatedAt time.Time `json:"createdAt"`
}

const providerCols = `id,kind,name,issuer,client_id,client_secret,allowed_domains,trust_email,join_workspace_id,join_role,created_at,
	groups_claim,group_mappings,require_group,saml_metadata,saml_metadata_url,scim_token_hash IS NOT NULL`

func (s *Store) scanProvider(r pgx.Row) (SignInProvider, error) {
	var p SignInProvider
	var secret []byte
	err := r.Scan(&p.ID, &p.Kind, &p.Name, &p.Issuer, &p.ClientID, &secret, &p.AllowedDomains, &p.TrustEmail,
		&p.JoinWorkspaceID, &p.JoinRole, &p.CreatedAt, &p.GroupsClaim, &p.GroupMappings, &p.RequireGroup,
		&p.samlMetadata, &p.SAMLMetadataURL, &p.SCIM)
	if err != nil {
		return p, mapErr(err)
	}
	p.HasSAMLMetadata = p.samlMetadata != ""
	if p.GroupMappings == nil {
		p.GroupMappings = []GroupMapping{}
	}
	if len(secret) > 0 {
		p.HasSecret = true
		if pt, err := s.box.Open(secret, p.ID[:]); err == nil {
			p.secret = string(pt)
		}
	}
	if p.AllowedDomains == nil {
		p.AllowedDomains = []string{}
	}
	return p, nil
}

func (s *Store) SignInProviders(ctx context.Context) ([]SignInProvider, error) {
	rows, err := s.db.Query(ctx, `SELECT `+providerCols+` FROM sign_in_providers ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SignInProvider, error) { return s.scanProvider(r) })
}

func (s *Store) SignInProvider(ctx context.Context, id uuid.UUID) (SignInProvider, error) {
	return s.scanProvider(s.db.QueryRow(ctx, `SELECT `+providerCols+` FROM sign_in_providers WHERE id=$1`, id))
}

// SaveSignInProvider creates or updates a provider; an empty secret keeps the one it has.
func (s *Store) SaveSignInProvider(ctx context.Context, p SignInProvider, secret string) error {
	var sealed []byte
	if secret != "" {
		sealed = s.box.Seal([]byte(secret), p.ID[:])
	}
	mappings := p.GroupMappings
	if mappings == nil {
		mappings = []GroupMapping{}
	}
	_, err := s.db.Exec(ctx, `INSERT INTO sign_in_providers (id,kind,name,issuer,client_id,client_secret,allowed_domains,trust_email,join_workspace_id,join_role,
			groups_claim,group_mappings,require_group,saml_metadata,saml_metadata_url)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		ON CONFLICT (id) DO UPDATE SET name=$3, issuer=$4, client_id=$5, client_secret=coalesce($6, sign_in_providers.client_secret),
			allowed_domains=$7, trust_email=$8, join_workspace_id=$9, join_role=$10, groups_claim=$11, group_mappings=$12,
			require_group=$13, saml_metadata=$14, saml_metadata_url=$15`,
		p.ID, p.Kind, p.Name, p.Issuer, p.ClientID, sealed, p.AllowedDomains, p.TrustEmail, p.JoinWorkspaceID, p.JoinRole,
		p.GroupsClaim, mappings, p.RequireGroup, p.samlMetadata, p.SAMLMetadataURL)
	return mapErr(err)
}

func (s *Store) DeleteSignInProvider(ctx context.Context, id uuid.UUID) (name string, err error) {
	err = s.db.QueryRow(ctx, `DELETE FROM sign_in_providers WHERE id=$1 RETURNING name`, id).Scan(&name)
	return name, mapErr(err)
}

// IdentityUser is the account an identity is linked to.
func (s *Store) IdentityUser(ctx context.Context, providerID uuid.UUID, subject string) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.db.QueryRow(ctx, `SELECT user_id FROM user_identities WHERE provider_id=$1 AND subject=$2`, providerID, subject).Scan(&id)
	return id, mapErr(err)
}

// LinkIdentity connects an identity to the account that has the address it vouches for, which is proven by it.
func (s *Store) LinkIdentity(ctx context.Context, providerID uuid.UUID, subject string, userID uuid.UUID, email string) error {
	return s.tx(ctx, func(tx pgx.Tx) error { return linkIdentity(ctx, tx, providerID, subject, userID, email) })
}

func linkIdentity(ctx context.Context, tx pgx.Tx, providerID uuid.UUID, subject string, userID uuid.UUID, email string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO user_identities (provider_id,subject,user_id,email) VALUES ($1,$2,$3,$4)
		ON CONFLICT (provider_id,subject) DO NOTHING`, providerID, subject, userID, email); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE users SET email_proven=true WHERE id=$1 AND lower(email)=lower($2)`, userID, email)
	return err
}

// CreateSSOUser makes the account of someone who signed in through a provider: it accepts every
// open invitation for their address and, when the provider says so, joins its workspace. Nothing is
// made when neither gives them a workspace (errNoInvitation). The account has no password.
func (s *Store) CreateSSOUser(ctx context.Context, p SignInProvider, subject, email, name string, groups []string) (*User, error) {
	u := &User{ID: ids.New(), Email: email, Name: name, CreatedAt: time.Now()}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM workspace_invites WHERE lower(email)=lower($1)
			AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now()`, email)
		if err != nil {
			return err
		}
		invites, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		if len(invites) == 0 && p.JoinWorkspaceID == nil && len(p.mappedRoles(groups)) == 0 {
			return errNoInvitation
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id,email,name,password_hash,admin,email_proven) VALUES ($1,$2,$3,'',false,true)`, u.ID, email, name); err != nil {
			return err
		}
		for _, inv := range invites {
			if err := claimInvite(ctx, tx, inv, u.ID); err != nil {
				return err
			}
		}
		if p.JoinWorkspaceID != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO workspace_members (workspace_id,user_id,role) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`,
				*p.JoinWorkspaceID, u.ID, p.JoinRole); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO user_identities (provider_id,subject,user_id,email) VALUES ($1,$2,$3,$4)`, p.ID, subject, u.ID, email); err != nil {
			return err
		}
		return applyGroupMappings(ctx, tx, p, u.ID, groups)
	})
	if err != nil {
		return nil, mapErr(err)
	}
	return u, nil
}

var errNoInvitation = errors.New("no invitation")

// CreateSSOSession starts a session that lasts a day, however active (ADR 0065).
func (s *Store) CreateSSOSession(ctx context.Context, idHash []byte, userID uuid.UUID, ua, ip string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO sessions (id_hash,user_id,expires_at,user_agent,ip,sso) VALUES ($1,$2,$3,$4,$5,true)`,
		idHash, userID, time.Now().Add(ssoSessionTTL), ua, ip)
	return err
}

// ---- policy -----------------------------------------------------------------------------------

// signInPolicy is how people may sign in to the installation.
type signInPolicy struct {
	// ProvidersOnly: only the installation's administrators may still sign in with a password, so
	// the installation is never locked out by a provider that is down or misconfigured.
	ProvidersOnly bool `json:"providersOnly"`
}

const signInPolicySetting = "signin.policy"

func (s *Server) signInPolicy(ctx context.Context) signInPolicy {
	var p signInPolicy
	_ = s.store.GetSetting(ctx, signInPolicySetting, &p)
	return p
}

// ---- the trip through the provider ----------------------------------------------------------

// ssoFlow is one browser's trip through a provider.
type ssoFlow struct {
	provider uuid.UUID
	verifier string // PKCE
	nonce    string
	redirect string
	at       time.Time
	// samlRequest is the id of the SAML request, which the response must answer (ADR 0073).
	samlRequest string
}

type ssoFlows struct {
	mu    sync.Mutex
	flows map[string]ssoFlow
	// discovery caches each OpenID provider's configuration for an hour.
	discovery map[string]cachedOIDC
}

type cachedOIDC struct {
	p  *oidc.Provider
	at time.Time
}

var signIns = &ssoFlows{flows: map[string]ssoFlow{}, discovery: map[string]cachedOIDC{}}

func (f *ssoFlows) start(fl ssoFlow) string {
	state := hex.EncodeToString(randomBytes(24))
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range f.flows {
		if time.Since(v.at) > 10*time.Minute {
			delete(f.flows, k)
		}
	}
	f.flows[state] = fl
	return state
}

func (f *ssoFlows) take(state string) (ssoFlow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.flows[state]
	delete(f.flows, state)
	return fl, ok && time.Since(fl.at) <= 10*time.Minute
}

func (f *ssoFlows) oidcProvider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	f.mu.Lock()
	c, ok := f.discovery[issuer]
	f.mu.Unlock()
	if ok && time.Since(c.at) < time.Hour {
		return c.p, nil
	}
	p, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.discovery[issuer] = cachedOIDC{p: p, at: time.Now()}
	f.mu.Unlock()
	return p, nil
}

// ssoStateCookie binds a trip to the browser that started it.
const ssoStateCookie = "servera_sso"

func (s *Server) ssoCallbackURL() string { return s.publicURL() + "/api/v1/auth/sso/callback" }

// oauthConfig is the OAuth client of a provider.
func (s *Server) oauthConfig(ctx context.Context, p SignInProvider) (*oauth2.Config, *oidc.Provider, error) {
	cfg := &oauth2.Config{ClientID: p.ClientID, ClientSecret: p.secret, RedirectURL: s.ssoCallbackURL()}
	if p.Kind == "github" {
		a, err := s.github.app(ctx)
		if err != nil || a == nil || a.ClientID == "" {
			return nil, nil, errors.New("no GitHub App is connected")
		}
		cfg.ClientID, cfg.ClientSecret = a.ClientID, a.ClientSecret
		cfg.Endpoint = oauth2.Endpoint{AuthURL: "https://github.com/login/oauth/authorize", TokenURL: "https://github.com/login/oauth/access_token"}
		return cfg, nil, nil
	}
	op, err := signIns.oidcProvider(ctx, p.Issuer)
	if err != nil {
		return nil, nil, fmt.Errorf("the provider at %s does not answer: %w", p.Issuer, err)
	}
	cfg.Endpoint = op.Endpoint()
	cfg.Scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	return cfg, op, nil
}

// localRedirect is where to go after signing in: a path of this installation, or its start page.
func localRedirect(raw string) string {
	if !isLocalPath(raw) {
		return "/"
	}
	return raw
}

// isLocalPath reports whether raw is a path on the same host ("/x?y"), never one a browser could
// read as another host: "//evil", "/\\evil", or a control character it strips ("/\t/evil" is
// "//evil" to a browser).
func isLocalPath(raw string) bool {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "/\\") {
		return false
	}
	for _, c := range raw {
		if c < 0x20 || c == 0x7f || c == '\\' {
			return false
		}
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "" && u.Host == ""
}

type ssoProviderParams struct {
	ProviderID uuid.UUID `path:"providerID" json:"-"`
}

type ssoStartRequest struct {
	ssoProviderParams
	Redirect string `query:"redirect" json:"-" description:"A path of this installation to return to."`
}

type publicSignInProvider struct {
	ID   uuid.UUID `json:"id"`
	Kind string    `json:"kind" enum:"oidc,github,saml"`
	Name string    `json:"name"`
}

type signInOptions struct {
	Providers []publicSignInProvider `json:"providers" nullable:"false"`
	// ProvidersOnly: passwords are for the installation's administrators only.
	ProvidersOnly bool `json:"providersOnly"`
	// PasskeyOrigin says nothing about whether anybody has one.
	PasskeyOrigin string `json:"passkeyOrigin,omitempty" description:"The one address where a page can ask for a passkey: the dashboard's own. Absent where passkeys cannot work, as at a bare IP address."`
}

// signInOptionsHandler lists the buttons of the sign-in page.
func (s *Server) signInOptionsHandler(w http.ResponseWriter, r *http.Request) {
	ps, err := s.store.SignInProviders(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	out := signInOptions{Providers: []publicSignInProvider{}, ProvidersOnly: s.signInPolicy(r.Context()).ProvidersOnly,
		PasskeyOrigin: s.passkeySite(r).Origin}
	for _, p := range ps {
		out.Providers = append(out.Providers, publicSignInProvider{ID: p.ID, Kind: p.Kind, Name: p.Name})
	}
	writeJSON(w, http.StatusOK, out)
}

// ssoStart sends the browser to the provider.
func (s *Server) ssoStart(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "providerID")
	if err != nil {
		s.fail(w, err)
		return
	}
	p, err := s.store.SignInProvider(r.Context(), id)
	if err != nil {
		s.ssoFail(w, r, "This way of signing in is no longer offered.")
		return
	}
	if p.Kind == "saml" {
		s.samlStart(w, r, p)
		return
	}
	cfg, _, err := s.oauthConfig(r.Context(), p)
	if err != nil {
		s.log.Warn("sign-in provider", "provider", p.Name, "err", err)
		s.ssoFail(w, r, p.Name+" cannot be reached. Try again, or ask the administrator.")
		return
	}
	fl := ssoFlow{provider: p.ID, verifier: oauth2.GenerateVerifier(), nonce: hex.EncodeToString(randomBytes(16)),
		redirect: localRedirect(r.URL.Query().Get("redirect")), at: time.Now()}
	state := signIns.start(fl)
	http.SetCookie(w, &http.Cookie{Name: ssoStateCookie, Value: ssoBinding(state), Path: "/api/v1/auth/sso", HttpOnly: true,
		Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode, MaxAge: 600})
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(fl.verifier)}
	if p.Kind == "oidc" {
		opts = append(opts, oidc.Nonce(fl.nonce))
	}
	http.Redirect(w, r, cfg.AuthCodeURL(state, opts...), http.StatusFound)
}

// ssoBinding is what the browser keeps of a trip: a hash of its state, so the cookie alone opens
// nothing.
func ssoBinding(state string) string {
	sum := sha256.Sum256([]byte("servera-sso:" + state))
	return hex.EncodeToString(sum[:])
}

// ssoFail sends the browser to the sign-in page with what went wrong.
func (s *Server) ssoFail(w http.ResponseWriter, r *http.Request, msg string) {
	http.Redirect(w, r, "/login?"+url.Values{"sso_error": {msg}}.Encode(), http.StatusFound)
}

// ssoIdentity is who the provider says signed in.
type ssoIdentity struct {
	subject, email, name string
	verified             bool
	groups               []string // nil when the provider sent none
}

type ssoCallbackRequest struct {
	Code  string `query:"code" json:"-"`
	State string `query:"state" json:"-"`
	Error string `query:"error" json:"-"`
}

// ssoCallback finishes the trip: the code becomes an identity, the identity an account, and the
// account a session.
func (s *Server) ssoCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	fl, ok := signIns.take(state)
	c, cerr := r.Cookie(ssoStateCookie)
	http.SetCookie(w, &http.Cookie{Name: ssoStateCookie, Path: "/api/v1/auth/sso", MaxAge: -1, HttpOnly: true, Secure: isHTTPS(r)})
	if !ok || cerr != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(ssoBinding(state))) != 1 {
		s.ssoFail(w, r, "The sign-in link expired or was opened in another browser. Start again here.")
		return
	}
	if e := q.Get("error"); e != "" {
		s.ssoFail(w, r, "The provider did not sign you in ("+words.Cut(e, 60)+").")
		return
	}
	if !s.loginLimiter.allow(s.clientIP(r)) {
		s.ssoFail(w, r, "Too many attempts. Try again in a minute.")
		return
	}
	p, err := s.store.SignInProvider(r.Context(), fl.provider)
	if err != nil {
		s.ssoFail(w, r, "This way of signing in is no longer offered.")
		return
	}
	id, err := s.ssoExchange(r.Context(), p, fl, q.Get("code"))
	if err != nil {
		s.log.Warn("sign-in", "provider", p.Name, "err", err)
		s.ssoFail(w, r, p.Name+" did not confirm who you are. Try again.")
		return
	}
	s.finishSSO(w, r, p, fl, id)
}

// finishSSO signs in, or connects, the identity a provider vouched for (OpenID, GitHub or SAML).
func (s *Server) finishSSO(w http.ResponseWriter, r *http.Request, p SignInProvider, fl ssoFlow, id ssoIdentity) {
	// A provider that requires a mapped group lets no one else in (ADR 0073).
	if p.RequireGroup && len(p.mappedRoles(id.groups)) == 0 {
		s.store.Audit(r.Context(), nil, nil, "system", "auth.sso.refused", "user", nil, map[string]string{"provider": p.Name, "email": id.email, "ip": s.clientIP(r), "reason": "no group"})
		s.ssoFail(w, r, firstNonEmpty(id.email, "This account")+" is in none of the groups that may sign in with "+p.Name+".")
		return
	}
	// Someone already signed in here is connecting the provider to their account: it is linked, and
	// their session stays as it is.
	var signedIn uuid.UUID
	if cur, err := s.authenticate(r); err == nil && cur.Kind == "session" {
		signedIn = cur.UserID
	}
	u, msg := s.ssoAccount(r.Context(), p, id, signedIn)
	if u != nil && u.ID == signedIn {
		s.store.Audit(r.Context(), nil, &u.ID, "user", "auth.sso.connect", "user", &u.ID, map[string]string{"ip": s.clientIP(r), "provider": p.Name})
		http.Redirect(w, r, fl.redirect, http.StatusFound)
		return
	}
	if u == nil && signedIn != uuid.Nil {
		// Connecting failed: back to where it started, with why.
		path, frag, _ := strings.Cut(fl.redirect, "#")
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		if frag != "" {
			frag = "#" + frag
		}
		http.Redirect(w, r, path+sep+url.Values{"sso_error": {msg}}.Encode()+frag, http.StatusFound)
		return
	}
	if u == nil {
		s.store.Audit(r.Context(), nil, nil, "system", "auth.sso.refused", "user", nil, map[string]string{"provider": p.Name, "email": id.email, "ip": s.clientIP(r)})
		s.ssoFail(w, r, msg)
		return
	}
	if u.Disabled {
		s.ssoFail(w, r, "This account is disabled. Ask the installation's administrator.")
		return
	}
	// The workspaces the provider's groups give follow them at every sign-in, those it keeps over SCIM too:
	// many a provider sends them there alone.
	if len(p.GroupMappings) > 0 {
		groups, err := s.store.scimGroupNames(r.Context(), p.ID, u.ID)
		if err == nil {
			err = s.store.ApplyGroupMappings(r.Context(), p, u.ID, append(groups, id.groups...))
		}
		if err != nil {
			s.log.Error("group mappings", "provider", p.Name, "err", err)
		}
	}
	tok, hash := newToken("")
	if err := s.store.CreateSSOSession(r.Context(), hash, u.ID, r.UserAgent(), s.clientIP(r)); err != nil {
		s.ssoFail(w, r, "Signing in failed. Try again.")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName(r), Value: tok, Path: "/", HttpOnly: true, Secure: isHTTPS(r),
		SameSite: http.SameSiteLaxMode, MaxAge: int(ssoSessionTTL.Seconds())})
	s.store.Audit(r.Context(), nil, &u.ID, "user", "auth.login", "user", &u.ID, map[string]string{"ip": s.clientIP(r), "provider": p.Name})
	// The provider has just vouched for the address: open invitations for it join their
	// workspaces, as they do for a new account. The dashboard says which, once.
	if id.verified && strings.EqualFold(id.email, u.Email) {
		if joined := s.acceptOpenInvites(r.Context(), u); len(joined) > 0 {
			b, _ := json.Marshal(joined)
			http.SetCookie(w, &http.Cookie{Name: joinedCookie, Value: url.QueryEscape(string(b)), Path: "/", Secure: isHTTPS(r),
				SameSite: http.SameSiteLaxMode, MaxAge: 300})
		}
	}
	http.Redirect(w, r, fl.redirect, http.StatusFound)
}

// joinedCookie carries the names of the workspaces a sign-in joined to the dashboard, which shows
// them and clears it. It holds nothing secret: the dashboard reads it.
const joinedCookie = "servera_joined"

// ssoExchange turns the provider's code into an identity it vouches for.
func (s *Server) ssoExchange(ctx context.Context, p SignInProvider, fl ssoFlow, code string) (ssoIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cfg, op, err := s.oauthConfig(ctx, p)
	if err != nil {
		return ssoIdentity{}, err
	}
	tok, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(fl.verifier))
	if err != nil {
		return ssoIdentity{}, fmt.Errorf("exchange: %w", err)
	}
	if p.Kind == "github" {
		return s.githubIdentity(ctx, tok.AccessToken)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return ssoIdentity{}, errors.New("no identity token")
	}
	idt, err := op.Verifier(&oidc.Config{ClientID: p.ClientID}).Verify(ctx, raw)
	if err != nil {
		return ssoIdentity{}, err
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(fl.nonce)) != 1 {
		return ssoIdentity{}, errors.New("nonce does not match")
	}
	var claims struct {
		Email             string          `json:"email"`
		EmailVerified     json.RawMessage `json:"email_verified"`
		Name              string          `json:"name"`
		PreferredUsername string          `json:"preferred_username"`
	}
	if err := idt.Claims(&claims); err != nil {
		return ssoIdentity{}, err
	}
	var all map[string]any
	_ = idt.Claims(&all)
	id := ssoIdentity{subject: idt.Subject, email: strings.TrimSpace(claims.Email), name: claims.Name, groups: claimGroups(all[p.groupsClaim()])}
	// Some providers send the flag as a string.
	switch strings.Trim(string(claims.EmailVerified), `"`) {
	case "true":
		id.verified = true
	case "":
		id.verified = p.TrustEmail
	}
	if id.email == "" && strings.Contains(claims.PreferredUsername, "@") && p.TrustEmail {
		id.email = claims.PreferredUsername // Entra puts the address here
	}
	return id, nil
}

// githubIdentity is the GitHub account a user token belongs to, with its primary checked address.
func (s *Server) githubIdentity(ctx context.Context, token string) (ssoIdentity, error) {
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := s.github.do(ctx, http.MethodGet, "/user", "Bearer "+token, nil, &u); err != nil {
		return ssoIdentity{}, err
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := s.github.do(ctx, http.MethodGet, "/user/emails", "Bearer "+token, nil, &emails); err != nil {
		return ssoIdentity{}, fmt.Errorf("the app may not read email addresses: %w", err)
	}
	id := ssoIdentity{subject: strconv.FormatInt(u.ID, 10), name: u.Name}
	if id.name == "" {
		id.name = u.Login
	}
	for _, e := range emails {
		if e.Primary {
			id.email, id.verified = e.Email, e.Verified
		}
	}
	return id, nil
}

// ssoAccount is the account an identity signs in to, or why there is none.
func (s *Server) ssoAccount(ctx context.Context, p SignInProvider, id ssoIdentity, signedIn uuid.UUID) (*User, string) {
	if uid, err := s.store.IdentityUser(ctx, p.ID, id.subject); err == nil {
		if u, err := s.store.UserByID(ctx, uid); err == nil {
			if signedIn != uuid.Nil && signedIn != u.ID {
				return nil, "This " + p.Name + " account signs in to another Servera account."
			}
			return u, ""
		}
	}
	if id.email == "" || !id.verified {
		return nil, p.Name + " did not confirm your email address, which Servera needs to know who you are."
	}
	domain := strings.ToLower(id.email[strings.LastIndexByte(id.email, '@')+1:])
	if len(p.AllowedDomains) > 0 && !slices.Contains(p.AllowedDomains, domain) {
		return nil, id.email + " may not sign in with " + p.Name + "."
	}
	if u, err := s.store.UserByEmail(ctx, id.email); err == nil {
		// An account the address alone may not open: one with two-step sign-in, whose second step a
		// provider would skip, an administrator's, or one that somebody else may have made for the
		// address and would share. Its owner connects the provider from their account, signed in; a
		// provider that only claims the address gets nothing.
		if unproven := !u.addressProven(); u.ID != signedIn && (u.TwoStep || u.Admin || unproven) {
			if u.TwoStep || u.Admin || !s.signInPolicy(ctx).ProvidersOnly {
				return nil, id.email + " signs in to Servera with a password first. Then connect " + p.Name + " in Settings → You."
			}
			// Its password opens nothing here, so the provider's word is the only one there is: the account
			// is the address's owner's from now on, and nobody else's.
			if err := s.store.takeBack(ctx, u.ID, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE users SET password_hash='', updated_at=now() WHERE id=$1`, u.ID); err != nil {
					return err
				}
				return linkIdentity(ctx, tx, p.ID, id.subject, u.ID, id.email)
			}); err != nil {
				return nil, "Signing in failed. Try again."
			}
			s.store.Audit(ctx, nil, &u.ID, "user", "auth.sso.connect", "user", &u.ID, map[string]string{"provider": p.Name, "password": "removed"})
			return u, ""
		}
		if err := s.store.LinkIdentity(ctx, p.ID, id.subject, u.ID, id.email); err != nil {
			return nil, "Signing in failed. Try again."
		}
		return u, ""
	}
	if signedIn != uuid.Nil {
		return nil, p.Name + " confirmed " + id.email + ", which is not the address of your Servera account."
	}
	name := strings.TrimSpace(id.name)
	if name == "" {
		name = id.email[:strings.IndexByte(id.email, '@')]
	}
	u, err := s.store.CreateSSOUser(ctx, p, id.subject, id.email, name, id.groups)
	if errors.Is(err, errNoInvitation) {
		return nil, "There is no Servera account for " + id.email + ". Ask a workspace's administrator for an invitation."
	}
	if err != nil {
		return nil, "Signing in failed. Try again."
	}
	return u, ""
}

// ---- administration -----------------------------------------------------------------------------

type signInSettings struct {
	Providers   []SignInProvider `json:"providers" nullable:"false"`
	Policy      signInPolicy     `json:"policy"`
	RedirectURI string           `json:"redirectUri" description:"Where providers send people back: give it to the provider."`
	// SAML (ADR 0073): Servera's entity id, which is its metadata's address, and where identity
	// providers post their responses.
	SAMLEntityID string `json:"samlEntityId"`
	SAMLACSURL   string `json:"samlAcsUrl"`
}

func (s *Server) getSignInSettings(w http.ResponseWriter, r *http.Request) {
	ps, err := s.store.SignInProviders(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	meta, acs := s.samlPaths()
	writeJSON(w, http.StatusOK, signInSettings{Providers: ps, Policy: s.signInPolicy(r.Context()), RedirectURI: s.ssoCallbackURL(),
		SAMLEntityID: meta, SAMLACSURL: acs})
}

type putSignInPolicyRequest struct {
	signInPolicy
}

func (s *Server) putSignInPolicy(w http.ResponseWriter, r *http.Request) {
	// Who may sign in, and as whom, is changed from the dashboard only: an API token must not be
	// able to add a provider that vouches for any address.
	if !s.requireSession(w, r) {
		return
	}
	var in putSignInPolicyRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.ProvidersOnly {
		if ps, err := s.store.SignInProviders(r.Context()); err != nil || len(ps) == 0 {
			s.fail(w, validationError{errors.New("add a provider first: people would have no way to sign in")})
			return
		}
	}
	if err := s.store.SetSetting(r.Context(), signInPolicySetting, in.signInPolicy); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "signin.policy", "settings", nil, in.signInPolicy)
	writeJSON(w, http.StatusOK, in.signInPolicy)
}

type saveSignInProviderRequest struct {
	Kind            string     `json:"kind" enum:"oidc,github,saml"`
	Name            string     `json:"name"`
	Issuer          string     `json:"issuer,omitempty"`
	ClientID        string     `json:"clientId,omitempty"`
	ClientSecret    string     `json:"clientSecret,omitempty" description:"Empty keeps the secret the provider has."`
	AllowedDomains  []string   `json:"allowedDomains,omitempty"`
	TrustEmail      bool       `json:"trustEmail,omitempty"`
	JoinWorkspaceID *uuid.UUID `json:"joinWorkspaceId,omitempty"`
	JoinRole        string     `json:"joinRole,omitempty" enum:"viewer,member,admin"`
	// Groups (ADR 0073).
	GroupsClaim   string         `json:"groupsClaim,omitempty"`
	GroupMappings []GroupMapping `json:"groupMappings,omitempty"`
	RequireGroup  bool           `json:"requireGroup,omitempty"`
	// SAML: the identity provider's metadata, by URL or as XML; empty keeps what the provider has.
	SAMLMetadataURL string `json:"samlMetadataUrl,omitempty"`
	SAMLMetadata    string `json:"samlMetadata,omitempty"`
}

type updateSignInProviderRequest struct {
	ssoProviderParams
	saveSignInProviderRequest
}

func (s *Server) createSignInProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	if s.private() { // a provider sends people back to the public address
		writeError(w, http.StatusConflict, errPrivate("a sign-in provider can be added"))
		return
	}
	var in saveSignInProviderRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	s.saveSignInProvider(w, r, SignInProvider{ID: ids.New()}, in, true)
}

func (s *Server) updateSignInProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	id, err := uuidParam(r, "providerID")
	if err != nil {
		s.fail(w, err)
		return
	}
	cur, err := s.store.SignInProvider(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in updateSignInProviderRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	in.Kind = cur.Kind
	s.saveSignInProvider(w, r, cur, in.saveSignInProviderRequest, false)
}

func (s *Server) saveSignInProvider(w http.ResponseWriter, r *http.Request, p SignInProvider, in saveSignInProviderRequest, isNew bool) {
	p.Kind, p.Name, p.TrustEmail = in.Kind, strings.TrimSpace(in.Name), in.TrustEmail
	p.Issuer, p.ClientID = strings.TrimSuffix(strings.TrimSpace(in.Issuer), "/"), strings.TrimSpace(in.ClientID)
	p.JoinWorkspaceID, p.JoinRole = in.JoinWorkspaceID, in.JoinRole
	p.GroupsClaim, p.GroupMappings, p.RequireGroup = strings.TrimSpace(in.GroupsClaim), in.GroupMappings, in.RequireGroup
	if p.GroupMappings == nil {
		p.GroupMappings = []GroupMapping{}
	}
	if err := s.store.validMappings(r.Context(), p.GroupMappings); err != nil {
		s.fail(w, err)
		return
	}
	if p.RequireGroup && len(p.GroupMappings) == 0 {
		s.fail(w, validationError{errors.New("requiring a group needs at least one group mapping")})
		return
	}
	if p.JoinRole == "" {
		p.JoinRole = "member"
	}
	p.AllowedDomains = []string{}
	for _, d := range in.AllowedDomains {
		if d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "@")); d != "" && !slices.Contains(p.AllowedDomains, d) {
			p.AllowedDomains = append(p.AllowedDomains, d)
		}
	}
	switch {
	case p.Kind != "oidc" && p.Kind != "github" && p.Kind != "saml":
		s.fail(w, validationError{errors.New("kind is oidc, github or saml")})
		return
	case p.Name == "" || utf8.RuneCountInString(p.Name) > providerNameMax:
		s.fail(w, validationError{fmt.Errorf("give the provider a name of up to %d characters", providerNameMax)})
		return
	case !slices.Contains([]string{"viewer", "member", "admin"}, p.JoinRole):
		s.fail(w, validationError{errors.New("joinRole is viewer, member or admin")})
		return
	case p.JoinWorkspaceID != nil && len(p.AllowedDomains) == 0:
		s.fail(w, validationError{errors.New("joining a workspace without an invitation needs the email domains that may")})
		return
	}
	if p.Kind == "oidc" {
		u, err := url.Parse(p.Issuer)
		if err != nil || u.Host == "" || (u.Scheme != "https" && !strings.HasSuffix(u.Hostname(), "localhost")) {
			s.fail(w, validationError{errors.New("the issuer is the provider's https address")})
			return
		}
		if p.ClientID == "" || (isNew && in.ClientSecret == "") {
			s.fail(w, validationError{errors.New("the provider's client ID and secret are needed")})
			return
		}
		// The provider must answer before it is offered: a typo would only show at sign-in.
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if _, err := oidc.NewProvider(ctx, p.Issuer); err != nil {
			s.fail(w, validationError{issuerProblem(p.Issuer, err)})
			return
		}
	} else if p.Kind == "saml" {
		p.Issuer, p.ClientID = "", ""
		if !s.saveSAMLMetadata(w, r, &p, in) {
			return
		}
	} else {
		p.Issuer, p.ClientID = "", ""
		if a, err := s.github.app(r.Context()); err != nil || a == nil {
			s.fail(w, validationError{errors.New("connect a GitHub App first: GitHub sign-in uses it")})
			return
		}
	}
	if err := s.store.SaveSignInProvider(r.Context(), p, in.ClientSecret); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "signin.provider.save", "settings", nil, map[string]any{"name": p.Name, "kind": p.Kind, "new": isNew})
	saved, err := s.store.SignInProvider(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusOK
	if isNew {
		status = http.StatusCreated
	}
	writeJSON(w, status, saved)
}

// issuerProblem says why an address is no OpenID provider's. What it answered can be a whole web page,
// so only its first words are kept.
func issuerProblem(issuer string, err error) error {
	why := err.Error()
	var other *oidc.IssuerMismatchError
	var unreachable *url.Error
	switch {
	case errors.As(err, &other):
		return fmt.Errorf("this provider's issuer is %s", words.Cut(other.Discovered, 200))
	case errors.As(err, &unreachable) && unreachable.Timeout():
		return fmt.Errorf("%s did not answer in time", issuer)
	case errors.As(err, &unreachable):
		why = unreachable.Err.Error() // "dial tcp [::1]:443: connect: connection refused"
		why = why[strings.LastIndex(why, ": ")+1:]
	case strings.HasPrefix(why, "oidc: failed to decode"):
		why = "it sent something else than its configuration"
	default:
		why, _, _ = strings.Cut(why, ": ") // "404 Not Found: <html>…"
	}
	return fmt.Errorf("%s does not answer as an OpenID provider: %s", issuer, strings.TrimSpace(why))
}

func (s *Server) deleteSignInProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	id, err := uuidParam(r, "providerID")
	if err != nil {
		s.fail(w, err)
		return
	}
	name, err := s.store.DeleteSignInProvider(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Passwords come back for everyone when no provider is left.
	if ps, _ := s.store.SignInProviders(r.Context()); len(ps) == 0 {
		_ = s.store.SetSetting(r.Context(), signInPolicySetting, signInPolicy{})
	}
	s.audit(r, nil, "signin.provider.delete", "settings", nil, map[string]string{"id": id.String(), "name": name})
	w.WriteHeader(http.StatusNoContent)
}

var signInRoutes = []route{
	{Method: http.MethodGet, Path: "/auth/providers", Access: accessPublic,
		Description: "The ways to sign in that the sign-in page offers.",
		Response:    signInOptions{}, Handler: (*Server).signInOptionsHandler},
	{Method: http.MethodGet, Path: "/auth/sso/{providerID}/start", Access: accessPublic,
		Description: "Sends the browser to the identity provider; it comes back to /auth/sso/callback.",
		Request:     ssoStartRequest{}, Response: githubRedirectResponse{}, ResponseContentType: "text/html",
		Status: http.StatusFound, Handler: (*Server).ssoStart},
	{Method: http.MethodGet, Path: "/auth/saml/metadata", Access: accessPublic,
		Description: "Servera's SAML service provider metadata, to give identity providers.",
		Response:    githubRedirectResponse{}, ResponseContentType: "application/samlmetadata+xml",
		Handler: (*Server).samlMetadataHandler},
	{Method: http.MethodPost, Path: "/auth/saml/acs", Access: accessPublic, CrossSite: true,
		Description: "Where the identity provider posts its SAML response; only answers to Servera's own requests are taken.",
		Request:     samlACSRequest{}, Response: githubRedirectResponse{}, ResponseContentType: "text/html",
		Status: http.StatusFound, Handler: (*Server).samlACS},
	{Method: http.MethodGet, Path: "/auth/sso/callback", Access: accessPublic,
		Description: "Where the identity provider sends the browser back: signs in and redirects.",
		Request:     ssoCallbackRequest{}, Response: githubRedirectResponse{}, ResponseContentType: "text/html",
		Status: http.StatusFound, Handler: (*Server).ssoCallback},
	{Method: http.MethodGet, Path: "/settings/sign-in", Access: accessInstanceAdmin,
		Response: signInSettings{}, Handler: (*Server).getSignInSettings},
	{Method: http.MethodPut, Path: "/settings/sign-in/policy", Access: accessInstanceAdmin, NoAsk: personOnly,
		Description: "providersOnly leaves passwords to the installation's administrators.",
		Request:     putSignInPolicyRequest{}, Response: signInPolicy{}, Handler: (*Server).putSignInPolicy},
	{Method: http.MethodPost, Path: "/settings/sign-in/providers", Access: accessInstanceAdmin, NoAsk: personOnly,
		Description: "An OpenID Connect provider is checked to answer before it is saved.",
		Request:     saveSignInProviderRequest{}, Response: SignInProvider{}, Status: http.StatusCreated, Handler: (*Server).createSignInProvider},
	{Method: http.MethodPatch, Path: "/settings/sign-in/providers/{providerID}", Access: accessInstanceAdmin, NoAsk: personOnly,
		Request: updateSignInProviderRequest{}, Response: SignInProvider{}, Handler: (*Server).updateSignInProvider},
	{Method: http.MethodDelete, Path: "/settings/sign-in/providers/{providerID}", Access: accessInstanceAdmin, NoAsk: personOnly,
		Request: ssoProviderParams{}, Status: http.StatusNoContent, Handler: (*Server).deleteSignInProvider},
}
