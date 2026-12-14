package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/internal/protocol"
)

// ---- database password rotation -------------------------------------------------------------
//
// Rotating a database password touches three things that must stay consistent: the password
// inside the database, the variable that holds it, and every container that connects with it.
// The order is chosen so a failure leaves a working system:
//
//  1. change the password in the running database (nothing else changed yet if this fails)
//  2. store the new variable, and replace the old password where other variables of the
//     environment contain it literally; if this fails, change the database back
//  3. redeploy the database (its container environment carries the password) and every
//     service that references it, with their current code
//
// Connections opened before step 1 keep working; new connections from services that were not
// redeployed yet fail until their redeploy finishes, usually within a minute.

type passwordRotation struct {
	ID          uuid.UUID  `json:"id"`
	ServiceID   uuid.UUID  `json:"serviceId"`
	Status      string     `json:"status" enum:"running,succeeded,failed"`
	Steps       []string   `json:"steps"`
	Error       string     `json:"error,omitempty"`
	Redeployed  []string   `json:"redeployed"`
	UpdatedVars []string   `json:"updatedVariables"`
	StartedAt   time.Time  `json:"startedAt"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty"`
}

type rotations struct {
	mu   sync.Mutex
	last map[string]*passwordRotation // service/env → latest rotation
}

var dbRotations = &rotations{last: map[string]*passwordRotation{}}

func (r *rotations) snapshot(key string) (passwordRotation, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.last[key]
	if !ok {
		return passwordRotation{}, false
	}
	c := *p
	c.Steps = append([]string(nil), p.Steps...)
	c.Redeployed = append([]string(nil), p.Redeployed...)
	c.UpdatedVars = append([]string(nil), p.UpdatedVars...)
	return c, true
}

func (r *rotations) update(p *passwordRotation, f func(*passwordRotation)) {
	r.mu.Lock()
	f(p)
	r.mu.Unlock()
}

// passwordVariable is the variable that holds a database template's password.
func passwordVariable(engine string) string {
	switch engine {
	case "postgres":
		return "POSTGRES_PASSWORD"
	case "mysql":
		return "MYSQL_ROOT_PASSWORD"
	case "redis":
		return "REDIS_PASSWORD"
	case "mongo":
		return "MONGO_INITDB_ROOT_PASSWORD"
	}
	return ""
}

// rotateCommand changes the password inside the database. The new password travels on
// stdin, never on a command line; authentication uses the container's (old) environment.
func rotateCommand(engine, newPassword string) ([]string, string) {
	switch engine {
	case "postgres":
		// Local socket connections are trusted in the official image, so this works even if
		// the stored password and the database already disagree.
		return []string{"sh", "-c", `exec psql -X -q -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"`},
			`ALTER USER CURRENT_USER WITH PASSWORD '` + newPassword + `';` + "\n"
	case "mysql":
		return []string{"sh", "-c", `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec "$(command -v mysql || command -v mariadb)" -u root`},
			"ALTER USER IF EXISTS 'root'@'%' IDENTIFIED BY '" + newPassword + "';\nALTER USER IF EXISTS 'root'@'localhost' IDENTIFIED BY '" + newPassword + "';\n"
	case "redis":
		return []string{"sh", "-c", `REDISCLI_AUTH="$REDIS_PASSWORD" exec "$(command -v valkey-cli || command -v redis-cli)"`},
			"CONFIG SET requirepass " + newPassword + "\n"
	case "mongo":
		return []string{"sh", "-c", `exec mongosh --quiet -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin`},
			`db.getSiblingDB("admin").changeUserPassword(process.env.MONGO_INITDB_ROOT_USERNAME, "` + newPassword + `")` + "\n"
	}
	return nil, ""
}

// execInDeployment runs a non-interactive command in replica 0 of a deployment, feeding
// stdin, and returns its combined output and exit code.
func (s *Server) execInDeployment(ctx context.Context, sv Service, dep Deployment, cmd []string, stdin string) (string, int, error) {
	if dep.NodeID == nil {
		return "", -1, errors.New("the deployment is not placed on a node")
	}
	var mu sync.Mutex
	var out strings.Builder
	send, wait, err := s.hub.Interactive(ctx, *dep.NodeID, protocol.RequestExecTTY, protocol.ExecTTYRequest{
		Container: workloadName(sv.Slug, dep.ID, 0), Cmd: cmd, TTY: false,
	}, func(lines []protocol.LogLine) {
		mu.Lock()
		defer mu.Unlock()
		for _, l := range lines {
			if b, err := base64.StdEncoding.DecodeString(l.Line); err == nil && out.Len() < 64<<10 {
				out.Write(b)
			}
		}
	})
	if err != nil {
		return "", -1, err
	}
	if stdin != "" {
		if err := send(protocol.Input{Data: []byte(stdin)}); err != nil {
			return "", -1, err
		}
	}
	_ = send(protocol.Input{EOF: true})
	res, err := wait()
	if err != nil {
		return "", -1, err
	}
	if !res.OK {
		return "", -1, errors.New(res.Error)
	}
	var er protocol.ExecResult
	_ = json.Unmarshal(res.Data, &er)
	mu.Lock()
	defer mu.Unlock()
	return out.String(), er.ExitCode, nil
}

// redeployActive re-runs a service's active deployment with its current settings and
// variables (like `servera redeploy`).
func (s *Server) redeployActive(ctx context.Context, serviceID, envID uuid.UUID, trigger string) error {
	old, err := s.store.ActiveDeployment(ctx, serviceID, envID)
	if err != nil {
		return err
	}
	d := Deployment{ServiceID: serviceID, EnvironmentID: envID, Trigger: trigger, Config: old.Config,
		Source: repeatSource(old)}
	if inst, err := s.store.GetInstance(ctx, serviceID, envID); err == nil {
		cfg := inst.Config
		cfg.Source = old.Config.Source
		d.Config, d.NodeID = cfg, inst.NodeID
	}
	if err := s.store.CreateDeployment(ctx, &d); err != nil {
		return err
	}
	s.deployer.kick()
	return nil
}

// POST /services/{id}/database/reset-password?environment=
func (s *Server) resetDatabasePassword(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if sv.StandbyOf != nil {
		writeError(w, http.StatusConflict, "a standby has the database's passwords: change it on the database, and the standby follows")
		return
	}
	engine := engineOf(sv.Template)
	key := passwordVariable(engine)
	if key == "" {
		writeError(w, http.StatusUnprocessableEntity, "only Servera database templates (Postgres, MySQL, Redis/Valkey, MongoDB) support password rotation")
		return
	}
	dep, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID)
	if err != nil || dep.Status != StatusActive {
		writeError(w, http.StatusConflict, "the database must be running to change its password")
		return
	}
	rk := sv.ID.String() + "/" + env.ID.String()
	if cur, ok := dbRotations.snapshot(rk); ok && cur.Status == "running" {
		writeError(w, http.StatusConflict, "a password rotation is already running")
		return
	}
	rot := &passwordRotation{ID: uuid.New(), ServiceID: sv.ID, Status: "running", StartedAt: time.Now().UTC(), Steps: []string{}, Redeployed: []string{}, UpdatedVars: []string{}}
	dbRotations.mu.Lock()
	dbRotations.last[rk] = rot
	dbRotations.mu.Unlock()
	s.audit(r, &sv.ProjectID, "database.password_rotate", "service", &sv.ID, map[string]string{"environment": env.Name})
	go s.rotatePassword(context.WithoutCancel(r.Context()), sv, *env, dep, engine, key, rot)
	snap, _ := dbRotations.snapshot(rk)
	writeJSON(w, http.StatusAccepted, snap)
}

func (s *Server) rotatePassword(ctx context.Context, sv Service, env Environment, dep Deployment, engine, key string, rot *passwordRotation) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	step := func(msg string) {
		dbRotations.update(rot, func(p *passwordRotation) { p.Steps = append(p.Steps, msg) })
	}
	finish := func(err error) {
		now := time.Now().UTC()
		dbRotations.update(rot, func(p *passwordRotation) {
			p.FinishedAt = &now
			p.Status = "succeeded"
			if err != nil {
				p.Status, p.Error = "failed", err.Error()
			}
		})
		if err != nil {
			s.log.Error("password rotation failed", "service", sv.ID, "err", err)
		}
	}

	resolved, _, err := s.ResolvedEnv(ctx, sv.ProjectID, env.ID, sv.ID, nil)
	if err != nil {
		finish(err)
		return
	}
	oldPassword := resolved[key]
	newPassword := password(32)

	// 1. Inside the database.
	cmd, stdin := rotateCommand(engine, newPassword)
	out, code, err := s.execInDeployment(ctx, sv, dep, cmd, stdin)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(out))
	}
	if err == nil && engine == "redis" && !strings.Contains(out, "OK") {
		err = fmt.Errorf("valkey refused the change: %s", strings.TrimSpace(out))
	}
	if err != nil {
		finish(fmt.Errorf("changing the password in the database failed, nothing was changed: %w", err))
		return
	}
	step("Changed the password in the database")

	// 2. Variables.
	set := map[string]string{key: newPassword}
	updated := []string{sv.Name + "." + key}
	vars, err := s.store.ListVariables(ctx, env.ID, nil, true)
	if err == nil && oldPassword != "" {
		perService := map[uuid.UUID]map[string]string{}
		var shared map[string]string
		for _, v := range vars {
			if v.ServiceID != nil && *v.ServiceID == sv.ID && v.Key == key {
				continue
			}
			if !strings.Contains(v.Value, oldPassword) {
				continue
			}
			nv := strings.ReplaceAll(v.Value, oldPassword, newPassword)
			if v.ServiceID == nil {
				if shared == nil {
					shared = map[string]string{}
				}
				shared[v.Key] = nv
				updated = append(updated, "shared."+v.Key)
				continue
			}
			if perService[*v.ServiceID] == nil {
				perService[*v.ServiceID] = map[string]string{}
			}
			perService[*v.ServiceID][v.Key] = nv
			updated = append(updated, v.Key+" ("+v.ServiceID.String()[:8]+")")
		}
		for id, m := range perService {
			if id == sv.ID {
				for k, v := range m {
					set[k] = v
				}
				continue
			}
			if err == nil {
				id := id
				err = s.store.UpsertVariables(ctx, sv.ProjectID, env.ID, &id, m, nil)
			}
		}
		if err == nil && shared != nil {
			err = s.store.UpsertVariables(ctx, sv.ProjectID, env.ID, nil, shared, nil)
		}
	}
	if err == nil {
		err = s.store.UpsertVariables(ctx, sv.ProjectID, env.ID, &sv.ID, set, nil)
	}
	if err != nil {
		// Put the old password back so the stored variables stay correct.
		cmd, stdin := rotateCommand(engine, oldPassword)
		if engine == "mongo" || engine == "mysql" || engine == "redis" {
			// These authenticate with the container's environment, which still has the old
			// password; after step 1 that no longer works, so authenticate with the new one.
			cmd = []string{"sh", "-c", strings.NewReplacer(`"$MYSQL_ROOT_PASSWORD"`, `'`+newPassword+`'`, `"$REDIS_PASSWORD"`, `'`+newPassword+`'`, `"$MONGO_INITDB_ROOT_PASSWORD"`, `'`+newPassword+`'`).Replace(cmd[2])}
		}
		_, _, rerr := s.execInDeployment(ctx, sv, dep, cmd, stdin)
		if rerr != nil {
			finish(fmt.Errorf("saving the new password failed (%v) and restoring the old one failed too (%v): the database password is now in the deployment's history only; reset it again", err, rerr))
			return
		}
		finish(fmt.Errorf("saving the new password failed, the old password was restored: %w", err))
		return
	}
	dbRotations.update(rot, func(p *passwordRotation) { p.UpdatedVars = updated })
	step(fmt.Sprintf("Updated %d variable(s)", len(updated)))

	// 3. Redeploy the database and every service that uses it.
	svcs, _ := s.store.ListServices(ctx, sv.ProjectID)
	refRe := regexp.MustCompile(`(?i)\$\{\{\s*["']?\s*(` + regexp.QuoteMeta(sv.Slug) + `|` + regexp.QuoteMeta(sv.Name) + `)\s*["']?\s*\.`)
	dependents := map[uuid.UUID]bool{}
	for _, v := range vars {
		if v.ServiceID != nil && *v.ServiceID != sv.ID && (refRe.MatchString(v.Value) || oldPassword != "" && strings.Contains(v.Value, oldPassword)) {
			dependents[*v.ServiceID] = true
		}
		if v.ServiceID == nil && (refRe.MatchString(v.Value) || oldPassword != "" && strings.Contains(v.Value, oldPassword)) {
			for _, o := range svcs { // a shared variable reaches every service
				if o.ID != sv.ID {
					dependents[o.ID] = true
				}
			}
		}
	}
	if err := s.redeployActive(ctx, sv.ID, env.ID, "password-rotation"); err != nil {
		finish(fmt.Errorf("the password was changed but redeploying the database failed: %w", err))
		return
	}
	redeployed := []string{sv.Name}
	for _, o := range svcs {
		if !dependents[o.ID] {
			continue
		}
		if err := s.redeployActive(ctx, o.ID, env.ID, "password-rotation"); err == nil {
			redeployed = append(redeployed, o.Name)
		}
	}
	dbRotations.update(rot, func(p *passwordRotation) { p.Redeployed = redeployed })
	step("Redeploying " + strings.Join(redeployed, ", "))
	finish(nil)
}

// GET /services/{id}/database/password-rotation?environment=
func (s *Server) passwordRotationStatus(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	snap, ok := dbRotations.snapshot(sv.ID.String() + "/" + env.ID.String())
	if !ok {
		writeError(w, http.StatusNotFound, "no password rotation since the control plane started")
		return
	}
	writeJSON(w, http.StatusOK, snap)
}
