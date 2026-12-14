package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/internal/ids"
	"github.com/tayfunerbilen/servera/scripts"
)

// ---- CLI login (device authorization flow) ---------------------------------------------------
//
// The CLI asks for a login, opens the browser at /cli-login?code=XXXX-XXXX and polls. The
// signed-in user approves in the dashboard; the CLI's next poll receives a new API token,
// exactly once. Pending logins live in memory for 10 minutes.

type cliLogin struct {
	deviceCode string
	userCode   string
	client     string
	ip         string // where the request came from, shown on the approval page
	userAgent  string
	created    time.Time
	approvedBy *uuid.UUID
	denied     bool
	approving  bool // an approval is minting the token
	token      string
	delivered  bool
}

type cliLogins struct {
	mu     sync.Mutex
	byCode map[string]*cliLogin // device code → login
}

const cliLoginTTL = 10 * time.Minute

func (c *cliLogins) gc() {
	for k, l := range c.byCode {
		if time.Since(l.created) > cliLoginTTL {
			delete(c.byCode, k)
		}
	}
}

func (c *cliLogins) byUserCode(code string) *cliLogin {
	code = strings.ToUpper(strings.TrimSpace(code))
	for _, l := range c.byCode {
		if l.userCode == code {
			return l
		}
	}
	return nil
}

func userCode() string {
	const alphabet = "BCDFGHJKLMNPQRSTVWXZ23456789" // no vowels or look-alikes
	b := randomBytes(8)
	out := make([]byte, 0, 9)
	for i, x := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, alphabet[int(x)%len(alphabet)])
	}
	return string(out)
}

func (s *Server) cliLoginStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Client string `json:"client"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
	if !s.loginLimiter.allow(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again in a minute")
		return
	}
	l := &cliLogin{deviceCode: hex.EncodeToString(randomBytes(32)), userCode: userCode(), client: truncate(in.Client, 80),
		ip: s.clientIP(r), userAgent: truncate(r.UserAgent(), 120), created: time.Now()}
	s.cli.mu.Lock()
	s.cli.gc()
	s.cli.byCode[l.deviceCode] = l
	s.cli.mu.Unlock()
	writeJSON(w, http.StatusCreated, map[string]any{
		"deviceCode": l.deviceCode, "userCode": l.userCode,
		// No code in the link: the person types the code shown in their terminal, so a link
		// sent by someone else cannot get their own CLI approved.
		"verifyUrl": s.publicURL() + "/cli-login",
		"interval":  2, "expiresIn": int(cliLoginTTL.Seconds()),
	})
}

func (s *Server) cliLoginPoll(w http.ResponseWriter, r *http.Request) {
	code := chiParam(r, "deviceCode")
	s.cli.mu.Lock()
	defer s.cli.mu.Unlock()
	l, ok := s.cli.byCode[code]
	switch {
	case !ok || time.Since(l.created) > cliLoginTTL:
		writeError(w, http.StatusGone, "login expired; run servera login again")
	case l.denied:
		delete(s.cli.byCode, code)
		writeError(w, http.StatusForbidden, "login was denied")
	case l.token == "":
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "pending"})
	case l.delivered:
		writeError(w, http.StatusGone, "token already delivered")
	default:
		l.delivered = true
		tok := l.token
		delete(s.cli.byCode, code)
		writeJSON(w, http.StatusOK, map[string]string{"token": tok})
	}
}

// cliLoginInfo lets the approval page show what is being approved.
func (s *Server) cliLoginInfo(w http.ResponseWriter, r *http.Request) {
	s.cli.mu.Lock()
	defer s.cli.mu.Unlock()
	l := s.cli.byUserCode(r.URL.Query().Get("code"))
	if l == nil || time.Since(l.created) > cliLoginTTL {
		writeError(w, http.StatusNotFound, "this login code is unknown or expired")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"userCode": l.userCode, "client": l.client, "createdAt": l.created,
		"ip": l.ip, "userAgent": l.userAgent, "requestedFromHere": l.ip == s.clientIP(r), "approved": l.token != ""})
}

func (s *Server) cliLoginApprove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserCode string `json:"userCode"`
		Approve  bool   `json:"approve"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	p := principal(r.Context())
	if p.Kind != "session" {
		// Approving mints a full token; only a signed-in person in the dashboard may do it.
		writeError(w, http.StatusForbidden, "approve CLI logins in the dashboard")
		return
	}
	s.cli.mu.Lock()
	l := s.cli.byUserCode(in.UserCode)
	if l == nil || time.Since(l.created) > cliLoginTTL || l.token != "" || l.denied || l.approving {
		s.cli.mu.Unlock()
		writeError(w, http.StatusNotFound, "this login code is unknown, expired or already used")
		return
	}
	if !in.Approve {
		l.denied = true
		s.cli.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Claimed before the lock is released: a second, concurrent approval of the same code must
	// not mint another token.
	l.approving = true
	s.cli.mu.Unlock()
	tok, hash := newToken(tokenPrefix)
	name := "CLI"
	if l.client != "" {
		name = "CLI on " + l.client
	}
	id, err := s.store.CreateAPIToken(r.Context(), p.UserID, name, hash, tok[:8])
	if err != nil {
		s.cli.mu.Lock()
		l.approving = false
		s.cli.mu.Unlock()
		s.fail(w, err)
		return
	}
	s.store.Audit(r.Context(), nil, &p.UserID, p.Kind, "token.create", "api_token", &id, map[string]string{"name": name, "via": "cli-login"})
	s.cli.mu.Lock()
	l.token, l.approvedBy = tok, &p.UserID
	s.cli.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// ---- source uploads (servera up) ----------------------------------------------------------------
//
// The CLI sends the working directory as a gzipped tar. The control plane stores it with its
// checksum and queues a deployment; the building node downloads it with its node token.

const maxUploadBytes = 1 << 30 // 1 GiB

func (s *Server) uploadDir() string { return filepath.Join(s.cfg.DataDir, "uploads") }

type createUploadRequest struct {
	serviceEnvParams
	ContentSHA256 string `header:"X-Content-SHA256" json:"-" description:"Hex-encoded SHA-256 checksum of the uploaded archive."`
	Message       string `header:"X-Servera-Message" json:"-" description:"Deployment message, truncated to 200 characters."`
}

func (s *Server) createUpload(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if sv.Kind == "database" {
		writeError(w, http.StatusUnprocessableEntity, "databases cannot be deployed from source")
		return
	}
	if err := os.MkdirAll(s.uploadDir(), 0o700); err != nil {
		s.fail(w, err)
		return
	}
	id := ids.New()
	path := filepath.Join(s.uploadDir(), id.String()+".tar.gz")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		s.fail(w, err)
		return
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), http.MaxBytesReader(w, r.Body, maxUploadBytes))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || n == 0 {
		os.Remove(path)
		writeError(w, http.StatusBadRequest, "upload failed or empty")
		return
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if want := r.Header.Get("X-Content-SHA256"); want != "" && want != sum {
		os.Remove(path)
		writeError(w, http.StatusBadRequest, "checksum mismatch: the upload was corrupted in transit")
		return
	}
	inst, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	uid := principal(r.Context()).UserID
	cfg := inst.Config
	d := Deployment{ServiceID: sv.ID, EnvironmentID: env.ID, Trigger: "cli", TriggeredBy: &uid, Config: cfg, NodeID: inst.NodeID,
		Source: DeploymentSource{Upload: id.String(), UploadSHA256: sum, Message: truncate(r.Header.Get("X-Servera-Message"), 200)}}
	if err := s.store.CreateDeployment(r.Context(), &d); err != nil {
		s.fail(w, err)
		return
	}
	s.deployer.kick()
	s.audit(r, &sv.ProjectID, "deployment.upload", "deployment", &d.ID, map[string]any{"bytes": n})
	writeJSON(w, http.StatusCreated, d)
}

// agentDownloadUpload serves an upload to a node agent (node-token authenticated).
func (s *Server) agentDownloadUpload(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	node, err := s.store.NodeByToken(r.Context(), hashToken(tok))
	if err != nil || tok == "" {
		http.Error(w, "invalid node token", http.StatusUnauthorized)
		return
	}
	id, err := uuid.Parse(chiParam(r, "uploadID"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Only the node building a deployment of this upload may fetch it: source code is not
	// shared with every node of the installation.
	var building bool
	_ = s.store.db.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM deployments WHERE source->>'upload'=$1 AND node_id=$2
		AND status `+sqlIn(inProgressStatuses())+`)`, id.String(), node.ID).Scan(&building)
	if !building {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(s.uploadDir(), id.String()+".tar.gz"))
}

// pruneUploads removes uploads no deployment from the last 14 days refers to.
func (s *Server) pruneUploads(ctx context.Context) {
	entries, err := os.ReadDir(s.uploadDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < 14*24*time.Hour {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".tar.gz")
		var inUse bool
		_ = s.store.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE source->>'upload'=$1 AND status = ANY($2))`, id, inUseStatuses()).Scan(&inUse)
		if !inUse {
			_ = os.Remove(filepath.Join(s.uploadDir(), e.Name()))
		}
	}
}

// ---- JSON log snapshots (CLI and MCP) ------------------------------------------------------------

// cliInstaller is the CLI's install script with this installation's version and address, so
// `curl …/cli/install.sh | sh` installs the CLI that matches the server.
func cliInstaller(version, publicURL string) []byte {
	return []byte(strings.NewReplacer("__SERVERA_VERSION__", version, "__SERVERA_URL__", strings.TrimRight(publicURL, "/")).
		Replace(string(scripts.CLIInstaller)))
}
