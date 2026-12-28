package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Emptying a server (ADR 0115, section 7): everything on it moves to another one. What has no data
// here moves at once, as draining does; what has some moves after it, one service at a time, each as
// "Move to another server" moves it (doMoveService): backed up, stopped, copied, compared, started.
// What it has come to is stored, so it goes on after a restart of Servera, and after a move of its home.

const settingEmptying = "node_emptying"

const (
	emptyingRuns    = "running"
	emptyingDone    = "done"
	emptyingStopped = "stopped"
)

// NodeEmptying is how far a server's emptying has come.
type NodeEmptying struct {
	NodeID uuid.UUID `json:"nodeId"`
	ToID   uuid.UUID `json:"toId"`
	ToName string    `json:"toName"`
	State  string    `json:"state" enum:"running,done,stopped"`
	// Total is how many services with data there were, and Moved how many of them have moved.
	Total int `json:"total"`
	Moved int `json:"moved"`
	// Now is the service that is moving, and Detail its step.
	Now    string `json:"now,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Left are those that could not move, each with why. They run on where they were.
	Left      []EmptyingLeft `json:"left" nullable:"false"`
	StartedAt time.Time      `json:"startedAt"`
	EndedAt   *time.Time     `json:"endedAt,omitempty"`
}

type EmptyingLeft struct {
	ServiceID     uuid.UUID `json:"serviceId"`
	EnvironmentID uuid.UUID `json:"environmentId"`
	Name          string    `json:"name"`
	Why           string    `json:"why"`
}

type emptyingRecord struct {
	NodeEmptying
	By *uuid.UUID `json:"by,omitempty"`
	// Current is the service that moves, and the deployment that says how.
	Current *emptyingCurrent `json:"current,omitempty"`
}

type emptyingCurrent struct {
	ServiceID     uuid.UUID `json:"serviceId"`
	EnvironmentID uuid.UUID `json:"environmentId"`
	Name          string    `json:"name"`
	DeploymentID  uuid.UUID `json:"deploymentId"`
	// Stopped: it did not run, and is not to run after its move either.
	Stopped bool `json:"stopped,omitempty"`
}

type emptier struct {
	mu   sync.Mutex // one change of what is stored at a time
	kick chan struct{}
}

type emptyNodeRequest struct {
	nodeParams
	ToID uuid.UUID `json:"toId"`
}

func (s *Server) emptying(ctx context.Context) (*emptyingRecord, error) {
	var e emptyingRecord
	if err := s.store.GetSetting(ctx, settingEmptying, &e); errors.Is(err, ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &e, nil
}

// POST /nodes/{nodeID}/empty
func (s *Server) emptyNode(w http.ResponseWriter, r *http.Request) {
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in emptyNodeRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	to, err := s.store.GetNode(r.Context(), in.ToID)
	if err != nil {
		s.fail(w, err)
		return
	}
	switch {
	case to.ID == n.ID:
		writeError(w, http.StatusUnprocessableEntity, "choose another server")
		return
	case !s.hub.Online(to.ID):
		writeError(w, http.StatusConflict, to.Name+" is offline")
		return
	case !to.takesWork():
		writeError(w, http.StatusConflict, to.Name+" takes no new services")
		return
	}
	if ok, known := s.meshWay(n, to, time.Now()); !ok {
		why := n.Name + " and " + to.Name + " are not connected to each other yet: try again in a minute"
		if known {
			why = noMesh(n, to)
		}
		writeError(w, http.StatusConflict, why)
		return
	}
	uid := principal(r.Context()).UserID
	s.empty.mu.Lock()
	defer s.empty.mu.Unlock()
	if e, err := s.emptying(r.Context()); err != nil {
		s.fail(w, err)
		return
	} else if e != nil && (e.State == emptyingRuns || e.Current != nil) {
		writeError(w, http.StatusConflict, "a server is being emptied already")
		return
	}
	if err := s.store.SetNodeSchedulable(r.Context(), n.ID, false); err != nil {
		s.fail(w, err)
		return
	}
	moved, _, err := s.moveWithoutData(r.Context(), n, &to.ID, &uid)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	todo, err := s.withData(r.Context(), n.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	e := emptyingRecord{NodeEmptying: NodeEmptying{NodeID: n.ID, ToID: to.ID, ToName: to.Name, State: emptyingRuns, Total: len(todo), Left: []EmptyingLeft{}, StartedAt: time.Now().UTC()}, By: &uid}
	if len(todo) == 0 {
		now := time.Now().UTC()
		e.State, e.EndedAt = emptyingDone, &now
	}
	if err := s.store.SetSetting(r.Context(), settingEmptying, e); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "node.empty", "node", &n.ID, map[string]any{"to": to.Name, "moved": moved, "withData": len(todo)})
	s.kickEmptying()
	writeJSON(w, http.StatusAccepted, e.NodeEmptying)
}

// DELETE /nodes/{nodeID}/empty: the service that is moving still arrives; no further one begins.
func (s *Server) stopEmptying(w http.ResponseWriter, r *http.Request) {
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.empty.mu.Lock()
	defer s.empty.mu.Unlock()
	e, err := s.emptying(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if e != nil && e.NodeID == n.ID && e.State == emptyingRuns {
		moving := e.Current
		e.end(emptyingStopped)
		e.Current = moving // it is looked after until it has arrived
		if err := s.store.SetSetting(r.Context(), settingEmptying, e); err != nil {
			s.fail(w, err)
			return
		}
		s.audit(r, nil, "node.empty.stop", "node", &n.ID, nil)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (e *emptyingRecord) end(state string) {
	now := time.Now().UTC()
	e.State, e.EndedAt, e.Now, e.Detail, e.Current = state, &now, "", "", nil
}

func (s *Server) kickEmptying() {
	select {
	case s.empty.kick <- struct{}{}:
	default:
	}
}

// withData are the services that keep a volume on a server, each once, the smallest first: most of them
// have moved by the time the large one stops for its copy. Those that run there with the volume of another
// service come last: they are named, with why they stay (mayMove).
func (s *Server) withData(ctx context.Context, node uuid.UUID) ([]NodeVolume, error) {
	vols, err := s.nodeVolumes(ctx, node)
	if err != nil {
		return nil, err
	}
	var out []NodeVolume
	for _, v := range slices.Backward(vols) { // they come largest first
		if v.ServiceID != nil && !slices.ContainsFunc(out, func(o NodeVolume) bool { return *o.ServiceID == *v.ServiceID && o.EnvironmentID == v.EnvironmentID }) {
			out = append(out, v)
		}
	}
	rows, err := s.store.db.Query(ctx, `SELECT DISTINCT d.service_id, d.environment_id, sv.name FROM deployments d JOIN services sv ON sv.id=d.service_id AND sv.deleted_at IS NULL
		JOIN volume_mounts m ON m.service_id=d.service_id JOIN volumes v ON v.id=m.volume_id AND v.environment_id=d.environment_id AND v.deleted_at IS NULL AND m.created_at <= d.created_at
		WHERE (d.node_id=$1 OR $1 = ANY(d.replica_nodes)) AND d.status = ANY($2) ORDER BY sv.name`, node, currentStatuses())
	if err != nil {
		return nil, err
	}
	sharing, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (NodeVolume, error) {
		var v NodeVolume
		return v, r.Scan(&v.ServiceID, &v.EnvironmentID, &v.ServiceName)
	})
	if err != nil {
		return nil, err
	}
	for _, v := range sharing {
		if !slices.ContainsFunc(out, func(o NodeVolume) bool { return *o.ServiceID == *v.ServiceID && o.EnvironmentID == v.EnvironmentID }) {
			out = append(out, v)
		}
	}
	return out, nil
}

func (s *Server) runEmptying(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.empty.kick:
		}
		if err := s.tendEmptying(ctx); err != nil {
			s.log.Warn("empty a server", "err", err)
		}
	}
}

// tendEmptying looks at the service that moves, and begins with the next once it has arrived.
func (s *Server) tendEmptying(ctx context.Context) error {
	s.empty.mu.Lock()
	defer s.empty.mu.Unlock()
	e, err := s.emptying(ctx)
	if err != nil || e == nil || e.State != emptyingRuns && e.Current == nil {
		return err
	}
	keep := func() error { return s.store.SetSetting(ctx, settingEmptying, e) }
	if c := e.Current; c != nil {
		d, err := s.store.GetDeployment(ctx, c.DeploymentID)
		switch {
		case errors.Is(err, ErrNotFound): // deleted with its service
		case err != nil:
			return err
		case d.Status == StatusActive:
			e.Moved++
			if c.Stopped {
				_ = s.store.SetDeploymentStatus(ctx, d.ID, StatusRemoved, "moved, and stopped as it was before")
				s.hub.PushAll(ctx)
			}
		case d.Status == StatusMoving || slices.Contains(inProgressStatuses(), d.Status) || d.Status == StatusWaiting:
			if e.Detail == d.StatusDetail || e.State != emptyingRuns {
				return nil
			}
			e.Detail = d.StatusDetail
			return keep()
		default:
			e.Left = append(e.Left, EmptyingLeft{ServiceID: c.ServiceID, EnvironmentID: c.EnvironmentID, Name: c.Name, Why: d.StatusDetail})
		}
		e.Current, e.Now, e.Detail = nil, "", ""
		if err := keep(); err != nil {
			return err
		}
	}
	if e.State != emptyingRuns {
		return nil
	}
	// A server that was removed is never online again.
	if _, err := s.store.GetNode(ctx, e.NodeID); errors.Is(err, ErrNotFound) {
		e.end(emptyingDone)
		return keep()
	} else if err != nil {
		return err
	}
	to, err := s.store.GetNode(ctx, e.ToID)
	if errors.Is(err, ErrNotFound) {
		e.end(emptyingStopped)
		return keep()
	} else if err != nil {
		return err
	}
	if s.held() || s.homeMoving(ctx) || !s.hub.Online(e.NodeID) || !s.hub.Online(e.ToID) {
		return nil // it goes on when they are back
	}
	todo, err := s.withData(ctx, e.NodeID)
	if err != nil {
		return err
	}
	waits, why := "", "" // the first that cannot move just now
	for _, v := range todo {
		if slices.ContainsFunc(e.Left, func(l EmptyingLeft) bool { return l.ServiceID == *v.ServiceID && l.EnvironmentID == v.EnvironmentID }) {
			continue
		}
		sv, err := s.store.GetService(ctx, *v.ServiceID)
		if err != nil {
			return err
		}
		_, running := s.store.ActiveDeployment(ctx, sv.ID, v.EnvironmentID)
		dep, err := s.doMoveService(ctx, sv, v.EnvironmentID, to, e.By)
		if busy := (busyError{}); errors.As(err, &busy) {
			if waits == "" {
				waits, why = sv.Name, err.Error()
			}
			continue
		} else if err != nil {
			e.Left = append(e.Left, EmptyingLeft{ServiceID: sv.ID, EnvironmentID: v.EnvironmentID, Name: sv.Name, Why: err.Error()})
			if err := keep(); err != nil {
				return err
			}
			continue
		}
		if dep == nil { // nothing had to be copied
			e.Moved++
			e.Now, e.Detail = "", ""
			return keep()
		}
		e.Current = &emptyingCurrent{ServiceID: sv.ID, EnvironmentID: v.EnvironmentID, Name: sv.Name, DeploymentID: dep.ID, Stopped: errors.Is(running, ErrNotFound)}
		e.Now, e.Detail = sv.Name, dep.StatusDetail
		return keep()
	}
	if waits != "" { // it is tried again at the next look
		if e.Now == waits && e.Detail == why {
			return nil
		}
		e.Now, e.Detail = waits, why
		return keep()
	}
	e.end(emptyingDone)
	return keep()
}
