package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/internal/protocol"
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

// dbShell is the database client command for an engine, run inside its own container, so
// nothing has to be installed locally.
func dbShell(engine string) ([]string, error) {
	switch engine {
	case "postgres":
		return []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" exec psql -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"`}, nil
	case "mysql":
		return []string{"sh", "-c", `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec "$(command -v mysql || command -v mariadb)" -h 127.0.0.1 -u root "$MYSQL_DATABASE"`}, nil
	case "redis":
		return []string{"sh", "-c", `REDISCLI_AUTH="$REDIS_PASSWORD" exec "$(command -v valkey-cli || command -v redis-cli)"`}, nil
	case "mongo":
		return []string{"sh", "-c", `exec mongosh -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin`}, nil
	}
	return nil, errors.New("this service is not a database")
}

func (s *Server) execWS(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, "member", true)
	if err != nil {
		s.fail(w, err)
		return
	}
	// A shell in a database is a superuser's: writing to it is an admin's, as in the database
	// browser (ADR 0042).
	if sv.Kind == "database" {
		if err := s.authorizeProject(r, sv.ProjectID, "admin"); err != nil {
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
		if cmd, err = dbShell(engineOf(sv.Template)); err != nil {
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
	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	s.audit(r, &sv.ProjectID, "service.exec", "service", &sv.ID, map[string]any{"mode": q.Get("mode"), "cmd": cmd})

	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Hour)
	defer cancel()

	out := make(chan execMsg, 256)
	send, wait, err := s.hub.Interactive(ctx, dep.NodeOf(replica), protocol.RequestExecTTY, protocol.ExecTTYRequest{
		Container: workloadName(sv.Slug, dep.ID, replica), Cmd: cmd, TTY: q.Get("tty") != "0",
		Cols: uint(max(cols, 0)), Rows: uint(max(rows, 0)),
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
			if !res.OK {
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

func (s *Server) deleteEnvironment(w http.ResponseWriter, r *http.Request) {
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
	env, err := s.store.GetEnvironment(r.Context(), envID)
	if err != nil || env.ProjectID != p.ID {
		s.fail(w, ErrNotFound)
		return
	}
	var in struct {
		ConfirmName string `json:"confirmName"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.ConfirmName != env.Name {
		writeError(w, http.StatusUnprocessableEntity, "type the environment name to confirm deletion")
		return
	}
	envs, _ := s.store.ListEnvironments(r.Context(), p.ID)
	if len(envs) <= 1 {
		writeError(w, http.StatusConflict, "a project needs at least one environment; delete the project instead")
		return
	}
	// A preview's databases hold a pull request's test data: no final backup (ADR 0041).
	var preview bool
	_ = s.store.db.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM previews WHERE environment_id=$1)`, env.ID).Scan(&preview)
	svcs, _ := s.store.ListServices(r.Context(), p.ID)
	for _, sv := range svcs {
		if engineOf(sv.Template) == "" || preview {
			continue
		}
		if _, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID); err != nil {
			continue
		}
		if _, err := s.runBackup(r.Context(), sv.ID, env.ID, "pre-delete"); err != nil {
			writeError(w, http.StatusConflict, fmt.Sprintf("final backup of %s failed, nothing was deleted: %v", sv.Name, err))
			return
		}
	}
	// A preview's environment deleted by hand keeps its pull request from getting another until
	// it is reopened (ADR 0041).
	if _, err := s.store.db.Exec(r.Context(), `UPDATE previews SET state='dismissed', environment_id=NULL, updated_at=now()
		WHERE environment_id=$1`, env.ID); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.RemoveEnvironment(r.Context(), env.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &p.ID, "environment.delete", "environment", &env.ID, map[string]string{"name": env.Name})
	go s.reconcileBuckets(context.Background())
	s.hub.PushAll(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

type deleteVolumeRequest struct {
	serviceEnvParams
	VolumeID uuid.UUID `path:"volumeID" json:"-"`
}

// deleteVolume soft-deletes a volume. Its data stays on the node until purged, so the
// deletion can be undone by support; a running service must be stopped first.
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
	if _, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID); err == nil {
		writeError(w, http.StatusConflict, "stop the service before deleting its volume (servera down)")
		return
	}
	tag, err := s.store.db.Exec(r.Context(), `UPDATE volumes SET deleted_at=now() WHERE id=$1 AND service_id=$2 AND environment_id=$3 AND deleted_at IS NULL`, volID, sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		s.fail(w, ErrNotFound)
		return
	}
	s.audit(r, &sv.ProjectID, "volume.delete", "volume", &volID, nil)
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
	inst, err := s.store.GetInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if inst.Config.Deploy.CronSchedule == "" {
		writeError(w, http.StatusConflict, "the service has no cron schedule")
		return
	}
	if _, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID); err != nil {
		writeError(w, http.StatusConflict, "deploy the service before running it")
		return
	}
	s.audit(r, &sv.ProjectID, "cron.run", "service", &sv.ID, nil)
	go s.runCron(context.Background(), inst)
	writeJSON(w, http.StatusAccepted, runCronResponse{Status: "started"})
}
