package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/protocol"
)

// Moving the home to another server of the installation (ADR 0115), as its control plane sees it: it
// says whether a server can become the home, starts the two programs that do the work, keeps what they
// report, and starts nothing long while they are about to stop it.

const (
	settingHomeMove = "homeMove"

	homeMoveRunning   = "running"
	homeMoveDone      = "done"
	homeMoveFailed    = "failed"
	homeMoveCancelled = "cancelled"
)

// HomeMove is the last move, or the one under way.
type HomeMove struct {
	Attempt  string    `json:"attempt"`
	FromID   uuid.UUID `json:"fromId"`
	FromName string    `json:"fromName"`
	ToID     uuid.UUID `json:"toId"`
	ToName   string    `json:"toName"`
	State    string    `json:"state" enum:"running,done,failed,cancelled"`
	Step     string    `json:"step" enum:"check,prepare,hold,switch,start,follow,done"`
	Detail   string    `json:"detail,omitempty"`
	Percent  int       `json:"percent,omitempty"`
	// WaitsFor is the work under way that ends before Servera steps aside.
	WaitsFor []string `json:"waitsFor,omitempty"`
	// ExpectedSeconds is how long the dashboard is away, measured with the trial copy.
	ExpectedSeconds int        `json:"expectedSeconds,omitempty"`
	Error           string     `json:"error,omitempty"`
	StartedAt       time.Time  `json:"startedAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	EndedAt         *time.Time `json:"endedAt,omitempty"`
}

// homeMoveRecord is what is stored: the move and the sum of the token its programs carry.
type homeMoveRecord struct {
	HomeMove
	Token string `json:"token"`
	Term  int64  `json:"term"`
	// Left: the server it was for may still hold what was copied; it is taken away when it is online.
	Left bool `json:"left,omitempty"`
}

// HomeInfo is where Servera runs.
type HomeInfo struct {
	NodeID  uuid.UUID  `json:"nodeId"`
	Name    string     `json:"name"`
	MovedAt *time.Time `json:"movedAt,omitempty"`
	// Copies are the servers that still keep the copy a move left there.
	Copies []HomeCopy `json:"copies" nullable:"false"`
	// Former are the servers that were the home and are servers still: names may lead to them.
	Former []uuid.UUID `json:"former" nullable:"false"`
	Move   *HomeMove   `json:"move,omitempty"`
	// URL is the dashboard's public address; Reachable, whether it opens from outside.
	URL       string `json:"url,omitempty"`
	Reachable bool   `json:"reachable"`
	// Address is set while the installation's address still leads through the server that was the home,
	// and moves to this one.
	Address *HomeAddress `json:"address,omitempty"`
}

// HomeCopy is a server that was the home and still has everything of then.
type HomeCopy struct {
	NodeID uuid.UUID `json:"nodeId"`
	Name   string    `json:"name"`
}

// HomeCheck says whether a server can become the home now.
type HomeCheck struct {
	// Problems stop the move from starting.
	Problems []string `json:"problems" nullable:"false"`
	// WaitsFor is work under way; the move starts, and waits for it before Servera steps aside.
	WaitsFor []string `json:"waitsFor" nullable:"false"`
	// CopyThere: the server still keeps an old copy of Servera, which has to be deleted first.
	CopyThere bool `json:"copyThere,omitempty"`
}

type homeMoveTarget struct {
	NodeID uuid.UUID `json:"nodeId"`
}

type startHomeMoveRequest struct {
	NodeID   uuid.UUID `json:"nodeId"`
	Password string    `json:"password,omitempty"`
	Code     string    `json:"code,omitempty"`
}

func (s *Server) homeMove(ctx context.Context) (homeMoveRecord, bool, error) {
	var m homeMoveRecord
	err := s.store.GetSetting(ctx, settingHomeMove, &m)
	if errors.Is(err, ErrNotFound) {
		return m, false, nil
	}
	return m, err == nil, err
}

// homeMoving: a move is under way. An update does not start beside it.
func (s *Server) homeMoving(ctx context.Context) bool {
	m, there, err := s.homeMove(ctx)
	return err != nil || there && m.State == homeMoveRunning
}

func (s *Server) homeNode(ctx context.Context) (Node, error) {
	return s.store.NodeByName(ctx, s.cfg.BootstrapNodeName)
}

func (s *Server) getHomeInfo(w http.ResponseWriter, r *http.Request) {
	n, err := s.homeNode(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	h := s.home()
	out := HomeInfo{NodeID: n.ID, Name: n.Name, MovedAt: h.MovedAt, Copies: []HomeCopy{}, Former: append([]uuid.UUID{}, h.Former...), URL: s.publicURL(), Reachable: !s.private(), Address: s.homeAddress(r.Context())}
	for _, id := range h.Copies { // a server that was removed since is not among them
		if old, err := s.store.GetNode(r.Context(), id); err == nil {
			out.Copies = append(out.Copies, HomeCopy{NodeID: id, Name: old.Name})
		}
	}
	if m, there, err := s.homeMove(r.Context()); err != nil {
		s.fail(w, err)
		return
	} else if there {
		out.Move = &m.HomeMove
	}
	writeJSON(w, http.StatusOK, out)
}

// homeCheck looks for what would stop the move, so that a person hears it before it starts.
func (s *Server) homeCheck(ctx context.Context, target Node) (HomeCheck, error) {
	c := HomeCheck{Problems: []string{}, WaitsFor: []string{}}
	add := func(format string, args ...any) { c.Problems = append(c.Problems, fmt.Sprintf(format, args...)) }
	if target.BuildServer {
		add("%s is a build server: make it an ordinary server first.", target.Name)
	}
	here, err := s.homeNode(ctx)
	if err != nil {
		return c, err
	}
	if target.ID == here.ID {
		add("Servera runs on %s already.", target.Name)
		return c, nil
	}
	if s.homeMoving(ctx) {
		add("A move is already under way.")
		return c, nil
	}
	if s.upgradeUnderWay(ctx) {
		add("An update is running. Try again when it has finished.")
	}
	for _, n := range []Node{here, target} {
		switch {
		case !s.hub.Online(n.ID):
			add("%s is offline.", n.Name)
		case !s.hub.hasFeature(n.ID, protocol.FeatureHome):
			add("%s needs an update first.", n.Name)
		case strings.TrimPrefix(n.Version, "v") != strings.TrimPrefix(s.cfg.Version, "v"):
			add("%s runs version %s and Servera %s. Update it first.", n.Name, n.Version, s.cfg.Version)
		}
	}
	// The others follow the home by themselves, which an older agent cannot. One that is offline is
	// updated when it is back.
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return c, err
	}
	for _, n := range nodes {
		if n.ID != here.ID && n.ID != target.ID && s.hub.Online(n.ID) && !s.hub.hasFeature(n.ID, protocol.FeatureHome) {
			add("%s needs an update first.", n.Name)
		}
	}
	if target.MeshIndex == nil || here.MeshIndex == nil || target.WGPublicKey == "" {
		add("%s is not connected to this installation's private network yet.", target.Name)
	}
	if !target.Public {
		add("%s has no public address. Servera moves to a server the others can reach.", target.Name)
	} else if ok, known := s.meshWay(here, target, time.Now()); !ok && known {
		add("%s.", noMesh(here, target))
	}
	if target.Public && s.joinsByCode() {
		for _, p := range s.addressProblems(ctx, target) {
			add("%s", p)
		}
	}
	if n := target.memory(); n > 0 && n < 900<<20 {
		add("%s has less than 1 GB of memory.", target.Name)
	}
	if slices.Contains(s.home().Copies, target.ID) {
		c.CopyThere = true
		add("%s still keeps a copy of Servera from before. Delete it first.", target.Name)
	}
	waits, err := s.wouldBreak(ctx)
	c.WaitsFor = append(c.WaitsFor, waits...)
	return c, err
}

// memory is what the server reported, 0 before its first report.
func (n Node) memory() uint64 {
	var c nodeCapacitySchema
	if n.Capacity == nil || json.Unmarshal(n.Capacity.RawMessage, &c) != nil {
		return 0
	}
	return c.MemoryBytes
}

func (s *Server) checkHomeMove(w http.ResponseWriter, r *http.Request) {
	var in homeMoveTarget
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	target, err := s.store.GetNode(r.Context(), in.NodeID)
	if err != nil {
		s.fail(w, err)
		return
	}
	c, err := s.homeCheck(r.Context(), target)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) startHomeMove(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	var in startHomeMoveRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	target, err := s.store.GetNode(r.Context(), in.NodeID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !s.confirmIdentity(w, r, principal(r.Context()).UserID, in.Password, in.Code) {
		return
	}
	s.autoUp.Lock() // no update starts between the check and the record
	defer s.autoUp.Unlock()
	c, err := s.homeCheck(r.Context(), target)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(c.Problems) > 0 {
		writeError(w, http.StatusConflict, c.Problems[0])
		return
	}
	here, err := s.homeNode(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var tokens [2][32]byte
	_, _ = rand.Read(tokens[0][:])
	_, _ = rand.Read(tokens[1][:])
	token, now := hex.EncodeToString(tokens[0][:]), time.Now().UTC()
	m := homeMoveRecord{HomeMove: HomeMove{Attempt: hex.EncodeToString(tokens[1][:8]), FromID: here.ID, FromName: here.Name, ToID: target.ID, ToName: target.Name,
		State: homeMoveRunning, Step: "check", StartedAt: now, UpdatedAt: now}, Token: tokenSum(token), Term: s.home().Term + 1}
	// What the new home opens to know that it has the right secret key (ReadyAsHome).
	err = s.store.SetSetting(r.Context(), settingHomeProbe, s.store.box.Seal([]byte("servera"), []byte(settingHomeProbe)))
	if err == nil {
		err = s.store.SetSetting(r.Context(), settingHomeMove, m)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "home.move", "node", &target.ID, map[string]string{"from": here.Name, "to": target.Name})
	ctx := context.WithoutCancel(r.Context())
	mesh := fmt.Sprintf("10.127.0.%d", *target.MeshIndex)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		err := s.hub.RequestOK(ctx, target.ID, protocol.RequestStartHomeReceiver, protocol.StartHomeReceiverRequest{
			Attempt: m.Attempt, Token: token, Name: target.Name, Listen: fmt.Sprintf("%s:%d", mesh, protocol.HomeReceiverPort)}, nil, nil)
		if err == nil {
			err = s.hub.RequestOK(ctx, here.ID, protocol.RequestStartHomeMove, protocol.StartHomeMoveRequest{
				Attempt: m.Attempt, Token: token, Term: m.Term, ToName: target.Name, ToMesh: mesh, FromID: here.ID.String(), FromPublic: here.MeshEndpoint != "", URL: s.publicURL(), Version: s.cfg.Version}, nil, nil)
		}
		if err != nil {
			s.log.Error("start the move of the home", "err", err)
			s.endHomeMove(context.WithoutCancel(ctx), m.Attempt, homeMoveFailed, err.Error())
		}
	}()
	writeJSON(w, http.StatusAccepted, m.HomeMove)
}

func tokenSum(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// changeHomeMove changes the stored move of an attempt under a lock of its own.
func (s *Server) changeHomeMove(ctx context.Context, attempt string, change func(*homeMoveRecord)) (homeMoveRecord, error) {
	s.homeMoveMu.Lock()
	defer s.homeMoveMu.Unlock()
	m, there, err := s.homeMove(ctx)
	if err != nil {
		return m, err
	}
	if !there || m.Attempt != attempt {
		return m, ErrNotFound
	}
	change(&m)
	m.UpdatedAt = time.Now().UTC()
	return m, s.store.SetSetting(ctx, settingHomeMove, m)
}

func (s *Server) endHomeMove(ctx context.Context, attempt, state, why string) {
	s.holdUntil.Store(0)
	if _, err := s.changeHomeMove(ctx, attempt, func(m *homeMoveRecord) {
		now := time.Now().UTC()
		if why != "" && !strings.HasPrefix(why, m.FromName) && !strings.HasPrefix(why, m.ToName) { // a sentence of its own
			why = strings.ToUpper(why[:1]) + why[1:]
		}
		m.State, m.Error, m.EndedAt, m.WaitsFor, m.Detail, m.Percent = state, why, &now, nil, "", 0
		m.Left = state != homeMoveDone
		if state == homeMoveDone {
			m.Step = "done"
		}
	}); err != nil {
		s.log.Error("end the move of the home", "err", err)
	}
	s.deployer.kick()
	go s.tendHomeMove(ctx)
}

// Silence of the mover this long means that it is gone: it reports every few seconds, and starts
// again by itself after a restart of its server.
const homeMoverSilence = 15 * time.Minute

// arrivedBy: Servera runs where that move took it. The term alone does not say so: "home take" on the
// old server goes past it.
func (s *Server) arrivedBy(ctx context.Context, m homeMoveRecord) (bool, error) {
	n, err := s.homeNode(ctx)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil && n.ID == m.ToID && s.home().Term >= m.Term, err
}

// After a move the old home's server still becomes an ordinary one, and its agent starts anew. Nothing
// long starts until it has said that it is done, or this long after the move when it never does.
const holdAfterMove = 10 * time.Minute

func (s *Server) holdUntilFollowed(ctx context.Context) error {
	m, there, err := s.homeMove(ctx)
	if err != nil || !there || m.State != homeMoveRunning {
		return err
	}
	arrived, err := s.arrivedBy(ctx, m)
	if at := s.home().MovedAt; err == nil && arrived && at != nil {
		s.holdUntil.Store(at.Add(holdAfterMove).UnixNano())
	}
	return err
}

// tendHomeMove looks after a move that nobody reports on any more, and after what an ended one left
// on the other server. It runs every minute.
func (s *Server) tendHomeMove(ctx context.Context) {
	m, there, err := s.homeMove(ctx)
	if err != nil || !there {
		return
	}
	arrived, err := s.arrivedBy(ctx, m)
	if err != nil {
		return
	}
	switch {
	case m.State == homeMoveRunning && time.Since(m.UpdatedAt) > homeMoverSilence && time.Since(s.startedAt) > homeMoverSilence:
		if arrived { // the old server went away before it could say so
			s.endHomeMove(ctx, m.Attempt, homeMoveDone, "")
			return
		}
		s.endHomeMove(ctx, m.Attempt, homeMoveFailed, "the move went silent on "+m.FromName)
	case m.State != homeMoveRunning && m.Left && !arrived && s.hub.Online(m.ToID):
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err := s.hub.RequestOK(ctx, m.ToID, protocol.RequestHomeCopy, protocol.HomeCopyRequest{Attempt: m.Attempt}, nil, nil); err != nil {
			s.log.Warn("take away what the move left", "node", m.ToName, "err", err)
			return
		}
		if _, err := s.changeHomeMove(ctx, m.Attempt, func(m *homeMoveRecord) { m.Left = false }); err != nil {
			s.log.Warn("take away what the move left", "err", err)
		}
	}
}

func (s *Server) cancelHomeMove(w http.ResponseWriter, r *http.Request) {
	m, there, err := s.homeMove(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	late := !there
	if there {
		_, err = s.changeHomeMove(r.Context(), m.Attempt, func(m *homeMoveRecord) {
			if late = m.State != homeMoveRunning || !slices.Contains([]string{"check", "prepare", "hold"}, m.Step); !late {
				m.State = homeMoveCancelled // under the lock the mover's go-ahead is given under
			}
		})
		if err != nil {
			s.fail(w, err)
			return
		}
	}
	if late {
		writeError(w, http.StatusConflict, "there is no move that can be cancelled now")
		return
	}
	s.audit(r, nil, "home.move.cancel", "node", &m.ToID, nil)
	s.endHomeMove(context.WithoutCancel(r.Context()), m.Attempt, homeMoveCancelled, "")
	w.WriteHeader(http.StatusNoContent)
}

// homeMoverReport takes what the mover says: on the old home until it steps aside, on the new one after.
func (s *Server) homeMoverReport(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	m, there, err := s.homeMove(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if !there || subtle.ConstantTimeCompare([]byte(tokenSum(token)), []byte(m.Token)) != 1 {
		writeError(w, http.StatusGone, "no such move")
		return
	}
	var in protocol.HomeMoverReport
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "not a report")
		return
	}
	out := protocol.HomeMoverAnswer{Term: s.home().Term}
	switch {
	case in.Attempt != m.Attempt:
		writeError(w, http.StatusGone, "another move has begun since")
		return
	case m.State == homeMoveCancelled || m.State == homeMoveFailed:
		out.Cancelled = true
	case in.Error != "":
		s.endHomeMove(context.WithoutCancel(r.Context()), m.Attempt, homeMoveFailed, in.Error)
	case in.Step == "follow" && m.State == homeMoveDone:
		// It ended by itself while the old server was away; that one still becomes an ordinary one.
		out.FromConnected = s.hub.upToDate(m.FromID)
	case in.Step == "done":
		s.endHomeMove(context.WithoutCancel(r.Context()), m.Attempt, homeMoveDone, "")
	default:
		var waits []string
		if in.Hold {
			// Asked again every two seconds; without the mover the old home takes work again.
			s.holdUntil.Store(time.Now().Add(30 * time.Second).UnixNano())
			if err := s.schedule.keep(r.Context(), s.store); err != nil {
				s.fail(w, err)
				return
			}
			if waits, err = s.wouldBreak(r.Context()); err != nil {
				s.fail(w, err)
				return
			}
			out.Held, out.WaitsFor = true, waits
		}
		if in.Step == "follow" {
			out.FromConnected = s.hub.upToDate(m.FromID)
		}
		if _, err := s.changeHomeMove(r.Context(), m.Attempt, func(m *homeMoveRecord) {
			if m.State != homeMoveRunning {
				if in.Step != "follow" || m.State != homeMoveDone {
					out = protocol.HomeMoverAnswer{Cancelled: true, Term: out.Term}
				}
				return
			}
			m.Step, m.WaitsFor = in.Step, waits
			if in.Hold && len(waits) == 0 {
				m.Step = "switch" // with this answer the mover stops Servera: too late to cancel
			}
			if in.Detail != "" {
				m.Detail, m.Percent = in.Detail, max(in.Percent, m.Percent)
			}
			if in.Step != "prepare" {
				m.Detail, m.Percent = "", 0
			}
			if in.ExpectedSeconds > 0 {
				m.ExpectedSeconds = in.ExpectedSeconds
			}
		}); err != nil {
			s.fail(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// deleteHomeCopy deletes what the old home left on its server. Until then that server cannot become
// the home again, and the copy could be made the home by hand if everything else were lost.
func (s *Server) deleteHomeCopy(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	n, err := s.nodeFromURL(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	id := n.ID
	if !slices.Contains(s.home().Copies, id) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if s.homeMoving(r.Context()) {
		writeError(w, http.StatusConflict, "the move has not finished yet")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if err := s.hub.RequestOK(ctx, id, protocol.RequestHomeCopy, protocol.HomeCopyRequest{Delete: true}, nil, nil); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.audit(r, nil, "home.copy.delete", "node", &id, nil)
	if err := s.changeHome(r.Context(), func(h *homeSetting) { h.Copies = withoutNode(h.Copies, id) }); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) changeHome(ctx context.Context, change func(*homeSetting)) error {
	s.homeMoveMu.Lock()
	defer s.homeMoveMu.Unlock()
	h := s.home()
	change(&h)
	if err := s.store.SetSetting(ctx, settingHome, h); err != nil {
		return err
	}
	s.homeNow.Store(&h)
	return nil
}

func withoutNode(in []uuid.UUID, id uuid.UUID) []uuid.UUID {
	return slices.DeleteFunc(slices.Clone(in), func(v uuid.UUID) bool { return v == id })
}

// forgetFormerHome: a server that was removed is where nothing of the home leads any more.
func (s *Server) forgetFormerHome(ctx context.Context, node uuid.UUID) error {
	if h := s.home(); h.Term > 0 {
		if err := s.changeHome(ctx, func(h *homeSetting) {
			h.Copies, h.Former = withoutNode(h.Copies, node), withoutNode(h.Former, node)
			if h.TCPNode != nil && *h.TCPNode == node {
				h.TCPNode = nil
			}
		}); err != nil {
			return err
		}
	}
	if d := s.doorNow.Load(); d != nil && d.Node != nil && *d.Node == node {
		next := *d
		next.Node = nil
		if err := s.store.SetSetting(ctx, settingDoor, next); err != nil {
			return err
		}
		s.doorNow.Store(&next)
	}
	return nil
}

// ---- nothing long starts --------------------------------------------------------------------

// held: Servera is about to step aside, and starts nothing that its stop would break.
func (s *Server) held() bool { return time.Now().UnixNano() < s.holdUntil.Load() }

// scheduleMark is the minute the scheduler has come to. Before Servera steps aside it is kept in the
// database, so that the new home runs what came due while it moved, once.
type scheduleMark struct {
	last atomic.Int64 // Unix; 0 before the scheduler has begun
	kept atomic.Bool  // it is in the database
}

const (
	settingScheduledTo = "scheduledTo"
	// Older than this it says nothing about a move: what was missed is long over.
	scheduledToCounts = 3 * time.Hour
)

func (m *scheduleMark) keep(ctx context.Context, st *Store) error {
	last := m.last.Load()
	if last == 0 {
		return nil
	}
	m.kept.Store(true)
	return st.SetSetting(ctx, settingScheduledTo, time.Unix(last, 0).UTC())
}

// from is the minute the scheduler begins after.
func (m *scheduleMark) from(ctx context.Context, st *Store, now time.Time) (time.Time, error) {
	var at time.Time
	if err := st.GetSetting(ctx, settingScheduledTo, &at); err != nil && !errors.Is(err, ErrNotFound) {
		return now, err
	} else if err == nil {
		m.kept.Store(true)
		if at.Before(now) && now.Sub(at) < scheduledToCounts {
			now = at
		}
	}
	m.last.Store(now.Unix())
	return now, nil
}

// goOn is asked before what is due runs: it takes the mark out of the database first, so that nothing
// of it runs a second time after a restart.
func (m *scheduleMark) goOn(ctx context.Context, st *Store, now time.Time) error {
	if m.kept.Load() {
		if err := forgetScheduledTo(ctx, st); err != nil {
			return err
		}
		m.kept.Store(false)
	}
	m.last.Store(now.Unix())
	return nil
}

func forgetScheduledTo(ctx context.Context, st *Store) error {
	_, err := st.db.Exec(ctx, `DELETE FROM settings WHERE key=$1`, settingScheduledTo)
	return err
}

// wouldBreak names the work under way that must end before the home moves: what a restart breaks off
// too, and deployments, whose builds end with the old home's agent. One that only waits for a server goes on
// waiting at the new home.
func (s *Server) wouldBreak(ctx context.Context) ([]string, error) {
	out, err := s.brokenOff(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.db.Query(ctx, `SELECT DISTINCT 'the deployment of ' || sv.name FROM deployments d JOIN services sv ON sv.id = d.service_id
		WHERE d.status IN ('building', 'deploying') AND d.status_detail <> ALL($1) ORDER BY 1`, waitsForServers)
	if err != nil {
		return nil, err
	}
	deps, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out = append(out, deps...)
	for _, id := range dbRotations.running() {
		name := "a database"
		if sv, err := s.store.GetService(ctx, id); err == nil {
			name = sv.Name
		}
		out = append(out, "the new password of "+name)
	}
	if n := s.longRequests.Load(); n > 0 {
		out = append(out, "a change somebody just asked for")
	}
	return out, nil
}

// longWork are the routes that start what a stop of Servera would break: they answer 409 while the
// home is about to move, for the minute or so that it takes. Everything else goes on as always: what
// is changed before the stop is in the copy.
var longWork = map[string]bool{
	"POST /services/{serviceID}/backups":                   true,
	"POST /services/{serviceID}/base-backups":              true,
	"POST /services/{serviceID}/backups/drills":            true,
	"POST /services/{serviceID}/import-data":               true,
	"POST /services/{serviceID}/move":                      true,
	"POST /services/{serviceID}/cron/run":                  true,
	"POST /services/{serviceID}/standby":                   true,
	"POST /services/{serviceID}/standby/promote":           true,
	"POST /services/{serviceID}/standby/takeover":          true,
	"POST /services/{serviceID}/database/reset-password":   true,
	"POST /services/{serviceID}/bucket/restore":            true,
	"POST /services/{serviceID}/database/extensions":       true,
	"POST /services/{serviceID}/database/rebuild":          true,
	"POST /services/{serviceID}/database/rebuild/rollback": true,
	"POST /services/{serviceID}/database/rebuild/finish":   true,
	"POST /backups/{backupID}/restore":                     true,
	"POST /import/railway":                                 true,
	"POST /import/dokploy":                                 true,
	"POST /projects/{projectID}/migration/cutover":         true,
	"POST /projects/{projectID}/migration/move-back":       true,
	"POST /projects/{projectID}/migration/copy":            true,
	"POST /projects/{projectID}/migration/command":         true,
	"POST /settings/control-plane-backups":                 true,
	"POST /settings/domains/move":                          true,
	"POST /settings/domains/move/commit":                   true,
	"POST /settings/domains/move-back":                     true,
	"POST /system/upgrade":                                 true,
	"POST /system/upgrade/nodes":                           true,
	"POST /nodes/{nodeID}/drain":                           true,
	"POST /nodes/{nodeID}/empty":                           true,
	"POST /nodes/{nodeID}/token":                           true,
	"DELETE /nodes/{nodeID}":                               true,
}

const errHeldText = "Servera is moving to another server. Try again in a few minutes."

// beginLong counts a request that starts long work, or answers that none starts now.
func (s *Server) beginLong(w http.ResponseWriter, rt route) (end func(), ok bool) {
	if !longWork[rt.Method+" "+rt.Path] {
		return func() {}, true
	}
	s.longRequests.Add(1)
	if s.held() {
		s.longRequests.Add(-1)
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusConflict, errHeldText)
		return nil, false
	}
	return func() { s.longRequests.Add(-1) }, true
}
