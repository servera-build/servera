package server

import (
	"bufio"
	"cmp"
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

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/words"
	"github.com/servera-build/servera/scripts"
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
	agent      string    // the coding agent that ran `servera login`, as it says itself; empty for a person
	project    uuid.UUID // the project linked to its folder, offered on the approval page
	ip         string    // where the request came from, shown on the approval page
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

type cliLoginStartRequest struct {
	Client    string `json:"client,omitempty" description:"The computer it runs on."`
	Agent     string `json:"agent,omitempty" description:"The coding agent that runs it, such as Claude Code; its token is named after it."`
	ProjectID string `json:"projectId,omitempty" description:"The project linked to the folder: offered on the approval page, never granted by itself."`
}

type cliLoginStartResponse struct {
	DeviceCode string `json:"deviceCode"`
	ExpiresIn  int    `json:"expiresIn" description:"Seconds before the login expires."`
	Interval   int    `json:"interval" description:"Seconds between polls."`
	UserCode   string `json:"userCode"`
	VerifyURL  string `json:"verifyUrl"`
}

func (s *Server) cliLoginStart(w http.ResponseWriter, r *http.Request) {
	var in cliLoginStartRequest
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
	if !s.loginLimiter.allow(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again in a minute")
		return
	}
	l := &cliLogin{deviceCode: hex.EncodeToString(randomBytes(32)), userCode: userCode(),
		client: words.Cut(strings.TrimSuffix(in.Client, ".local"), 80), // a Mac's name on its network, less its ending
		agent:  cleanAgent(in.Agent),
		ip:     s.clientIP(r), userAgent: words.Cut(r.UserAgent(), 120), created: time.Now()}
	l.project, _ = uuid.Parse(in.ProjectID)
	s.cli.mu.Lock()
	s.cli.gc()
	s.cli.byCode[l.deviceCode] = l
	s.cli.mu.Unlock()
	writeJSON(w, http.StatusCreated, cliLoginStartResponse{
		DeviceCode: l.deviceCode, UserCode: l.userCode,
		// No code in the link: the person types the code shown in their terminal, so a link
		// sent by someone else cannot get their own CLI approved.
		VerifyURL: s.requestURL(r) + "/cli-login",
		Interval:  2, ExpiresIn: int(cliLoginTTL.Seconds()),
	})
}

type cliLoginPollParams struct {
	DeviceCode string `path:"deviceCode" json:"-"`
}

type cliLoginToken struct {
	Token string `json:"token"`
}

func (s *Server) cliLoginPoll(w http.ResponseWriter, r *http.Request) {
	code := chiParam(r, "deviceCode")
	s.cli.mu.Lock()
	defer s.cli.mu.Unlock()
	l, ok := s.cli.byCode[code]
	switch {
	case !ok || time.Since(l.created) > cliLoginTTL:
		writeError(w, http.StatusGone, "the code has run out: run `servera login` again")
	case l.denied:
		delete(s.cli.byCode, code)
		writeError(w, http.StatusForbidden, "the sign-in was not allowed")
	case l.token == "":
		writeJSON(w, http.StatusAccepted, pendingResponse{Status: "pending"})
	case l.delivered:
		writeError(w, http.StatusGone, "token already delivered")
	default:
		l.delivered = true
		tok := l.token
		delete(s.cli.byCode, code)
		writeJSON(w, http.StatusOK, cliLoginToken{Token: tok})
	}
}

type cliLoginInfoRequest struct {
	Code string `query:"code" required:"true" json:"-"`
}

type cliLoginInfoResponse struct {
	Approved          bool      `json:"approved"`
	Client            string    `json:"client"`
	CreatedAt         time.Time `json:"createdAt"`
	IP                string    `json:"ip"`
	RequestedFromHere bool      `json:"requestedFromHere"`
	UserAgent         string    `json:"userAgent"`
	UserCode          string    `json:"userCode"`
	// Agent and Project are what the page offers first: "My agent, on this project" (ADR 0108).
	Agent   string           `json:"agent,omitempty" description:"The coding agent the command line says it runs under. When present, offer to limit it to a project first."`
	Project *cliLoginProject `json:"project,omitempty" description:"The project linked to the folder it was started in, when you can see it."`
}

type cliLoginProject struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// cliLoginInfo lets the approval page show what is being approved.
func (s *Server) cliLoginInfo(w http.ResponseWriter, r *http.Request) {
	s.cli.mu.Lock()
	l := s.cli.byUserCode(r.URL.Query().Get("code"))
	if l == nil || time.Since(l.created) > cliLoginTTL {
		s.cli.mu.Unlock()
		writeError(w, http.StatusNotFound, "this code is unknown or has run out")
		return
	}
	project := l.project
	out := cliLoginInfoResponse{
		UserCode: l.userCode, Client: l.client, Agent: l.agent, CreatedAt: l.created,
		IP: l.ip, UserAgent: l.userAgent, RequestedFromHere: l.ip == s.clientIP(r), Approved: l.token != "",
	}
	s.cli.mu.Unlock()
	if project != uuid.Nil && s.authorizeProject(r, project, "viewer") == nil {
		if p, err := s.store.GetProject(r.Context(), project); err == nil {
			out.Project = &cliLoginProject{ID: p.ID, Name: p.Name}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// agentTokenFor is how long a token made for an agent lasts.
const agentTokenFor = 30 * 24 * time.Hour

type cliLoginApproveRequest struct {
	UserCode string `json:"userCode"`
	Approve  bool   `json:"approve,omitempty" description:"True to approve or false to deny."`
	// ProjectID is the answer to "what is it for": an agent, on this project.
	ProjectID *uuid.UUID `json:"projectId,omitempty" description:"For an agent: its token sees and changes only this project, and ends after 30 days. Omitted: everything the person may do."`
}

func (s *Server) cliLoginApprove(w http.ResponseWriter, r *http.Request) {
	var in cliLoginApproveRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	p := principal(r.Context())
	// Approving mints a full token: only a person may do it, signed in to the dashboard or on a
	// paired phone (which asks for Face ID first). Other API tokens may not.
	via, expires := "cli-login", (*time.Time)(nil)
	if p.Kind != "session" {
		if p.Scope == nil || !s.store.isDeviceToken(r.Context(), p.Scope.TokenID) {
			writeError(w, http.StatusForbidden, "approve a sign-in in the dashboard or on a paired phone")
			return
		}
		via = "cli-login-phone"
	}
	var projects []uuid.UUID
	if in.Approve && in.ProjectID != nil {
		if err := s.authorizeProject(r, *in.ProjectID, "viewer"); err != nil {
			s.fail(w, err)
			return
		}
		projects = []uuid.UUID{*in.ProjectID}
		end := time.Now().Add(agentTokenFor)
		expires = &end
	}
	expires, err := s.capToken(r, expires)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.cli.mu.Lock()
	l := s.cli.byUserCode(in.UserCode)
	if l == nil || time.Since(l.created) > cliLoginTTL || l.token != "" || l.denied || l.approving {
		s.cli.mu.Unlock()
		writeError(w, http.StatusNotFound, "this code is unknown, has run out or was used already")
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
	name := cmp.Or(l.agent, "CLI")
	if projects != nil {
		name = cmp.Or(l.agent, "Agent")
	}
	if l.client != "" {
		name += " on " + l.client
	}
	// Every sign-in of the command line asks before it loses data or opens it to strangers.
	id, err := s.store.CreateScopedToken(r.Context(), p.UserID, name, hash, tok[:8], nil, projects, expires, true)
	if err != nil {
		s.cli.mu.Lock()
		l.approving = false
		s.cli.mu.Unlock()
		s.fail(w, err)
		return
	}
	s.store.Audit(r.Context(), nil, &p.UserID, p.actorKind(), "token.create", "api_token", &id, map[string]any{"name": name, "via": via, "projects": projects})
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

// gzipHeader is how every gzip file begins: its two marks and the one method there is.
const gzipHeader = "\x1f\x8b\x08"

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
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxUploadBytes))
	if head, _ := body.Peek(len(gzipHeader)); len(head) > 0 && string(head) != gzipHeader {
		writeError(w, http.StatusUnprocessableEntity, "the upload is not a gzipped tar archive (.tar.gz)")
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
	n, err := io.Copy(io.MultiWriter(f, h), body)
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
		Source: DeploymentSource{Upload: id.String(), UploadSHA256: sum, Message: words.Cut(r.Header.Get("X-Servera-Message"), 200)}}
	if err := s.store.CreateDeployment(r.Context(), &d); err != nil {
		s.fail(w, err)
		return
	}
	s.deployer.kick()
	s.audit(r, &sv.ProjectID, "deployment.upload", "deployment", &d.ID, map[string]any{"bytes": n})
	writeJSON(w, http.StatusCreated, d)
}

// agentDownloadUpload serves an upload to a node agent (its download token, or its own).
func (s *Server) agentDownloadUpload(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	node, err := s.store.NodeByDownload(r.Context(), tok)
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
	building := s.buildsUpload(r.Context(), node.ID, id)
	if !building { // one built on a build server is for that one alone (ADR 0120)
		_ = s.store.db.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM deployments WHERE source->>'upload'=$1 AND node_id=$2
			AND status `+sqlIn(inProgressStatuses())+` AND NOT `+buildsElsewhereSQL+`)`, id.String(), node.ID).Scan(&building)
	}
	if s.sends.loadedBy(id.String(), node.ID) {
		http.ServeFile(w, r, s.moveFile(id.String()))
		return
	}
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
