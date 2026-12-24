package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/takeover"
)

// Automatic takeover on the agent (ADR 0033): this node's voter, served on the voters' network;
// the guard of every database primary that runs here; and the gate through which the control
// plane's promote commands pass. It keeps working while the control plane is out of reach: its
// configuration is kept on disk.

const (
	guardEvery     = 500 * time.Millisecond
	heartbeatEvery = 2 * time.Second
	// heartbeatTimeout: longer than a new connection takes on a slow and lossy link, shorter than
	// the lease.
	heartbeatTimeout = 6 * time.Second
)

type takeoverSvc struct {
	a     *Agent
	log   *slog.Logger
	dir   string
	store *takeover.FileStore
	acc   *takeover.Acceptor
	hb    *takeover.Heartbeats

	mu      sync.Mutex
	cfg     *protocol.Takeover
	secret  []byte
	gates   map[string]*takeover.Gate
	clients map[string]*takeover.Client
	guards  map[string]guardHandle // register key → its guard loop
	fenced  map[string]bool
	fencing sync.Mutex // held while fenced changes and is written down, before mu
	srv     *http.Server
	voting  bool
	errText string
}

func newTakeoverSvc(a *Agent) (*takeoverSvc, error) {
	dir := filepath.Join(a.cfg.DataDir, "takeover")
	store, err := takeover.NewFileStore(filepath.Join(dir, "registers"))
	if err != nil {
		return nil, err
	}
	s := &takeoverSvc{a: a, log: a.log.With("part", "takeover"), dir: dir, store: store, hb: takeover.NewHeartbeats(),
		gates: map[string]*takeover.Gate{}, clients: map[string]*takeover.Client{}, guards: map[string]guardHandle{}, fenced: map[string]bool{}}
	s.acc = &takeover.Acceptor{Name: "", Store: store}
	// What the last control plane said, and what this node fenced, survive a restart: an agent
	// that starts while the control plane is out of reach still votes, guards and keeps fenced
	// databases stopped.
	if raw, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		var cfg protocol.Takeover
		if json.Unmarshal(raw, &cfg) == nil {
			s.cfg = &cfg
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "fenced.json")); err == nil {
		var keys []string
		if json.Unmarshal(raw, &keys) == nil {
			for _, k := range keys {
				s.fenced[k] = true
			}
		}
	}
	return s, nil
}

// writeFile writes a file of the takeover directory durably.
func (s *takeoverSvc) writeFile(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "."+name+".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, name))
}

// Start resumes from the configuration kept on disk.
func (s *takeoverSvc) Start(ctx context.Context) {
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if cfg != nil {
		if err := s.Apply(ctx, cfg); err != nil {
			s.log.Warn("takeover: resume", "err", err)
		}
	}
}

// Apply takes the control plane's configuration (nil: no register on this node).
func (s *takeoverSvc) Apply(ctx context.Context, cfg *protocol.Takeover) error {
	if cfg == nil {
		s.mu.Lock()
		had := s.cfg != nil
		s.mu.Unlock()
		if had {
			s.stopAll()
			s.mu.Lock()
			s.cfg = nil
			s.mu.Unlock()
			_ = os.Remove(filepath.Join(s.dir, "config.json"))
		}
		return nil
	}
	secret, err := base64.StdEncoding.DecodeString(cfg.Secret)
	if err != nil || len(secret) < 16 {
		return errors.New("takeover: invalid secret")
	}
	s.mu.Lock()
	changed := s.cfg == nil || !sameTakeover(*s.cfg, *cfg)
	s.cfg, s.secret = cfg, secret
	s.acc.Name = cfg.Self
	s.mu.Unlock()
	if changed {
		if err := s.writeFile("config.json", cfg); err != nil {
			return fmt.Errorf("takeover: keep configuration: %w", err)
		}
	}
	var errs []error
	if err := s.joinVoters(ctx, cfg); err != nil {
		errs = append(errs, err)
	}
	s.syncGuards(cfg)
	s.mu.Lock()
	s.errText = ""
	if len(errs) > 0 {
		s.errText = errors.Join(errs...).Error()
	}
	s.mu.Unlock()
	return errors.Join(errs...)
}

func sameTakeover(a, b protocol.Takeover) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// joinVoters serves the voter on a unix socket of the agent's data directory, and runs the relay
// that reaches it from the mesh (voterrelay.go).
func (s *takeoverSvc) joinVoters(ctx context.Context, cfg *protocol.Takeover) error {
	socket := filepath.Join(s.dir, voterSocketName)
	s.mu.Lock()
	running := s.srv != nil
	s.mu.Unlock()
	if !running {
		_ = os.Remove(socket) // left by an earlier run
		ln, err := net.Listen("unix", socket)
		if err != nil {
			return fmt.Errorf("serve the voter: %w", err)
		}
		_ = os.Chmod(socket, 0o600)
		srv := &http.Server{
			Handler: &takeover.Server{Secret: s.currentSecret, Acceptor: s.acc, Heartbeats: s.hb},
			// Small and short: only other agents talk to it.
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, MaxHeaderBytes: 8 << 10,
		}
		s.mu.Lock()
		s.srv, s.voting = srv, true
		s.mu.Unlock()
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("takeover: voter stopped", "err", err)
				s.mu.Lock()
				if s.srv == srv {
					s.voting, s.srv = false, nil
				}
				s.mu.Unlock()
			}
		}()
		s.log.Info("takeover: voting", "address", cfg.Listen)
	}
	if err := s.a.runtime.ensureVoterRelay(ctx, s.a.cfg.AgentImage, cfg.Listen, s.a.cfg.DataDir); err != nil {
		s.mu.Lock()
		s.voting = false
		s.mu.Unlock()
		return fmt.Errorf("voter relay: %w", err)
	}
	s.mu.Lock()
	s.voting = s.srv != nil
	s.mu.Unlock()
	return nil
}

func (s *takeoverSvc) currentSecret() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secret
}

func (s *takeoverSvc) transport() *takeover.HTTPTransport {
	return &takeover.HTTPTransport{
		Self: s.selfName(), Local: s.acc, Secret: s.currentSecret,
		Addresses: func(v string) (string, bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.cfg == nil {
				return "", false
			}
			a, ok := s.cfg.Peers[v]
			return a, ok
		},
		Client: &http.Client{Timeout: 8 * time.Second}, // the callers bound their messages
	}
}

func (s *takeoverSvc) selfName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		return ""
	}
	return s.cfg.Self
}

func (s *takeoverSvc) register(key string) (protocol.TakeoverRegister, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		return protocol.TakeoverRegister{}, false
	}
	for _, r := range s.cfg.Registers {
		if r.Key == key {
			return r, true
		}
	}
	return protocol.TakeoverRegister{}, false
}

// gate is a register's gate, its epoch kept in the store.
func (s *takeoverSvc) gate(key string) *takeover.Gate {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g, ok := s.gates[key]; ok {
		return g
	}
	epoch, err := s.store.Epoch(key)
	if err != nil {
		// An epoch that cannot be read refuses every command: start from the highest possible.
		s.log.Error("takeover: read the gate's epoch", "key", key, "err", err)
		epoch = ^uint64(0)
	}
	g := takeover.NewGate(epoch, func(e uint64) error { return s.store.SaveEpoch(key, e) })
	s.gates[key] = g
	return g
}

// client is the register's proposer on this node.
func (s *takeoverSvc) client(reg protocol.TakeoverRegister) *takeover.Client {
	t := s.transport()
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.clients[reg.Key]; ok && slices.Equal(c.Voters, reg.Voters) {
		return c
	}
	c := &takeover.Client{Key: reg.Key, Name: takeover.Incarnation(s.cfg.Self), Voters: slices.Clone(reg.Voters), Transport: t}
	s.clients[reg.Key] = c
	return c
}

// syncGuards runs a guard for every register whose primary runs here, and stops the others.
func (s *takeoverSvc) syncGuards(cfg *protocol.Takeover) {
	want := map[string]protocol.TakeoverRegister{}
	for _, r := range cfg.Registers {
		if r.Container != "" {
			want[r.Key] = r
		}
	}
	s.mu.Lock()
	for key, g := range s.guards {
		if r, ok := want[key]; !ok || r.Container != g.container || !slices.Equal(r.Voters, g.voters) {
			g.stop() // gone, or the database runs in another container now (a new deployment)
			delete(s.guards, key)
		}
	}
	var start []protocol.TakeoverRegister
	for key, r := range want {
		if _, ok := s.guards[key]; !ok {
			start = append(start, r)
		}
	}
	s.mu.Unlock()
	for _, r := range start {
		ctx, cancel := context.WithCancel(s.a.runCtx)
		s.mu.Lock()
		s.guards[r.Key] = guardHandle{stop: cancel, container: r.Container, voters: slices.Clone(r.Voters)}
		s.mu.Unlock()
		go s.runGuard(ctx, r)
	}
}

// guardHandle is a running guard loop.
type guardHandle struct {
	stop      context.CancelFunc
	container string
	voters    []string
}

func (s *takeoverSvc) stopAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, g := range s.guards {
		g.stop()
		delete(s.guards, key)
	}
	if s.srv != nil {
		_ = s.srv.Close()
		s.srv, s.voting = nil, false
	}
	go s.a.runtime.removeVoterRelay(context.Background())
}

// isFenced says whether this node stopped the primary of key and keeps it stopped.
func (s *takeoverSvc) isFenced(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fenced[key]
}

// setFenced records whether this node keeps the primary of key stopped. The guards of several databases
// change it at the same moment, when their server is cut off or comes back: one after the other, or they
// write the same file at once. A database that cannot be written down as free again stays fenced.
func (s *takeoverSvc) setFenced(key string, on bool) error {
	s.fencing.Lock()
	defer s.fencing.Unlock()
	s.mu.Lock()
	if s.fenced[key] == on {
		s.mu.Unlock()
		return nil
	}
	if on {
		s.fenced[key] = true // whatever becomes of the file, nothing may start it here
	}
	keys := make([]string, 0, len(s.fenced))
	for k := range s.fenced {
		if on || k != key {
			keys = append(keys, k)
		}
	}
	s.mu.Unlock()
	slices.Sort(keys)
	if err := s.writeFile("fenced.json", keys); err != nil {
		return err
	}
	if !on {
		s.mu.Lock()
		delete(s.fenced, key)
		s.mu.Unlock()
	}
	return nil
}

// Manages says whether a container is a primary whose waiting for its standby the register's
// guard keeps (ADR 0033): ADR 0032's sync guard leaves it alone.
func (s *takeoverSvc) Manages(container string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil || container == "" {
		return false
	}
	for _, r := range s.cfg.Registers {
		if r.Container == container {
			return true
		}
	}
	return false
}

// Hold says whether a workload must not run here: a database whose primary this node fenced, or
// one deployed for an older takeover epoch than the gate knows (a desired state pushed late).
func (s *takeoverSvc) Hold(w protocol.Workload) bool {
	if w.TakeoverKey == "" {
		return false
	}
	if s.isFenced(w.TakeoverKey) {
		return true
	}
	return w.TakeoverEpoch < s.gate(w.TakeoverKey).Epoch()
}

// runGuard drives the guard of the primary of reg until stopped.
func (s *takeoverSvc) runGuard(ctx context.Context, reg protocol.TakeoverRegister) {
	self := s.selfName()
	pg := &pgGuardAdapter{s: s, key: reg.Key, container: reg.Container, standby: reg.StandbyName}
	newGuard := func() *takeover.Guard {
		return &takeover.Guard{Self: self, Key: reg.Key, PG: pg, Cfg: takeover.DefaultGuardConfig}
	}
	g := newGuard()
	t := time.NewTicker(guardEvery)
	defer t.Stop()
	// An operation runs beside the loop: while one waits for a slow majority, the heartbeats go on
	// and a database cut off from it is still stopped in time.
	type outcome struct {
		g    *takeover.Guard // the guard that asked: a later one must not take its answer
		name string
		res  takeover.Result
		err  error
	}
	outcomes := make(chan outcome, 1)
	running := false
	var lastBeat, lastUnfence time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case o := <-outcomes:
			running = false
			if o.err == nil && o.res.Has {
				_ = s.gate(reg.Key).Observe(o.res.Value.Epoch)
			}
			if o.g != g || g.Fenced() {
				continue
			}
			if o.err != nil {
				g.Failed(time.Now())
				continue
			}
			g.Done(time.Now(), o.res)
			if o.name != "read" {
				s.log.Info("takeover: register", "key", reg.Key, "op", o.name, "applied", o.res.Applied, "value", o.res.Value.String())
			}
			continue
		case <-t.C:
		}
		c := s.client(reg)
		gate := s.gate(reg.Key)
		now := time.Now()
		if s.isFenced(reg.Key) {
			// Stopped while cut off: start it again once the register, read through the majority,
			// still names this node at the epoch it knows (no takeover happened).
			if now.Sub(lastUnfence) < 2*time.Second {
				continue
			}
			lastUnfence = now
			res, err := c.Do(ctx, takeover.Read())
			if err != nil || !res.Has {
				continue
			}
			_ = gate.Observe(res.Value.Epoch)
			if res.Value.Primary == self && res.Value.Epoch == gate.Epoch() {
				if err := s.setFenced(reg.Key, false); err != nil {
					s.log.Error("takeover: record the end of the fence", "key", reg.Key, "err", err)
					continue
				}
				s.log.Info("takeover: the register still names this server; starting the database again", "key", reg.Key)
				g = newGuard()
				s.a.kickReconcile()
			}
			continue
		}
		if running && g.Idle() {
			continue // a new guard waits for the last one's operation to end
		}
		if change, name := g.Next(now); change != nil {
			running = true
			asking := g
			go func() {
				res, err := c.Do(ctx, change)
				outcomes <- outcome{g: asking, name: name, res: res, err: err}
			}()
		}
		if st, ok := g.State(); ok && st.Primary == self && !g.Fenced() && now.Sub(lastBeat) >= heartbeatEvery {
			lastBeat = now
			s.heartbeat(ctx, reg)
		}
	}
}

func (s *takeoverSvc) heartbeat(ctx context.Context, reg protocol.TakeoverRegister) {
	t := s.transport()
	for _, v := range reg.Voters {
		go func(v string) {
			hctx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
			defer cancel()
			_ = t.Heartbeat(hctx, v, reg.Key, s.hb)
		}(v)
	}
}

// Promote promotes the standby of a register on this node, if the register still says what the
// command assumes and no newer epoch is known here (ADR 0033, section 4b).
func (s *takeoverSvc) Promote(ctx context.Context, req protocol.TakeoverPromoteRequest) error {
	reg, ok := s.register(req.Key)
	if !ok {
		return fmt.Errorf("no register %s on this server", req.Key)
	}
	res, err := s.client(reg).Do(ctx, takeover.Read())
	if err != nil {
		return err
	}
	gate := s.gate(req.Key)
	if err := gate.Verify(req.Command, res.Value); err != nil {
		return err
	}
	return gate.Admit(req.Command, func() error {
		pctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		out, err := s.a.runtime.psqlLocal(pctx, req.Container, `SELECT pg_promote(true, 60)`)
		if err != nil {
			return fmt.Errorf("promote: %w", err)
		}
		if strings.TrimSpace(out) != "t" {
			return fmt.Errorf("promote: postgres answered %q", strings.TrimSpace(out))
		}
		s.log.Info("takeover: promoted the standby", "key", req.Key, "epoch", req.Command.Epoch)
		return nil
	})
}

// Lease answers how long since this voter heard primary as the primary of key.
func (s *takeoverSvc) Lease(req protocol.TakeoverLeaseRequest) protocol.TakeoverLeaseResult {
	return protocol.TakeoverLeaseResult{AgeMs: s.hb.Age(req.Key, req.Primary).Milliseconds()}
}

// Vote passes the control plane's proposer message to this node's acceptor.
func (s *takeoverSvc) Vote(m takeover.Msg) (takeover.Msg, error) {
	if s.selfName() == "" {
		return takeover.Msg{}, errors.New("this server is not a voter")
	}
	reply, ok := s.acc.Handle(m)
	if !ok {
		return takeover.Msg{}, errors.New("the voter cannot answer")
	}
	return reply, nil
}

// Forget drops a register.
func (s *takeoverSvc) Forget(key string) error {
	s.mu.Lock()
	if g, ok := s.guards[key]; ok {
		g.stop()
		delete(s.guards, key)
	}
	delete(s.gates, key)
	delete(s.clients, key)
	s.mu.Unlock()
	s.hb.Forget(key)
	if err := s.setFenced(key, false); err != nil {
		return err
	}
	return s.store.Forget(key)
}

// Status is the node's part, for its status report.
func (s *takeoverSvc) Status() *protocol.TakeoverStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		return nil
	}
	st := &protocol.TakeoverStatus{Voting: s.voting, Error: s.errText}
	for k := range s.fenced {
		st.Fenced = append(st.Fenced, k)
	}
	slices.Sort(st.Fenced)
	return st
}

// ---- the database, as the guard sees it ----

type pgGuardAdapter struct {
	s         *takeoverSvc
	key       string
	container string
	standby   string
}

func (p *pgGuardAdapter) psql(timeout time.Duration, stmts ...string) (string, error) {
	ctx, cancel := context.WithTimeout(p.s.a.runCtx, timeout)
	defer cancel()
	return p.s.a.runtime.psqlLocal(ctx, p.container, stmts...)
}

func pgQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// Observe reads, in a new session, whether commits wait for a standby, how far the database's own
// log is, and how the standby follows.
func (p *pgGuardAdapter) Observe() (takeover.Observation, error) {
	out, err := p.psql(5*time.Second, `SELECT (current_setting('synchronous_standby_names') <> '')::text || '|' ||
		coalesce((SELECT (state = 'streaming')::text || '|' || coalesce((flush_lsn - '0/0'::pg_lsn)::bigint, 0)
			FROM pg_stat_replication WHERE application_name = `+pgQuote(p.standby)+` ORDER BY state = 'streaming' DESC LIMIT 1), 'false|0') || '|' ||
		CASE WHEN pg_is_in_recovery() THEN 0 ELSE (pg_current_wal_flush_lsn() - '0/0'::pg_lsn)::bigint END`)
	if err != nil {
		return takeover.Observation{}, err
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) != 4 {
		return takeover.Observation{}, fmt.Errorf("unexpected answer %q", out)
	}
	flushed, err := strconv.ParseUint(f[2], 10, 64)
	if err != nil {
		return takeover.Observation{}, err
	}
	written, err := strconv.ParseUint(f[3], 10, 64)
	if err != nil {
		return takeover.Observation{}, err
	}
	return takeover.Observation{WaitsForStandby: f[0] == "true", Written: written, Standby: takeover.Standby{Streaming: f[1] == "true", Flushed: flushed}}, nil
}

func (p *pgGuardAdapter) StopWaiting() error {
	_, err := p.psql(10*time.Second, `ALTER SYSTEM RESET synchronous_standby_names`, `SELECT pg_reload_conf()`)
	if err == nil {
		p.s.log.Warn("takeover: the standby does not follow; commits no longer wait for it", "key", p.key)
	}
	return err
}

// WaitAgain turns waiting on, then takes the mark only once the setting is in force for every
// commit: a commit waits for a standby once the checkpointer has read the setting, not when the
// reload returns (ADR 0033, section 5c).
func (p *pgGuardAdapter) WaitAgain() (uint64, error) {
	if _, err := p.psql(10*time.Second, `ALTER SYSTEM SET synchronous_standby_names = `+pgQuote(p.standby), `SELECT pg_reload_conf()`); err != nil {
		return 0, err
	}
	mark, err := p.Mark()
	if err == nil {
		p.s.log.Info("takeover: commits wait for the standby again", "key", p.key, "mark", mark)
	}
	return mark, err
}

// Mark waits until a new session sees waiting turned on (the postmaster reloaded and signalled
// every process), runs CHECKPOINT (the checkpointer starts it only after handling the reload, and
// with it the setting that makes commits wait), and returns the WAL position after it.
func (p *pgGuardAdapter) Mark() (uint64, error) {
	deadline := time.Now().Add(15 * time.Second)
	for {
		out, err := p.psql(5*time.Second, `SHOW synchronous_standby_names`)
		if err != nil {
			return 0, err
		}
		if strings.TrimSpace(out) != "" {
			break
		}
		if time.Now().After(deadline) {
			return 0, errors.New("waiting for the standby is not in force")
		}
		time.Sleep(200 * time.Millisecond)
	}
	out, err := p.psql(10*time.Minute, `CHECKPOINT`, `SELECT (pg_current_wal_lsn() - '0/0'::pg_lsn)::bigint`)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(out), 10, 64)
}

// Stop fences the database: recorded first, so that nothing starts it again, then stopped.
func (p *pgGuardAdapter) Stop() {
	if err := p.s.setFenced(p.key, true); err != nil {
		p.s.log.Error("takeover: record the fence", "key", p.key, "err", err)
	}
	ctx, cancel := context.WithTimeout(p.s.a.runCtx, 60*time.Second)
	defer cancel()
	timeout := 30
	if _, err := p.s.a.docker.ContainerStop(ctx, p.container, client.ContainerStopOptions{Timeout: &timeout}); err != nil {
		p.s.log.Error("takeover: stop the database", "key", p.key, "err", err)
		return
	}
	p.s.log.Warn("takeover: stopped the database: another server is its primary, or no majority answers", "key", p.key)
}

// agentContainer is the agent's own container: the system container named like the agent.
func (r *Runtime) agentContainer() string {
	for _, sc := range r.systemContainers {
		if strings.Contains(sc, "agent") {
			return sc
		}
	}
	if h, err := os.Hostname(); err == nil {
		return h
	}
	return "servera-agent"
}
