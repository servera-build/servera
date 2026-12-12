package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"
)

const (
	sessionCookie = "servera_session"
	sessionTTL    = 30 * 24 * time.Hour // idle lifetime, extended on use
	// sessionMaxAge ends a session however active it is: a stolen cookie stops working.
	sessionMaxAge = 90 * 24 * time.Hour
	tokenPrefix   = "srv_"
)

// Password hashing: argon2id with OWASP-recommended parameters (m=19 MiB, t=2, p=1).
const (
	argonTime    = 2
	argonMemory  = 19 * 1024
	argonThreads = 1
	argonKeyLen  = 32
)

func hashPassword(pw string) string {
	salt := randomBytes(16)
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

func checkPassword(encoded, pw string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

// newToken returns an opaque token and its SHA-256 hash (only the hash is stored).
func newToken(prefix string) (string, []byte) {
	tok := prefix + base64.RawURLEncoding.EncodeToString(randomBytes(32))
	return tok, hashToken(tok)
}

func hashToken(tok string) []byte {
	h := sha256.Sum256([]byte(tok))
	return h[:]
}

type ctxKey int

const userKey ctxKey = 1

// Principal is the authenticated caller of an API request.
type Principal struct {
	UserID uuid.UUID
	Kind   string      // session or token
	Scope  *TokenScope // tokens only
}

func principal(ctx context.Context) *Principal {
	p, _ := ctx.Value(userKey).(*Principal)
	return p
}

// authenticate resolves a session cookie or a bearer API token.
func (s *Server) authenticate(r *http.Request) (*Principal, error) {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		tok := strings.TrimPrefix(h, "Bearer ")
		if !strings.HasPrefix(tok, tokenPrefix) {
			return nil, errors.New("invalid token")
		}
		uid, scope, err := s.store.APITokenScope(r.Context(), hashToken(tok))
		if err != nil {
			return nil, errors.New("invalid token")
		}
		return &Principal{UserID: uid, Kind: "token", Scope: scope}, nil
	}
	c, err := r.Cookie(sessionCookieName(r))
	if err != nil {
		return nil, errors.New("not signed in")
	}
	uid, err := s.store.SessionUser(r.Context(), hashToken(c.Value), sessionTTL, sessionMaxAge)
	if err != nil {
		return nil, errors.New("session expired")
	}
	return &Principal{UserID: uid, Kind: "session"}, nil
}

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.authenticate(r)
		if err != nil {
			writeError(w, http.StatusUnauthorized, err.Error())
			return
		}
		// Cookie-authenticated state changes must come from our own origin (CSRF defense
		// in addition to SameSite=Lax cookies).
		if p.Kind == "session" && r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !s.sameOrigin(r) {
				writeError(w, http.StatusForbidden, "cross-origin request rejected")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey, p)))
	})
}

func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// Browsers always send Origin on cross-origin POSTs; a missing Origin with a
		// fetch-metadata header of same-origin is fine, anything else is not.
		return r.Header.Get("Sec-Fetch-Site") == "same-origin" || r.Header.Get("Sec-Fetch-Site") == ""
	}
	host := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	return strings.EqualFold(host, r.Host) || (s.cfg.DevOrigin != "" && strings.EqualFold(origin, s.cfg.DevOrigin))
}

// isHTTPS reports whether the browser reached the dashboard over HTTPS (directly or through the
// edge, which sets X-Forwarded-Proto).
func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// sessionCookieName is the session cookie's name for this request. Over HTTPS it carries the
// __Host- prefix: browsers accept such a cookie only when it is Secure, host-only and on Path=/,
// so a site on a sibling subdomain (an app on *.example.com next to the dashboard on
// app.example.com) can neither set nor overwrite it ("cookie tossing", session fixation). Plain
// HTTP, used only in local development, keeps the plain name, which browsers reject the prefix on.
func sessionCookieName(r *http.Request) string {
	if isHTTPS(r) {
		return "__Host-" + sessionCookie
	}
	return sessionCookie
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName(r),
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

// roleRank orders roles by privilege.
var roleRank = map[string]int{"viewer": 1, "member": 2, "admin": 3, "owner": 4}

// can reports whether both roles are known and role is at least min.
func can(role, min string) bool {
	rank, roleOK := roleRank[role]
	minRank, minOK := roleRank[min]
	return roleOK && minOK && rank >= minRank
}
