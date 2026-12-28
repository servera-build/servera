package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/codebundle"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/scripts"
)

// ---- helpers --------------------------------------------------------------------------

// requestHostRe is a Host header that is only a host name or IP address, with an optional port.
var requestHostRe = regexp.MustCompile(`^(\[[0-9a-fA-F:.]+\]|[A-Za-z0-9.-]+)(:[0-9]{1,5})?$`)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// apiError is the body of every error the API answers with. An error that clients tell apart from
// the others also carries a code: its text may change, its code does not
// (docs/guides/api-tokens.md#errors). A code is added only where a client branches on it.
type apiError struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

// The codes, named for what went wrong.
const (
	codeFinalBackupFailed = "final_backup_failed" // a delete stopped: a database's final backup failed
	codeConfirmIdentity   = "confirm_identity"    // a paired app confirms its account (POST /me/confirm), then retries
)

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, apiError{Error: msg})
}

// finalBackupFailed is the error of a delete that stopped because a database's final backup
// failed. Nothing was deleted; the delete can be sent again with skipFinalBackup.
func finalBackupFailed(err error) apiError {
	return apiError{Error: "final backup failed, nothing was deleted: " + err.Error(), Code: codeFinalBackupFailed}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNoMigration):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "This is not here any more")
	case errors.Is(err, ErrConflict):
		writeError(w, http.StatusConflict, "Something with this name is already here")
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, "you do not have permission for this action")
	case errors.Is(err, ErrNodeOffline):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, errStale):
		writeError(w, http.StatusPreconditionFailed, err.Error())
	default:
		var ve validationError
		if errors.As(err, &ve) {
			writeError(w, http.StatusUnprocessableEntity, ve.Error())
			return
		}
		var conflict conflictError
		if errors.As(err, &conflict) {
			writeError(w, http.StatusConflict, conflict.Error())
			return
		}
		var many tooManyQuestions
		if errors.As(err, &many) {
			writeError(w, http.StatusTooManyRequests, many.Error())
			return
		}
		var forbidden forbiddenError
		if errors.As(err, &forbidden) {
			writeError(w, http.StatusForbidden, forbidden.Error())
			return
		}
		var ce cfAPIError
		if errors.As(err, &ce) {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		s.log.Error("request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "Servera could not do this. Its log says why: docker logs servera-server")
	}
}

type validationError struct{ error }

// conflictError is a request the current state does not allow; its message says why (409).
type conflictError struct{ error }

var errForbidden = errors.New("forbidden")

// errOthersImage: an image Servera built for another service (ADR 0042).
var errOthersImage = errors.New("this image was built by Servera for another service; deploy that service's source instead")

func decode(r *http.Request, v any) error {
	var raw bytes.Buffer
	if err := decodeAny(r, v, &raw); err != nil {
		return err
	}
	if hasZeroByte(raw.Bytes()) {
		return validationError{errors.New("the text has a zero byte in it, which nothing here can keep: copy it again as plain text")}
	}
	return nil
}

// decodeData is decode for what goes into somebody's own database, which may hold any byte.
func decodeData(r *http.Request, v any) error { return decodeAny(r, v, io.Discard) }

func decodeAny(r *http.Request, v any, seen io.Writer) error {
	dec := json.NewDecoder(io.TeeReader(http.MaxBytesReader(nil, r.Body, 4<<20), seen))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return validationError{fmt.Errorf("invalid request body: %w", err)}
	}
	return nil
}

// hasZeroByte says whether a string in valid JSON has \u0000 in it. PostgreSQL's text cannot hold it, and
// neither can a variable of a container.
func hasZeroByte(raw []byte) bool {
	for i := 0; i < len(raw)-5; i++ {
		if raw[i] != '\\' {
			continue
		}
		if string(raw[i+1:i+6]) == "u0000" {
			return true
		}
		i++ // what is escaped is no beginning of another one
	}
	return false
}

func chiParam(r *http.Request, name string) string { return chi.URLParam(r, name) }

// listLimit is how many a list gives: its usual number when none was asked for, and never more than most.
func listLimit(asked, usual, most int) int {
	if asked <= 0 {
		return usual
	}
	return min(asked, most)
}

func uuidParam(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func envQuery(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.URL.Query().Get("environment"))
	if err != nil {
		return id, validationError{errors.New("query parameter environment is required")}
	}
	return id, nil
}

// authorizeProject checks the caller's role on a project.
func (s *Server) authorizeProject(r *http.Request, projectID uuid.UUID, min string) error {
	p := principal(r.Context())
	if !p.Scope.allowsProject(projectID) {
		return ErrNotFound // outside the token's scope: do not reveal that it exists
	}
	role, err := s.store.ProjectRole(r.Context(), p.UserID, projectID)
	if err != nil {
		return err
	}
	if !can(p.Scope.capRole(role), min) {
		return errForbidden
	}
	return nil
}

// serviceCtx loads a service from the URL and checks access. If withEnv, it also loads
// the environment from ?environment= and checks it belongs to the same project.
func (s *Server) serviceCtx(r *http.Request, min string, withEnv bool) (Service, *Environment, error) {
	id, err := uuidParam(r, "serviceID")
	if err != nil {
		return Service{}, nil, err
	}
	sv, err := s.store.GetService(r.Context(), id)
	if err != nil {
		return sv, nil, err
	}
	if err := s.authorizeProject(r, sv.ProjectID, min); err != nil {
		return sv, nil, err
	}
	if !withEnv {
		return sv, nil, nil
	}
	envID, err := envQuery(r)
	if err != nil {
		return sv, nil, err
	}
	env, err := s.store.GetEnvironment(r.Context(), envID)
	if err != nil || env.ProjectID != sv.ProjectID {
		return sv, nil, ErrNotFound
	}
	return sv, &env, nil
}

func (s *Server) audit(r *http.Request, projectID *uuid.UUID, action, targetKind string, targetID *uuid.UUID, data any) {
	ctx := context.WithoutCancel(r.Context()) // what was done is written down, though the browser went away
	var ws *uuid.UUID
	if projectID != nil {
		ws = s.store.projectWorkspace(ctx, *projectID) // a deleted project's too: who deleted it is its workspace's to know
	} else if targetKind == "workspace" && targetID != nil {
		ws = targetID // a workspace's own events (members, invitations) are its members' (ADR 0043)
	}
	p := principal(ctx)
	s.store.Audit(ctx, ws, &p.UserID, p.actorKind(), action, targetKind, targetID, data)
	if projectID == nil || ws != nil {
		s.publishChange(ctx, projectID, ws, targetKind, action, targetID)
	} else {
		// The project is gone (deleted): no workspace to scope the event to, so no ids in it.
		s.publishChange(ctx, nil, nil, targetKind, action, nil)
	}
}

// ---- routes ---------------------------------------------------------------------------

func (s *Server) routes() http.Handler {
	r := chi.NewRouter()
	r.Use(securityHeaders)
	r.Use(s.movedHost)
	r.Use(refuseExtensions)
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.store.db.Ping(r.Context()); err != nil {
			writeError(w, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.cfg.Version})
	})
	r.Get("/api/agent/connect", s.hub.handleConnect)
	r.Post("/api/github/webhook", s.githubWebhook)
	// Domains behind sign-in (ADR 0058): asked by the edges, and the way back from signing in.
	r.Get("/api/edge/check", s.edgeCheck)
	r.Get("/api/edge/signin", s.edgeSignin)
	r.Get("/api/agent/whoami", s.agentWhoami)
	r.Get("/api/home", s.getHome)
	r.Post("/api/home/move", s.homeMoverReport)
	// The data of a move, from the server it moves away from (ADR 0123).
	r.Get("/api/move/script", s.sendMoveScript)
	r.Put("/api/move/data/{piece}", s.takeMovePiece)
	r.Post("/api/move/done", s.endMoveItem)
	r.Get("/api/move/switch", s.moveSwitchReady)
	r.Delete("/api/move/switch", s.moveSwitchStopped)
	r.Post("/api/move/switch", s.moveSwitchThere)
	r.Get("/api/agent/uploads/{uploadID}", s.agentDownloadUpload)
	r.Get("/api/agent/bundles/{hash}", s.agentDownloadBundle)
	r.Get("/install.sh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		_, _ = w.Write(scripts.Installer)
	})
	r.Get("/cli/install.sh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		base := s.cfg.PublicURL
		if s.private() {
			base = s.requestURL(r) // the public address leads nowhere yet
		}
		if base == "" { // the address it was asked at: what the person's browser uses
			scheme := "https"
			if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
				scheme = "http"
			}
			if !requestHostRe.MatchString(r.Host) {
				// It is written into a shell script: only a host name, an IP and a port pass.
				http.Error(w, "invalid Host header", http.StatusBadRequest)
				return
			}
			base = scheme + "://" + r.Host
		}
		_, _ = w.Write(cliInstaller(s.cfg.Version, base))
	})

	r.Mount(extensionDoor, s.extensionRouter(false))
	r.Route("/api/v1", func(r chi.Router) {
		authenticated := r.With(s.requireAuth)
		s.mountDeclared(r.With(compressed), authenticated.With(compressed))
		// The streams and WebSocket are outside the document (ADR 0046), and go as they are: a stream
		// would hold on to its compressor for as long as it is open.
		authenticated.Get("/changes", s.streamChanges)
		authenticated.Get("/services/{serviceID}/logs", s.runtimeLogs)
		authenticated.Get("/services/{serviceID}/exec", s.execWS)
		authenticated.Get("/deployments/{deploymentID}/logs", s.deploymentLogs)
	})
	r.With(compressed).Handle("/*", s.web)
	return r
}

// compressed sends JSON and the dashboard's scripts, styles and drawings with gzip to whoever takes it:
// about a third of their size, which is what a phone waits for. No proxy in front does it for Servera.
var compressed = middleware.Compress(5, "application/json", "text/javascript", "application/javascript", "text/css", "image/svg+xml")

// form-action allows github.com besides the panel itself: creating the GitHub App is GitHub's
// manifest flow, a form POST of the manifest to github.com. Without it the browser silently blocks
// Create GitHub App on every installation served with this policy.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob: https:; font-src 'self' data:; connect-src 'self'; object-src 'none'; " +
	"base-uri 'self'; form-action 'self' https://github.com; frame-ancestors 'none'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		// Scripts only from the dashboard's own files: an injected <script> or event handler does
		// not run. Inline styles stay allowed (UI libraries set them at runtime).
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		// Behind the edge over HTTPS, browsers must never fall back to plain HTTP.
		if r.Header.Get("X-Forwarded-Proto") == "https" || r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// ---- setup & auth ----------------------------------------------------------------------

type setupStatus struct {
	NeedsSetup         bool `json:"needsSetup"`
	SetupTokenRequired bool `json:"setupTokenRequired"`
}

func (s *Server) getSetup(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.CountUsers(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, setupStatus{NeedsSetup: n == 0, SetupTokenRequired: true})
}

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

type setupRequest struct {
	Email      string `json:"email"`
	Name       string `json:"name,omitempty"`
	Password   string `json:"password"`
	SetupToken string `json:"setupToken"`
}

func (s *Server) postSetup(w http.ResponseWriter, r *http.Request) {
	var in setupRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if !s.validSetupToken(in.SetupToken) {
		if n, err := s.store.CountUsers(r.Context()); err == nil && n > 0 {
			writeError(w, http.StatusConflict, "setup has already been completed")
			return
		}
		s.log.Warn("setup attempt with a wrong token", "remote", s.clientIP(r))
		writeError(w, http.StatusForbidden, "a valid setup token is required: the installer prints it, and it is SERVERA_SETUP_TOKEN in /opt/servera/.env")
		return
	}
	if !emailRe.MatchString(in.Email) || len(in.Password) < 12 {
		writeError(w, http.StatusUnprocessableEntity, "a valid email and a password of at least 12 characters are required")
		return
	}
	u, ws, err := s.store.CreateOwner(r.Context(), strings.TrimSpace(in.Email), strings.TrimSpace(in.Name), hashPassword(in.Password))
	if errors.Is(err, ErrConflict) {
		writeError(w, http.StatusConflict, "setup has already been completed")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.store.Audit(r.Context(), &ws.ID, &u.ID, "user", "setup.complete", "user", &u.ID, nil)
	s.clearSetupToken()
	s.startSession(w, r, u.ID)
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, uid uuid.UUID) {
	tok, hash := newToken("")
	if err := s.store.CreateSession(r.Context(), hash, uid, time.Now().Add(sessionTTL), r.UserAgent(), s.clientIP(r)); err != nil {
		s.fail(w, err)
		return
	}
	s.setSessionCookie(w, r, tok)
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type loginChallenge struct {
	Challenge string `json:"challenge"`
	TwoStep   bool   `json:"twoStep" enum:"[true]"`
}

type loginResponse struct{}

func (loginResponse) JSONSchemaAnyOf() []any {
	return []any{User{}, loginChallenge{}}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in loginRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	ip := s.clientIP(r)
	if !s.loginLimiter.allow(networkOf(ip)) {
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again in a minute")
		return
	}
	// Failed attempts also count per account, so guessing from many addresses is slowed too.
	account := strings.ToLower(strings.TrimSpace(in.Email))
	if s.accountLimiter.full(account) {
		writeError(w, http.StatusTooManyRequests, "too many failed sign-ins for this account; try again in 15 minutes")
		return
	}
	u, err := s.store.UserByEmail(r.Context(), in.Email)
	if err != nil || !checkPassword(u.hash, in.Password) {
		if err != nil {
			checkPassword(dummyHash, in.Password) // keep timing similar for unknown users
		}
		s.accountLimiter.allow(account)
		writeError(w, http.StatusUnauthorized, "email or password is incorrect")
		return
	}
	if u.Disabled {
		writeError(w, http.StatusForbidden, "this account is disabled; ask the installation's administrator")
		return
	}
	// With providers only, passwords are the installation administrators' way in (ADR 0065).
	if !u.Admin && s.signInPolicy(r.Context()).ProvidersOnly {
		writeError(w, http.StatusForbidden, "this installation signs in through its identity provider: use the button above")
		return
	}
	if u.TwoStep {
		// The password was right: the session waits for the code (ADR 0034).
		writeJSON(w, http.StatusOK, loginChallenge{Challenge: s.challenges.issue(u.ID), TwoStep: true})
		return
	}
	s.store.Audit(r.Context(), nil, &u.ID, "user", "auth.login", "user", &u.ID, map[string]string{"ip": ip})
	s.startSession(w, r, u.ID)
	writeJSON(w, http.StatusOK, u)
}

var dummyHash = hashPassword("servera-dummy-password")

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName(r)); err == nil {
		_ = s.store.DeleteSession(r.Context(), hashToken(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName(r), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: isHTTPS(r)})
	w.WriteHeader(http.StatusNoContent)
}

type meResponse struct {
	BaseDomain string `json:"baseDomain"`
	// Door is how visitors reach the installation: none while it is private, on its own computer
	// only (ADR 0099).
	Door       string      `json:"door" enum:"none,address,cloudflare"`
	User       User        `json:"user"`
	Workspaces []Workspace `json:"workspaces" nullable:"false"`
	// Invitations are the open invitations for the account's own address, to join from the
	// dashboard.
	Invitations []MyInvitation `json:"invitations" nullable:"false"`
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	p := principal(r.Context())
	u, err := s.store.UserByID(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	wss, err := s.store.UserWorkspaces(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if u, err = s.shownTo(r, u); err != nil {
		s.fail(w, err)
		return
	}
	invs, err := s.openInvites(r.Context(), u)
	if err != nil {
		s.fail(w, err)
		return
	}
	if invs == nil {
		invs = []MyInvitation{}
	}
	writeJSON(w, http.StatusOK, meResponse{BaseDomain: s.baseDomain(), Door: s.door(), User: *u, Workspaces: wss, Invitations: invs})
}

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, templates)
}

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) {
	if s.denyRestricted(w, r) {
		return
	}
	nodes, err := s.store.ListNodes(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	// Addresses, capacity, versions and how busy each server is (with every workspace's workloads)
	// are the installation administrator's; others see enough to pick a server (ADR 0042).
	if !s.isInstanceAdmin(r) {
		out := make([]nodeSummary, 0, len(nodes))
		for _, n := range nodes {
			out = append(out, nodeSummary{ID: n.ID, Name: n.Name, Status: n.Status, Online: s.hub.Online(n.ID), Schedulable: n.Schedulable, Public: n.Public, BuildServer: n.BuildServer})
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	ctx := r.Context()
	volumes, err := s.store.volumesByNode(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := make([]clusterNode, 0, len(nodes))
	for _, n := range nodes {
		st, _ := s.hub.NodeStatus(n.ID)
		o := clusterNode{Node: n, Online: s.hub.Online(n.ID), Workloads: len(st.Workloads), Volumes: volumes[n.ID], ControlPlane: s.isControlPlaneNode(ctx, n.ID), CanBuild: s.cannotBuild(ctx, n, nodes) == "",
			MeshUnreachable: s.meshUnreachable(n, nodes, time.Now())}
		o.Tunnel = s.tunnelEndsAt(n.ID, o.ControlPlane)
		if o.ControlPlane && s.door() == doorNone {
			o.Address = "" // that of its own network inside the computer
		}
		if len(st.Workloads) > 0 {
			services, _, err := s.servicesOn(ctx, n.ID, st)
			if err != nil {
				s.fail(w, err)
				return
			}
			o.Services = len(services)
		}
		out = append(out, o)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- projects -------------------------------------------------------------------------

type projectListItem struct {
	Project
	Services int `json:"services"`
	// The state at a glance, over every environment that is not a pull request's preview (ADR 0101).
	Running    int              `json:"running"`
	Deploying  int              `json:"deploying"`
	Failing    int              `json:"failing" description:"Services that are down."`
	LastFailed int              `json:"lastFailed" description:"Services that serve although their newest deployment failed."`
	Preview    []ServicePreview `json:"preview" description:"The project's services as its card draws them."`
	// Each environment with its own counts, for "production · 4/4 online".
	Environments []EnvironmentSummary `json:"environments" description:"Environment summaries, oldest first."`
	Favorite     bool                 `json:"favorite" description:"Starred by the user asking."`
	// Connections draw the project's card as its canvas: which service uses which, in the
	// environment the project opens with.
	Connections []ProjectLink `json:"connections" nullable:"false" description:"Which service uses which, in the environment the project opens with."`
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	ps, err := s.store.ListProjects(r.Context(), principal(r.Context()).UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if sc := principal(r.Context()).Scope; sc != nil && sc.Projects != nil {
		ps = slices.DeleteFunc(ps, func(p Project) bool { return !sc.allowsProject(p.ID) })
	}
	states, err := s.instanceStates(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	envs := s.store.ProjectEnvironments(r.Context())
	favorites := s.store.FavoriteProjects(r.Context(), principal(r.Context()).UserID)
	previews := s.store.ProjectPreviews(r.Context())
	withStates(previews, envs, states, s.store.openingEnvironments(r.Context()))
	links := s.projectLinks(r.Context(), ps)
	out := make([]projectListItem, 0, len(ps))
	for _, p := range ps {
		svcs, _ := s.store.ListServices(r.Context(), p.ID)
		item := projectListItem{Project: p, Services: len(svcs), Preview: previews[p.ID], Environments: envs[p.ID], Favorite: favorites[p.ID], Connections: links[p.ID]}
		for _, e := range envs[p.ID] {
			if !e.Preview {
				item.Running += e.Running
				item.Deploying += e.Deploying
				item.Failing += e.Failing
				item.LastFailed += e.LastFailed
			}
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, out)
}

type createProjectRequest struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	WorkspaceID uuid.UUID `json:"workspaceId,omitempty" description:"Defaults to the user's first workspace."`
}

type createProjectResponse struct {
	Project     Project     `json:"project"`
	Environment Environment `json:"environment"`
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var in createProjectRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if principal(r.Context()).Scope.restricted() {
		writeError(w, http.StatusForbidden, "a restricted token cannot create projects")
		return
	}
	var err error
	if in.Name, err = givenName(in.Name, projectNameMax); err != nil {
		s.fail(w, err)
		return
	}
	uid := principal(r.Context()).UserID
	if in.WorkspaceID == uuid.Nil {
		wss, err := s.store.UserWorkspaces(r.Context(), uid)
		if err != nil || len(wss) == 0 {
			s.fail(w, ErrNotFound)
			return
		}
		in.WorkspaceID = wss[0].ID
	}
	role, err := s.store.WorkspaceRole(r.Context(), uid, in.WorkspaceID)
	if err != nil || !can(role, routeAccess(r)) {
		s.fail(w, errForbidden)
		return
	}
	p, env, err := s.store.CreateProject(r.Context(), in.WorkspaceID, in.Name, in.Description)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "project.create", "project", &p.ID, map[string]string{"name": p.Name})
	writeJSON(w, http.StatusCreated, createProjectResponse{Project: p, Environment: env})
}

func (s *Server) projectFromURL(r *http.Request, min string) (Project, error) {
	id, err := uuidParam(r, "projectID")
	if err != nil {
		return Project{}, err
	}
	if err := s.authorizeProject(r, id, min); err != nil {
		return Project{}, err
	}
	return s.store.GetProject(r.Context(), id)
}

type projectDetail struct {
	Project      Project       `json:"project"`
	Environments []Environment `json:"environments" nullable:"false"`
	// AddsBuildServers says that an extension adds build servers for it when a build waits (ADR 0133).
	AddsBuildServers bool `json:"addsBuildServers,omitempty"`
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	envs, err := s.store.ListEnvironments(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	helpers, _, err := s.extensionBuilders(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, projectDetail{Project: p, Environments: envs, AddsBuildServers: len(helpers) > 0})
}

func (s *Server) favoriteProject(w http.ResponseWriter, r *http.Request) {
	s.setFavorite(w, r, true)
}

func (s *Server) unfavoriteProject(w http.ResponseWriter, r *http.Request) {
	s.setFavorite(w, r, false)
}

// setFavorite changes only the signed-in user's favorites. Anyone who can see the project may star it.
func (s *Server) setFavorite(w http.ResponseWriter, r *http.Request, on bool) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.SetFavorite(r.Context(), principal(r.Context()).UserID, p.ID, on); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type updateProjectRequest struct {
	projectParams
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	// GitHubBuildLogs shows the end of a failed build's log on GitHub (ADR 0064).
	GitHubBuildLogs *bool `json:"githubBuildLogs,omitempty" description:"Show the last lines of a failed build's log in its GitHub check run. Private repositories only: everyone who can read the repository reads them."`
}

func (s *Server) updateProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in updateProjectRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	was := p.Name
	if in.Name != nil {
		if p.Name, err = givenName(*in.Name, projectNameMax); err != nil {
			s.fail(w, err)
			return
		}
	}
	if in.Description != nil {
		p.Description = *in.Description
	}
	if in.GitHubBuildLogs != nil {
		if err := s.store.SetProjectGitHubBuildLogs(r.Context(), p.ID, *in.GitHubBuildLogs); err != nil {
			s.fail(w, err)
			return
		}
		p.GitHubBuildLogs = *in.GitHubBuildLogs
		s.audit(r, &p.ID, "project.github_build_logs", "project", &p.ID, map[string]bool{"on": p.GitHubBuildLogs})
	}
	if err := s.store.UpdateProject(r.Context(), p.ID, p.Name, p.Description); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "project.update", "project", &p.ID, map[string]*string{"name": in.Name, "description": in.Description, "was": formerName(was, p.Name)})
	writeJSON(w, http.StatusOK, p)
}

type deleteProjectRequest struct {
	projectParams
	ConfirmName     string `json:"confirmName" description:"The project's name, typed to confirm."`
	SkipFinalBackup bool   `json:"skipFinalBackup,omitempty" description:"Delete even when a final backup fails (409 final_backup_failed)."`
}

func (deleteProjectRequest) ForceRequestBody() {}

type projectFinalBackupError struct {
	apiError
	// Kept for scripts outside the repository: the code replaces it, and a later release removes it.
	FinalBackupFailed bool `json:"finalBackupFailed"`
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in deleteProjectRequest
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.ConfirmName != p.Name {
		writeError(w, http.StatusUnprocessableEntity, "type the project name to confirm deletion")
		return
	}
	r = unhurried(r)
	envs, err := s.store.ListEnvironments(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Final backups of every database before anything stops.
	var audit map[string]any
	if err := s.finalBackups(r.Context(), p.ID, envs, in.SkipFinalBackup); err != nil {
		if !in.SkipFinalBackup {
			writeJSON(w, http.StatusConflict, projectFinalBackupError{apiError: finalBackupFailed(err), FinalBackupFailed: true})
			return
		}
		audit = map[string]any{"skippedFinalBackup": err.Error()}
	}
	if err := s.store.SoftDeleteProject(r.Context(), p.ID, s.newDeletion(r, deletedProject, p.ID, p.Name, p.ID)); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "project.delete", "project", &p.ID, audit)
	go s.reconcileBuckets(context.Background()) // revoke its buckets' keys now
	s.hub.PushAll(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// unhurried is a request that is carried out though nobody waits for its answer any more. The final
// backups of a deletion can take longer than an app or a proxy in front of the panel waits: the deletion
// that was confirmed goes on, instead of ending at a backup that was cut off.
func unhurried(r *http.Request) *http.Request {
	return r.WithContext(context.WithoutCancel(r.Context()))
}

// finalBackups backs up every database of a project that runs in one of these environments. It stops at
// the first that fails; with goOn the others are still backed up, and the error says which were not.
func (s *Server) finalBackups(ctx context.Context, projectID uuid.UUID, envs []Environment, goOn bool) error {
	svcs, err := s.store.ListServices(ctx, projectID)
	if err != nil {
		return err
	}
	var failed []error
	for _, sv := range svcs {
		if engineOf(sv.Template) == "" || sv.StandbyOf != nil { // a standby is a copy
			continue
		}
		for _, e := range envs {
			if _, err := s.store.ActiveDeployment(ctx, sv.ID, e.ID); err != nil {
				continue // not running, nothing to back up beyond the volume, which is kept
			}
			_, err := s.runBackup(ctx, sv.ID, e.ID, "pre-delete")
			if err == nil {
				continue
			}
			if strings.Contains(err.Error(), "is restarting") {
				err = fmt.Errorf("%s (%s) keeps restarting because it fails to start, so it cannot be backed up", sv.Name, e.Name)
			} else {
				err = fmt.Errorf("%s (%s): %w", sv.Name, e.Name, err)
			}
			if !goOn {
				return err
			}
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

type projectEnvironmentParams struct {
	projectParams
	EnvironmentID uuid.UUID `path:"environmentID" json:"-"`
}

type renameEnvironmentRequest struct {
	projectEnvironmentParams
	Name string `json:"name"`
}

func (s *Server) renameEnvironment(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	envID, err := uuidParam(r, "environmentID")
	if err != nil {
		s.fail(w, err)
		return
	}
	old, err := s.store.GetEnvironment(r.Context(), envID)
	if err != nil || old.ProjectID != p.ID {
		s.fail(w, ErrNotFound)
		return
	}
	var in renameEnvironmentRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Name, err = givenName(in.Name, environmentNameMax); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.environmentNameFree(r.Context(), p.ID, envID, in.Name); err != nil {
		s.fail(w, err)
		return
	}
	env, err := s.store.RenameEnvironment(r.Context(), envID, in.Name, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "environment.rename", "environment", &env.ID, map[string]*string{"name": &env.Name, "was": formerName(old.Name, env.Name)})
	writeJSON(w, http.StatusOK, env)
}

// environmentNameFree refuses a name that another environment of the project has: the command line and
// agents find an environment by its name, and would take, or delete, the first one.
func (s *Server) environmentNameFree(ctx context.Context, projectID, except uuid.UUID, name string) error {
	envs, err := s.store.ListEnvironments(ctx, projectID)
	if err != nil {
		return err
	}
	for _, e := range envs {
		if e.ID != except && strings.EqualFold(e.Name, name) {
			return conflictError{fmt.Errorf("there is already an environment called %s", e.Name)}
		}
	}
	return nil
}

type createEnvironmentRequest struct {
	projectParams
	Name string     `json:"name"`
	From *uuid.UUID `json:"from,omitempty" description:"An environment in this project to copy settings, variables and volume definitions from."`
}

func (s *Server) createEnvironment(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in createEnvironmentRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Name, err = givenName(in.Name, environmentNameMax); err != nil {
		s.fail(w, err)
		return
	}
	if in.From != nil {
		if e, err := s.store.GetEnvironment(r.Context(), *in.From); err != nil || e.ProjectID != p.ID {
			s.fail(w, ErrNotFound)
			return
		}
	}
	if err := s.environmentNameFree(r.Context(), p.ID, uuid.Nil, in.Name); err != nil {
		s.fail(w, err)
		return
	}
	env, err := s.store.CreateEnvironment(r.Context(), p.ID, in.Name, in.From)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "environment.create", "environment", &env.ID, map[string]any{"name": in.Name, "from": in.From})
	// Buckets cost nothing until used: give the new environment its own right away, so its
	// services' references resolve to its own credentials.
	if svcs, err := s.store.ListServices(r.Context(), p.ID); err == nil {
		for _, sv := range svcs {
			if sv.Kind == "bucket" {
				if _, err := s.enqueueDeployment(r.Context(), sv.ID, env.ID, "create", askedBy(r.Context())); err != nil {
					s.log.Warn("bucket for new environment", "err", err)
				}
			}
		}
	}
	writeJSON(w, http.StatusCreated, env)
}

type canvasService struct {
	Service    Service             `json:"service"`
	Config     model.ServiceConfig `json:"config"`
	Deployment *Deployment         `json:"deployment"`
	// Next is a newer deployment on its way while Deployment still serves: the card shows it
	// building or deploying, and the changes it carries no longer wait (ADR 0056).
	Next *Deployment `json:"next,omitempty"`
	// State is how the service is, decided in one place (ADR 0101); Failed the newest deployment when
	// it failed and Deployment, from before it, still serves.
	State            ServiceState              `json:"state"`
	Failed           *Deployment               `json:"failed,omitempty" description:"The newest deployment, when it failed while an older one still serves."`
	Domains          []Domain                  `json:"domains" nullable:"false"`
	Volumes          []Volume                  `json:"volumes" nullable:"false"`
	CPU              float64                   `json:"cpuPercent"`
	MemoryMB         float64                   `json:"memoryMB"`
	Replicas         []protocol.WorkloadStatus `json:"replicas" nullable:"false"`
	VariablesChanged bool                      `json:"variablesChanged" description:"Whether variables differ from those used for the latest deployment."`
	Changes          int                       `json:"changes" description:"The number of changes waiting for the next deploy: each setting and variable, shared ones included."`
	SettingsChanged  bool                      `json:"settingsChanged" description:"Whether settings differ from those deployed, including libraries loaded at startup and a volume added since."`
	JustFailed       bool                      `json:"justFailed,omitempty" description:"The changes that wait are those the newest deployment failed with: deploying them as they are would fail again."`
	Attention        []Attention               `json:"attention" nullable:"false" description:"What works but needs a person, such as a domain that does not resolve."`
	// SignIn names variables and not what they hold: who may read those reads them (a viewer may not).
	SignIn *StackSignIn `json:"signIn,omitempty" description:"The first account of an app made from a template, while its variables still hold it."`
	// Asleep: a preview's app that nobody asked for in a while; its first request wakes it (ADR 0066).
	Asleep bool `json:"asleep"`
	// Idle: a serverless function with no instance running; its next request starts one (ADR 0067).
	Idle bool `json:"idle"`
}

type canvas struct {
	Services    []canvasService `json:"services" nullable:"false"`
	Connections []Connection    `json:"connections" nullable:"false"`
}

// canvas returns everything the project canvas needs for one environment in one call.
func (s *Server) canvas(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	envID, err := envQuery(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	// The environment must belong to this project: the project check above says nothing about it.
	if env, err := s.store.GetEnvironment(r.Context(), envID); err != nil || env.ProjectID != p.ID {
		s.fail(w, ErrNotFound)
		return
	}
	out, present, vars, err := s.environmentServices(r.Context(), p, envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, canvas{Services: out, Connections: serviceConnections(present, vars)})
}

// environmentServices are an environment's services with what the canvas shows of each, the services
// themselves, and the environment's variables.
func (s *Server) environmentServices(ctx context.Context, p Project, envID uuid.UUID) ([]canvasService, []Service, []Variable, error) {
	svcs, err := s.store.ListServices(ctx, p.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	latest, err := s.store.LatestDeployments(ctx, envID)
	if err != nil {
		return nil, nil, nil, err
	}
	domains, err := s.store.EnvironmentDomains(ctx, envID)
	if err != nil {
		return nil, nil, nil, err
	}
	vols, err := s.store.EnvironmentsVolumes(ctx, []uuid.UUID{envID})
	if err != nil {
		return nil, nil, nil, err
	}
	vars, err := s.store.ListVariables(ctx, envID, nil, true)
	if err != nil {
		return nil, nil, nil, err
	}
	inflight, err := s.store.InFlightDeployments(ctx, envID)
	if err != nil {
		return nil, nil, nil, err
	}
	depIDs := make([]uuid.UUID, 0, len(latest)+len(inflight))
	for _, d := range latest {
		depIDs = append(depIDs, d.ID)
	}
	for _, d := range inflight {
		depIDs = append(depIDs, d.ID)
	}
	// Attention needs every service's resolved variables, the domains' Cloudflare zones and
	// whether Cloudflare is connected: each read once for the whole canvas.
	resolve, err := s.envResolver(ctx, p.ID, envID)
	if err != nil {
		return nil, nil, nil, err
	}
	s.withCloudflareZones(ctx, domains)
	s.withLocalHosts(domains)
	cf, _ := s.cloudflare(ctx)
	states, err := s.instanceStates(ctx, &p.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	stateOf := map[uuid.UUID]instanceState{}
	for _, st := range states {
		if st.EnvironmentID == envID {
			stateOf[st.ServiceID] = st
			if st.State.LastFailed && st.DeploymentID != nil {
				depIDs = append(depIDs, *st.DeploymentID)
			}
		}
	}
	hashes, err := s.store.DeploymentVarsHashes(ctx, depIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	out := make([]canvasService, 0, len(svcs))
	present := make([]Service, 0, len(svcs))
	rebuilds := s.store.SwitchedRebuilds(ctx, envID)
	losses, err := s.store.losses(ctx, "l.environment_id=$1 AND l.state='open' AND NOT l.quiet", envID)
	if err != nil {
		return nil, nil, nil, err
	}
	updates := map[uuid.UUID]ImageUpdate{}
	if ups, err := s.store.ImageUpdates(ctx, p.ID, envID); err == nil {
		for _, u := range ups {
			updates[u.ServiceID] = u
		}
	}
	asleep, _ := s.store.AsleepInstances(ctx)
	idle := s.idleFunctions(envID)
	var deleted map[string]GoneService // read once, and only when a variable leads nowhere
	for _, sv := range svcs {
		n := canvasService{Service: sv, Domains: []Domain{}, Volumes: []Volume{}, Replicas: []protocol.WorkloadStatus{}}
		_, n.Asleep = asleep[[2]uuid.UUID{sv.ID, envID}]
		n.Idle = idle[[2]uuid.UUID{sv.ID, envID}]
		inst, err := s.store.GetInstance(ctx, sv.ID, envID)
		if errors.Is(err, ErrNotFound) {
			continue // the service does not exist in this environment
		} else if err != nil {
			return nil, nil, nil, err
		}
		n.Config = inst.Config
		n.State = stateOf[sv.ID].State
		if st := stateOf[sv.ID]; st.State.LastFailed && st.State.Doing == "" && st.DeploymentID != nil {
			if d, err := s.store.GetDeployment(ctx, *st.DeploymentID); err == nil {
				n.Failed = &d
			}
		}
		present = append(present, sv)
		for i := range latest {
			if latest[i].ServiceID == sv.ID {
				d := latest[i]
				// The canvas compares the service's settings with the ones deployed, not with what the
				// deployment runs (railway.json merged in, start libraries added).
				d.Config = d.Settings
				n.Deployment = &d
				if d.Status != StatusRemoved && sv.Kind != "bucket" {
					// Changes are measured against a newer deployment on its way, if there is one: they
					// stop showing the moment Deploy is pressed, not when the new one goes live.
					base := changesBase(d, inflight)
					if base.ID != d.ID {
						next := *base
						next.Config = next.Settings
						n.Next = &next
					}
					n.VariablesChanged = variablesChangedSince(vars, sv.ID, hashes[base.ID], base.CreatedAt)
					n.SettingsChanged = len(changedSections(sv, inst.Config, base.Settings)) > 0
					// Only services with something waiting pay for the detailed count.
					if n.VariablesChanged || n.SettingsChanged {
						if c, _, err := s.serviceChanges(ctx, sv, envID); err == nil {
							n.Changes = c.count()
						}
						if f := n.Failed; f != nil {
							n.JustFailed = !variablesChangedSince(vars, sv.ID, hashes[f.ID], f.CreatedAt) && len(changedSections(sv, inst.Config, f.Settings)) == 0
						}
					}
				}
				for _, ws := range s.hub.WorkloadStatuses(d.ID) {
					n.CPU += ws.CPUPercent
					n.MemoryMB += float64(ws.MemoryBytes) / (1 << 20)
					n.Replicas = append(n.Replicas, ws)
				}
			}
		}
		s.deployer.sayWhyQueued(n.Deployment, n.Next)
		for _, d := range domains {
			if d.ServiceID == sv.ID {
				n.Domains = append(n.Domains, d)
			}
		}
		n.Volumes = append(n.Volumes, vols[[2]uuid.UUID{sv.ID, envID}]...)
		n.countAddedVolumes()
		in := attentionInput{service: sv, config: inst.Config, domains: n.Domains, replicas: n.Replicas, cloudflareConnected: cf != nil, noRecords: s.tlsMode("") != "acme", now: time.Now()}
		// Deployed from an upload (servera up, a folder dropped on the Mac): it has a source.
		in.uploaded = n.Deployment != nil && n.Deployment.Source.Upload != "" || n.Next != nil && n.Next.Source.Upload != ""
		for _, l := range losses {
			if l.ServiceID == sv.ID {
				in.losses = append(in.losses, l)
			}
		}
		if d := n.Deployment; d != nil && d.Status == StatusActive && d.Check != nil && len(d.Check.Leaks) > 0 {
			public, err := s.store.PublicVariables(ctx, sv.ID)
			if err != nil {
				return nil, nil, nil, err
			}
			in.secrets, in.serving = notPublic(d.Check.Leaks, public), d.ID
		}
		if rb, ok := rebuilds[sv.ID]; ok {
			in.rebuild = &rb
		}
		if sv.Kind == "database" {
			if dep, err := s.store.ActiveDeployment(ctx, sv.ID, envID); err == nil {
				in.image = dep.Image
				if sv.Template == "postgres" {
					in.newerBuild = s.newerPostgresBuild(dep.Image)
				}
			}
			if u, ok := updates[sv.ID]; ok {
				in.update = &u
			}
		}
		if sv.Kind != "bucket" {
			in.resolved, in.warnings = resolve(sv.ID, nil)
			if len(n.Domains) > 0 {
				n.SignIn = firstSignIn(sv.Icon, in.resolved)
			}
		}
		if len(in.warnings) > 0 {
			if deleted == nil {
				if deleted, err = s.store.deletedServices(ctx, p.ID); err != nil {
					return nil, nil, nil, err
				}
			}
			in.deleted = deleted
		}
		n.Attention = serviceAttention(in)
		if n.Attention == nil {
			n.Attention = []Attention{}
		}
		out = append(out, n)
	}
	return out, present, vars, nil
}

// ---- services -------------------------------------------------------------------------

type createServiceRequest struct {
	projectParams
	Name      string              `json:"name,omitempty"`
	Template  string              `json:"template,omitempty" description:"A database or bucket template's key; empty for an app."`
	Version   string              `json:"version,omitempty" description:"A database template's version, such as Postgres 16, 17 or 18."`
	Source    *model.SourceConfig `json:"source,omitempty"`
	Variables map[string]string   `json:"variables,omitempty"`
	CanvasX   float64             `json:"canvasX,omitempty"`
	CanvasY   float64             `json:"canvasY,omitempty"`
	Deploy    bool                `json:"deploy,omitempty"`
	// A function's first files (source.type code, ADR 0067): these, or the runtime's starter.
	Files   []codebundle.File `json:"files,omitempty"`
	Starter string            `json:"starter,omitempty" enum:"http,webhook,cron," description:"Without files, the runtime's starter to begin from: http (the default), webhook or cron."`
	// StartCommand and CronSchedule come with the service, not after it: one that exists without its schedule would run all the time.
	StartCommand string `json:"startCommand,omitempty" description:"What an app runs instead of its image's own command."`
	CronSchedule string `json:"cronSchedule,omitempty" description:"An app or a function that runs on this schedule (UTC, cron's five fields) instead of all the time."`
	// NodeID: the server it runs on from its first deployment, instead of the one placement picks
	// (ADR 0091); a server behind a router (a Mac, ADR 0088) takes work only this way or by a move.
	NodeID *uuid.UUID `json:"nodeId,omitempty" description:"The server it runs on from the start (GET /nodes), instead of the one Servera picks. It stays there, as after a move."`
}

func (s *Server) createService(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in createServiceRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	ns := NewService{ProjectID: p.ID, Name: strings.TrimSpace(in.Name), Kind: "app", CanvasX: in.CanvasX, CanvasY: in.CanvasY, Variables: in.Variables}
	if in.Template == bucketTemplate {
		if !s.storageEnabled() {
			writeError(w, http.StatusUnprocessableEntity, errStorageDisabled.Error())
			return
		}
		ns.Kind, ns.Template, ns.Icon, ns.Config = "bucket", bucketTemplate, "bucket", bucketConfig()
		if ns.Name == "" {
			ns.Name = "Bucket"
		}
	} else if in.Template != "" {
		t, ok := templateByKey(in.Template)
		if !ok {
			writeError(w, http.StatusUnprocessableEntity, "unknown template")
			return
		}
		ns.Kind, ns.Template, ns.Icon, ns.VolumeMount = "database", t.Key, t.Icon, t.MountPath
		if ns.Name == "" {
			ns.Name = t.Name
		}
		cfg, vars, err := s.instantiate(t, in.Version, model.Slugify(ns.Name), "")
		if err != nil {
			s.fail(w, err)
			return
		}
		ns.Config, ns.Variables = cfg, vars
	} else {
		if in.Source != nil {
			ns.Config.Source = *in.Source
			ns.Config.Source.AutoDeploy = in.Source.FromRepo()
		}
		if ns.Config.Source.Type == model.SourceCode {
			if err := s.newFunctionSource(r.Context(), &ns.Config.Source, in.Files, in.Starter); err != nil {
				s.fail(w, err)
				return
			}
			if in.Starter != "cron" && in.CronSchedule == "" && ns.Config.Source.Mode != model.FunctionModeWorker {
				// A new function that answers requests is serverless: none of it runs until called
				// (ADR 0067).
				ns.Config.Deploy.Scale = &model.ScaleConfig{}
			}
			if rt, _ := functionRuntime(ns.Config.Source.Runtime); in.Starter == "cron" && len(in.Files) == 0 {
				for _, st := range rt.Starters {
					if st.Key == "cron" {
						ns.Config.Deploy.CronSchedule = st.Cron
					}
				}
			}
		}
		if in.StartCommand != "" {
			ns.Config.Deploy.StartCommand = in.StartCommand
		}
		if in.CronSchedule != "" {
			ns.Config.Deploy.CronSchedule = in.CronSchedule
		}
		if ns.Name == "" {
			ns.Name = defaultServiceName(ns.Config.Source)
		}
	}
	if err := ns.Config.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if ns.Config.Source.Type == model.SourceImage && othersBuiltImage(ns.Config.Source.Image, uuid.Nil) {
		writeError(w, http.StatusUnprocessableEntity, errOthersImage.Error())
		return
	}
	if ns.Name, err = givenName(ns.Name, serviceNameMax); err != nil {
		s.fail(w, err)
		return
	}
	if strings.TrimSpace(in.Name) != "" { // a name nobody chose is made free instead
		if err := s.serviceNameFree(r.Context(), p.ID, uuid.Nil, ns.Name); err != nil {
			s.fail(w, err)
			return
		}
	}
	if in.NodeID != nil {
		if _, err := s.chosenNode(r, *in.NodeID); err != nil {
			s.fail(w, err)
			return
		}
	}
	sv, err := s.store.CreateService(r.Context(), ns)
	if err != nil {
		s.fail(w, err)
		return
	}
	if in.NodeID != nil {
		if err := s.placeOn(r.Context(), p.ID, sv.ID, *in.NodeID); err != nil {
			s.fail(w, err)
			return
		}
	}
	if ns.Config.Source.FromRepo() {
		s.kickGitHooks() // a newly followed repository's webhook (ADR 0044)
	}
	if ns.Template != "" && ns.Template != bucketTemplate && model.Slugify(ns.Name) != sv.Slug {
		// The slug was made unique; regenerate references to the right slug.
		envs, _ := s.store.ListEnvironments(r.Context(), p.ID)
		t, _ := templateByKey(ns.Template)
		for _, e := range envs {
			vars := t.variables(sv.Slug)
			cur, _ := s.store.ListVariables(r.Context(), e.ID, &sv.ID, false)
			for _, v := range cur {
				if strings.Contains(vars[v.Key], "${{") {
					continue
				}
				if _, ok := vars[v.Key]; ok {
					vars[v.Key] = v.Value // keep generated secrets
				}
			}
			_ = s.store.UpsertVariables(r.Context(), p.ID, e.ID, &sv.ID, vars, nil)
		}
	}
	s.audit(r, &p.ID, "service.create", "service", &sv.ID, map[string]string{"name": sv.Name, "template": ns.Template})
	s.announceService(r.Context())

	if in.Deploy || ns.Template != "" {
		envs, _ := s.store.ListEnvironments(r.Context(), p.ID)
		for _, e := range envs {
			if _, err := s.enqueueDeployment(r.Context(), sv.ID, e.ID, "create", askedBy(r.Context())); err != nil {
				s.log.Warn("initial deploy", "err", err)
			}
		}
	}
	writeJSON(w, http.StatusCreated, sv)
}

// announceService pushes every node its desired state right after a service is created, before
// anything deploys it: each node where the environment has a network then holds the service's
// address, and its name resolves from the moment it exists (ADR 0028). A deployment pushes only to
// the node that runs it, so without this the other nodes learned of the service from that node's
// next status report (every 5 s, once its container runs) or the periodic push (every 15 s), and an
// app there that looked the name up first was told "no such host", which caching resolvers keep.
// It comes before the deployment is queued, so this push never races the deployer's own.
func (s *Server) announceService(ctx context.Context) {
	s.hub.PushAll(ctx)
}

func defaultServiceName(src model.SourceConfig) string {
	switch src.Type {
	case model.SourceRepo:
		parts := strings.Split(strings.TrimSuffix(strings.TrimSuffix(src.Repo, "/"), ".git"), "/")
		return parts[len(parts)-1]
	case model.SourceImage:
		name := src.Image
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if i := strings.IndexAny(name, ":@"); i >= 0 {
			name = name[:i]
		}
		return name
	case model.SourceCode:
		return "function"
	case model.SourceHTTP:
		return "request"
	}
	return "service"
}

func (s *Server) getService(w http.ResponseWriter, r *http.Request) {
	sv, _, err := s.serviceCtx(r, routeAccess(r), false)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sv)
}

// updateServiceRequest changes what it carries: an empty name keeps the current one.
type updateServiceRequest struct {
	serviceParams
	Name    string   `json:"name,omitempty"`
	Icon    *string  `json:"icon,omitempty" description:"A logo's or a template's icon. Empty goes back to the logo of what the service runs."`
	CanvasX *float64 `json:"canvasX,omitempty"`
	CanvasY *float64 `json:"canvasY,omitempty"`
}

func (s *Server) updateService(w http.ResponseWriter, r *http.Request) {
	sv, _, err := s.serviceCtx(r, routeAccess(r), false)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in updateServiceRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name != "" {
		if in.Name, err = givenName(in.Name, serviceNameMax); err == nil {
			err = s.serviceNameFree(r.Context(), sv.ProjectID, sv.ID, in.Name)
		}
		if err != nil {
			s.fail(w, err)
			return
		}
	}
	if err := s.store.UpdateService(r.Context(), sv.ID, in.Name, in.Icon, in.CanvasX, in.CanvasY); err != nil {
		s.fail(w, err)
		return
	}
	was := sv.Name
	sv, _ = s.store.GetService(r.Context(), sv.ID)
	if in.Name != "" {
		s.audit(r, &sv.ProjectID, "service.update", "service", &sv.ID, struct {
			updateServiceRequest
			Was *string `json:"was,omitempty"`
		}{in, formerName(was, sv.Name)})
	}
	writeJSON(w, http.StatusOK, sv)
}

// formerName is what something was called, when it is called something else now: a question about it
// says both for a day (ADR 0108).
func formerName(was, now string) *string {
	if was == now {
		return nil
	}
	return &was
}

type deleteServiceRequest struct {
	serviceParams
	ConfirmName string `json:"confirmName" description:"The service's name, typed to confirm."`
	// SkipFinalBackup deletes even when the database cannot be backed up first, as for a project.
	// Only sent after the person saw why the backup failed.
	SkipFinalBackup bool `json:"skipFinalBackup,omitempty" description:"Delete even when the database's final backup fails (409 final_backup_failed)."`
}

// ForceRequestBody tells the API document's reflector that this DELETE has a body (ADR 0046).
func (deleteServiceRequest) ForceRequestBody() {}

func (s *Server) deleteService(w http.ResponseWriter, r *http.Request) {
	sv, _, err := s.serviceCtx(r, routeAccess(r), false)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in deleteServiceRequest
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.ConfirmName != sv.Name {
		writeError(w, http.StatusUnprocessableEntity, "type the service name to confirm deletion")
		return
	}
	r = unhurried(r)
	if err := s.store.usedByOthers(r.Context(), `v.service_id=$1`, sv.ID); err != nil {
		s.fail(w, err) // before anything of it is backed up or deleted; SoftDeleteService looks again
		return
	}
	audit := map[string]string{"name": sv.Name}
	if engineOf(sv.Template) != "" && sv.StandbyOf == nil { // a standby is a copy: no final backup
		envs, _ := s.store.ListEnvironments(r.Context(), sv.ProjectID)
		for _, e := range envs {
			if _, err := s.store.ActiveDeployment(r.Context(), sv.ID, e.ID); err != nil {
				continue
			}
			if _, err := s.runBackup(r.Context(), sv.ID, e.ID, "pre-delete"); err != nil {
				if !in.SkipFinalBackup {
					writeJSON(w, http.StatusConflict, finalBackupFailed(err))
					return
				}
				audit["skippedFinalBackup"] = err.Error() // the other environments are still backed up
			}
		}
	}
	// Automatic takeover goes off with it (ADR 0033): the voters drop its registers.
	if regs, err := s.store.ActiveTakeovers(r.Context()); err == nil {
		for _, reg := range regs {
			if reg.ServiceID == sv.ID {
				_ = s.disableTakeover(r.Context(), reg)
			}
		}
	}
	// A database's standbys go with it, first, so nothing follows a database that is gone (ADR 0032).
	// They are copies: putting the database back does not bring them.
	if standbys, err := s.store.StandbysOf(r.Context(), sv.ID); err == nil {
		for _, sb := range standbys {
			if err := s.store.SoftDeleteService(r.Context(), sb.ID, nil); err != nil {
				s.fail(w, err)
				return
			}
			s.audit(r, &sv.ProjectID, "service.delete", "service", &sb.ID, map[string]string{"name": sb.Name, "with": sv.Name})
		}
	}
	if err := s.store.SoftDeleteService(r.Context(), sv.ID, s.newDeletion(r, deletedService, sv.ID, sv.Name, sv.ProjectID)); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "service.delete", "service", &sv.ID, audit)
	if sv.Kind == "bucket" {
		go s.reconcileBuckets(context.Background()) // revoke the keys now; the data goes once it can no longer be put back
	}
	s.hub.PushAll(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	inst, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set(settingsHeader, configTag(inst.Config))
	writeJSON(w, http.StatusOK, inst.Config)
}

// settingsHeader names one state of a service's settings. Who saves all of them sends it back, and does
// not undo what somebody else changed in between. Not an ETag: a proxy that compresses rewrites those.
const settingsHeader = "X-Servera-Settings"

func configTag(cfg model.ServiceConfig) string {
	raw, _ := json.Marshal(cfg)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func stale(r *http.Request, cfg model.ServiceConfig) bool {
	tag := r.Header.Get(settingsHeader)
	return tag != "" && tag != configTag(cfg)
}

// errStale is a change made from settings that are not the current ones any more (412).
var errStale = errors.New("somebody changed this in the meantime: read it again")

type putConfigRequest struct {
	serviceEnvParams
	model.ServiceConfig
}

func (s *Server) putConfig(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in putConfigRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	cfg := in.ServiceConfig
	if err := cfg.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	cur, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// An app that does not know the arguments does not send them: that does not remove them, an empty
	// list does. A start command takes their place for good.
	if cfg.Deploy.StartArgs == nil {
		cfg.Deploy.StartArgs = cur.Config.Deploy.StartArgs
	}
	cfg.Deploy.StartArgs = cfg.Deploy.Args()
	// An app from before the check of new versions does not send its switch (ADR 0105): that does not
	// turn it on again.
	if cfg.Deploy.PageCheck == nil && !cur.Config.Deploy.ChecksPages() {
		cfg.Deploy.PageCheck = cur.Config.Deploy.PageCheck
	}
	cfg.Source.DropFormer()
	if err := cur.Config.GivesReservedName(cfg); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.mayConfigure(r, sv, env.ID, cur.Config, cfg); err != nil {
		s.fail(w, err)
		return
	}
	// The pooler is read as saved (ADR 0062): a change to it is pushed now, not deployed.
	pooling := cfg.Database.PoolOn() != cur.Config.Database.PoolOn() || cfg.Database.PoolSize() != cur.Config.Database.PoolSize()
	if cfg.Database.PoolOn() && (engineOf(sv.Template) != "postgres" || sv.StandbyOf != nil) {
		writeError(w, http.StatusUnprocessableEntity, "connection pooling is for Postgres databases")
		return
	}
	if _, err := s.store.ChangeInstanceConfig(r.Context(), sv.ID, env.ID, func(now *model.ServiceConfig) error {
		if stale(r, *now) {
			return errStale
		}
		*now = cfg
		return nil
	}); err != nil {
		s.fail(w, err)
		return
	}
	if pooling {
		s.hub.PushAll(r.Context())
	}
	if cfg.Source.FromRepo() || cur.Config.Source.FromRepo() {
		s.kickGitHooks() // a repository followed or not any more: its webhook (ADR 0044)
	}
	// The environment is recorded so the review of changes can say who made each one (ADR 0056).
	s.audit(r, &sv.ProjectID, "service.config.update", "service", &sv.ID, map[string]any{"environment": env.ID, "config": cfg})
	writeJSON(w, http.StatusOK, cfg)
}

// ---- variables ------------------------------------------------------------------------

var varKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type variablesPatch struct {
	Set    map[string]string `json:"set,omitempty"`
	Remove []string          `json:"remove,omitempty"`
	// Seal seals variables (ADR 0051): set in this patch or already there. It cannot be undone.
	Seal []string `json:"seal,omitempty" description:"Keys to seal, set in this patch or already set: deployments get their values, the API never returns them again. Sealing cannot be undone."`
}

func (p variablesPatch) validate() error {
	for _, k := range p.Seal {
		if !varKeyRe.MatchString(k) || len(k) > 256 {
			return validationError{fmt.Errorf("invalid variable name %q", k)}
		}
		if slices.Contains(p.Remove, k) {
			return validationError{fmt.Errorf("%s is both removed and sealed", k)}
		}
	}
	for k, v := range p.Set {
		if !varKeyRe.MatchString(k) || len(k) > 256 {
			return validationError{fmt.Errorf("invalid variable name %q", k)}
		}
		if len(v) > 64*1024 {
			return validationError{fmt.Errorf("variable %s is larger than 64 KiB", k)}
		}
	}
	return nil
}

type serviceVariables struct {
	Variables []Variable        `json:"variables" nullable:"false"`
	Resolved  map[string]string `json:"resolved" nullable:"false" description:"Final values, without the ones in sealed."`
	// Sealed are the names left out of Resolved: sealed variables, and those whose references
	// reach one (ADR 0051).
	Sealed   []string `json:"sealed" nullable:"false" description:"Names whose resolved value is not returned: sealed variables, and variables that reference one."`
	Warnings []string `json:"warnings" nullable:"false"`
	Provided []string `json:"provided" nullable:"false" description:"Names of the variables Servera provides."`
	Public   []string `json:"public" nullable:"false" description:"Names somebody said are meant to be public (public-variables)."`
	// Port is what "Automatic" came to: the image's own port, PORT, or 8080.
	Port int `json:"port,omitempty" description:"The port the running deployment is asked on, where none is set."`
	// Extensions are the variables that extensions added (ADR 0129): in none of the lists above.
	Extensions []serviceExtensionVariable `json:"extensions" nullable:"false" description:"Variables that extensions added, without their values. The service gets them with its next deployment; they are no change that waits for one."`
}

func (s *Server) getVariables(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	vars, err := s.store.ListVariables(r.Context(), env.ID, &sv.ID, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	resolve, err := s.envResolverSealed(r.Context(), sv.ProjectID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	resolved, warnings, hidden := resolve(sv.ID, nil)
	if warnings == nil {
		warnings = []string{}
	}
	added, err := s.extensionVariablesOf(r.Context(), sv, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, v := range added {
		delete(resolved, v.Key)
		delete(hidden, v.Key)
	}
	sealed := []string{}
	for k := range hidden {
		delete(resolved, k)
		sealed = append(sealed, k)
	}
	slices.Sort(sealed)
	// What Servera provides (SERVERA_*, Railway's names for imported apps, PORT, a bucket's
	// credentials): everything resolved that is neither the service's nor a shared variable.
	own := map[string]bool{}
	for _, v := range vars {
		own[v.Key] = true
	}
	if shared, err := s.store.ListVariables(r.Context(), env.ID, nil, false); err == nil {
		for _, v := range shared {
			own[v.Key] = true
		}
	}
	provided := []string{}
	for k := range resolved {
		if !own[k] {
			provided = append(provided, k)
		}
	}
	slices.Sort(provided)
	public, err := s.store.PublicVariables(r.Context(), sv.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	port := 0
	if dep, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID); err == nil && sv.Kind == "app" && dep.Config.Networking.Port == 0 {
		if ran, err := s.store.DeploymentEnv(r.Context(), dep.ID); err == nil {
			port = servicePort(0, ran)
		}
	}
	writeJSON(w, http.StatusOK, serviceVariables{Variables: withoutSealedValues(vars), Resolved: resolved, Sealed: sealed, Warnings: warnings, Provided: provided, Public: public, Port: port, Extensions: added})
}

type patchVariablesRequest struct {
	serviceEnvParams
	variablesPatch
}

func (s *Server) patchVariables(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in patchVariablesRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if err := in.validate(); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.UpsertVariablesSealing(r.Context(), sv.ProjectID, env.ID, &sv.ID, in.Set, in.Remove, in.Seal); err != nil {
		s.fail(w, err)
		return
	}
	keys := make([]string, 0, len(in.Set))
	for k := range in.Set {
		keys = append(keys, k)
	}
	s.audit(r, &sv.ProjectID, "variables.update", "service", &sv.ID, map[string]any{"environment": env.ID, "set": keys, "remove": in.Remove, "seal": in.Seal})
	w.WriteHeader(http.StatusNoContent)
}

type sharedVariables struct {
	Variables []Variable `json:"variables" nullable:"false"`
}

func (s *Server) getSharedVariables(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	envID, err := envQuery(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if e, err := s.store.GetEnvironment(r.Context(), envID); err != nil || e.ProjectID != p.ID {
		s.fail(w, ErrNotFound)
		return
	}
	vars, err := s.store.ListVariables(r.Context(), envID, nil, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sharedVariables{Variables: withoutSealedValues(vars)})
}

type patchSharedVariablesRequest struct {
	projectEnvParams
	variablesPatch
}

func (s *Server) patchSharedVariables(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	envID, err := envQuery(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if e, err := s.store.GetEnvironment(r.Context(), envID); err != nil || e.ProjectID != p.ID {
		s.fail(w, ErrNotFound)
		return
	}
	var in patchSharedVariablesRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if err := in.validate(); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.UpsertVariablesSealing(r.Context(), p.ID, envID, nil, in.Set, in.Remove, in.Seal); err != nil {
		s.fail(w, err)
		return
	}
	keys := make([]string, 0, len(in.Set))
	for k := range in.Set {
		keys = append(keys, k)
	}
	s.audit(r, &p.ID, "shared_variables.update", "environment", &envID, map[string]any{"set": keys, "remove": in.Remove, "seal": in.Seal})
	w.WriteHeader(http.StatusNoContent)
}

// ---- deployments ----------------------------------------------------------------------

// mayDeploy refuses a deployment of a service whose data is on its way: it would start without it. Whoever
// changes something before its deployment asks first; createDeployment asks for every one.
func (s *Server) mayDeploy(ctx context.Context, sv Service, envID uuid.UUID, trigger string) error {
	// Its data goes to another server (ADR 0090): a deployment now would start it on the old one.
	if _, err := s.store.MovingDeployment(ctx, sv.ID, envID); err == nil {
		return conflictError{errors.New("it is moving to another server: deploy it once the move is done")}
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	// It would start empty, and write into what is being brought.
	if sv.RestoringTo != nil && trigger != "restore" {
		return errDataComing
	}
	return nil
}

// createDeployment queues a deployment somebody or something asked for; every way to one ends here, so
// that what holds for a plain deploy holds for all. Only what Servera does to keep a service running
// (runElsewhere, restorePrevious, a standby) and a move's own deployment are made without it.
func (s *Server) createDeployment(ctx context.Context, d *Deployment) error {
	sv, err := s.store.GetService(ctx, d.ServiceID)
	if err != nil {
		return err
	}
	if err := s.mayDeploy(ctx, sv, d.EnvironmentID, d.Trigger); err != nil {
		return err
	}
	if err := s.store.CreateDeployment(ctx, d); err != nil {
		return err
	}
	// A Postgres deployment runs with the start libraries its declared extensions need (ADR 0027);
	// the person's settings stay what pending changes compare with.
	eff := effectiveConfig(sv, d.Config)
	if eff.Deploy.StartCommand == d.Config.Deploy.StartCommand {
		return nil
	}
	d.Config = eff
	return s.store.SetDeploymentConfig(ctx, d.ID, eff)
}

// enqueueDeployment freezes the current config and queues a deployment.
func (s *Server) enqueueDeployment(ctx context.Context, serviceID, envID uuid.UUID, trigger string, by *uuid.UUID) (Deployment, error) {
	return s.enqueueDeploymentOf(ctx, serviceID, envID, trigger, by, "", nil)
}

// enqueueDeploymentOf is enqueueDeployment for one commit of the service's repository, or for a
// deployment of a change set (ADR 0056): the set is part of it from the start, so the deployer sees
// which apps were deployed together.
func (s *Server) enqueueDeploymentOf(ctx context.Context, serviceID, envID uuid.UUID, trigger string, by *uuid.UUID, commit string, cs *ChangeSet) (Deployment, error) {
	inst, err := s.store.GetInstance(ctx, serviceID, envID)
	if err != nil {
		return Deployment{}, err
	}
	sv, err := s.store.GetService(ctx, serviceID)
	if err != nil {
		return Deployment{}, err
	}
	if err := s.mayDeploy(ctx, sv, envID, trigger); err != nil { // says more than that it has no source yet
		return Deployment{}, err
	}
	d := Deployment{ServiceID: serviceID, EnvironmentID: envID, Trigger: trigger, TriggeredBy: by, Config: inst.Config, NodeID: inst.NodeID}
	if cs != nil {
		d.ChangeSetID, d.ChangeMessage = &cs.ID, cs.Message
	}
	if d.Source, err = s.sourceToDeploy(ctx, serviceID, envID, inst.Config, commit); err != nil {
		return Deployment{}, err
	}
	if err := s.createDeployment(ctx, &d); err != nil {
		return d, err
	}
	s.deployer.kick()
	return d, nil
}

// sourceToDeploy is what a new deployment of a service's settings builds from, where the settings
// alone do not say it: a fork's approved commit, or the last upload of a service without a
// connected source; and what a function's files change. Empty when they do. commit asks for one commit
// of the service's repository.
func (s *Server) sourceToDeploy(ctx context.Context, serviceID, envID uuid.UUID, cfg model.ServiceConfig, commit string) (DeploymentSource, error) {
	if commit != "" && !cfg.Source.FromRepo() {
		return DeploymentSource{}, validationError{errors.New("the service is not connected to a repository")}
	}
	// A fork's preview builds only the commit a project admin approved, whoever presses Deploy
	// (ADR 0059): the change request's ref may be anything since, and so may a commit that is named.
	sha, err := s.store.ApprovedCommit(ctx, envID)
	if err != nil {
		return DeploymentSource{}, err
	}
	if cfg.Source.FromRepo() && (isChangeRef(cfg.Source.Branch) || sha != "" && commit != "") {
		if sha == "" {
			return DeploymentSource{}, validationError{errors.New("this preview is of a pull request from a fork: run its commit in the project's settings, under Environments")}
		}
		if !strings.HasPrefix(sha, strings.ToLower(commit)) {
			return DeploymentSource{}, conflictError{fmt.Errorf("this preview is of a pull request from a fork, and only its commit %.7s was approved: run another one in the project's settings, under Environments", sha)}
		}
		return DeploymentSource{Repo: cfg.Source.Repo, Branch: cfg.Source.Branch, Commit: sha}, nil
	}
	if commit != "" {
		return DeploymentSource{Repo: cfg.Source.Repo, Branch: cfg.Source.Branch, Commit: commit}, nil
	}
	if cfg.Source.Bundle != "" {
		return DeploymentSource{Message: s.codeMessage(ctx, serviceID, envID, cfg.Source.Bundle)}, nil
	}
	if cfg.Source.Type != "" {
		return DeploymentSource{}, nil
	}
	if sv, err := s.store.GetService(ctx, serviceID); err == nil && sv.Kind == "bucket" {
		return DeploymentSource{}, nil // nothing to build: deploying creates the environment's bucket
	}
	// A service deployed with `servera up` has no configured source: deploy its latest upload again
	// with the current configuration.
	deps, _ := s.store.ListDeployments(ctx, serviceID, envID, 20)
	for _, old := range deps {
		if old.Source.Upload != "" {
			return DeploymentSource{Upload: old.Source.Upload, UploadSHA256: old.Source.UploadSHA256, Folder: old.Source.Folder, Message: old.Source.Message}, nil
		}
	}
	return DeploymentSource{}, validationError{errors.New("connect a repository or an image, or upload code with `servera up`, before deploying")}
}

type deployRequest struct {
	serviceEnvParams
	Commit string `json:"commit,omitempty" pattern:"^[0-9a-fA-F]{7,40}$" description:"A commit of the service's repository to deploy, without pinning it. The body may be left out."`
}

var commitRe = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

func (s *Server) deploy(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in deployRequest
	if r.ContentLength > 0 {
		if err := decode(r, &in); err != nil {
			s.fail(w, err)
			return
		}
	}
	uid := principal(r.Context()).UserID
	if in.Commit != "" && !commitRe.MatchString(in.Commit) {
		writeError(w, http.StatusUnprocessableEntity, "commit must be a hexadecimal SHA")
		return
	}
	d, err := s.enqueueDeploymentOf(r.Context(), sv.ID, env.ID, "manual", &uid, in.Commit, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "deployment.create", "deployment", &d.ID, map[string]string{"commit": in.Commit})
	writeJSON(w, http.StatusCreated, d)
}

type listDeploymentsRequest struct {
	serviceEnvParams
	Limit  int        `query:"limit" json:"-" minimum:"1" maximum:"100" default:"30" description:"More than 100 gives 100, and 0 or less the default."`
	Before *uuid.UUID `query:"before" json:"-" description:"Only deployments older than this one, for the next page."`
}

func (s *Server) listDeployments(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	limit = listLimit(limit, 30, 100)
	var before *uuid.UUID
	if q := r.URL.Query().Get("before"); q != "" {
		id, err := uuid.Parse(q)
		if err != nil {
			s.fail(w, validationError{errors.New("before is not a deployment's id")})
			return
		}
		before = &id
	}
	deps, err := s.store.DeploymentsBefore(r.Context(), sv.ID, env.ID, before, limit+1)
	if err == nil {
		err = s.tellChanges(r.Context(), deps, s.authorizeProject(r, sv.ProjectID, string(accessMember)) == nil)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	deps = deps[:min(limit, len(deps))]
	for i := range deps {
		s.deployer.sayWhyQueued(&deps[i])
	}
	writeJSON(w, http.StatusOK, deps)
}

func (s *Server) deploymentFromURL(r *http.Request, min string) (Deployment, Service, error) {
	id, err := uuidParam(r, "deploymentID")
	if err != nil {
		return Deployment{}, Service{}, err
	}
	d, err := s.store.GetDeployment(r.Context(), id)
	if err != nil {
		return d, Service{}, err
	}
	sv, err := s.store.GetService(r.Context(), d.ServiceID)
	if err != nil {
		return d, sv, err
	}
	if err := s.authorizeProject(r, sv.ProjectID, min); err != nil {
		return d, sv, err
	}
	// A deployment of a deleted environment is history: it can be read, not acted on.
	if r.Method != http.MethodGet {
		if _, err := s.store.GetEnvironment(r.Context(), d.EnvironmentID); err != nil {
			return d, sv, err
		}
	}
	return d, sv, nil
}

type deploymentDetail struct {
	Deployment Deployment `json:"deployment"`
	// Replicas are its containers as their nodes report them; null when none reports.
	Replicas []protocol.WorkloadStatus `json:"replicas"`
}

func (s *Server) getDeployment(w http.ResponseWriter, r *http.Request) {
	d, sv, err := s.deploymentFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	// Further back than the one before it, for the variables: one cancelled before it began has none.
	if older, err := s.store.DeploymentsBefore(r.Context(), d.ServiceID, d.EnvironmentID, &d.ID, 5); err == nil && len(older) > 0 {
		deps := append([]Deployment{d}, older...)
		if s.tellChanges(r.Context(), deps, s.authorizeProject(r, sv.ProjectID, string(accessMember)) == nil) == nil {
			d = deps[0]
		}
	}
	s.deployer.sayWhyQueued(&d)
	writeJSON(w, http.StatusOK, deploymentDetail{Deployment: d, Replicas: s.hub.WorkloadStatuses(d.ID)})
}

type redeployRequest struct {
	deploymentParams
	Rollback  bool `query:"rollback" json:"-" description:"Put the old deployment back whole: its settings, and an app's own variables, become the saved ones again. Without it the current ones apply."`
	Unchecked bool `query:"unchecked" json:"-" description:"Deploy anyway: this deployment's own image and settings, without opening its pages first."`
}

// redeploy deploys the exact same commit/image and config again (also used for rollback).
func (s *Server) redeploy(w http.ResponseWriter, r *http.Request) {
	old, sv, err := s.deploymentFromURL(r, routeAccess(r))
	if err == nil {
		err = s.mayDeploy(r.Context(), sv, old.EnvironmentID, "redeploy") // before a rollback changes the settings
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	uid := principal(r.Context()).UserID
	d := Deployment{ServiceID: old.ServiceID, EnvironmentID: old.EnvironmentID, Trigger: "redeploy", TriggeredBy: &uid,
		Config: old.Config, Source: repeatSource(old)}
	if r.URL.Query().Get("rollback") == "true" {
		// A rollback restores the old deployment exactly. What it takes back is taken back in the
		// settings too: left there, the next deploy would bring it again.
		if err := s.putBackDeployment(r, sv, old); err != nil {
			s.fail(w, err)
			return
		}
		d.Trigger, d.Source.PutBack = "rollback", old.ID.String()
		if old.LiveAt != nil {
			d.Check = withoutVisit(old, putBackWhy)
		}
	} else if inst, err := s.store.GetInstance(r.Context(), old.ServiceID, old.EnvironmentID); err == nil {
		// A redeploy keeps the code of the old deployment but applies the current settings
		// (replicas, start command, healthcheck…); variables are always resolved fresh.
		cfg, err := repeatConfig(old, inst.Config)
		if err != nil {
			s.fail(w, err)
			return
		}
		d.Config, d.NodeID = cfg, inst.NodeID
	}
	audit := map[string]any{"from": old.ID.String()}
	unchecked := r.URL.Query().Get("unchecked") == "true"
	if unchecked {
		// Deploy Anyway (ADR 0105): what was held back goes live as it was, its image and its settings.
		if d.Trigger != "rollback" {
			newer, err := s.store.NewerDeployment(r.Context(), old)
			if err != nil {
				s.fail(w, err)
				return
			}
			if newer {
				writeError(w, http.StatusConflict, "a newer deployment of this service is live or on its way: roll back to this one instead")
				return
			}
		}
		d.Config, d.Source = old.Config, sameImageSource(old)
		d.Check = withoutVisit(old, uncheckedWhy)
		audit["unchecked"] = true
	}
	if err := s.createDeployment(r.Context(), &d); err != nil {
		s.fail(w, err)
		return
	}
	if unchecked || d.Trigger == "rollback" {
		if err := s.store.SetDeploymentSettings(r.Context(), d.ID, old.Settings); err != nil {
			s.fail(w, err)
			return
		}
	}
	s.deployer.kick()
	s.audit(r, &sv.ProjectID, "deployment."+d.Trigger, "deployment", &d.ID, audit)
	writeJSON(w, http.StatusCreated, d)
}

func (s *Server) cancelDeployment(w http.ResponseWriter, r *http.Request) {
	d, sv, err := s.deploymentFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	switch {
	case d.Status == StatusWaiting || slices.Contains(inProgressStatuses(), d.Status):
		_ = s.store.SetDeploymentStatus(r.Context(), d.ID, StatusCancelled, "cancelled by user")
		s.deployer.cancel(d.ID)
		s.reportStatus(d, "cancelled", "Cancelled")
		s.hub.PushAll(r.Context())
	case slices.Contains(currentStatuses(), d.Status):
		// Stop the running deployment (the service goes offline).
		_ = s.store.SetDeploymentStatus(r.Context(), d.ID, StatusRemoved, "stopped by user")
		s.hub.PushAll(r.Context())
		s.emitDeployment(d, EventDeploymentRemoved, "stopped by user")
	default:
		writeError(w, http.StatusConflict, "deployment is not running")
		return
	}
	s.audit(r, &sv.ProjectID, "deployment.cancel", "deployment", &d.ID, nil)
	w.WriteHeader(http.StatusNoContent)
}

// deploymentLogs streams build and deploy logs as server-sent events until the
// deployment reaches a final state.
func (s *Server) deploymentLogs(w http.ResponseWriter, r *http.Request) {
	d, sv, err := s.deploymentFromURL(r, "viewer")
	if err != nil {
		s.fail(w, err)
		return
	}
	if r.URL.Query().Get("format") == "json" {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		lines, err := s.store.DeploymentLogs(r.Context(), d.ID, after, 5000)
		if err != nil {
			s.fail(w, err)
			return
		}
		if lines == nil {
			lines = []LogLine{}
		}
		cur, _ := s.store.GetDeployment(r.Context(), d.ID)
		s.deployer.sayWhyQueued(&cur)
		writeJSON(w, http.StatusOK, map[string]any{"deployment": cur, "lines": lines})
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	r, stop := s.whileAllowed(r, &sv.ProjectID, "viewer")
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	var after int64
	for {
		lines, err := s.store.DeploymentLogs(r.Context(), d.ID, after, 1000)
		if err != nil {
			return
		}
		if len(lines) > 0 {
			raw, _ := json.Marshal(lines)
			fmt.Fprintf(w, "event: logs\ndata: %s\n\n", raw)
			after = lines[len(lines)-1].Seq
		}
		cur, err := s.store.GetDeployment(r.Context(), d.ID)
		if err != nil {
			return
		}
		s.deployer.sayWhyQueued(&cur)
		raw, _ := json.Marshal(cur)
		fmt.Fprintf(w, "event: deployment\ndata: %s\n\n", raw)
		fl.Flush()
		final := cur.Status != StatusWaiting && !slices.Contains(inProgressStatuses(), cur.Status)
		if final && len(lines) == 0 {
			fmt.Fprint(w, "event: end\ndata: {}\n\n")
			fl.Flush()
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(700 * time.Millisecond):
		}
	}
}

// runtimeLogs streams the running containers' logs of a service as server-sent events.
// ---- domains --------------------------------------------------------------------------

var hostnameRe = regexp.MustCompile(`^(?i)([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

func (s *Server) listDomains(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	ds, err := s.store.ListDomains(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	ds = s.withRecords(r.Context(), ds)
	s.withCloudflareZones(r.Context(), ds)
	writeJSON(w, http.StatusOK, ds)
}

type createDomainRequest struct {
	serviceEnvParams
	Hostname   string `json:"hostname,omitempty" description:"Leave empty for a Servera-generated hostname."`
	TargetPort *int   `json:"targetPort,omitempty" minimum:"1" maximum:"65535"`
}

// refusesDomain says why a service may not have a hostname, "" when it may. Every way to give a service
// one that a person chose asks here: a hostname leads visitors to the service, and one of Servera's own
// would lead them, and their sessions, away from it. generatedHost keeps clear of those itself.
func (s *Server) refusesDomain(host string, custom, admin bool) (status int, why string) {
	// A wildcard (ADR 0061) is "*." before a name with at least two labels of its own: *.example.com,
	// never *.com.
	if strings.HasPrefix(host, "*.") && (!custom || strings.Count(host, ".") < 2) {
		return http.StatusUnprocessableEntity, "a wildcard covers the names under a domain of your own: *.example.com"
	}
	if !hostnameRe.MatchString(strings.TrimPrefix(host, "*.")) {
		return http.StatusUnprocessableEntity, "invalid hostname"
	}
	// Every domain has a name of its own under .localhost then, the dashboard and the storage
	// gateway too: one chosen here could take theirs, and with it a session or an upload (ADR 0099).
	if s.localToo() && strings.HasSuffix(host, ".localhost") {
		return http.StatusUnprocessableEntity, "names under .localhost are given by Servera in this installation"
	}
	n := s.names()
	if host == n.Panel || host == n.PrevPanel || host == n.StagedPanel || host == n.CheckHost {
		return http.StatusConflict, "this hostname is used by the Servera dashboard"
	}
	// Names under the installation's own domain are Servera's to hand out: a member of one workspace
	// must not take the name another's service will be given, or one that looks official (ADR 0042).
	// The administrator may still choose one. During a move the old and the new apps domain count
	// too (ADR 0095).
	if custom && !admin {
		for _, base := range n.appBases() {
			if strings.HasSuffix(host, "."+base) {
				return http.StatusUnprocessableEntity, "names under " + base + " are given out by Servera; use a domain of your own"
			}
		}
	}
	if n.reserved(host) {
		// The storage gateway's or the TCP proxies' host: a service holding it would receive their traffic.
		return http.StatusConflict, "this hostname is used by Servera itself"
	}
	return 0, ""
}

func (s *Server) createDomain(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in createDomainRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	kind := "custom"
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(in.Hostname), "."))
	if host == "" {
		// <service>-<project>, -<env> outside production; <project> alone for a service named as it.
		kind = "generated"
		p, _ := s.store.GetProject(r.Context(), sv.ProjectID)
		host = s.generatedHost(r.Context(), sv, p, *env, env.Slug == "production")
		// The service may have one already: its first deployment that answers gets one on its own.
		// Asking again gives that one, not an error, nor a second one after the project's name changed.
		if ds, err := s.store.ListDomains(r.Context(), sv.ID, env.ID); err == nil {
			for _, d := range ds {
				if d.Kind == "generated" && strings.HasSuffix(strings.ToLower(d.Hostname), "."+s.baseDomain()) {
					writeJSON(w, http.StatusOK, s.withLocalHost(d))
					return
				}
			}
		}
	}
	if status, why := s.refusesDomain(host, kind == "custom", s.isInstanceAdmin(r)); why != "" {
		writeError(w, status, why)
		return
	}
	if in.TargetPort != nil && (*in.TargetPort < 1 || *in.TargetPort > 65535) {
		writeError(w, http.StatusUnprocessableEntity, "targetPort must be between 1 and 65535")
		return
	}
	d, err := s.store.CreateDomain(r.Context(), sv.ID, env.ID, host, kind, in.TargetPort)
	if errors.Is(err, ErrConflict) {
		if has, _ := s.store.ListDomains(r.Context(), sv.ID, env.ID); slices.ContainsFunc(has, func(d Domain) bool { return strings.EqualFold(d.Hostname, host) }) {
			writeError(w, http.StatusConflict, "This service has it already.")
			return
		}
		if !s.store.HostnameTakenByOther(r.Context(), host, sv.ID) {
			writeError(w, http.StatusConflict, "This service has it already, in another environment.")
			return
		}
		writeError(w, http.StatusConflict, "Another service has it already.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "domain.create", "domain", &d.ID, map[string]string{"hostname": host})
	s.hub.PushAll(r.Context())
	// Check it now rather than at the next background run; the answer arrives with the next fetch.
	go func(d Domain) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
		defer cancel()
		_, _ = s.checkDomain(ctx, d)
	}(d)
	writeJSON(w, http.StatusCreated, s.withLocalHost(d))
}

func (s *Server) deleteDomain(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "domainID")
	if err != nil {
		s.fail(w, err)
		return
	}
	d, err := s.store.GetDomain(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	sv, err := s.store.GetService(r.Context(), d.ServiceID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.authorizeProject(r, sv.ProjectID, routeAccess(r)); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteDomain(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "domain.delete", "domain", &d.ID, map[string]any{"hostname": d.Hostname, "service": d.ServiceID, "environment": d.EnvironmentID, "protected": d.Protected})
	s.hub.PushAll(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// ---- volumes & backups ----------------------------------------------------------------

func (s *Server) listVolumes(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	vols, err := s.store.ServiceVolumes(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, vols)
}

type createVolumeRequest struct {
	serviceEnvParams
	MountPath string     `json:"mountPath" description:"An absolute path within the container."`
	VolumeID  *uuid.UUID `json:"volumeId,omitempty" description:"A volume of another app in the environment, to use it together with that app. Without it the service gets a new volume."`
}

func (s *Server) createVolume(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in createVolumeRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if err := mountable(in.MountPath); err != nil {
		s.fail(w, err)
		return
	}
	if in.VolumeID != nil {
		s.attachVolume(w, r, sv, env.ID, *in.VolumeID, in.MountPath)
		return
	}
	existing, err := s.store.ServiceVolumes(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if slices.ContainsFunc(existing, func(v Volume) bool { return v.ownedBy(sv.ID) }) {
		writeError(w, http.StatusConflict, "the service already has a volume")
		return
	}
	if err := freeFolder(in.MountPath, sv, existing); err != nil {
		s.fail(w, err)
		return
	}
	v, err := s.store.CreateVolume(r.Context(), sv.ProjectID, env.ID, sv.ID, sv.Slug+"-volume", in.MountPath)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.enableVolumeBackups(r.Context(), sv, env.ID)
	s.audit(r, &sv.ProjectID, "volume.create", "volume", &v.ID, in)
	writeJSON(w, http.StatusCreated, v)
}

// attachVolume gives a service a volume that another one has (ADR 0138). It mounts it from its next deployment
// on, as it does a new one.
func (s *Server) attachVolume(w http.ResponseWriter, r *http.Request, sv Service, envID, volume uuid.UUID, at string) {
	vols, err := s.store.ListVolumes(r.Context(), envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	i := slices.IndexFunc(vols, func(v Volume) bool { return v.ID == volume })
	if i < 0 {
		s.fail(w, ErrNotFound)
		return
	}
	v := vols[i]
	v.MountPath = at
	if err := s.mayShare(r.Context(), v, sv, envID); err != nil {
		s.fail(w, err)
		return
	}
	if v, err = s.store.AttachVolume(r.Context(), v.ID, sv.ID, at); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "volume.attach", "volume", &v.ID, sharedWith(v, sv))
	writeJSON(w, http.StatusCreated, v)
}

// sharedWith is what the activity says of a volume that was shared with a service, or taken away from it.
func sharedWith(v Volume, sv Service) map[string]string {
	return map[string]string{"name": v.Name, "mountPath": v.MountPath, "service": sv.ID.String(), "serviceName": sv.Name, "environment": v.EnvironmentID.String()}
}

func (s *Server) listBackups(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	bs, err := s.store.ListBackups(r.Context(), sv.ID, env.ID)
	if err == nil {
		err = s.store.withVolumes(r.Context(), sv.ID, env.ID, bs)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, bs)
}

type serviceWaitParams struct {
	serviceEnvParams
	Wait bool `query:"wait" json:"-" description:"Set to true to wait for the result instead of starting background work."`
}

type pendingResponse struct {
	Status string `json:"status" enum:"pending"`
}

type startedBackupResponse struct {
	Status  string      `json:"status" enum:"pending"`
	Backups []uuid.UUID `json:"backups" nullable:"false" description:"The backups being made: one, or one for each volume of an app. The service's list says how each goes."`
}

type createBackupParams struct {
	serviceWaitParams
	Volume *uuid.UUID `query:"volume" json:"-" description:"Of an app, only this volume. Without it every volume of the app is backed up, each into its own backup."`
}

func (s *Server) createBackup(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	// An app's volumes are backed up (ADR 0035), all or the one asked for.
	var only *uuid.UUID
	if engineOf(sv.Template) == "" {
		if v := r.URL.Query().Get("volume"); v != "" {
			id, err := uuid.Parse(v)
			if err != nil {
				s.fail(w, validationError{errors.New("this service has no such volume")})
				return
			}
			only = &id
		}
	}
	var sb *startedBackup
	if only != nil {
		sb, err = s.beginVolumeBackups(r.Context(), sv, env.ID, only, "manual")
	} else {
		sb, err = s.beginBackup(r.Context(), sv.ID, env.ID, "logical", "manual")
	}
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, &sv.ProjectID, "backup.create", "service", &sv.ID, nil)
	s.answerBackup(w, r, sv, sb)
}

type restoreParams struct {
	BackupID uuid.UUID `path:"backupID" json:"-"`
	Wait     bool      `query:"wait" json:"-" description:"Set to true to be answered when it has ended, which can take hours."`
}

type restoreStarted struct {
	Status        string    `json:"status" enum:"pending"`
	ServiceID     uuid.UUID `json:"serviceId"`
	EnvironmentID uuid.UUID `json:"environmentId"`
}

// startsRestore answers a restore once it is certain that it runs, unless wait=true asks for its end:
// a restore can take hours, and a proxy in between gives up on a request long before.
func (s *Server) startsRestore(w http.ResponseWriter, r *http.Request, serviceID, envID uuid.UUID, kind string, to *time.Time, do func(context.Context) error) bool {
	if r.URL.Query().Get("wait") == "true" {
		return false
	}
	finish, err := s.restores.begin(serviceID, envID, &RestoreState{Kind: kind, To: to})
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return true
	}
	ctx := context.WithoutCancel(r.Context())
	go func() {
		if err := finish(ctx, do); err != nil {
			s.log.Warn("restore failed", "service", serviceID, "err", err)
		}
	}()
	writeJSON(w, http.StatusAccepted, restoreStarted{Status: "pending", ServiceID: serviceID, EnvironmentID: envID})
	return true
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request) {
	b, sv, err := s.backupFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "backup.restore", "backup", &b.ID, nil)
	do := func(ctx context.Context) error { return s.restoreBackup(ctx, b) }
	if s.startsRestore(w, r, b.ServiceID, b.EnvironmentID, "backup", &b.CreatedAt, do) {
		return
	}
	if err := s.restores.run(r.Context(), b.ServiceID, b.EnvironmentID, "backup", &b.CreatedAt, do); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type importDataRequest struct {
	serviceEnvParams
	Wait      bool   `query:"wait" json:"-" description:"Set to true to be answered when it has ended, which can take hours."`
	SourceURL string `json:"sourceUrl" description:"Connection URL of the database to copy."`
}

// importData copies a whole database from an external URL into a database service,
// after taking a safety backup of the current contents.
func (s *Server) importData(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in importDataRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if sv.StandbyOf != nil {
		writeError(w, http.StatusUnprocessableEntity, "this is a standby, a copy of its database: import into the database")
		return
	}
	if sv.Database == nil || !sv.Database.ImportFromURL {
		writeError(w, http.StatusUnprocessableEntity, "data import is available for Postgres, MySQL, MariaDB, MongoDB and Redis services")
		return
	}
	if err := checkSourceURL(engineOf(sv.Template), in.SourceURL); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.audit(r, &sv.ProjectID, "database.import", "service", &sv.ID, nil) // the URL holds credentials: not logged
	var res *protocol.ImportDBResult
	do := func(ctx context.Context) (err error) {
		ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
		defer cancel()
		if res, err = s.copyDatabase(ctx, sv, env.ID, protocol.ImportDBRequest{SourceURL: in.SourceURL}); err == nil {
			s.restores.imported(sv.ID, env.ID, res)
		}
		return err
	}
	if s.startsRestore(w, r, sv.ID, env.ID, "import", nil, do) {
		return
	}
	if err := s.restores.run(r.Context(), sv.ID, env.ID, "import", nil, do); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// withoutSealedValues is what the API shows of variables: a sealed one's name, never its value
// (ADR 0051).
func withoutSealedValues(vars []Variable) []Variable {
	out := make([]Variable, len(vars))
	for i, v := range vars {
		if v.Sealed {
			v.Value = ""
		}
		out[i] = v
	}
	return out
}
