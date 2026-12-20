package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/takeover"
)

// Automatic takeover on the control plane (ADR 0033): the registers, the voters, the lease and
// the takeover itself. The register, kept by the agents, decides; this side reads it, asks the
// voters for the lease, and carries a takeover out.

const (
	// takeoverLease: a majority of the voters have not heard the primary this long.
	takeoverLease = 15 * time.Second
	takeoverEvery = 2 * time.Second
	// maxTakeoverVoters: more voters only make a majority larger.
	maxTakeoverVoters  = 5
	settingTakeoverKey = "takeover_secret"
	// EventTakeover is sent when a database's standby took over automatically.
	EventTakeover = "database.taken_over"
)

// TakeoverRegister is the control plane's record of a register: its voters, and what it last read.
type TakeoverRegister struct {
	ID            uuid.UUID   `json:"id"`
	ServiceID     uuid.UUID   `json:"serviceId"`
	EnvironmentID uuid.UUID   `json:"environmentId"`
	Generation    int         `json:"generation"`
	Voters        []uuid.UUID `json:"voters"`
	Epoch         uint64      `json:"epoch"`
	PrimaryNode   *uuid.UUID  `json:"primaryNode"`
	Mode          string      `json:"mode"`
	ReadAt        *time.Time  `json:"readAt"`
	CreatedAt     time.Time   `json:"createdAt"`
}

// Key is the register's key on the agents.
func (r TakeoverRegister) Key() string {
	return fmt.Sprintf("%s/%s/%d", r.ServiceID, r.EnvironmentID, r.Generation)
}

func (r TakeoverRegister) voterNames() []string {
	out := make([]string, len(r.Voters))
	for i, v := range r.Voters {
		out[i] = v.String()
	}
	return out
}

const takeoverCols = `id, service_id, environment_id, generation, voters, epoch, primary_node, mode, read_at, created_at`

func scanTakeover(r pgx.Row) (TakeoverRegister, error) {
	var t TakeoverRegister
	var epoch int64
	err := r.Scan(&t.ID, &t.ServiceID, &t.EnvironmentID, &t.Generation, &t.Voters, &epoch, &t.PrimaryNode, &t.Mode, &t.ReadAt, &t.CreatedAt)
	t.Epoch = uint64(epoch)
	return t, mapErr(err)
}

// ActiveTakeovers are the registers of databases with automatic takeover on.
func (s *Store) ActiveTakeovers(ctx context.Context) ([]TakeoverRegister, error) {
	rows, err := s.db.Query(ctx, `SELECT `+takeoverCols+` FROM takeover_registers t
		WHERE t.disabled_at IS NULL AND EXISTS (SELECT 1 FROM services s WHERE s.id = t.service_id AND s.deleted_at IS NULL)
		ORDER BY t.created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (TakeoverRegister, error) { return scanTakeover(r) })
}

// ActiveTakeover is a database's register, if automatic takeover is on.
func (s *Store) ActiveTakeover(ctx context.Context, serviceID, envID uuid.UUID) (TakeoverRegister, error) {
	return scanTakeover(s.db.QueryRow(ctx, `SELECT `+takeoverCols+` FROM takeover_registers
		WHERE service_id=$1 AND environment_id=$2 AND disabled_at IS NULL`, serviceID, envID))
}

// CreateTakeover starts a new generation of a database's register with these voters.
func (s *Store) CreateTakeover(ctx context.Context, serviceID, envID, primary uuid.UUID, voters []uuid.UUID) (TakeoverRegister, error) {
	return scanTakeover(s.db.QueryRow(ctx, `INSERT INTO takeover_registers (id, service_id, environment_id, generation, voters, primary_node, mode)
		VALUES ($1, $2, $3, (SELECT coalesce(max(generation), 0) + 1 FROM takeover_registers WHERE service_id=$2 AND environment_id=$3), $4, $5, 'alone')
		RETURNING `+takeoverCols, ids.New(), serviceID, envID, voters, primary))
}

// RecordTakeoverRead keeps what the register said.
func (s *Store) RecordTakeoverRead(ctx context.Context, id uuid.UUID, st takeover.State) error {
	primary, err := uuid.Parse(st.Primary)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE takeover_registers SET epoch=$2, primary_node=$3, mode=$4, read_at=now() WHERE id=$1`,
		id, int64(st.Epoch), primary, string(st.Mode))
	return err
}

// DisableTakeover turns a register off.
func (s *Store) DisableTakeover(ctx context.Context, id uuid.UUID) error {
	_, err := s.db.Exec(ctx, `UPDATE takeover_registers SET disabled_at=now() WHERE id=$1 AND disabled_at IS NULL`, id)
	return err
}

// ---- the installation's secret and the voters ----

var takeoverSecretMu sync.Mutex

// takeoverSecret signs the requests between agents; created on first use.
func (s *Server) takeoverSecret(ctx context.Context) (string, error) {
	takeoverSecretMu.Lock()
	defer takeoverSecretMu.Unlock()
	var v struct{ Secret string }
	ok, err := s.loadSealed(ctx, settingTakeoverKey, &v)
	if err != nil {
		return "", err
	}
	if ok && v.Secret != "" {
		return v.Secret, nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	v.Secret = base64.StdEncoding.EncodeToString(b)
	return v.Secret, s.saveSealed(ctx, settingTakeoverKey, v)
}

// voterAddress is where a server's voter is reached: its mesh address (the agent's relay, ADR 0033).
func voterAddress(meshIndex int) string {
	return fmt.Sprintf("10.127.0.%d:%d", meshIndex, takeover.Port)
}

// TakeoverVoter is a server and whether it can vote.
type TakeoverVoter struct {
	NodeID uuid.UUID `json:"nodeId"`
	Name   string    `json:"name"`
	Online bool      `json:"online"`
	Voting bool      `json:"voting"` // its agent serves its voter
	Reason string    `json:"reason,omitempty"`
}

// takeoverCandidates are the servers that can vote now, and why the others cannot.
func (s *Server) takeoverCandidates(ctx context.Context) (ok []Node, not []TakeoverVoter, err error) {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range nodes {
		why := ""
		switch {
		case n.Status == "disabled":
			why = "disabled"
		case n.MeshIndex == nil:
			why = "not on the mesh"
		case !n.Public:
			why = "no public address" // often away: a majority would be harder to reach (ADR 0085)
		case !s.hub.Online(n.ID):
			why = "offline"
		case !s.hub.hasFeature(n.ID, protocol.FeatureTakeover):
			why = "its agent is older: upgrade it"
		}
		if why == "" {
			ok = append(ok, n)
		} else {
			not = append(not, TakeoverVoter{NodeID: n.ID, Name: n.Name, Online: s.hub.Online(n.ID), Reason: why})
		}
	}
	return ok, not, nil
}

// ---- the register, through the agents ----

// hubTransport relays the control plane's proposer messages to the voters' agents.
type hubTransport struct{ s *Server }

func (t hubTransport) Send(ctx context.Context, voter string, m takeover.Msg) (takeover.Msg, error) {
	id, err := uuid.Parse(voter)
	if err != nil {
		return takeover.Msg{}, err
	}
	var reply takeover.Msg
	err = t.s.hub.RequestOK(ctx, id, protocol.RequestTakeoverVote, m, nil, &reply)
	return reply, err
}

type takeoverState struct {
	mu      sync.Mutex
	clients map[string]*takeover.Client
	busy    map[uuid.UUID]bool   // registers being watched or taken over
	held    map[uuid.UUID]string // why a register whose primary looks lost was not taken over
	// answering: since when each register has answered through a majority without a break (the
	// lease counts from then, takeover.LeaseRanOut).
	answering map[uuid.UUID]time.Time
}

// registerAnswered notes a read of a register through a majority, and returns since when it has
// answered without a break: this control plane's start, or the end of a stretch with no majority.
func (s *Server) registerAnswered(id uuid.UUID, now time.Time) time.Time {
	s.takeovers.mu.Lock()
	defer s.takeovers.mu.Unlock()
	if s.takeovers.answering == nil {
		s.takeovers.answering = map[uuid.UUID]time.Time{}
	}
	since, ok := s.takeovers.answering[id]
	if !ok {
		since = now
		s.takeovers.answering[id] = since
	}
	return since
}

// registerSilent notes that a register's majority did not answer.
func (s *Server) registerSilent(id uuid.UUID) {
	s.takeovers.mu.Lock()
	defer s.takeovers.mu.Unlock()
	delete(s.takeovers.answering, id)
}

// holdTakeover logs why a database whose primary looks lost is not taken over, once per reason:
// the watch runs every 2 s. An empty reason clears it.
func (s *Server) holdTakeover(r TakeoverRegister, name, reason string, args ...any) {
	s.takeovers.mu.Lock()
	if s.takeovers.held == nil {
		s.takeovers.held = map[uuid.UUID]string{}
	}
	same := s.takeovers.held[r.ID] == reason
	if reason == "" {
		delete(s.takeovers.held, r.ID)
	} else {
		s.takeovers.held[r.ID] = reason
	}
	s.takeovers.mu.Unlock()
	if !same && reason != "" {
		s.log.Warn("takeover: the primary looks lost, no takeover yet: "+reason, append([]any{"database", name}, args...)...)
	}
}

func (s *Server) takeoverClient(r TakeoverRegister) *takeover.Client {
	s.takeovers.mu.Lock()
	defer s.takeovers.mu.Unlock()
	if s.takeovers.clients == nil {
		s.takeovers.clients = map[string]*takeover.Client{}
	}
	if c, ok := s.takeovers.clients[r.Key()]; ok {
		return c
	}
	c := &takeover.Client{Key: r.Key(), Name: takeover.Incarnation("cp"), Voters: r.voterNames(), Transport: hubTransport{s}}
	s.takeovers.clients[r.Key()] = c
	return c
}

// claim marks a register busy; false when it already is.
func (s *Server) claimTakeover(id uuid.UUID) bool {
	s.takeovers.mu.Lock()
	defer s.takeovers.mu.Unlock()
	if s.takeovers.busy == nil {
		s.takeovers.busy = map[uuid.UUID]bool{}
	}
	if s.takeovers.busy[id] {
		return false
	}
	s.takeovers.busy[id] = true
	return true
}

// takeoverWait is how long an operator's change to a register waits for the watcher: its routine
// read holds the register for one round trip to the voters (at most a few seconds when one is
// slow), and a change that arrives meanwhile is not refused for that. A takeover still running
// after it is a real one.
const takeoverWait = 15 * time.Second

// waitTakeover claims a register for an operator's change, waiting up to takeoverWait for the
// watcher to let go of it.
func (s *Server) waitTakeover(ctx context.Context, id uuid.UUID) bool {
	deadline := time.Now().Add(takeoverWait)
	for {
		if s.claimTakeover(id) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *Server) releaseTakeover(id uuid.UUID) {
	s.takeovers.mu.Lock()
	defer s.takeovers.mu.Unlock()
	delete(s.takeovers.busy, id)
}

// takeoverFresh is how recent a reading of the register the dashboard trusts.
const takeoverFresh = 15 * time.Second

// leaseAges asks every voter how long since it heard primary.
func (s *Server) leaseAges(ctx context.Context, r TakeoverRegister, primary string) []time.Duration {
	var mu sync.Mutex
	var ages []time.Duration
	var wg sync.WaitGroup
	for _, v := range r.Voters {
		wg.Add(1)
		go func(v uuid.UUID) {
			defer wg.Done()
			lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			var res protocol.TakeoverLeaseResult
			if err := s.hub.RequestOK(lctx, v, protocol.RequestTakeoverLease, protocol.TakeoverLeaseRequest{Key: r.Key(), Primary: primary}, nil, &res); err == nil {
				mu.Lock()
				ages = append(ages, time.Duration(res.AgeMs)*time.Millisecond)
				mu.Unlock()
			}
		}(v)
	}
	wg.Wait()
	return ages
}

// runTakeovers watches every register, every takeoverEvery.
func (s *Server) runTakeovers(ctx context.Context) {
	t := time.NewTicker(takeoverEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		regs, err := s.store.ActiveTakeovers(ctx)
		if err != nil {
			continue
		}
		for _, r := range regs {
			if !s.claimTakeover(r.ID) {
				continue
			}
			go func(r TakeoverRegister) {
				defer s.releaseTakeover(r.ID)
				s.watchTakeover(ctx, r)
			}(r)
		}
	}
}

// watchTakeover reads one register and takes over when the lease of its primary ran out.
func (s *Server) watchTakeover(ctx context.Context, r TakeoverRegister) {
	c := s.takeoverClient(r)
	res, err := c.Do(ctx, takeover.Read())
	if err != nil {
		// No majority now: nothing can be decided, and nothing needs to be.
		s.registerSilent(r.ID)
		s.holdTakeover(r, r.Key(), "the register has no majority", "err", err)
		return
	}
	answering := s.registerAnswered(r.ID, time.Now())
	if !res.Has {
		return // turned on, not written yet: enableTakeover writes it
	}
	st := res.Value
	_ = s.store.RecordTakeoverRead(ctx, r.ID, st)
	t, err := s.takeoverTarget(ctx, r)
	if err != nil {
		return
	}
	// The register names another server than the one the database runs on: a takeover was
	// decided and not finished (the control plane stopped in between). Finish it.
	if t.dep.NodeID == nil || t.dep.NodeID.String() != st.Primary {
		if _, err := s.finishTakeover(ctx, r, t, st, "failover"); err != nil {
			s.log.Warn("takeover: finish", "database", t.sv.Name, "err", err)
		}
		return
	}
	ages := s.leaseAges(ctx, r, st.Primary)
	if !takeover.LeaseRanOut(ages, len(r.Voters), takeoverLease, time.Since(answering)) {
		lost := 0
		for _, a := range ages {
			if a >= takeoverLease {
				lost++
			}
		}
		switch {
		case takeover.LeaseExpired(ages, len(r.Voters), takeoverLease):
			// The majority answers again after a stretch this control plane could not see (it
			// started, or the register had no majority): the primary, which may have fenced itself
			// meanwhile, gets a lease to be heard first.
			s.holdTakeover(r, t.sv.Name, "the register answers again; the primary gets a lease to be heard first",
				"ages", ages, "answering", time.Since(answering).Round(time.Second))
		case lost > 0:
			s.holdTakeover(r, t.sv.Name, "too few voters answer that they lost it", "ages", ages, "voters", len(r.Voters))
		default:
			s.holdTakeover(r, t.sv.Name, "")
		}
		return
	}
	if st.Mode != takeover.Sync {
		// The primary may commit alone: no takeover may lose its writes.
		s.holdTakeover(r, t.sv.Name, "it may commit alone", "epoch", st.Epoch)
		return
	}
	sb, err := s.store.StandbyOf(ctx, t.sv.ID, t.env.ID)
	if err != nil {
		s.holdTakeover(r, t.sv.Name, "no standby", "err", err)
		return
	}
	sdep, err := s.store.ActiveDeployment(ctx, sb.ID, t.env.ID)
	switch {
	case err != nil:
		s.holdTakeover(r, t.sv.Name, "the standby has no deployment", "err", err)
		return
	case sdep.Status != StatusActive || sdep.NodeID == nil:
		s.holdTakeover(r, t.sv.Name, "the standby is not running", "status", sdep.Status)
		return
	case !s.hub.Online(*sdep.NodeID):
		s.holdTakeover(r, t.sv.Name, "the standby's server is not connected")
		return
	case !slices.Contains(r.Voters, *sdep.NodeID):
		s.holdTakeover(r, t.sv.Name, "the standby's server is not a voter")
		return
	}
	s.holdTakeover(r, t.sv.Name, "")
	res, err = c.Do(ctx, takeover.TakeOver(st.Primary, sdep.NodeID.String()))
	if err != nil {
		s.log.Warn("takeover: the register did not answer", "database", t.sv.Name, "err", err)
		return
	}
	if res.Value.Primary != sdep.NodeID.String() {
		return // the primary asked to commit alone first, or another takeover happened
	}
	_ = s.store.RecordTakeoverRead(ctx, r.ID, res.Value)
	s.log.Warn("takeover: the database's server is lost; its standby takes over", "database", t.sv.Name, "epoch", res.Value.Epoch)
	if _, err := s.finishTakeover(ctx, r, t, res.Value, "failover"); err != nil {
		s.log.Error("takeover: finish", "database", t.sv.Name, "err", err)
	}
}

// takeoverTarget loads a register's database and its live deployment.
func (s *Server) takeoverTarget(ctx context.Context, r TakeoverRegister) (*dbTarget, error) {
	sv, err := s.store.GetService(ctx, r.ServiceID)
	if err != nil {
		return nil, err
	}
	env, err := s.store.GetEnvironment(ctx, r.EnvironmentID)
	if err != nil {
		return nil, err
	}
	t := &dbTarget{sv: sv, env: env, engine: "postgres"}
	if dep, err := s.store.ActiveDeployment(ctx, sv.ID, env.ID); err == nil {
		t.dep = dep
	}
	return t, nil
}

// finishTakeover carries out a takeover the register decided (st names the new primary): the
// standby's agent promotes it through its gate, then the database is handed its volume and runs
// there (ADR 0032's steps).
func (s *Server) finishTakeover(ctx context.Context, r TakeoverRegister, t *dbTarget, st takeover.State, trigger string) (*promoteStandbyResponse, error) {
	target, err := uuid.Parse(st.Primary)
	if err != nil {
		return nil, err
	}
	sb, err := s.store.StandbyOf(ctx, t.sv.ID, t.env.ID)
	if err != nil {
		// No standby left: the handover happened; the database's deployment on its new server
		// may still be starting.
		return nil, nil
	}
	sdep, err := s.store.ActiveDeployment(ctx, sb.ID, t.env.ID)
	if err != nil || sdep.NodeID == nil || *sdep.NodeID != target {
		return nil, errors.New("the standby does not run on the server the register names")
	}
	if !s.hub.Online(target) {
		return nil, errors.New("the standby's server is not connected")
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := takeover.Command{Kind: "promote", Epoch: st.Epoch, Primary: st.Primary}
	if err := s.hub.RequestOK(pctx, target, protocol.RequestTakeoverPromote,
		protocol.TakeoverPromoteRequest{Key: r.Key(), Container: workloadName(sb.Slug, sdep.ID, 0), Command: cmd}, nil, nil); err != nil {
		return nil, fmt.Errorf("promote the standby: %w", err)
	}
	stTarget := &dbTarget{sv: sb, env: t.env, dep: sdep, engine: "postgres"}
	res, err := s.completeTakeover(ctx, t, sb, stTarget, trigger)
	if err == nil {
		s.emitTakeover(t, res)
	}
	return res, err
}

// emitTakeover notifies the project's webhooks.
func (s *Server) emitTakeover(t *dbTarget, res *promoteStandbyResponse) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ev, err := s.newServiceEvent(ctx, EventTakeover, t.sv.ID, t.env.ID)
		if err != nil {
			return
		}
		ev.Message = fmt.Sprintf("%s (%s/%s): its server was lost; its standby on %s took over", ev.Service.Name, ev.Project.Name, ev.Environment.Name, res.Node)
		s.dispatch(ctx, ev)
	}()
}

// ---- turning it on and off ----

// enableTakeover turns automatic takeover on for a database with a standby.
func (s *Server) enableTakeover(ctx context.Context, t *dbTarget) (TakeoverRegister, error) {
	if _, err := s.store.ActiveTakeover(ctx, t.sv.ID, t.env.ID); err == nil {
		return TakeoverRegister{}, conflictError{errors.New("automatic takeover is already on")}
	}
	if t.dep.Status != StatusActive || t.dep.NodeID == nil {
		return TakeoverRegister{}, conflictError{errors.New("the database must be running")}
	}
	sb, err := s.store.StandbyOf(ctx, t.sv.ID, t.env.ID)
	if err != nil {
		return TakeoverRegister{}, conflictError{errors.New("automatic takeover needs a standby: add one first")}
	}
	sdep, err := s.store.ActiveDeployment(ctx, sb.ID, t.env.ID)
	if err != nil || sdep.Status != StatusActive || sdep.NodeID == nil {
		return TakeoverRegister{}, conflictError{errors.New("the standby must be running")}
	}
	voters, err := s.pickVoters(ctx, *t.dep.NodeID, *sdep.NodeID)
	if err != nil {
		return TakeoverRegister{}, conflictError{err}
	}
	if _, err := s.takeoverSecret(ctx); err != nil {
		return TakeoverRegister{}, err
	}
	r, err := s.store.CreateTakeover(ctx, t.sv.ID, t.env.ID, *t.dep.NodeID, voters)
	if err != nil {
		return TakeoverRegister{}, err
	}
	s.hub.PushAll(ctx) // the voters join their network; ADR 0032's sync guard lets the database go
	// The first value, once a majority of the voters serve: always "alone" (ADR 0033, section 5c).
	c := s.takeoverClient(r)
	deadline := time.Now().Add(90 * time.Second)
	for {
		res, err := c.Do(ctx, takeover.Init(t.dep.NodeID.String(), takeover.Alone))
		if err == nil && res.Has {
			_ = s.store.RecordTakeoverRead(ctx, r.ID, res.Value)
			return r, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			_ = s.store.DisableTakeover(context.WithoutCancel(ctx), r.ID)
			s.hub.PushAll(context.WithoutCancel(ctx))
			return TakeoverRegister{}, errors.New("the voters did not answer in time; automatic takeover stays off")
		}
		time.Sleep(time.Second)
	}
}

// pickVoters chooses the register's voters: the database's server, the standby's, and up to three
// more, least loaded first. At least three.
func (s *Server) pickVoters(ctx context.Context, primary, standby uuid.UUID) ([]uuid.UUID, error) {
	ok, not, err := s.takeoverCandidates(ctx)
	if err != nil {
		return nil, err
	}
	can := map[uuid.UUID]bool{}
	for _, n := range ok {
		can[n.ID] = true
	}
	for _, id := range []uuid.UUID{primary, standby} {
		if !can[id] {
			for _, n := range not {
				if n.NodeID == id {
					return nil, fmt.Errorf("%s cannot vote: %s", n.Name, n.Reason)
				}
			}
			return nil, errors.New("the database's or the standby's server cannot vote")
		}
	}
	voters := []uuid.UUID{primary, standby}
	var others []uuid.UUID
	for _, n := range ok {
		if n.ID != primary && n.ID != standby {
			others = append(others, n.ID)
		}
	}
	if len(others) == 0 {
		var why []string
		for _, n := range not {
			why = append(why, n.Name+": "+n.Reason)
		}
		msg := "automatic takeover needs a third server to vote (one that takes no work is enough)"
		if len(why) > 0 {
			msg += "; " + strings.Join(why, ", ")
		}
		return nil, errors.New(msg)
	}
	sort.Slice(others, func(i, j int) bool { return others[i].String() < others[j].String() })
	for _, o := range others {
		if len(voters) >= maxTakeoverVoters {
			break
		}
		voters = append(voters, o)
	}
	return voters, nil
}

// disableTakeover turns automatic takeover off: ADR 0032's confirmed takeover and sync guard take
// over again, and the voters drop the register.
func (s *Server) disableTakeover(ctx context.Context, r TakeoverRegister) error {
	if err := s.store.DisableTakeover(ctx, r.ID); err != nil {
		return err
	}
	s.hub.PushAll(ctx)
	go func() {
		fctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, v := range r.Voters {
			_ = s.hub.RequestOK(fctx, v, protocol.RequestTakeoverForget, protocol.TakeoverForgetRequest{Key: r.Key()}, nil, nil)
		}
	}()
	return nil
}

// ---- the desired state ----

// takeoverPlan is what the planner needs about the registers.
type takeoverPlan struct {
	registers []TakeoverRegister
	byDB      map[[2]uuid.UUID]TakeoverRegister
	meshIndex map[uuid.UUID]int
	secret    string
}

func (s *Server) loadTakeoverPlan(ctx context.Context) (*takeoverPlan, error) {
	regs, err := s.store.ActiveTakeovers(ctx)
	if err != nil || len(regs) == 0 {
		return nil, err
	}
	p := &takeoverPlan{registers: regs, byDB: map[[2]uuid.UUID]TakeoverRegister{}, meshIndex: map[uuid.UUID]int{}}
	for _, r := range regs {
		p.byDB[[2]uuid.UUID{r.ServiceID, r.EnvironmentID}] = r
	}
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		if n.MeshIndex != nil {
			p.meshIndex[n.ID] = *n.MeshIndex
		}
	}
	if p.secret, err = s.takeoverSecret(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// register is a database's register, if it has automatic takeover.
func (p *takeoverPlan) register(db [2]uuid.UUID) (TakeoverRegister, bool) {
	if p == nil {
		return TakeoverRegister{}, false
	}
	r, ok := p.byDB[db]
	return r, ok
}

// forNode is a node's Takeover configuration, or nil when it votes on no register. containers
// are the databases' primary containers on this node, by service and environment.
func (p *takeoverPlan) forNode(nodeID uuid.UUID, containers map[[2]uuid.UUID]string) *protocol.Takeover {
	if p == nil {
		return nil
	}
	idx, ok := p.meshIndex[nodeID]
	if !ok {
		return nil
	}
	tk := &protocol.Takeover{Self: nodeID.String(), Secret: p.secret, Listen: voterAddress(idx), Peers: map[string]string{}}
	for _, r := range p.registers {
		if !slices.Contains(r.Voters, nodeID) {
			continue
		}
		reg := protocol.TakeoverRegister{Key: r.Key(), Voters: r.voterNames(), StandbyName: standbySlot,
			Container: containers[[2]uuid.UUID{r.ServiceID, r.EnvironmentID}]}
		tk.Registers = append(tk.Registers, reg)
		for _, v := range r.Voters {
			if v == nodeID {
				continue
			}
			if vi, ok := p.meshIndex[v]; ok {
				tk.Peers[v.String()] = voterAddress(vi)
			}
		}
	}
	if len(tk.Registers) == 0 {
		return nil
	}
	return tk
}

// ---- the dashboard ----

// TakeoverView is automatic takeover as the database page shows it.
type TakeoverView struct {
	// Automatic: on. Available: it can be turned on now; Reason says why not.
	Automatic bool   `json:"automatic"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// What the register said when last read.
	Mode    string     `json:"mode,omitempty"`
	Epoch   uint64     `json:"epoch,omitempty"`
	Primary string     `json:"primary,omitempty"`
	ReadAt  *time.Time `json:"readAt,omitempty"`
	// Fresh: read in the last takeoverFresh. The control plane reads every 2 s; cut off from the
	// voters it reads nothing, and the last reading may no longer be true (the database went alone).
	Fresh bool `json:"fresh"`
	// Voters: the register's, when on; the servers that could vote, when off.
	Voters []TakeoverVoter `json:"voters" nullable:"false"`
	// Fenced: servers that stopped this database because they were cut off or replaced.
	Fenced []string `json:"fenced,omitempty"`
}

func (s *Server) takeoverView(ctx context.Context, t *dbTarget, hasStandby bool) *TakeoverView {
	v := &TakeoverView{Voters: []TakeoverVoter{}}
	names := map[uuid.UUID]string{}
	if nodes, err := s.store.ListNodes(ctx); err == nil {
		for _, n := range nodes {
			names[n.ID] = n.Name
		}
	}
	if r, err := s.store.ActiveTakeover(ctx, t.sv.ID, t.env.ID); err == nil {
		v.Automatic, v.Mode, v.Epoch, v.ReadAt = true, r.Mode, r.Epoch, r.ReadAt
		v.Fresh = r.ReadAt != nil && time.Since(*r.ReadAt) < takeoverFresh
		if r.PrimaryNode != nil {
			v.Primary = names[*r.PrimaryNode]
		}
		for _, id := range r.Voters {
			tv := TakeoverVoter{NodeID: id, Name: names[id], Online: s.hub.Online(id)}
			if st, ok := s.hub.NodeStatus(id); ok && st.Takeover != nil {
				tv.Voting = st.Takeover.Voting && tv.Online
				if st.Takeover.Error != "" {
					tv.Reason = st.Takeover.Error
				}
				if slices.Contains(st.Takeover.Fenced, r.Key()) {
					v.Fenced = append(v.Fenced, names[id])
				}
			}
			v.Voters = append(v.Voters, tv)
		}
		return v
	}
	ok, not, err := s.takeoverCandidates(ctx)
	if err != nil {
		v.Reason = err.Error()
		return v
	}
	for _, n := range ok {
		v.Voters = append(v.Voters, TakeoverVoter{NodeID: n.ID, Name: n.Name, Online: true})
	}
	v.Voters = append(v.Voters, not...)
	switch {
	case !hasStandby:
		v.Reason = "automatic takeover needs a standby"
	case len(ok) < 3:
		v.Reason = fmt.Sprintf("automatic takeover needs three servers that can vote (%d can); a server that takes no work is enough as the third", len(ok))
	default:
		v.Available = true
	}
	return v
}

type setTakeoverRequest struct {
	serviceEnvParams
	Automatic bool `json:"automatic"`
}

// POST /services/{id}/standby/takeover {automatic}: turn automatic takeover on or off
// (installation owner).
func (s *Server) setTakeover(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	t, err := s.standbyTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in setTakeoverRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	cur, curErr := s.store.ActiveTakeover(r.Context(), t.sv.ID, t.env.ID)
	switch {
	case in.Automatic && curErr == nil, !in.Automatic && curErr != nil:
		// Already as asked.
	case in.Automatic:
		reg, err := s.enableTakeover(r.Context(), t)
		if err != nil {
			s.fail(w, err)
			return
		}
		s.audit(r, &t.sv.ProjectID, "database.takeover.on", "service", &t.sv.ID, map[string]any{"voters": reg.Voters, "generation": reg.Generation})
	default:
		if !s.waitTakeover(r.Context(), cur.ID) {
			writeError(w, http.StatusConflict, "a takeover of this database is under way")
			return
		}
		err := s.disableTakeover(r.Context(), cur)
		s.releaseTakeover(cur.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		s.audit(r, &t.sv.ProjectID, "database.takeover.off", "service", &t.sv.ID, nil)
	}
	writeJSON(w, http.StatusOK, s.standbyStatus(r.Context(), t))
}
