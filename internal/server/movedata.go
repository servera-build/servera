package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/words"
)

// The data of a move from Dokploy (ADR 0123). Its databases have no address the internet reaches, so
// they are not fetched: a person runs one command on Dokploy's server, which reads each database and
// each volume there and sends it here over HTTPS. The command is good for an hour, until it has begun to
// send, and what it runs has a token for each of them that takes one of them in, once.
//
// ponytail: the tokens live in memory, so a restart of Servera ends a copy, and the person makes a new
// command. Keep them in the database if copies of many hours have to outlive one.

const (
	// movePiece is how much of a dump goes in one request: less than the 100 MB that Cloudflare lets
	// through, and little enough to be sent again after a broken connection.
	movePiece      = 48 << 20
	moveCommandTTL = time.Hour
	// moveQuiet is how long nothing may come of a copy that has begun: the tables are counted at its end.
	moveQuiet = time.Hour
	// moveSpareDisk is what stays free on the control plane's server while it takes data in.
	moveSpareDisk = 2 << 30
)

// moveSend is a command that was made for an environment.
type moveSend struct {
	project, env uuid.UUID
	what         string // the project and the environment there
	url          string // where it sends
	token        []byte // hash of the one that fetches the script
	made         time.Time
	expires      time.Time
	begun        bool // something of it has arrived: the script is not given out any more
	items        []*moveItem
	over         context.Context // done once another command has taken its place, or the move is finished
	end          context.CancelFunc
	loading      sync.Mutex // one of them is put in place at a time: volumes of one app share its containers
}

// moveItem is one database, or one volume of an app.
type moveItem struct {
	send  *moveSend
	ms    MigrationService
	path  string // where the volume is mounted; empty for a database
	token []byte

	mu     sync.Mutex
	id     string // of the file it is received into, as an upload
	pieces int
	size   int64
	ended  atomic.Bool // set with mu held: nothing more is taken in, and what arrived is put in place
	quiet  *time.Timer
}

type moveSends struct {
	mu    sync.Mutex
	list  []*moveSend
	files map[string]uuid.UUID // an upload that a server is told to load, and which one
}

func (it *moveItem) name() string {
	if it.path != "" {
		return it.ms.Name + " " + it.path
	}
	return it.ms.Name
}

// is compares a token with a hash that is kept.
func isToken(token string, hash []byte) bool {
	return token != "" && subtle.ConstantTimeCompare(hashToken(token), hash) == 1
}

// script writes what a command runs, as often as it is asked for until something of it has arrived: sudo may
// be missing, or its password mistyped. Each has tokens of its own, so that only the last one can send.
func (m *moveSends) script(token string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.list {
		if c.begun || !isToken(token, c.token) || time.Now().After(c.expires) {
			continue
		}
		var b strings.Builder
		b.WriteString(moveScript(c.url, c.what))
		for _, it := range c.items {
			var token string
			token, it.token = newToken("svm_")
			app, service, _ := strings.Cut(it.ms.Container, "/")
			line := []string{"database", token, it.name(), app, service, it.ms.Engine}
			if it.path != "" {
				line[0], line[5] = "volume", it.path
			}
			b.WriteString(compose.ShellJoin(line) + "\n")
		}
		b.WriteString("finish\n")
		return b.String()
	}
	return ""
}

// item finds what a token takes in, which has begun with it. Nothing is taken in with one that is a day old.
func (m *moveSends) item(token string) *moveItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.list {
		for _, it := range c.items {
			if isToken(token, it.token) && time.Now().Before(c.expires.Add(24*time.Hour)) {
				c.begun = true
				return it
			}
		}
	}
	return nil
}

// receives says whether a copy is still being sent here, and not put in place already.
func (m *moveSends) receives(env uuid.UUID, cp MigrationCopy) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.list, func(c *moveSend) bool {
		return c.env == env && slices.ContainsFunc(c.items, func(it *moveItem) bool {
			return it.ms.ServiceID == cp.ServiceID && it.path == cp.Path && !it.ended.Load()
		})
	})
}

// drop ends the commands of a project, or of one environment of it, and returns what they were to send.
func (m *moveSends) drop(project, env uuid.UUID) (items []*moveItem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.list = slices.DeleteFunc(m.list, func(c *moveSend) bool {
		if c.project != project || env != uuid.Nil && c.env != env {
			return time.Now().After(c.expires.Add(48 * time.Hour))
		}
		c.end()
		items = append(items, c.items...)
		return true
	})
	return items
}

// loadedBy says whether a server is told to load an upload now.
func (m *moveSends) loadedBy(upload string, node uuid.UUID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.files[upload]
	return ok && at == node
}

type migrationCommandRequest struct {
	projectEnvParams
	ServiceIDs []uuid.UUID `json:"serviceIds,omitempty" description:"The services whose data is copied; all of them when empty."`
}

type migrationCommand struct {
	Command   string    `json:"command" description:"Runs once, as root on the server that Dokploy runs on: with sudo, where there is one."`
	ExpiresAt time.Time `json:"expiresAt"`
}

// POST /projects/{projectID}/migration/command?environment= {serviceIds?}: the command that copies the
// data of an environment from Dokploy's server. A new one takes the place of the last.
func (s *Server) postMigrationCommand(w http.ResponseWriter, r *http.Request) {
	m, envID, err := s.migrationCtx(r, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in migrationCommandRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	env := m.env(envID)
	switch {
	case env == nil:
		err = validationError{errors.New("query parameter environment is required")}
	case m.Source != sourceDokploy:
		err = conflictError{errors.New("Railway's databases are copied without a command")}
	case s.private():
		err = conflictError{errors.New(errPrivate("Dokploy's server can send its data here"))}
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	// Not at the address this browser uses: that may be .localhost, which is Dokploy's own server there.
	c := &moveSend{project: m.ProjectID, env: envID, what: m.SourceProjectName + " / " + env.Name, url: s.publicURL() + "/api/move", made: time.Now().UTC()}
	c.expires = c.made.Add(moveCommandTTL)
	c.over, c.end = context.WithCancel(context.Background())
	services, err := s.store.ListServices(r.Context(), m.ProjectID)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, ms := range env.Services {
		if ms.Container == "" || len(in.ServiceIDs) > 0 && !slices.Contains(in.ServiceIDs, ms.ServiceID) ||
			!slices.ContainsFunc(services, func(sv Service) bool { return sv.ID == ms.ServiceID }) { // deleted here since
			continue
		}
		// One that is still being sent is sent anew: whoever runs the command may have broken it off.
		if slices.ContainsFunc(env.Copies, func(cp MigrationCopy) bool {
			return cp.ServiceID == ms.ServiceID && cp.State == "running" && !s.sends.receives(envID, cp)
		}) {
			s.fail(w, conflictError{errors.New("the data of " + ms.Name + " is being put in place: wait until that is done")})
			return
		}
		if ms.Engine != "" {
			c.items = append(c.items, &moveItem{send: c, ms: ms})
		}
		vols, err := s.store.ServiceVolumes(r.Context(), ms.ServiceID, envID)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, at := range ms.Volumes {
			if volumeAt(vols, at) != nil {
				c.items = append(c.items, &moveItem{send: c, ms: ms, path: at})
			}
		}
	}
	if len(c.items) == 0 {
		s.fail(w, validationError{errors.New("nothing here can be copied from Dokploy")})
		return
	}
	if _, err := s.store.UpdateMigration(r.Context(), m.ProjectID, func(m *Migration) error {
		if m.FinishedAt != nil {
			return errMoveFinished(m)
		}
		m.env(envID).Command = &MoveCommand{MadeAt: c.made, ExpiresAt: c.expires}
		return nil
	}); err != nil {
		s.fail(w, err)
		return
	}
	token, hash := newToken("svm_")
	c.token = hash
	for _, it := range s.sends.drop(c.project, c.env) {
		if it.receiving() {
			it.fail(s, "A newer command took its place")
		}
	}
	s.sends.mu.Lock()
	s.sends.list = append(s.sends.list, c)
	s.sends.mu.Unlock()
	s.startMovedDatabases(r.Context(), c)
	s.audit(r, &m.ProjectID, "migration.copy", "project", &m.ProjectID, map[string]any{"environment": env.Name, "services": len(c.items)})
	writeJSON(w, http.StatusCreated, migrationCommand{ExpiresAt: c.expires,
		Command: "curl -fsSL -H 'Authorization: Bearer " + token + "' " + c.url + "/script | $(command -v sudo) bash"})
}

// volumeAt is the volume that is mounted at a path, nil when there is none.
func volumeAt(vols []Volume, at string) *Volume {
	if i := slices.IndexFunc(vols, func(v Volume) bool { return path.Clean(v.MountPath) == at }); i >= 0 {
		return &vols[i]
	}
	return nil
}

// startMovedDatabases deploys the databases of a copy that were only made: a dump needs a server to
// go into. The apps stay as they are.
func (s *Server) startMovedDatabases(ctx context.Context, c *moveSend) {
	uid := principal(ctx).UserID
	for _, it := range c.items {
		if it.path != "" {
			continue
		}
		if _, err := s.store.ActiveDeployment(ctx, it.ms.ServiceID, c.env); err == nil {
			continue
		}
		if last, err := s.store.ListDeployments(ctx, it.ms.ServiceID, c.env, 1); err == nil && len(last) > 0 && slices.Contains(inProgressStatuses(), last[0].Status) {
			continue
		}
		if _, err := s.enqueueDeployment(ctx, it.ms.ServiceID, c.env, "import", &uid); err != nil {
			s.log.Warn("move: start a database", "service", it.ms.Name, "err", err)
		}
	}
}

func bearer(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token
}

const moveRefused = "This command was used already or is too old: make a new one in Servera."

// GET /api/move/script: what the command runs. What is refused is a script too, since curl -f says
// nothing but the number of an error.
func (s *Server) sendMoveScript(w http.ResponseWriter, r *http.Request) {
	script := s.sends.script(bearer(r))
	if script == "" {
		script = "echo '" + moveRefused + "' >&2\nexit 1\n"
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, script)
}

// PUT /api/move/data/{piece}: the next piece of what a token takes in, or the last one again.
func (s *Server) takeMovePiece(w http.ResponseWriter, r *http.Request) {
	it := s.sends.item(bearer(r))
	n, err := strconv.Atoi(chiParam(r, "piece"))
	if it == nil || err != nil || n < 0 {
		http.Error(w, moveRefused, http.StatusGone)
		return
	}
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.ended.Load() {
		http.Error(w, "all of it was sent already", http.StatusGone)
		return
	}
	if it.send.over.Err() != nil {
		http.Error(w, moveRefused, http.StatusGone)
		return
	}
	if s.held() {
		w.Header().Set("Retry-After", "60")
		http.Error(w, errHeldText, http.StatusServiceUnavailable)
		return
	}
	// Whole pieces before it, one after the other: nothing can be missing between them.
	if n != it.pieces && n != it.pieces-1 || n == it.pieces && it.size != int64(n)*movePiece {
		http.Error(w, "that is not the next piece", http.StatusConflict)
		return
	}
	if home, err := s.homeNode(r.Context()); err == nil {
		if st, ok := s.hub.NodeStatus(home.ID); ok && st.Capacity.DiskFree > 0 && st.Capacity.DiskFree < moveSpareDisk {
			http.Error(w, "Servera's own server has only "+words.Bytes(float64(st.Capacity.DiskFree))+" of disk left", http.StatusInsufficientStorage)
			return
		}
	}
	if it.id == "" {
		if err := s.recordMove(it, func(cp *MigrationCopy) {
			*cp = MigrationCopy{ServiceID: it.ms.ServiceID, Path: it.path, State: "running", StartedAt: time.Now().UTC(), Counts: []protocol.ImportCount{}}
		}); err != nil {
			code := http.StatusInternalServerError
			if errors.As(err, new(conflictError)) {
				code = http.StatusConflict
			}
			http.Error(w, err.Error(), code)
			return
		}
		it.id = ids.New().String()
		it.quiet = time.AfterFunc(moveQuiet, func() { it.fail(s, "Nothing more came from Dokploy's server") })
	}
	it.quiet.Reset(moveQuiet)
	// A connection that is gone without a word would hold up the command that takes its place.
	defer context.AfterFunc(it.send.over, func() { _ = http.NewResponseController(w).SetReadDeadline(time.Now()) })()
	size, err := writePiece(s.moveFile(it.id), int64(n)*movePiece, http.MaxBytesReader(w, r.Body, movePiece))
	if err != nil {
		s.log.Warn("move: receive", "service", it.ms.Name, "err", err)
		http.Error(w, "this piece could not be kept", http.StatusInternalServerError)
		return
	}
	it.pieces, it.size = n+1, size
	w.WriteHeader(http.StatusNoContent)
}

// moveDir holds what has arrived, apart from the uploads: no token outlives a restart, so all of it goes at
// the next start.
func (s *Server) moveDir() string { return filepath.Join(s.cfg.DataDir, "moves") }

func (s *Server) moveFile(id string) string { return filepath.Join(s.moveDir(), id+".tar.gz") }

// writePiece puts what in holds at a place in a file, which ends there, and says how long it is now.
func writePiece(name string, at int64, in io.Reader) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if err := f.Truncate(at); err != nil {
		return 0, err
	}
	if _, err := f.Seek(at, io.SeekStart); err != nil {
		return 0, err
	}
	n, err := io.Copy(f, in)
	if err != nil {
		return 0, err
	}
	return at + n, f.Close()
}

// moveReport is what the script says at the end of a database or a volume.
type moveReport struct {
	failed   string
	pieces   int
	counts   map[string]int64
	warnings []string
}

func readMoveReport(in io.Reader) (moveReport, error) {
	rep := moveReport{pieces: -1, counts: map[string]int64{}}
	raw, err := io.ReadAll(in)
	for line := range strings.Lines(string(raw)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		switch {
		case len(f) == 2 && f[0] == "failed":
			rep.failed = words.Cut(f[1], 1000)
		case len(f) == 2 && f[0] == "warn":
			rep.warnings = append(rep.warnings, words.Cut(f[1], 1000))
		case len(f) == 2 && f[0] == "pieces":
			if n, err := strconv.Atoi(strings.TrimSpace(f[1])); err == nil {
				rep.pieces = n
			}
		case len(f) == 3 && f[0] == "count":
			if n, err := strconv.ParseInt(strings.TrimSpace(f[2]), 10, 64); err == nil {
				rep.counts[f[1]] = n
			}
		}
	}
	return rep, err
}

// POST /api/move/done: all of it was sent, or why not. What was received is then put in place, which
// the person follows here and not where the command runs.
func (s *Server) endMoveItem(w http.ResponseWriter, r *http.Request) {
	it := s.sends.item(bearer(r))
	if it == nil {
		http.Error(w, moveRefused, http.StatusGone)
		return
	}
	rep, err := readMoveReport(http.MaxBytesReader(w, r.Body, 16<<20))
	if err != nil {
		http.Error(w, "not a report", http.StatusBadRequest)
		return
	}
	it.mu.Lock()
	if it.ended.Load() {
		it.mu.Unlock()
		w.WriteHeader(http.StatusNoContent) // said again after a broken connection
		return
	}
	if it.send.over.Err() != nil {
		it.mu.Unlock()
		http.Error(w, moveRefused, http.StatusGone)
		return
	}
	if rep.failed == "" && (rep.pieces != it.pieces || it.pieces == 0) {
		rep.failed = "Not all of it arrived"
	}
	if rep.failed == "" {
		it.ended.Store(true)
		it.quiet.Stop()
	}
	it.mu.Unlock()
	if rep.failed != "" {
		it.fail(s, rep.failed)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.longRequests.Add(1)
	go func() {
		defer s.longRequests.Add(-1)
		defer os.Remove(s.moveFile(it.id))
		counts, err := s.loadMoved(context.Background(), it, rep)
		s.finishMoveItem(it, counts, rep.warnings, err)
	}()
	w.WriteHeader(http.StatusNoContent)
}

// receiving says whether some of it has arrived, and not all.
func (it *moveItem) receiving() bool {
	it.mu.Lock()
	defer it.mu.Unlock()
	return it.id != "" && !it.ended.Load()
}

// fail ends what was not all received.
func (it *moveItem) fail(s *Server, why string) {
	it.mu.Lock()
	if it.ended.Load() {
		it.mu.Unlock()
		return
	}
	it.ended.Store(true)
	if it.quiet != nil {
		it.quiet.Stop()
	}
	if it.id != "" {
		_ = os.Remove(s.moveFile(it.id))
	}
	it.mu.Unlock()
	s.finishMoveItem(it, nil, nil, errors.New(why))
}

func (s *Server) finishMoveItem(it *moveItem, counts []protocol.ImportCount, warnings []string, err error) {
	if err != nil {
		s.log.Warn("move: copy failed", "service", it.ms.Name, "err", err)
		if sv, gerr := s.store.GetService(context.Background(), it.ms.ServiceID); gerr == nil {
			s.importLog(context.Background(), sv, it.send.env, "✖ Copying data from Dokploy failed: %v", err)
		}
	}
	_ = s.recordMove(it, func(cp *MigrationCopy) {
		now := time.Now().UTC()
		cp.ServiceID, cp.Path, cp.FinishedAt, cp.State, cp.Error, cp.Counts, cp.Warnings = it.ms.ServiceID, it.path, &now, "done", "", counts, warnings
		if cp.StartedAt.IsZero() {
			cp.StartedAt = now
		}
		if cp.Counts == nil {
			cp.Counts = []protocol.ImportCount{}
		}
		if err != nil {
			cp.State, cp.Error, cp.Warnings = "failed", upperFirst(err.Error()), nil
		}
	})
}

// recordMove writes down how a copy stands, and with it how long its command is still waited for: until all
// of it has ended, or nothing has come for a while. It refuses once the move is finished.
func (s *Server) recordMove(it *moveItem, fn func(cp *MigrationCopy)) error {
	_, err := s.store.UpdateMigration(context.Background(), it.send.project, func(m *Migration) error {
		if m.FinishedAt != nil {
			return errMoveFinished(m)
		}
		e := m.env(it.send.env)
		if e == nil {
			return nil
		}
		if e.Command == nil || !e.Command.MadeAt.Equal(it.send.made) {
			fn(e.copyAt(it.ms.ServiceID, it.path))
			return nil // a newer one's
		}
		// A command that has begun copies all it was made for anew. What an earlier one brought counts no more:
		// broken off after the first, this one would leave the rest as old as it was and look complete.
		e.Copies = slices.DeleteFunc(e.Copies, func(cp MigrationCopy) bool {
			return cp.State == "done" && cp.FinishedAt != nil && cp.FinishedAt.Before(it.send.made) &&
				slices.ContainsFunc(it.send.items, func(o *moveItem) bool { return o.ms.ServiceID == cp.ServiceID && o.path == cp.Path })
		})
		fn(e.copyAt(it.ms.ServiceID, it.path))
		if !slices.ContainsFunc(it.send.items, func(o *moveItem) bool { return !o.ended.Load() }) {
			e.Command = nil
		} else if until := time.Now().UTC().Add(moveQuiet); until.After(e.Command.ExpiresAt) {
			e.Command.ExpiresAt = until
		}
		return nil
	})
	if err != nil {
		s.log.Warn("migration: record copy", "service", it.ms.Name, "err", err)
	}
	return err
}

// loadMoved puts what was received in place, after a backup of what is there, and says what was counted.
func (s *Server) loadMoved(ctx context.Context, it *moveItem, rep moveReport) (counts []protocol.ImportCount, err error) {
	sv, err := s.store.GetService(ctx, it.ms.ServiceID)
	if err != nil {
		return nil, err
	}
	sum, err := fileSum(s.moveFile(it.id))
	if err != nil {
		return nil, err
	}
	up := &protocol.Upload{ID: it.id, SHA256: sum}
	env := it.send.env
	if it.path == "" {
		s.importLog(ctx, sv, env, "Received %s from Dokploy; waiting for %s to run", words.Bytes(float64(it.size)), sv.Name)
		if _, err := s.waitActive(ctx, sv.ID, env, 15*time.Minute); err != nil {
			return nil, err
		}
	}
	it.send.loading.Lock()
	defer it.send.loading.Unlock()
	if m, err := s.store.ProjectMigration(ctx, it.send.project); err != nil {
		return nil, err
	} else if m.FinishedAt != nil {
		return nil, errMoveFinished(m)
	}
	err = s.restores.run(ctx, sv.ID, env, "import", nil, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
		defer cancel()
		if it.path != "" {
			return s.loadMovedVolume(ctx, sv, env, it.path, up)
		}
		dep, err := s.store.ActiveDeployment(ctx, sv.ID, env)
		if err != nil || dep.NodeID == nil {
			return errors.New("the database is not running")
		}
		back, err := s.lendUpload(up.ID, *dep.NodeID)
		if err != nil {
			return err
		}
		defer back()
		res, err := s.copyDatabase(ctx, sv, env, protocol.ImportDBRequest{Upload: up})
		if err != nil {
			return err
		}
		counts = withSource(res.Counts, rep.counts)
		rep.warnings = append(rep.warnings, res.Warnings...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.importLog(ctx, sv, env, "✔ Data copied from Dokploy")
	if it.path == "" {
		if line := countsSummary(engineOf(sv.Template), "Dokploy", counts); line != "" {
			s.importLog(ctx, sv, env, "%s", line)
		}
		if names := s.redeployReferencing(ctx, sv, env, "data-import"); len(names) > 0 {
			s.importLog(ctx, sv, env, "Restarting the services that use it: %v", names)
		}
	}
	for _, line := range rep.warnings {
		s.importLog(ctx, sv, env, "⚠ %s", line)
	}
	return counts, nil
}

// lendUpload lets a server download an upload until it is given back.
func (s *Server) lendUpload(id string, node uuid.UUID) (back func(), err error) {
	if !s.hub.hasFeature(node, protocol.FeatureUploads) {
		return nil, errors.New("this server's agent is older than copies from Dokploy: update Servera on it (Settings → Updates → Update Servers), then copy again")
	}
	s.sends.mu.Lock()
	defer s.sends.mu.Unlock()
	if s.sends.files == nil {
		s.sends.files = map[string]uuid.UUID{}
	}
	s.sends.files[id] = node
	return func() {
		s.sends.mu.Lock()
		defer s.sends.mu.Unlock()
		delete(s.sends.files, id)
	}, nil
}

// loadMovedVolume fills a volume. One of an app that never ran is put on the server the app will run on,
// so that the app finds its files the first time it starts.
func (s *Server) loadMovedVolume(ctx context.Context, sv Service, env uuid.UUID, at string, up *protocol.Upload) error {
	vols, err := s.store.ServiceVolumes(ctx, sv.ID, env)
	if err != nil {
		return err
	}
	v := volumeAt(vols, at)
	if v == nil {
		return errors.New("it has no volume at " + at + " any more")
	}
	node, err := s.placeService(ctx, sv.ID, env)
	if err != nil {
		return err
	}
	back, err := s.lendUpload(up.ID, node)
	if err != nil {
		return err
	}
	defer back()
	// One that had a server may hold something, whether its app runs or not.
	if v.NodeID != nil {
		if _, err := s.runVolumeBackup(ctx, sv, *v, env, "pre-import"); err != nil {
			return fmt.Errorf("the backup of what the volume holds failed, nothing was copied: %w", err)
		}
	}
	return s.hub.RequestOK(ctx, node, protocol.RequestVolumeRestore, protocol.VolumeRestoreRequest{Volume: v.DockerName(), Upload: up}, nil, nil)
}

// withSource puts what was counted at the source beside what is here now; -1 is a side without a count.
func withSource(here []protocol.ImportCount, there map[string]int64) []protocol.ImportCount {
	out := []protocol.ImportCount{}
	seen := map[string]bool{}
	for _, c := range here {
		seen[c.Name], c.Source = true, -1
		if n, ok := there[c.Name]; ok {
			c.Source = n
		}
		out = append(out, c)
	}
	for name, n := range there {
		if !seen[name] {
			out = append(out, protocol.ImportCount{Name: name, Source: n, Target: -1})
		}
	}
	slices.SortFunc(out, func(a, b protocol.ImportCount) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func fileSum(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// moveScript is the first part of what the command runs: the functions that the lines after it call.
func moveScript(url, what string) string {
	var b bytes.Buffer
	b.WriteString("#!/usr/bin/env bash\n# Sends the data of " + strings.Map(func(r rune) rune {
		if r < ' ' {
			return ' '
		}
		return r
	}, what) + " to Servera. It only reads here: nothing is stopped or changed.\n")
	b.WriteString("url=" + compose.ShellJoin([]string{url}) + "\npiece=" + strconv.Itoa(movePiece>>20) + "\n") // in MiB
	for _, engine := range []string{dbengine.Postgres, dbengine.MySQL, dbengine.Mongo, dbengine.Redis} {
		shell, script, _ := dbengine.Dump(engine)
		b.WriteString("shell_" + engine + "=" + shell + "\ndump_" + engine + "=" + compose.ShellJoin([]string{script}) + "\n")
	}
	b.WriteString(moveFunctions)
	return b.String()
}

const moveFunctions = `set -u -o pipefail
if [ "$(id -u)" != 0 ]; then echo "Run this as root." >&2; exit 1; fi
for t in docker curl dd tar find gzip awk; do
  command -v "$t" >/dev/null || { echo "This server has no $t, which the copy needs." >&2; exit 1; }
done
tar --version | grep GNU >/dev/null || { echo "The copy needs GNU tar." >&2; exit 1; }
tmp=$(mktemp -d) || exit 1
bad=0; item=""
# What is broken off says so: else its copy stands as running for as long as Servera waits for more.
leave() {
  trap '' INT TERM HUP
  if [ -n "$item" ]; then
    printf 'failed\tThe command was stopped\n' >"$tmp/report"
    call 3 --data-binary "@$tmp/report" "$url/done"
  fi
  rm -rf "$tmp"
}
trap leave EXIT; trap 'exit 129' HUP; trap 'exit 130' INT; trap 'exit 143' TERM

# A request to Servera, made again when the connection breaks: curl does that by itself only from 7.71 on.
call() { # how often at most, and curl's arguments
  local most=$1 try=1 code; shift
  while :; do
    : >"$tmp/answer"
    code=$(curl -sS -o "$tmp/answer" -w '%{http_code}' --connect-timeout 30 --speed-limit 1 --speed-time 120 -H "@$tmp/auth" "$@" 2>"$tmp/curl") ||
      case "$code" in 2*) code=000 ;; esac
    case "$code" in
      2*) return 0 ;;
      507) return 1 ;;
      '' | 0* | 1* | 408 | 429 | 5*) ;;
      *) return 1 ;;
    esac
    [ "$try" -lt "$most" ] || return 1
    sleep $((try * 5)); try=$((try + 1))
  done
}
refusal() {
  [ -s "$tmp/answer" ] || [ -s "$tmp/curl" ] || echo "Servera answered with an error" >"$tmp/curl"
  { head -c 300 "$tmp/answer"; head -c 300 "$tmp/curl"; } | tr '\n\t' '  '
}
begin() { # token name
  printf 'Authorization: Bearer %s\n' "$1" >"$tmp/auth"
  rm -f "$tmp/refused"; : >"$tmp/pieces"; : >"$tmp/said"; : >"$tmp/report"
  item=$2; echo "$2"
}
# One piece at a time, kept until it has arrived, so that it can be sent again.
send() {
  local n=0
  while dd bs=1M count="$piece" iflag=fullblock status=none of="$tmp/piece" 2>"$tmp/refused" || return 1; [ -s "$tmp/piece" ]; do
    call 8 -T "$tmp/piece" "$url/data/$n" || { refusal >"$tmp/refused"; return 1; }
    echo x >>"$tmp/pieces"; printf .
    n=$((n + 1))
  done
}
end() { # status
  local why=""
  if [ "$1" = 0 ]; then
    printf 'pieces\t%s\n' "$(wc -l <"$tmp/pieces")" >>"$tmp/report"
  else
    why=$(cat "$tmp/refused" 2>/dev/null)
    [ -n "$why" ] || why=$(grep -v -E "^(count|warn)$(printf '\t')" "$tmp/said" | tail -n 3 | tr '\n\t' '  ' | head -c 600)
    [ -n "$why" ] || why="It could not be read on the Dokploy server"
    printf 'failed\t%s\n' "$why" >"$tmp/report"
  fi
  call 8 --data-binary "@$tmp/report" "$url/done" || why=${why:-"Servera did not take the end of it: $(refusal)"}
  item=""
  if [ -z "$why" ]; then
    echo "  sent"; grep "^warn$(printf '\t')" "$tmp/report" | cut -f 2- | sed 's/^/  /'
  else
    echo "  failed: $why"; bad=1
  fi
}
container() { # app, service of a Compose file, more for docker ps
  local app=$1 service=$2; shift 2
  if [ -n "$service" ]; then
    docker ps -q "$@" --filter "label=com.docker.compose.project=$app" --filter "label=com.docker.compose.service=$service"
    docker ps -q "$@" --filter "label=com.docker.swarm.service.name=${app}_$service"
  else
    docker ps -q "$@" --filter "label=com.docker.swarm.service.name=$app"
  fi | awk 'NR == 1'
}
database() { # token name app service engine
  begin "$1" "$2"
  local c shell="shell_$5" dump="dump_$5"
  c=$(container "$3" "$4")
  if [ -z "$c" ]; then echo "It does not run on this server" >"$tmp/said"; end 1; return; fi
  docker exec "$c" "${!shell}" -c "${!dump}" 2>"$tmp/said" </dev/null | send
  local ok=$?
  grep -E "^(count|warn)$(printf '\t')" "$tmp/said" >"$tmp/report"
  end "$ok"
}
volume() { # token name app service path
  begin "$1" "$2"
  local c src=""
  c=$(container "$3" "$4"); [ -n "$c" ] || c=$(container "$3" "$4" -a)
  # An app that was stopped on Dokploy has no container any more: its service still knows its volumes.
  if [ -z "$c" ]; then src=$(stopped "$3${4:+_$4}" "$5"); fi
  [ -n "$src" ] || [ -z "$c" ] || src=$(docker inspect -f '{{range .Mounts}}{{.Destination}}{{"\t"}}{{.Source}}{{"\n"}}{{end}}' "$c" | at="$5" awk -F '\t' '{ d = $1; if (d != "/") sub(/\/+$/, "", d) } d == ENVIRON["at"] { print $2; exit }')
  if [ -z "$src" ] || [ ! -d "$src" ]; then echo "Its app has no folder at $5 on this server" >"$tmp/said"; end 1; return; fi
  files "$src" | gzip -1 | send
  local ok=$? changed
  changed=$(grep -c -E 'file changed as we read it|No such file|File removed' "$tmp/said")
  if [ "$changed" -gt 0 ]; then printf 'warn\t%s: %s of its files changed while they were copied. Stop the app on Dokploy and copy again to have them whole.\n' "$5" "$changed" >"$tmp/report"; fi
  end "$ok"
}
stopped() { # Swarm service, path
  local from
  from=$(docker service inspect -f '{{range .Spec.TaskTemplate.ContainerSpec.Mounts}}{{.Target}}{{"\t"}}{{.Type}}{{"\t"}}{{.Source}}{{"\n"}}{{end}}' "$1" 2>/dev/null | at="$2" awk -F '\t' '{ d = $1; if (d != "/") sub(/\/+$/, "", d) } d == ENVIRON["at"] { print $2 "\t" $3; exit }')
  case "$from" in
    volume*) docker volume inspect -f '{{.Mountpoint}}' "${from#*$'\t'}" 2>/dev/null ;;
    bind*) printf '%s\n' "${from#*$'\t'}" ;;
  esac
}
# Files, folders and links, with their owners. A file that goes or changes meanwhile is no failure.
files() {
  (
    cd "$1" || exit 1
    find . \( -type f -o -type d -o -type l \) -print0 2>/dev/null | LC_ALL=C tar --create --file=- --no-recursion --hard-dereference --numeric-owner --null --files-from=- 2>"$tmp/said"
    code=$?
    if [ "$code" -gt 1 ] && ! grep -v -E 'No such file|File removed|file changed as we read it|Exiting with failure status' "$tmp/said" | grep -q .; then code=0; fi
    [ "$code" -le 1 ]
  )
}
finish() {
  if [ "$bad" = 0 ]; then
    echo "All of it was sent. Servera puts it in place now: follow it there, on the map of the project."
  else
    echo "Not all of it was sent. Servera says what is missing, on the map of the project." >&2; exit 1
  fi
}
`
