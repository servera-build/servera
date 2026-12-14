package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/internal/model"
	"github.com/tayfunerbilen/servera/internal/protocol"
	"github.com/tayfunerbilen/servera/scripts"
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
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, ErrConflict):
		writeError(w, http.StatusConflict, "already exists")
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, "you do not have permission for this action")
	case errors.Is(err, ErrNodeOffline):
		writeError(w, http.StatusServiceUnavailable, err.Error())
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
		var ce cfAPIError
		if errors.As(err, &ce) {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		s.log.Error("request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

type validationError struct{ error }

// conflictError is a request the current state does not allow; its message says why (409).
type conflictError struct{ error }

var errForbidden = errors.New("forbidden")

// errOthersImage: an image Servera built for another service (ADR 0042).
var errOthersImage = errors.New("this image was built by Servera for another service; deploy that service's source instead")

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return validationError{fmt.Errorf("invalid request body: %w", err)}
	}
	return nil
}

func chiParam(r *http.Request, name string) string { return chi.URLParam(r, name) }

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
	var ws *uuid.UUID
	if projectID != nil {
		if p, err := s.store.GetProject(r.Context(), *projectID); err == nil {
			ws = &p.WorkspaceID
		}
	} else if targetKind == "workspace" && targetID != nil {
		ws = targetID // a workspace's own events (members, invitations) are its members' (ADR 0043)
	}
	p := principal(r.Context())
	s.store.Audit(r.Context(), ws, &p.UserID, p.Kind, action, targetKind, targetID, data)
	if projectID == nil || ws != nil {
		s.publishChange(r.Context(), projectID, ws, targetKind, action, targetID)
	} else {
		// The project is gone (deleted): no workspace to scope the event to, so no ids in it.
		s.publishChange(r.Context(), nil, nil, targetKind, action, nil)
	}
}

// ---- routes ---------------------------------------------------------------------------

func (s *Server) routes() http.Handler {
	r := chi.NewRouter()
	r.Use(securityHeaders)
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.store.db.Ping(r.Context()); err != nil {
			writeError(w, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.cfg.Version})
	})
	r.Get("/api/agent/connect", s.hub.handleConnect)
	r.Post("/api/github/webhook", s.githubWebhook)
	r.Get("/api/agent/uploads/{uploadID}", s.agentDownloadUpload)
	r.Get("/install.sh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		_, _ = w.Write(scripts.Installer)
	})
	r.Get("/cli/install.sh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		base := s.cfg.PublicURL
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

	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/setup", s.getSetup)
		r.Get("/stacks/{key}/icon.svg", s.stackIcon) // public: a template's mark, like the catalog itself
		r.Post("/setup", s.postSetup)
		r.Post("/auth/login", s.login)
		r.Post("/auth/logout", s.logout)
		r.Post("/auth/login/two-step", s.loginTwoStep)
		r.Get("/invites/{token}", s.getInvite) // public: the link is the credential (ADR 0043)
		r.Post("/invites/{token}/accept", s.acceptInvite)
		r.Post("/git/{connectionID}/push", s.gitPush) // public: the hook's secret proves the sender (ADR 0044)
		r.Post("/cli/login", s.cliLoginStart)
		r.Get("/cli/login/{deviceCode}", s.cliLoginPoll)

		s.mountDeclared(r, r.With(s.requireAuth))
		r.Group(func(r chi.Router) {
			r.Use(s.requireAuth)
			r.Get("/me", s.me)
			r.Get("/me/security", s.getAccountSecurity)
			r.Post("/me/password", s.changePassword)
			r.Post("/me/two-step/setup", s.setupTwoStep)
			r.Post("/me/two-step/enable", s.enableTwoStep)
			r.Post("/me/two-step/disable", s.disableTwoStep)
			r.Post("/me/two-step/recovery-codes", s.newRecoveryCodes)
			r.Delete("/me/sessions/{sessionID}", s.deleteAccountSession)
			r.Get("/changes", s.streamChanges)
			r.Get("/system/version", s.getVersion)
			r.Get("/system/upgrade", s.getUpgrade)
			r.Post("/system/upgrade", s.startUpgrade)
			r.Post("/system/upgrade/nodes", s.startNodeUpgrades)
			r.Post("/system/image-gc", s.imageGCNow)
			r.Post("/system/volume-gc", s.volumeGCNow)
			r.Get("/setup/checklist", s.getChecklist)
			r.Put("/setup/checklist", s.putChecklist)
			r.Post("/system/version/check", s.postVersionCheck)
			r.Get("/cli/login-info", s.cliLoginInfo)
			r.Post("/cli/login/approve", s.cliLoginApprove)
			r.Post("/tokens", s.createToken)
			r.Get("/tokens", s.listTokens)
			r.Get("/tokens/current", s.currentToken)
			r.Delete("/tokens/{tokenID}", s.deleteToken)
			r.Get("/templates", s.listTemplates)
			r.Get("/nodes", s.listNodes)
			r.Post("/nodes", s.createNode)
			r.Patch("/nodes/{nodeID}", s.updateNode)
			r.Post("/nodes/{nodeID}/drain", s.drainNode)
			r.Post("/nodes/{nodeID}/token", s.rotateNodeToken)
			r.Delete("/nodes/{nodeID}", s.deleteNode)
			r.Post("/import/railway/projects", s.importRailwayProjects)
			r.Post("/import/railway/plan", s.importRailwayPlan)
			r.Post("/import/railway", s.importRailway)
			r.Get("/settings/backup-target", s.getBackupTarget)
			r.Put("/settings/backup-target", s.putBackupTarget)
			r.Delete("/settings/backup-target", s.deleteBackupTarget)
			r.Get("/settings/recovery-key", s.getRecoveryKey)
			r.Get("/settings/control-plane-backups", s.listControlPlaneBackups)
			r.Get("/github", s.githubStatus)
			r.Post("/github/manifest", s.githubManifest)
			r.Get("/github/manifest/callback", s.githubManifestCallback)
			r.Get("/github/setup", s.githubSetup)
			r.Delete("/github", s.githubDisconnect)
			r.Get("/github/repos", s.githubRepos)
			r.Get("/github/branches", s.githubBranches)
			// Every provider's (ADR 0044); the /github paths stay for older clients.
			r.Get("/git/repos", s.githubRepos)
			r.Get("/git/branches", s.githubBranches)
			r.Get("/git/connections", s.listGitConnections)
			r.Post("/git/connections", s.createGitConnection)
			r.Delete("/git/connections/{connectionID}", s.deleteGitConnection)
			r.Post("/settings/control-plane-backups", s.createControlPlaneBackup)

			r.Post("/workspaces", s.createWorkspace)
			r.Patch("/workspaces/{workspaceID}", s.renameWorkspace)
			r.Delete("/workspaces/{workspaceID}", s.deleteWorkspace)
			r.Get("/workspaces/{workspaceID}/logo", s.workspaceLogo)
			r.Put("/workspaces/{workspaceID}/logo", s.setWorkspaceLogo)
			r.Delete("/workspaces/{workspaceID}/logo", s.deleteWorkspaceLogo)
			r.Put("/workspaces/{workspaceID}/github", s.setWorkspaceGitHub)
			r.Get("/workspaces/{workspaceID}/members", s.listMembers)
			r.Patch("/workspaces/{workspaceID}/members/{userID}", s.setMemberRole)
			r.Delete("/workspaces/{workspaceID}/members/{userID}", s.removeMember)
			r.Post("/workspaces/{workspaceID}/invites", s.createInvite)
			r.Delete("/workspaces/{workspaceID}/invites/{inviteID}", s.revokeInvite)

			r.Get("/projects", s.listProjects)
			r.Post("/projects", s.createProject)
			r.Post("/projects/{projectID}/move", s.moveProject)
			r.Get("/projects/{projectID}", s.getProject)
			r.Patch("/projects/{projectID}", s.updateProject)
			r.Delete("/projects/{projectID}", s.deleteProject)
			r.Put("/projects/{projectID}/favorite", s.setFavorite(true))
			r.Delete("/projects/{projectID}/favorite", s.setFavorite(false))
			r.Post("/projects/{projectID}/environments", s.createEnvironment)
			r.Get("/projects/{projectID}/previews", s.getPreviews)
			r.Put("/projects/{projectID}/previews", s.putPreviews)
			r.Post("/projects/{projectID}/previews/sync", s.syncPreviews)
			r.Get("/projects/{projectID}/canvas", s.canvas)
			r.Post("/projects/{projectID}/arrange", s.arrangeCanvas)
			r.Get("/projects/{projectID}/image-updates", s.listImageUpdates)
			r.Get("/projects/{projectID}/references", s.listReferences)
			r.Get("/stacks", s.listStacks)
			r.Post("/projects/{projectID}/stacks/{key}", s.createStack)
			r.Post("/compose/preview", s.previewCompose)
			r.Post("/projects/{projectID}/compose", s.importCompose)
			r.Get("/projects/{projectID}/migration", s.getMigration)
			r.Get("/projects/{projectID}/migration/cutover", s.getCutoverPlan)
			r.Post("/projects/{projectID}/migration/cutover", s.postCutover)
			r.Post("/projects/{projectID}/migration/move-back", s.postMoveBack)
			r.Post("/projects/{projectID}/migration/copy", s.postMigrationCopy)
			r.Post("/projects/{projectID}/migration/finish", s.finishMigration)
			r.Delete("/projects/{projectID}/migration/token", s.forgetMigrationToken)
			r.Get("/projects/{projectID}/observability", s.observabilitySeries)
			r.Get("/projects/{projectID}/observability/usage", s.observabilityUsage)
			r.Get("/projects/{projectID}/observability/http-logs", s.observabilityHTTPLogs)
			r.Get("/projects/{projectID}/logs", s.listLogs)
			r.Get("/projects/{projectID}/logs/histogram", s.logHistogram)
			r.Get("/projects/{projectID}/logs/attributes", s.logAttributes)
			r.Get("/projects/{projectID}/logs/{logID}/context", s.logContext)
			r.Get("/projects/{projectID}/dashboard", s.getDashboard)
			r.Put("/projects/{projectID}/dashboard", s.putDashboard)
			r.Get("/projects/{projectID}/shared-variables", s.getSharedVariables)
			r.Patch("/projects/{projectID}/shared-variables", s.patchSharedVariables)

			r.Post("/image-updates/check", s.checkImagesNow)
			r.Get("/services/{serviceID}/logs", s.runtimeLogs)
			r.Get("/services/{serviceID}/exec", s.execWS)
			r.Delete("/projects/{projectID}/environments/{environmentID}", s.deleteEnvironment)
			r.Patch("/projects/{projectID}/environments/{environmentID}", s.renameEnvironment)

			r.Get("/deployments/{deploymentID}/logs", s.deploymentLogs)
			r.Delete("/domains/{domainID}", s.deleteDomain)
			r.Post("/domains/{domainID}/check", s.recheckDomain)
			r.Get("/domains/{domainID}/cloudflare", s.getDomainCloudflare)
			r.Post("/domains/{domainID}/cloudflare", s.applyDomainCloudflare)
			r.Post("/domains/{domainID}/cloudflare/revert", s.revertDomainCloudflare)
			r.Post("/domains/{domainID}/cloudflare/proxy", s.proxyDomainCloudflare)
			r.Get("/settings/cloudflare", s.getCloudflare)
			r.Put("/settings/cloudflare", s.putCloudflare)
			r.Delete("/settings/cloudflare", s.deleteCloudflare)
			r.Get("/projects/{projectID}/webhooks", s.listWebhooks)
			r.Post("/projects/{projectID}/webhooks", s.createWebhook)
			r.Patch("/webhooks/{webhookID}", s.updateWebhook)
			r.Delete("/webhooks/{webhookID}", s.deleteWebhook)
			r.Post("/webhooks/{webhookID}/test", s.testWebhook)
			r.Get("/webhooks/{webhookID}/deliveries", s.listWebhookDeliveries)
			r.Patch("/monitors/{monitorID}", s.updateMonitor)
			r.Delete("/monitors/{monitorID}", s.deleteMonitor)
			r.Get("/settings/notifications", s.listChannels)
			r.Post("/settings/notifications", s.createChannel)
			r.Patch("/settings/notifications/{channelID}", s.updateChannel)
			r.Delete("/settings/notifications/{channelID}", s.deleteChannel)
			r.Post("/settings/notifications/{channelID}/test", s.testChannel)
			r.Put("/settings/smtp", s.putSMTP)
			r.Get("/nodes/{nodeID}/metrics", s.nodeMetrics)
			r.Patch("/tcp-proxies/{proxyID}", s.updateTCPProxy)
			r.Delete("/tcp-proxies/{proxyID}", s.deleteTCPProxy)
			r.Post("/backups/{backupID}/restore", s.restore)
		})
	})
	r.Handle("/*", s.web)
	return r
}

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

func (s *Server) getSetup(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.CountUsers(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"needsSetup": n == 0, "setupTokenRequired": true})
}

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

func (s *Server) postSetup(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email, Name, Password, SetupToken string }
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

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email, Password string }
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	ip := s.clientIP(r)
	if !s.loginLimiter.allow(ip) {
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
	if u.TwoStep {
		// The password was right: the session waits for the code (ADR 0034).
		writeJSON(w, http.StatusOK, map[string]any{"twoStep": true, "challenge": s.challenges.issue(u.ID)})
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
	writeJSON(w, http.StatusOK, map[string]any{"user": u, "workspaces": wss, "baseDomain": s.cfg.BaseDomain})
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
	type nodeOut struct {
		Node
		Online    bool `json:"online"`
		Workloads int  `json:"workloads"`
	}
	// Addresses, capacity, versions and how busy each server is (with every workspace's workloads)
	// are the installation administrator's; others see enough to pick a server (ADR 0042).
	if !s.isInstanceAdmin(r) {
		type brief struct {
			ID          uuid.UUID `json:"id"`
			Name        string    `json:"name"`
			Status      string    `json:"status"`
			Online      bool      `json:"online"`
			Schedulable bool      `json:"schedulable"`
		}
		out := make([]brief, 0, len(nodes))
		for _, n := range nodes {
			out = append(out, brief{ID: n.ID, Name: n.Name, Status: n.Status, Online: s.hub.Online(n.ID), Schedulable: n.Schedulable})
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	out := make([]nodeOut, 0, len(nodes))
	for _, n := range nodes {
		st, _ := s.hub.NodeStatus(n.ID)
		out = append(out, nodeOut{Node: n, Online: s.hub.Online(n.ID), Workloads: len(st.Workloads)})
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- projects -------------------------------------------------------------------------

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	ps, err := s.store.ListProjects(r.Context(), principal(r.Context()).UserID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if sc := principal(r.Context()).Scope; sc != nil && sc.Projects != nil {
		ps = slices.DeleteFunc(ps, func(p Project) bool { return !sc.allowsProject(p.ID) })
	}
	type projectOut struct {
		Project
		Services int `json:"services"`
		// The state at a glance, from each service's latest deployment in every environment:
		// running, in progress, and failed or crashed (the dashboard's sidebar and overview).
		Running   int              `json:"running"`
		Deploying int              `json:"deploying"`
		Failing   int              `json:"failing"`
		Preview   []ServicePreview `json:"preview"`
		// Each environment with its own counts, for "production · 4/4 online".
		Environments []EnvironmentSummary `json:"environments"`
		// Starred by the user asking.
		Favorite bool `json:"favorite"`
	}
	states := s.store.ProjectStates(r.Context())
	envs := s.store.ProjectEnvironments(r.Context())
	favorites := s.store.FavoriteProjects(r.Context(), principal(r.Context()).UserID)
	previews := s.store.ProjectPreviews(r.Context())
	out := make([]projectOut, 0, len(ps))
	for _, p := range ps {
		svcs, _ := s.store.ListServices(r.Context(), p.ID)
		st := states[p.ID]
		out = append(out, projectOut{Project: p, Services: len(svcs), Running: st[0], Deploying: st[1], Failing: st[2], Preview: previews[p.ID], Environments: envs[p.ID], Favorite: favorites[p.ID]})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string    `json:"name"`
		Description string    `json:"description"`
		WorkspaceID uuid.UUID `json:"workspaceId"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if principal(r.Context()).Scope.restricted() {
		writeError(w, http.StatusForbidden, "a restricted token cannot create projects")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 80 {
		writeError(w, http.StatusUnprocessableEntity, "name must be 1-80 characters")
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
	if err != nil || !can(role, "member") {
		s.fail(w, errForbidden)
		return
	}
	p, env, err := s.store.CreateProject(r.Context(), in.WorkspaceID, in.Name, in.Description)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "project.create", "project", &p.ID, map[string]string{"name": p.Name})
	writeJSON(w, http.StatusCreated, map[string]any{"project": p, "environment": env})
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

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, "viewer")
	if err != nil {
		s.fail(w, err)
		return
	}
	envs, err := s.store.ListEnvironments(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"project": p, "environments": envs})
}

// setFavorite stars (PUT) or unstars (DELETE) a project for the signed-in user. Any member who
// can see the project may star it; it changes nothing for anyone else.
func (s *Server) setFavorite(on bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.projectFromURL(r, "viewer")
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
}

func (s *Server) updateProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, "admin")
	if err != nil {
		s.fail(w, err)
		return
	}
	var in struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Name != nil {
		p.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		p.Description = *in.Description
	}
	if p.Name == "" {
		writeError(w, http.StatusUnprocessableEntity, "name is required")
		return
	}
	if err := s.store.UpdateProject(r.Context(), p.ID, p.Name, p.Description); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "project.update", "project", &p.ID, in)
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, "owner")
	if err != nil {
		s.fail(w, err)
		return
	}
	var in struct {
		ConfirmName string `json:"confirmName"`
		// SkipFinalBackup deletes even when a database cannot be backed up first (one that
		// crashes on start, for example). Only sent after the person saw why the backup failed.
		SkipFinalBackup bool `json:"skipFinalBackup"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.ConfirmName != p.Name {
		writeError(w, http.StatusUnprocessableEntity, "type the project name to confirm deletion")
		return
	}
	// Final backups of every database before anything stops.
	var audit map[string]any
	if err := s.finalBackups(r.Context(), p.ID); err != nil {
		if !in.SkipFinalBackup {
			writeJSON(w, http.StatusConflict, struct {
				apiError
				// Kept for scripts outside the repository: the code replaces it, and a later
				// release removes it.
				FinalBackupFailed bool `json:"finalBackupFailed"`
			}{finalBackupFailed(err), true})
			return
		}
		audit = map[string]any{"skippedFinalBackup": err.Error()}
	}
	if err := s.store.SoftDeleteProject(r.Context(), p.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "project.delete", "project", &p.ID, audit)
	go s.reconcileBuckets(context.Background()) // revoke its buckets' keys now
	s.hub.PushAll(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// finalBackups backs up every running database of a project.
func (s *Server) finalBackups(ctx context.Context, projectID uuid.UUID) error {
	svcs, err := s.store.ListServices(ctx, projectID)
	if err != nil {
		return err
	}
	envs, err := s.store.ListEnvironments(ctx, projectID)
	if err != nil {
		return err
	}
	for _, sv := range svcs {
		if engineOf(sv.Template) == "" {
			continue
		}
		for _, e := range envs {
			if _, err := s.store.ActiveDeployment(ctx, sv.ID, e.ID); err != nil {
				continue // not running, nothing to back up beyond the volume, which is kept
			}
			if _, err := s.runBackup(ctx, sv.ID, e.ID, "pre-delete"); err != nil {
				if strings.Contains(err.Error(), "is restarting") {
					return fmt.Errorf("%s (%s) keeps restarting because it fails to start, so it cannot be backed up", sv.Name, e.Name)
				}
				return fmt.Errorf("%s (%s): %w", sv.Name, e.Name, err)
			}
		}
	}
	return nil
}

// PATCH /projects/{id}/environments/{envID} {name} — renames an environment; its slug follows.
func (s *Server) renameEnvironment(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, "admin")
	if err != nil {
		s.fail(w, err)
		return
	}
	envID, err := uuidParam(r, "environmentID")
	if err != nil {
		s.fail(w, err)
		return
	}
	if env, err := s.store.GetEnvironment(r.Context(), envID); err != nil || env.ProjectID != p.ID {
		s.fail(w, ErrNotFound)
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 60 || model.Slugify(in.Name) == "" {
		writeError(w, http.StatusUnprocessableEntity, "name must be 1-60 characters with at least one letter or digit")
		return
	}
	env, err := s.store.RenameEnvironment(r.Context(), envID, in.Name, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "environment.rename", "environment", &env.ID, map[string]string{"name": env.Name})
	writeJSON(w, http.StatusOK, env)
}

func (s *Server) createEnvironment(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, "admin")
	if err != nil {
		s.fail(w, err)
		return
	}
	var in struct {
		Name string     `json:"name"`
		From *uuid.UUID `json:"from"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		writeError(w, http.StatusUnprocessableEntity, "name is required")
		return
	}
	if in.From != nil {
		if e, err := s.store.GetEnvironment(r.Context(), *in.From); err != nil || e.ProjectID != p.ID {
			s.fail(w, ErrNotFound)
			return
		}
	}
	env, err := s.store.CreateEnvironment(r.Context(), p.ID, strings.TrimSpace(in.Name), in.From)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "environment.create", "environment", &env.ID, in)
	// Buckets cost nothing until used: give the new environment its own right away, so its
	// services' references resolve to its own credentials.
	if svcs, err := s.store.ListServices(r.Context(), p.ID); err == nil {
		for _, sv := range svcs {
			if sv.Kind == "bucket" {
				if _, err := s.enqueueDeployment(r.Context(), sv.ID, env.ID, "create", nil); err != nil {
					s.log.Warn("bucket for new environment", "err", err)
				}
			}
		}
	}
	writeJSON(w, http.StatusCreated, env)
}

// canvas returns everything the project canvas needs for one environment in one call.
func (s *Server) canvas(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, "viewer")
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
	svcs, err := s.store.ListServices(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	latest, err := s.store.LatestDeployments(r.Context(), envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	domains, err := s.store.EnvironmentDomains(r.Context(), envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	vols, err := s.store.ListVolumes(r.Context(), envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	vars, err := s.store.ListVariables(r.Context(), envID, nil, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	depIDs := make([]uuid.UUID, 0, len(latest))
	for _, d := range latest {
		depIDs = append(depIDs, d.ID)
	}
	hashes, err := s.store.DeploymentVarsHashes(r.Context(), depIDs)
	if err != nil {
		s.fail(w, err)
		return
	}
	type node struct {
		Service    Service                   `json:"service"`
		Config     model.ServiceConfig       `json:"config"`
		Deployment *Deployment               `json:"deployment"`
		Domains    []Domain                  `json:"domains"`
		Volumes    []Volume                  `json:"volumes"`
		CPU        float64                   `json:"cpuPercent"`
		MemoryMB   float64                   `json:"memoryMB"`
		Replicas   []protocol.WorkloadStatus `json:"replicas"`
		// VariablesChanged: the variables differ from those the deployment was built with.
		VariablesChanged bool `json:"variablesChanged"`
		// Changes counts what waits for the next deploy: changed variables (own and shared)
		// and settings sections.
		Changes int `json:"changes"`
		// SettingsChanged: the service's settings differ from the deployed ones, start libraries of
		// declared extensions included (ADR 0027).
		SettingsChanged bool `json:"settingsChanged"`
		// Attention lists what works but needs a person (attention.go).
		Attention []Attention `json:"attention"`
	}
	// Attention needs every service's resolved variables, the domains' Cloudflare zones and
	// whether Cloudflare is connected: each read once for the whole canvas.
	resolve, err := s.envResolver(r.Context(), p.ID, envID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.withCloudflareZones(r.Context(), domains)
	cf, _ := s.cloudflare(r.Context())
	out := make([]node, 0, len(svcs))
	present := make([]Service, 0, len(svcs))
	rebuilds := s.store.SwitchedRebuilds(r.Context(), envID)
	updates := map[uuid.UUID]ImageUpdate{}
	if ups, err := s.store.ImageUpdates(r.Context(), p.ID, envID); err == nil {
		for _, u := range ups {
			updates[u.ServiceID] = u
		}
	}
	for _, sv := range svcs {
		n := node{Service: sv, Domains: []Domain{}, Volumes: []Volume{}, Replicas: []protocol.WorkloadStatus{}}
		inst, err := s.store.GetInstance(r.Context(), sv.ID, envID)
		if errors.Is(err, ErrNotFound) {
			continue // the service does not exist in this environment
		} else if err != nil {
			s.fail(w, err)
			return
		}
		n.Config = inst.Config
		present = append(present, sv)
		for i := range latest {
			if latest[i].ServiceID == sv.ID {
				d := latest[i]
				// The canvas compares the service's settings with the ones deployed, not with what the
				// deployment runs (railway.json merged in, start libraries added).
				d.Config = d.Settings
				n.Deployment = &d
				if d.Status != StatusRemoved && sv.Kind != "bucket" {
					n.VariablesChanged = variablesChangedSince(vars, sv.ID, hashes[d.ID], d.CreatedAt)
					now, then := configSections(inst.Config), configSections(d.Settings)
					settingsChanged := !slices.Equal(pgPreloads(inst.Config), pgPreloads(d.Settings))
					for _, k := range settingsSections {
						settingsChanged = settingsChanged || now[k] != then[k]
					}
					n.SettingsChanged = settingsChanged
					// Only services with something waiting pay for the detailed count.
					if n.VariablesChanged || settingsChanged {
						if c, _, err := s.serviceChanges(r.Context(), sv, envID); err == nil {
							n.Changes = len(c.Variables) + len(c.Shared) + len(c.Settings)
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
		for _, d := range domains {
			if d.ServiceID == sv.ID {
				n.Domains = append(n.Domains, d)
			}
		}
		for _, v := range vols {
			if v.ServiceID != nil && *v.ServiceID == sv.ID {
				n.Volumes = append(n.Volumes, v)
			}
		}
		in := attentionInput{service: sv, config: inst.Config, domains: n.Domains, cloudflareConnected: cf != nil, now: time.Now()}
		if rb, ok := rebuilds[sv.ID]; ok {
			in.rebuild = &rb
		}
		if sv.Kind == "database" {
			if dep, err := s.store.ActiveDeployment(r.Context(), sv.ID, envID); err == nil {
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
		}
		n.Attention = serviceAttention(in)
		if n.Attention == nil {
			n.Attention = []Attention{}
		}
		out = append(out, n)
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": out, "connections": serviceConnections(present, vars)})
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
			ns.Config.Source.AutoDeploy = in.Source.Type == model.SourceRepo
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
	if len(ns.Name) > 64 {
		writeError(w, http.StatusUnprocessableEntity, "name must be at most 64 characters")
		return
	}
	sv, err := s.store.CreateService(r.Context(), ns)
	if err != nil {
		s.fail(w, err)
		return
	}
	if ns.Config.Source.Type == model.SourceRepo {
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
			if _, err := s.enqueueDeployment(r.Context(), sv.ID, e.ID, "create", nil); err != nil {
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

// updateServiceRequest changes what it carries: an empty name or icon keeps the current one.
type updateServiceRequest struct {
	serviceParams
	Name    string   `json:"name,omitempty"`
	Icon    string   `json:"icon,omitempty"`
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
	if err := s.store.UpdateService(r.Context(), sv.ID, strings.TrimSpace(in.Name), in.Icon, in.CanvasX, in.CanvasY); err != nil {
		s.fail(w, err)
		return
	}
	if in.Name != "" {
		s.audit(r, &sv.ProjectID, "service.update", "service", &sv.ID, in)
	}
	sv, _ = s.store.GetService(r.Context(), sv.ID)
	writeJSON(w, http.StatusOK, sv)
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
	if standbys, err := s.store.StandbysOf(r.Context(), sv.ID); err == nil {
		for _, sb := range standbys {
			if err := s.store.SoftDeleteService(r.Context(), sb.ID); err != nil {
				s.fail(w, err)
				return
			}
			s.audit(r, &sv.ProjectID, "service.delete", "service", &sb.ID, map[string]string{"name": sb.Name, "with": sv.Name})
		}
	}
	if err := s.store.SoftDeleteService(r.Context(), sv.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "service.delete", "service", &sv.ID, audit)
	if sv.Kind == "bucket" {
		go s.reconcileBuckets(context.Background()) // revoke the keys now; data goes after 48 hours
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
	writeJSON(w, http.StatusOK, inst.Config)
}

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
	if cfg.Source.Type == model.SourceImage && othersBuiltImage(cfg.Source.Image, sv.ID) {
		writeError(w, http.StatusUnprocessableEntity, errOthersImage.Error())
		return
	}
	// A database's image and start command decide what runs on its data: an admin's change, as its
	// version and the browser's writes are (ADR 0042).
	if sv.Kind == "database" {
		if cur, err := s.store.GetInstance(r.Context(), sv.ID, env.ID); err == nil &&
			(cur.Config.Source.Image != cfg.Source.Image || cur.Config.Deploy.StartCommand != cfg.Deploy.StartCommand) {
			if err := s.authorizeProject(r, sv.ProjectID, "admin"); err != nil {
				s.fail(w, err)
				return
			}
		}
	}
	if err := s.store.UpdateInstanceConfig(r.Context(), sv.ID, env.ID, cfg); err != nil {
		s.fail(w, err)
		return
	}
	if cfg.Source.Type == model.SourceRepo {
		s.kickGitHooks() // a repository followed or not any more: its webhook (ADR 0044)
	}
	s.audit(r, &sv.ProjectID, "service.config.update", "service", &sv.ID, cfg)
	writeJSON(w, http.StatusOK, cfg)
}

// ---- variables ------------------------------------------------------------------------

var varKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type variablesPatch struct {
	Set    map[string]string `json:"set,omitempty"`
	Remove []string          `json:"remove,omitempty"`
}

func (p variablesPatch) validate() error {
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
	Resolved  map[string]string `json:"resolved" nullable:"false"`
	Warnings  []string          `json:"warnings" nullable:"false"`
	Provided  []string          `json:"provided" nullable:"false" description:"Names of the variables Servera provides."`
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
	resolved, warnings, err := s.ResolvedEnv(r.Context(), sv.ProjectID, env.ID, sv.ID, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	if warnings == nil {
		warnings = []string{}
	}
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
	writeJSON(w, http.StatusOK, serviceVariables{Variables: vars, Resolved: resolved, Warnings: warnings, Provided: provided})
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
	if err := s.store.UpsertVariables(r.Context(), sv.ProjectID, env.ID, &sv.ID, in.Set, in.Remove); err != nil {
		s.fail(w, err)
		return
	}
	keys := make([]string, 0, len(in.Set))
	for k := range in.Set {
		keys = append(keys, k)
	}
	s.audit(r, &sv.ProjectID, "variables.update", "service", &sv.ID, map[string]any{"set": keys, "remove": in.Remove})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getSharedVariables(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, "member")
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
	writeJSON(w, http.StatusOK, map[string]any{"variables": vars})
}

func (s *Server) patchSharedVariables(w http.ResponseWriter, r *http.Request) {
	p, err := s.projectFromURL(r, "member")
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
	var in variablesPatch
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if err := in.validate(); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.UpsertVariables(r.Context(), p.ID, envID, nil, in.Set, in.Remove); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "shared_variables.update", "environment", &envID, nil)
	w.WriteHeader(http.StatusNoContent)
}

// ---- deployments ----------------------------------------------------------------------

// enqueueDeployment freezes the current config and queues a deployment.
func (s *Server) enqueueDeployment(ctx context.Context, serviceID, envID uuid.UUID, trigger string, by *uuid.UUID) (Deployment, error) {
	inst, err := s.store.GetInstance(ctx, serviceID, envID)
	if err != nil {
		return Deployment{}, err
	}
	d := Deployment{ServiceID: serviceID, EnvironmentID: envID, Trigger: trigger, TriggeredBy: by, Config: inst.Config, NodeID: inst.NodeID}
	isBucket := false
	if inst.Config.Source.Type == "" {
		if sv, err := s.store.GetService(ctx, serviceID); err == nil && sv.Kind == "bucket" {
			isBucket = true // nothing to build: deploying creates the environment's bucket
		}
	}
	if inst.Config.Source.Type == "" && !isBucket {
		// A service deployed with `servera up` has no configured source: deploy its latest
		// upload again with the current configuration.
		deps, _ := s.store.ListDeployments(ctx, serviceID, envID, 20)
		for _, old := range deps {
			if old.Source.Upload != "" {
				d.Source = DeploymentSource{Upload: old.Source.Upload, UploadSHA256: old.Source.UploadSHA256, Message: old.Source.Message}
				break
			}
		}
		if d.Source.Upload == "" {
			return Deployment{}, validationError{errors.New("connect a repository or an image, or upload code with `servera up`, before deploying")}
		}
	}
	if err := s.store.CreateDeployment(ctx, &d); err != nil {
		return d, err
	}
	// A Postgres deployment runs with the start libraries its declared extensions need (ADR 0027);
	// the person's settings stay what pending changes compare with.
	if sv, err := s.store.GetService(ctx, serviceID); err == nil {
		if eff := effectiveConfig(sv, d.Config); eff.Deploy.StartCommand != d.Config.Deploy.StartCommand {
			if err := s.store.SetDeploymentConfig(ctx, d.ID, eff); err != nil {
				return d, err
			}
			d.Config = eff
		}
	}
	s.deployer.kick()
	return d, nil
}

type deployRequest struct {
	serviceEnvParams
	Commit string `json:"commit,omitempty" pattern:"^[0-9a-fA-F]{7,40}$" description:"A commit of the service's repository to deploy, without pinning it. The body may be left out."`
}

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
	var d Deployment
	if in.Commit != "" {
		// Deploy one specific commit of the configured repository, without pinning it.
		if !regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`).MatchString(in.Commit) {
			writeError(w, http.StatusUnprocessableEntity, "commit must be a hexadecimal SHA")
			return
		}
		inst, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		if inst.Config.Source.Type != model.SourceRepo {
			writeError(w, http.StatusUnprocessableEntity, "the service is not connected to a repository")
			return
		}
		d = Deployment{ServiceID: sv.ID, EnvironmentID: env.ID, Trigger: "manual", TriggeredBy: &uid, Config: inst.Config, NodeID: inst.NodeID,
			Source: DeploymentSource{Repo: inst.Config.Source.Repo, Branch: inst.Config.Source.Branch, Commit: in.Commit}}
		if err := s.store.CreateDeployment(r.Context(), &d); err != nil {
			s.fail(w, err)
			return
		}
		s.deployer.kick()
	} else {
		d, err = s.enqueueDeployment(r.Context(), sv.ID, env.ID, "manual", &uid)
		if err != nil {
			s.fail(w, err)
			return
		}
	}
	s.audit(r, &sv.ProjectID, "deployment.create", "deployment", &d.ID, map[string]string{"commit": in.Commit})
	writeJSON(w, http.StatusCreated, d)
}

type listDeploymentsRequest struct {
	serviceEnvParams
	Limit int `query:"limit" json:"-" minimum:"1" maximum:"100" default:"30" description:"A limit outside 1-100 gives the default."`
}

func (s *Server) listDeployments(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	deps, err := s.store.ListDeployments(r.Context(), sv.ID, env.ID, limit)
	if err != nil {
		s.fail(w, err)
		return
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
	d, _, err := s.deploymentFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deploymentDetail{Deployment: d, Replicas: s.hub.WorkloadStatuses(d.ID)})
}

type redeployRequest struct {
	deploymentParams
	Rollback bool `query:"rollback" json:"-" description:"Restore the old deployment's settings too, instead of applying the current ones."`
}

// redeploy deploys the exact same commit/image and config again (also used for rollback).
func (s *Server) redeploy(w http.ResponseWriter, r *http.Request) {
	old, sv, err := s.deploymentFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	uid := principal(r.Context()).UserID
	d := Deployment{ServiceID: old.ServiceID, EnvironmentID: old.EnvironmentID, Trigger: "redeploy", TriggeredBy: &uid,
		Config: old.Config, Source: repeatSource(old)}
	if r.URL.Query().Get("rollback") == "true" {
		// A rollback restores the old deployment exactly, configuration included.
		d.Trigger = "rollback"
	} else if inst, err := s.store.GetInstance(r.Context(), old.ServiceID, old.EnvironmentID); err == nil {
		// A redeploy keeps the code of the old deployment but applies the current settings
		// (replicas, start command, healthcheck…); variables are always resolved fresh.
		cfg := inst.Config
		cfg.Source = old.Config.Source
		d.Config, d.NodeID = cfg, inst.NodeID
	}
	if err := s.store.CreateDeployment(r.Context(), &d); err != nil {
		s.fail(w, err)
		return
	}
	s.deployer.kick()
	s.audit(r, &sv.ProjectID, "deployment."+d.Trigger, "deployment", &d.ID, map[string]string{"from": old.ID.String()})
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
	d, _, err := s.deploymentFromURL(r, "viewer")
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
		writeJSON(w, http.StatusOK, map[string]any{"deployment": cur, "lines": lines})
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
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
	}
	if !hostnameRe.MatchString(host) && !strings.HasSuffix(host, ".localhost") {
		writeError(w, http.StatusUnprocessableEntity, "invalid hostname")
		return
	}
	if host == s.cfg.PanelDomain {
		writeError(w, http.StatusConflict, "this hostname is used by the Servera dashboard")
		return
	}
	// Names under the installation's own domain are Servera's to hand out: a member of one workspace
	// must not take the name another's service will be given, or one that looks official (ADR 0042).
	// The administrator may still choose one.
	if kind == "custom" && s.cfg.BaseDomain != "" && strings.HasSuffix(host, "."+s.cfg.BaseDomain) && !s.isInstanceAdmin(r) {
		writeError(w, http.StatusUnprocessableEntity, "names under "+s.cfg.BaseDomain+" are generated: leave the hostname empty for one, or use a domain of your own")
		return
	}
	if s.cfg.BaseDomain != "" && host == s.storageHost() {
		// The storage gateway's host: a service holding it would receive every bucket's traffic.
		writeError(w, http.StatusConflict, "this hostname is used by Servera's storage gateway")
		return
	}
	if in.TargetPort != nil && (*in.TargetPort < 1 || *in.TargetPort > 65535) {
		writeError(w, http.StatusUnprocessableEntity, "targetPort must be between 1 and 65535")
		return
	}
	d, err := s.store.CreateDomain(r.Context(), sv.ID, env.ID, host, kind, in.TargetPort)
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
	writeJSON(w, http.StatusCreated, d)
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
	if err := s.authorizeProject(r, sv.ProjectID, "member"); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteDomain(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "domain.delete", "domain", &d.ID, map[string]string{"hostname": d.Hostname})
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
	MountPath string `json:"mountPath" description:"An absolute path within the container."`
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
	if !strings.HasPrefix(in.MountPath, "/") || strings.Contains(in.MountPath, "..") || in.MountPath == "/" {
		writeError(w, http.StatusUnprocessableEntity, "mountPath must be an absolute path")
		return
	}
	existing, _ := s.store.ServiceVolumes(r.Context(), sv.ID, env.ID)
	if len(existing) > 0 {
		writeError(w, http.StatusConflict, "the service already has a volume")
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

func (s *Server) listBackups(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	bs, err := s.store.ListBackups(r.Context(), sv.ID, env.ID)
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

func (s *Server) createBackup(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if engineOf(sv.Template) == "" {
		// An app's volume is backed up (ADR 0035).
		if _, err := s.serviceVolume(r.Context(), sv.ID, env.ID); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
	} else if _, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID); err != nil {
		writeError(w, http.StatusConflict, "the database is not running")
		return
	}
	s.audit(r, &sv.ProjectID, "backup.create", "service", &sv.ID, nil)
	if r.URL.Query().Get("wait") != "true" {
		// Large databases take minutes: run in the background, the backup list shows progress.
		go func() {
			if _, err := s.runBackup(context.Background(), sv.ID, env.ID, "manual"); err != nil {
				s.log.Warn("manual backup failed", "service", sv.ID, "err", err)
			}
		}()
		writeJSON(w, http.StatusAccepted, pendingResponse{Status: "pending"})
		return
	}
	b, err := s.runBackup(r.Context(), sv.ID, env.ID, "manual")
	if err != nil && b.ID == uuid.Nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "backupID")
	if err != nil {
		s.fail(w, err)
		return
	}
	b, err := s.store.GetBackup(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	sv, err := s.store.GetService(r.Context(), b.ServiceID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.authorizeProject(r, sv.ProjectID, "admin"); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "backup.restore", "backup", &b.ID, nil)
	if err := s.restoreBackup(r.Context(), b); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type importDataRequest struct {
	serviceEnvParams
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
	engine := engineOf(sv.Template)
	if engine != "postgres" && engine != "mysql" && engine != "mongo" && engine != "redis" {
		writeError(w, http.StatusUnprocessableEntity, "data import is available for Postgres, MySQL, MariaDB, MongoDB and Redis services")
		return
	}
	if !strings.Contains(in.SourceURL, "://") {
		writeError(w, http.StatusUnprocessableEntity, "sourceUrl must be a connection URL, e.g. postgresql://user:pass@host:port/db")
		return
	}
	s.audit(r, &sv.ProjectID, "database.import", "service", &sv.ID, nil) // the URL holds credentials: not logged
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Hour)
	defer cancel()
	res, err := s.copyDatabase(ctx, sv, env.ID, in.SourceURL)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
