package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/protocol"
)

// ---- interactive exec (servera ssh / servera connect) ------------------------------------------
//
// GET /api/v1/services/{id}/exec?environment=…&mode=shell|db|cmd&cmd=["ls","-la"]&tty=1&cols=&rows=
// upgrades to a WebSocket. Client → server: {"type":"stdin","data":"<b64>"}, {"type":"resize",
// "cols":N,"rows":N}, {"type":"eof"}. Server → client: {"type":"stdout"|"stderr","data":"<b64>"},
// {"type":"exit","code":N}, {"type":"error","message":"…"}.

type execMsg struct {
	Type    string `json:"type"`
	Data    string `json:"data,omitempty"`
	Cols    uint   `json:"cols,omitempty"`
	Rows    uint   `json:"rows,omitempty"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// dbShell is the database client command for a template, run inside its own container, so
// nothing has to be installed locally.
func dbShell(template string) ([]string, error) {
	facts := dbengine.Of(template)
	switch facts.Engine {
	case "postgres":
		return []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" exec psql -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"`}, nil
	case "mysql":
		return []string{"sh", "-c", `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec "` + facts.Client + `" -h 127.0.0.1 -u root "$MYSQL_DATABASE"`}, nil
	case "redis":
		return []string{"sh", "-c", `REDISCLI_AUTH="$REDIS_PASSWORD" exec "` + facts.Client + `"`}, nil
	case "mongo":
		return []string{"sh", "-c", `exec mongosh -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin`}, nil
	}
	return nil, errors.New("this service is not a database")
}

func (s *Server) execWS(w http.ResponseWriter, r *http.Request) {
	needs := "member"
	sv, env, err := s.serviceCtx(r, needs, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	// A shell in a database is a superuser's: writing to it is an admin's, as in the database
	// browser (ADR 0042).
	if sv.Kind == "database" {
		needs = "admin"
		if err := s.authorizeProject(r, sv.ProjectID, needs); err != nil {
			s.fail(w, err)
			return
		}
	}
	q := r.URL.Query()
	var cmd []string
	switch q.Get("mode") {
	case "", "shell":
		cmd = []string{"sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash; else exec sh; fi"}
	case "db":
		if cmd, err = dbShell(sv.Template); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	case "cmd":
		if err := json.Unmarshal([]byte(q.Get("cmd")), &cmd); err != nil || len(cmd) == 0 {
			writeError(w, http.StatusUnprocessableEntity, `cmd must be a JSON array, e.g. ["ls","-la"]`)
			return
		}
	default:
		writeError(w, http.StatusUnprocessableEntity, "mode must be shell, db or cmd")
		return
	}
	dep, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID)
	if err != nil || dep.NodeID == nil {
		writeError(w, http.StatusConflict, "the service has no running deployment")
		return
	}
	replica, _ := strconv.Atoi(q.Get("replica"))
	replicas := dep.Config.Defaults().Deploy.Replicas
	if len(dep.ReplicaNodes) > 0 {
		replicas = len(dep.ReplicaNodes)
	}
	if replica < 0 || replica >= replicas {
		writeError(w, http.StatusUnprocessableEntity, "no such replica")
		return
	}
	r, ok := s.askFirst(w, r, askExec)
	if !ok {
		return
	}
	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	s.audit(r, &sv.ProjectID, "service.exec", "service", &sv.ID, map[string]any{"mode": q.Get("mode"), "cmd": cmd})
	s.lookedAt(r.Context(), sv.ID)

	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Hour)
	defer cancel()
	// A session ends when its token is revoked or its person signed out, deactivated or without the role,
	// and one in a database with its yes: after an hour, or when a person takes it back (ADR 0108). Only
	// the command does: the connection still says why.
	work, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	yes, asked := approvedBy(r.Context())
	go func() {
		look := time.NewTicker(2 * time.Second)
		defer look.Stop()
		for {
			select {
			case <-work.Done():
				return
			case <-look.C:
				if why := s.accessOver(r, &sv.ProjectID, needs, yes); why != nil {
					stop(why)
					return
				}
			}
		}
	}()

	out := make(chan execMsg, 256)
	send, wait, err := s.hub.Interactive(work, dep.NodeOf(replica), protocol.RequestExecTTY, protocol.ExecTTYRequest{
		Container: workloadName(sv.Slug, dep.ID, replica), Cmd: cmd, TTY: q.Get("tty") != "0",
		Cols: uint(max(cols, 0)), Rows: uint(max(rows, 0)), LeaveNothing: asked,
	}, func(lines []protocol.LogLine) {
		for _, l := range lines {
			t := "stdout"
			if l.Stream == "b64err" {
				t = "stderr"
			}
			select {
			case out <- execMsg{Type: t, Data: l.Line}:
			case <-ctx.Done():
			}
		}
	})
	if err != nil {
		_ = wsjson.Write(ctx, ws, execMsg{Type: "error", Message: err.Error()})
		return
	}

	// client → agent
	go func() {
		for {
			var m execMsg
			if err := wsjson.Read(ctx, ws, &m); err != nil {
				cancel()
				return
			}
			switch m.Type {
			case "stdin":
				data, err := base64.StdEncoding.DecodeString(m.Data)
				if err == nil {
					_ = send(protocol.Input{Data: data})
				}
			case "resize":
				_ = send(protocol.Input{Cols: m.Cols, Rows: m.Rows})
			case "eof":
				_ = send(protocol.Input{EOF: true})
			}
		}
	}()
	// agent → client
	done := make(chan protocol.Result, 1)
	go func() {
		res, err := wait()
		if err != nil {
			res = protocol.Result{Error: err.Error()}
		}
		done <- res
	}()
	for {
		select {
		case m := <-out:
			if err := wsjson.Write(ctx, ws, m); err != nil {
				return
			}
		case res := <-done:
			// Flush remaining output, then report the exit code.
			for len(out) > 0 {
				_ = wsjson.Write(ctx, ws, <-out)
			}
			if over := new(sessionEnd); errors.As(context.Cause(work), over) {
				_ = wsjson.Write(ctx, ws, execMsg{Type: "error", Message: over.Error()})
			} else if !res.OK {
				_ = wsjson.Write(ctx, ws, execMsg{Type: "error", Message: res.Error})
			} else {
				var er protocol.ExecResult
				_ = json.Unmarshal(res.Data, &er)
				_ = wsjson.Write(ctx, ws, execMsg{Type: "exit", Code: er.ExitCode})
			}
			_ = ws.Close(websocket.StatusNormalClosure, "")
			return
		case <-ctx.Done():
			return
		}
	}
}

// sessionEnd is why an open session may not go on.
type sessionEnd struct{ error }

// sessionOver tells why the token or the yes behind an open session does not stand any more; nil while
// both do, and while that cannot be read.
func (s *Store) sessionOver(ctx context.Context, token uuid.UUID, yes approval) error {
	var signedIn, allowed, hourOver bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM api_tokens t JOIN users u ON u.id=t.user_id
				WHERE t.id=$1 AND (t.expires_at IS NULL OR t.expires_at > now()) AND u.disabled_at IS NULL),
			EXISTS (SELECT 1 FROM approvals WHERE id=$2 AND state='allowed'),
			EXISTS (SELECT 1 FROM approvals WHERE id=$2 AND state='allowed' AND expires_at <= now())`, token, yes.ID).Scan(&signedIn, &allowed, &hourOver)
	switch {
	case hourOver, yes.ID != uuid.Nil && !yes.ExpiresAt.After(time.Now()): // the second also when that could not be read
		return sessionEnd{errors.New("the hour this was allowed for is over: run it again to ask again")}
	case err != nil:
		return nil
	case !signedIn:
		return sessionEnd{errors.New("this token was revoked")}
	case yes.ID != uuid.Nil && !allowed:
		return sessionEnd{errors.New("the yes for this was taken back. Do not try another way.")}
	}
	return nil
}

// accessOver tells why the person behind an open session or stream may not go on with it: signed out,
// deactivated, or without the role it needs on the project (nil: none asked). nil while they may, and
// while that cannot be read.
func (s *Server) accessOver(r *http.Request, project *uuid.UUID, min string, yes approval) error {
	p := principal(r.Context())
	if p.Kind == "token" {
		if why := s.store.sessionOver(r.Context(), p.Scope.TokenID, yes); why != nil {
			return why
		}
	} else if stands, err := s.store.sessionStands(r.Context(), p.UserID, currentSessionHash(r), time.Time{}); err == nil && !stands {
		return sessionEnd{errors.New("you are signed out: sign in again")}
	}
	if project == nil {
		return nil
	}
	if err := s.authorizeProject(r, *project, min); errors.Is(err, ErrNotFound) || errors.Is(err, errForbidden) {
		return sessionEnd{errors.New("you no longer have access to this service")}
	}
	return nil
}

// streamLook is how often an open stream asks again whether its person may read it.
const streamLook = 5 * time.Second

// whileAllowed is r, cancelled once its person may not go on (accessOver): a stream opened before an
// account was deactivated ends with the account.
func (s *Server) whileAllowed(r *http.Request, project *uuid.UUID, min string) (*http.Request, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.Context())
	r = r.WithContext(ctx)
	go func() {
		look := time.NewTicker(streamLook)
		defer look.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-look.C:
				if s.accessOver(r, project, min, approval{}) != nil {
					cancel()
					return
				}
			}
		}
	}()
	return r, cancel
}

// ---- restart, down, environment and volume deletion, cron -----------------------------------------

// restartDeployment restarts the containers of a running deployment without rebuilding.
func (s *Server) restartDeployment(w http.ResponseWriter, r *http.Request) {
	d, sv, err := s.deploymentFromURL(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if d.NodeID == nil || !slices.Contains(currentStatuses(), d.Status) {
		writeError(w, http.StatusConflict, "only running deployments can be restarted")
		return
	}
	// Every node running one of its replicas restarts its own (ADR 0031).
	for _, node := range d.Nodes() {
		if err := s.hub.RequestOK(r.Context(), node, protocol.RequestRestart, protocol.RestartRequest{DeploymentID: d.ID.String()}, nil, nil); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
	}
	s.audit(r, &sv.ProjectID, "deployment.restart", "deployment", &d.ID, nil)
	w.WriteHeader(http.StatusNoContent)
}

type deleteEnvironmentRequest struct {
	projectEnvironmentParams
	ConfirmName string `json:"confirmName" description:"The environment's name, typed to confirm."`
	// SkipFinalBackup is only sent after the person saw why the backup failed, as for a project.
	SkipFinalBackup bool `json:"skipFinalBackup,omitempty" description:"Delete even when a final backup fails (409 final_backup_failed)."`
}

func (deleteEnvironmentRequest) ForceRequestBody() {}

func (s *Server) deleteEnvironment(w http.ResponseWriter, r *http.Request) {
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
	env, err := s.store.GetEnvironment(r.Context(), envID)
	if err != nil || env.ProjectID != p.ID {
		s.fail(w, ErrNotFound)
		return
	}
	var in deleteEnvironmentRequest
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.ConfirmName != env.Name {
		writeError(w, http.StatusUnprocessableEntity, "type the environment name to confirm deletion")
		return
	}
	r = unhurried(r)
	envs, _ := s.store.ListEnvironments(r.Context(), p.ID)
	if len(envs) <= 1 {
		writeError(w, http.StatusConflict, "a project needs at least one environment; delete the project instead")
		return
	}
	// A preview's databases hold a pull request's test data: no final backup (ADR 0041).
	var preview bool
	_ = s.store.db.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM previews WHERE environment_id=$1)`, env.ID).Scan(&preview)
	audit := map[string]string{"name": env.Name}
	if !preview {
		if err := s.finalBackups(r.Context(), p.ID, []Environment{env}, in.SkipFinalBackup); err != nil {
			if !in.SkipFinalBackup {
				writeJSON(w, http.StatusConflict, finalBackupFailed(err))
				return
			}
			audit["skippedFinalBackup"] = err.Error()
		}
	}
	// A preview's environment deleted by hand keeps its pull request from getting another until
	// it is reopened (ADR 0041).
	if _, err := s.store.db.Exec(r.Context(), `UPDATE previews SET state='dismissed', environment_id=NULL, updated_at=now()
		WHERE environment_id=$1`, env.ID); err != nil {
		s.fail(w, err)
		return
	}
	var keep *deletion
	if !preview {
		keep = s.newDeletion(r, deletedEnvironment, env.ID, env.Name, p.ID)
	}
	if err := s.store.RemoveEnvironment(r.Context(), env.ID, keep); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "environment.delete", "environment", &env.ID, audit)
	go s.reconcileBuckets(context.Background())
	s.hub.PushAll(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

type deleteVolumeRequest struct {
	serviceEnvParams
	VolumeID uuid.UUID `path:"volumeID" json:"-"`
}

// deleteVolume deletes a volume nothing runs with: its service is stopped, or no deploy has mounted it
// yet. Until its data is removed it can be put back (ADR 0100). A volume of another service is only taken
// away from this one (ADR 0138), under the same condition.
func (s *Server) deleteVolume(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	volID, err := uuidParam(r, "volumeID")
	if err != nil {
		s.fail(w, err)
		return
	}
	vols, err := s.store.ServiceVolumes(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	i := slices.IndexFunc(vols, func(v Volume) bool { return v.ID == volID })
	if i < 0 {
		s.fail(w, ErrNotFound)
		return
	}
	v := vols[i]
	if v.ownedBy(sv.ID) {
		if err := s.store.usedByOthers(r.Context(), `v.id=$1`, v.ID); err != nil {
			s.fail(w, err) // stopping it, which is asked for next, would not help
			return
		}
	}
	if _, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID); err == nil {
		waits, err := s.volumeWaits(r.Context(), volID, sv.ID, env.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		if !waits {
			doing := "deleting its volume"
			if !v.ownedBy(sv.ID) {
				doing = "taking the shared volume away from it"
			}
			writeError(w, http.StatusConflict, "stop the service before "+doing+" (servera down)")
			return
		}
	}
	if !v.ownedBy(sv.ID) {
		s.detachVolume(w, r, sv, v)
		return
	}
	if err := s.store.SoftDeleteVolume(r.Context(), volID, sv.ID, env.ID, s.newDeletion(r, deletedVolume, volID, sv.Name+" volume", sv.ProjectID)); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "volume.delete", "volume", &volID, nil)
	w.WriteHeader(http.StatusNoContent)
}

// detachVolume takes another service's volume away from sv, which does not run with it.
func (s *Server) detachVolume(w http.ResponseWriter, r *http.Request, sv Service, v Volume) {
	under, err := s.store.InFlightDeployments(r.Context(), v.EnvironmentID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if d, ok := under[sv.ID]; ok && !d.CreatedAt.Before(v.since) { // it is about to run with it
		writeError(w, http.StatusConflict, "a deployment of "+sv.Name+" is under way: stop it before you remove the volume")
		return
	}
	if stopping, err := s.stillMounts(r.Context(), v, sv.ID); err != nil {
		s.fail(w, err)
		return
	} else if stopping { // it would be started again without its folder
		writeError(w, http.StatusConflict, sv.Name+" is still stopping: wait until it has stopped, then take the volume away from it")
		return
	}
	if err := s.store.DetachVolume(r.Context(), v.ID, sv.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &sv.ProjectID, "volume.detach", "volume", &v.ID, sharedWith(v, sv))
	w.WriteHeader(http.StatusNoContent)
}

type runCronResponse struct {
	Status string `json:"status" enum:"started"`
}

// runCronNow runs a cron service once, outside its schedule.
func (s *Server) runCronNow(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	dep, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID)
	if err != nil {
		writeError(w, http.StatusConflict, "deploy the service before running it")
		return
	}
	if dep.Config.Deploy.CronSchedule == "" {
		writeError(w, http.StatusConflict, "the service runs without a cron schedule: deploy it with one first")
		return
	}
	if _, busy := s.cronRunning.Load(cronKey(sv.ID, env.ID)); busy {
		writeError(w, http.StatusConflict, "the last run has not ended yet: stop it first, or wait")
		return
	}
	s.audit(r, &sv.ProjectID, "cron.run", "service", &sv.ID, nil)
	uid := principal(r.Context()).UserID
	go s.runCron(context.Background(), sv.ID, env.ID, cronByHand, &uid)
	writeJSON(w, http.StatusAccepted, runCronResponse{Status: "started"})
}
