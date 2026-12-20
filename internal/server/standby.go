package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/takeover"
)

// A standby for a Postgres database (ADR 0032): a service of its own on another node, which takes a
// base backup of the database and then follows it by streaming replication.

const (
	standbySlot    = "servera_standby"
	replicatorRole = "servera_replicator"
	// standbyWALCap bounds the WAL the database keeps for a standby that falls behind or is gone, so
	// a standby can never fill the database's disk; beyond it the standby needs a new copy.
	standbyWALCap = "10GB"
	// standbyPasswordVar holds the replication password in the standby's variables.
	standbyPasswordVar = "SERVERA_REPLICATION_PASSWORD"
	standbyPrimaryVar  = "SERVERA_PRIMARY_HOST"
)

// standbyPrepare is the start of a standby's command. On a volume without data it waits until the
// database answers, copies it with pg_basebackup into a directory beside the data directory, writes
// how to follow it, and only then moves the copy into place, so a copy cut short is never taken for
// data. On a volume with data it refuses to start unless the data is a standby's, so it can never
// start as a second primary. Then, on every start, it sets the settings a standby must have at
// least as high as its database (hotStandbySettings). The database's own start command follows it.
func standbyPrepare(floors map[string]int) string {
	host := `"$` + standbyPrimaryVar + `"`
	return `set -e; ` +
		`if [ ! -s "$PGDATA/PG_VERSION" ]; then ` +
		`echo "Copying the database from $` + standbyPrimaryVar + `"; ` +
		`n=0; until pg_isready -q -h ` + host + ` -p 5432; do n=$((n+1)); ` +
		`if [ $n -ge 120 ]; then echo "the database did not answer for 10 minutes" >&2; exit 1; fi; sleep 5; done; ` +
		`tmp="$PGDATA.copying"; rm -rf "$tmp"; mkdir -p "$tmp" && chown postgres:postgres "$(dirname "$PGDATA")" "$tmp" && chmod 700 "$tmp"; ` +
		`PGPASSWORD="$` + standbyPasswordVar + `" gosu postgres pg_basebackup -h ` + host + ` -p 5432 -U ` + replicatorRole +
		` -D "$tmp" -X stream -S ` + standbySlot + ` -c fast --progress --verbose; ` +
		`printf "%s\n" "primary_conninfo = 'host=$` + standbyPrimaryVar + ` port=5432 user=` + replicatorRole +
		` password=$` + standbyPasswordVar + ` application_name=` + standbySlot + `'" "primary_slot_name = '` + standbySlot + `'" ` +
		`>> "$tmp/postgresql.auto.conf"; ` +
		`gosu postgres touch "$tmp/standby.signal"; ` +
		`rm -rf "$PGDATA"; mv "$tmp" "$PGDATA"; echo "Copied; following the database"; ` +
		`fi; ` +
		`if [ ! -f "$PGDATA/standby.signal" ]; then echo "This volume holds a primary's data, not a standby's: refusing to start a second primary." >&2; exit 1; fi; ` +
		hotStandbyScript(floors)
}

// hotStandbySettings are the settings PostgreSQL requires a standby to have at least as high as its
// primary: a standby below its primary pauses replay, and does not start again until they are
// raised. The second name is pg_controldata's.
var hotStandbySettings = [][2]string{
	{"max_connections", "max_connections"},
	{"max_worker_processes", "max_worker_processes"},
	{"max_wal_senders", "max_wal_senders"},
	{"max_prepared_transactions", "max_prepared_xacts"},
	{"max_locks_per_transaction", "max_locks_per_xact"},
}

// hotStandbyFlag is one of those settings in a start command.
var hotStandbyFlag = regexp.MustCompile(`\s+(?:-c\s+'?|--)(max_connections|max_worker_processes|max_wal_senders|max_prepared_transactions|max_locks_per_transaction)=(\d+)'?`)

// hotStandbyScript sets each of hotStandbySettings in the standby's postgresql.auto.conf to the
// highest of: the database's start command (floors), the database's values as the data directory
// last recorded them (pg_controldata), and the database's values now (asked over the replication
// connection, when it answers). Higher than the database is harmless; lower would stop the
// standby. Settings the database changes with ALTER SYSTEM and a restart are seen at the standby's
// next start; the control plane restarts a standby that paused for them (standbyWatch).
func hotStandbyScript(floors map[string]int) string {
	names := make([]string, len(hotStandbySettings))
	shows := ""
	for i, hs := range hotStandbySettings {
		names[i] = hs[0]
		shows += ` -c "SHOW ` + hs[0] + `"`
	}
	sb := strings.Builder{}
	sb.WriteString(`ctl=$(pg_controldata "$PGDATA" 2>/dev/null || true); `)
	sb.WriteString(`prim=$(PGPASSWORD="$` + standbyPasswordVar + `" PGCONNECT_TIMEOUT=5 psql "host=$` + standbyPrimaryVar +
		` port=5432 user=` + replicatorRole + ` replication=true" -XAt` + shows + ` 2>/dev/null || true); `)
	sb.WriteString(`conf="$PGDATA/postgresql.auto.conf"; ` +
		`grep -Ev '^[[:space:]]*(` + strings.Join(names, "|") + `)[[:space:]]*=' "$conf" > "$conf.servera" 2>/dev/null || true; hs=""; `)
	for i, hs := range hotStandbySettings {
		sb.WriteString(fmt.Sprintf(`v=%d; c=$(printf '%%s\n' "$ctl" | sed -n 's/^%s setting: *//p'); p=$(printf '%%s\n' "$prim" | sed -n '%dp'); `+
			`for x in $c $p; do case $x in ''|*[!0-9]*) ;; *) if [ "$x" -gt "$v" ]; then v=$x; fi ;; esac; done; `+
			`if [ "$v" -gt 0 ]; then printf "%s = '%%s'\n" "$v" >> "$conf.servera"; hs="$hs %s=$v"; fi; `,
			floors[hs[0]], hs[1], i+1, hs[0], hs[0]))
	}
	sb.WriteString(`chown postgres:postgres "$conf.servera"; chmod 600 "$conf.servera"; mv "$conf.servera" "$conf"; ` +
		`echo "Standby settings, at least the database's:$hs"; `)
	return sb.String()
}

// standbyConfigOf is the configuration a standby runs, from its database's: the same image, start
// command and extensions, behind standbyPrepare. The settings of hotStandbySettings in the
// database's command become the standby's floors. The standby archives the WAL it receives
// (archive_mode=always) into its own archive, which holds what the database has not shipped
// off-site yet: after a takeover it ships that, so point-in-time recovery to times before the
// takeover has no gap (ADR 0032). It has no backups or drills of its own and runs one replica.
func standbyConfigOf(db model.ServiceConfig) model.ServiceConfig {
	cfg := db
	cmd := startManaged.ReplaceAllString(db.Deploy.StartCommand, "")
	floors := map[string]int{}
	for _, m := range hotStandbyFlag.FindAllStringSubmatch(cmd, -1) {
		n, _ := strconv.Atoi(m[2])
		floors[m[1]] = max(floors[m[1]], n)
	}
	cmd = hotStandbyFlag.ReplaceAllString(cmd, "")
	cmd = strings.Replace(cmd, "-c archive_mode=on", "-c archive_mode=always", 1)
	cfg.Deploy.StartCommand = standbyPrepare(floors) + cmd
	cfg.Deploy.HealthcheckTimeout = 6 * 3600 // the first copy of a large database takes a while
	cfg.Deploy.Replicas = 1
	cfg.Backup = model.BackupConfig{DrillIntervalDays: -1, RetentionDays: db.Backup.RetentionDays, PITR: db.Backup.PITR, PITRDays: db.Backup.PITRDays}
	return cfg
}

// StandbyStatus is what the database page shows under High availability.
type StandbyStatus struct {
	// Standby is the standby service, when there is one.
	Standby *Service `json:"standby,omitempty"`
	Node    string   `json:"node,omitempty"`
	// State: none, copying (base backup), streaming, catching-up, disconnected, needs-copy (the
	// database no longer has the WAL it needs).
	State string `json:"state"`
	// Sync: "sync" when no committed transaction can be lost on failover, else "async".
	Sync        string  `json:"sync,omitempty" enum:"sync,async"`
	LagBytes    int64   `json:"lagBytes"`
	LagSeconds  float64 `json:"lagSeconds"`
	PrimaryNode string  `json:"primaryNode,omitempty"`
	// CanAdd says whether a standby can be added now; Reason says why not.
	CanAdd bool   `json:"canAdd"`
	Reason string `json:"reason,omitempty"`
	// PrimaryLost: the database's server has been disconnected long enough that its standby may be
	// promoted.
	PrimaryLost bool `json:"primaryLost"`
	// Previous are the data volumes a failover left on lost servers, kept until removed by hand.
	Previous []PreviousData `json:"previous" nullable:"false"`
	// Takeover is automatic takeover (ADR 0033).
	Takeover *TakeoverView `json:"takeover"`
}

// PreviousData is a volume a failover detached from the database (ADR 0032).
type PreviousData struct {
	Name   string `json:"name"`
	Node   string `json:"node"`
	Docker string `json:"docker"` // the Docker volume to remove by hand once it is not needed
}

// standbyTarget loads a Postgres database and its running deployment for HA.
func (s *Server) standbyTarget(r *http.Request, min string) (*dbTarget, error) {
	sv, env, err := s.serviceCtx(r, min, true)
	if err != nil {
		return nil, err
	}
	if sv.Kind != "database" || engineOf(sv.Template) != "postgres" {
		return nil, validationError{errors.New("high availability is for Postgres databases")}
	}
	if sv.StandbyOf != nil {
		return nil, validationError{errors.New("this is a standby; its database has the high availability settings")}
	}
	t := &dbTarget{sv: sv, env: *env, engine: "postgres"}
	if dep, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID); err == nil {
		t.dep = dep
	}
	return t, nil
}

// GET /services/{id}/standby: the database's standby and how it follows.
func (s *Server) getStandby(w http.ResponseWriter, r *http.Request) {
	t, err := s.standbyTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.standbyStatus(r.Context(), t))
}

func (s *Server) standbyStatus(ctx context.Context, t *dbTarget) StandbyStatus {
	st := StandbyStatus{State: "none", Previous: s.previousData(ctx, t)}
	if t.dep.NodeID != nil {
		if n, err := s.store.GetNode(ctx, *t.dep.NodeID); err == nil {
			st.PrimaryNode = n.Name
		}
		st.PrimaryLost = s.hub.OfflineFor(*t.dep.NodeID) >= promoteSafeAfter
	}
	sb, err := s.store.StandbyOf(ctx, t.sv.ID, t.env.ID)
	st.Takeover = s.takeoverView(ctx, t, err == nil)
	if err != nil {
		st.CanAdd, st.Reason = s.canAddStandby(ctx, t)
		return st
	}
	st.Standby = &sb
	sdep, serr := s.store.ActiveDeployment(ctx, sb.ID, t.env.ID)
	if serr == nil && sdep.NodeID != nil {
		if n, err := s.store.GetNode(ctx, *sdep.NodeID); err == nil {
			st.Node = n.Name
		}
	}
	if t.dep.Status != StatusActive || t.dep.NodeID == nil {
		st.State = "disconnected"
		return st
	}
	out, _, err := s.pgRun(ctx, t, `\pset format unaligned
\pset tuples_only on
\pset fieldsep '|'
SELECT coalesce((SELECT state || '|' || sync_state || '|' || coalesce(pg_wal_lsn_diff(pg_current_wal_lsn(), replay_lsn), 0)::bigint || '|' ||
	coalesce(extract(epoch FROM replay_lag), 0) FROM pg_stat_replication WHERE application_name = `+pgLit(standbySlot)+` LIMIT 1), '') || '#' ||
	coalesce((SELECT wal_status FROM pg_replication_slots WHERE slot_name = `+pgLit(standbySlot)+`), '');
`, 10*time.Second)
	if err != nil {
		st.State = "disconnected"
		return st
	}
	repl, slot, _ := strings.Cut(strings.TrimSpace(out), "#")
	switch {
	case slot == "lost":
		st.State = "needs-copy"
	case repl == "":
		st.State = "disconnected"
		if serr != nil || sdep.Status != StatusActive {
			st.State = "copying"
		}
	default:
		f := strings.Split(repl, "|")
		if len(f) == 4 {
			st.State = map[string]string{"streaming": "streaming", "catchup": "catching-up", "startup": "copying", "backup": "copying"}[f[0]]
			if st.State == "" {
				st.State = f[0]
			}
			st.Sync = "async"
			if f[1] == "sync" || f[1] == "quorum" {
				st.Sync = "sync"
			}
			st.LagBytes, _ = strconv.ParseInt(f[2], 10, 64)
			st.LagSeconds, _ = strconv.ParseFloat(f[3], 64)
		}
	}
	return st
}

// canAddStandby says whether a standby can be added: the database runs, on a node whose agent
// supervises databases, and another such node can take the standby.
func (s *Server) canAddStandby(ctx context.Context, t *dbTarget) (bool, string) {
	if t.dep.Status != StatusActive || t.dep.NodeID == nil {
		return false, "the database must be running"
	}
	if !s.hub.hasFeature(*t.dep.NodeID, protocol.FeatureSupervised) {
		return false, "the database's server runs an older agent: upgrade it first"
	}
	if _, err := s.standbyNode(ctx, *t.dep.NodeID, uuid.Nil); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// standbyNode picks where a standby runs: want when given, else the least loaded other node. It
// must be online, take work, be on the mesh and supervise databases.
func (s *Server) standbyNode(ctx context.Context, primary, want uuid.UUID) (uuid.UUID, error) {
	ok := func(id uuid.UUID) bool {
		if id == primary || !s.hub.Online(id) || !s.hub.hasFeature(id, protocol.FeatureSupervised) {
			return false
		}
		n, err := s.store.GetNode(ctx, id)
		return err == nil && n.takesWork() && n.MeshIndex != nil
	}
	if want != uuid.Nil {
		if !ok(want) {
			return uuid.Nil, errors.New("that server cannot take the standby: it must be another online server with a public address that takes work, with an up-to-date agent")
		}
		return want, nil
	}
	var candidates []uuid.UUID
	for _, id := range s.hub.OnlineNodes() {
		if ok(id) {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return uuid.Nil, errors.New("a standby needs a second server: add one under Servers")
	}
	return s.leastLoaded(candidates), nil
}

type addStandbyRequest struct {
	serviceEnvParams
	NodeID uuid.UUID `json:"nodeId,omitempty" description:"When omitted, Servera selects a server for the standby."`
}

// POST /services/{id}/standby {nodeId?}: add a standby (installation owner).
func (s *Server) addStandby(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	t, err := s.standbyTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in addStandbyRequest
	if r.ContentLength > 0 {
		if err := decode(r, &in); err != nil {
			s.fail(w, err)
			return
		}
	}
	if _, err := s.store.StandbyOf(r.Context(), t.sv.ID, t.env.ID); err == nil {
		writeError(w, http.StatusConflict, "this database already has a standby")
		return
	}
	if ok, why := s.canAddStandby(r.Context(), t); !ok {
		writeError(w, http.StatusConflict, why)
		return
	}
	node, err := s.standbyNode(r.Context(), *t.dep.NodeID, in.NodeID)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	sb, err := s.createStandby(r.Context(), t, node)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.standby.add", "service", &t.sv.ID, map[string]string{"standby": sb.Name, "node": node.String()})
	writeJSON(w, http.StatusCreated, s.standbyStatus(r.Context(), t))
}

// createStandby prepares the database for replication and creates and deploys the standby.
func (s *Server) createStandby(ctx context.Context, t *dbTarget, node uuid.UUID) (Service, error) {
	pw := password(32)
	// 1. The database: a replication role, a line in pg_hba.conf, a capped slot. Nothing restarts.
	if _, _, err := s.pgRun(ctx, t, `DO $$BEGIN
	IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = `+pgLit(replicatorRole)+`) THEN
		ALTER ROLE `+replicatorRole+` WITH REPLICATION LOGIN PASSWORD `+pgLit(pw)+`;
	ELSE
		CREATE ROLE `+replicatorRole+` WITH REPLICATION LOGIN PASSWORD `+pgLit(pw)+`;
	END IF;
END$$;
ALTER SYSTEM SET max_slot_wal_keep_size = `+pgLit(standbyWALCap)+`;
-- A standby that is gone is noticed in 10 seconds, not 60: commits wait for it at most that long
-- before the agent stops waiting (ADR 0032).
ALTER SYSTEM SET wal_sender_timeout = '10s';
SELECT pg_create_physical_replication_slot(`+pgLit(standbySlot)+`)
	WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = `+pgLit(standbySlot)+`);
`, time.Minute); err != nil {
		return Service{}, fmt.Errorf("prepare the database: %w", err)
	}
	hba := `f=$(psql -U "$POSTGRES_USER" -d postgres -Atc 'SHOW hba_file') && ` +
		`(grep -q '^host replication ` + replicatorRole + ` ' "$f" || printf '\nhost replication ` + replicatorRole + ` all scram-sha-256\n' >> "$f") && ` +
		`psql -U "$POSTGRES_USER" -d postgres -Atc 'SELECT pg_reload_conf()' >/dev/null`
	res, err := s.dbExec(ctx, t, []string{"sh", "-c", hba}, nil, "", time.Minute)
	if err != nil {
		return Service{}, fmt.Errorf("allow replication: %w", err)
	}
	if res.ExitCode != 0 {
		return Service{}, fmt.Errorf("allow replication: %s", strings.TrimSpace(res.Stderr))
	}

	// 2. The standby service: the database's settings and exact image, its own volume on node,
	// in this environment only.
	// What the database runs, not settings it has not deployed yet: the standby follows its
	// deployments (standbyFollow).
	cfg := standbyConfigOf(t.dep.Config)
	sb, err := s.store.CreateService(ctx, NewService{
		ProjectID: t.sv.ProjectID, Name: t.sv.Name + "-standby", Kind: "database", Template: t.sv.Template, Icon: t.sv.Icon,
		CanvasX: t.sv.CanvasX + 320, CanvasY: t.sv.CanvasY, Config: cfg, VolumeMount: volumeMountOf(ctx, s, t),
		// The database's credentials by reference: the browser, health checks and backups of the
		// copy use them, and a password rotated on the database follows.
		Variables: map[string]string{standbyPasswordVar: pw, standbyPrimaryVar: t.sv.Slug + ".servera.internal",
			"POSTGRES_USER": "${{" + t.sv.Slug + ".POSTGRES_USER}}", "POSTGRES_PASSWORD": "${{" + t.sv.Slug + ".POSTGRES_PASSWORD}}",
			"POSTGRES_DB": "${{" + t.sv.Slug + ".POSTGRES_DB}}"},
		StandbyOf: &t.sv.ID,
	})
	if err != nil {
		return Service{}, err
	}
	envs, _ := s.store.ListEnvironments(ctx, t.sv.ProjectID)
	for _, e := range envs {
		if e.ID != t.env.ID {
			if err := s.store.RemoveInstance(ctx, sb.ID, e.ID); err != nil {
				return sb, err
			}
		}
	}
	if err := s.store.SetInstanceNode(ctx, sb.ID, t.env.ID, node); err != nil {
		return sb, err
	}
	// 3. Its first deployment runs the database's image by digest, not the newest of the tag.
	name, digest := splitImage(t.dep.Image)
	d := Deployment{ServiceID: sb.ID, EnvironmentID: t.env.ID, Trigger: "create", Config: cfg,
		Source: DeploymentSource{Image: name, Digest: digest}, NodeID: &node}
	if err := s.store.CreateDeployment(ctx, &d); err != nil {
		return sb, err
	}
	if eff := effectiveConfig(sb, cfg); eff.Deploy.StartCommand != cfg.Deploy.StartCommand {
		if err := s.store.SetDeploymentConfig(ctx, d.ID, eff); err != nil {
			return sb, err
		}
	}
	s.deployer.kick()
	s.hub.PushAll(ctx) // the database becomes supervised (ADR 0032)
	return sb, nil
}

// volumeMountOf is where the database's volume is mounted.
func volumeMountOf(ctx context.Context, s *Server, t *dbTarget) string {
	if vols, err := s.store.ServiceVolumes(ctx, t.sv.ID, t.env.ID); err == nil && len(vols) > 0 {
		return vols[0].MountPath
	}
	if tpl, ok := templateByKey(t.sv.Template); ok {
		return tpl.MountPath
	}
	return "/var/lib/postgresql"
}

// DELETE /services/{id}/standby: remove the standby; the database stops keeping WAL for it.
func (s *Server) removeStandby(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	t, err := s.standbyTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	sb, err := s.store.StandbyOf(r.Context(), t.sv.ID, t.env.ID)
	if err != nil {
		writeError(w, http.StatusNotFound, "this database has no standby")
		return
	}
	if err := s.dropStandby(r.Context(), t, sb); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.standby.remove", "service", &t.sv.ID, map[string]string{"standby": sb.Name})
	writeJSON(w, http.StatusOK, s.standbyStatus(r.Context(), t))
}

// dropStandby deletes the standby service (its container and volume) and, when the database runs,
// its replication slot, so the database stops keeping WAL for it.
func (s *Server) dropStandby(ctx context.Context, t *dbTarget, sb Service) error {
	// Without a standby there is nothing to take over: automatic takeover goes off first, and the
	// database's waiting goes back to ADR 0032's sync guard.
	if r, err := s.store.ActiveTakeover(ctx, t.sv.ID, t.env.ID); err == nil {
		if !s.waitTakeover(ctx, r.ID) {
			return errors.New("a takeover of this database is under way")
		}
		err := s.disableTakeover(ctx, r)
		s.releaseTakeover(r.ID)
		if err != nil {
			return err
		}
	}
	if err := s.deleteServiceNow(ctx, sb, t.env.ID); err != nil {
		return err
	}
	s.hub.PushAll(ctx)
	if t.dep.Status != StatusActive || t.dep.NodeID == nil {
		return nil
	}
	// The slot is dropped once the standby has stopped using it.
	deadline := time.Now().Add(2 * time.Minute)
	for {
		_, _, err := s.pgRun(ctx, t, `ALTER SYSTEM RESET synchronous_standby_names;
SELECT pg_reload_conf();
SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots
	WHERE slot_name = `+pgLit(standbySlot)+` AND NOT active;
ALTER SYSTEM RESET max_slot_wal_keep_size;
ALTER SYSTEM RESET wal_sender_timeout;
SELECT pg_reload_conf();
`, 30*time.Second)
		if err == nil {
			out, _, _ := s.pgRun(ctx, t, `\pset tuples_only on
SELECT count(*) FROM pg_replication_slots WHERE slot_name = `+pgLit(standbySlot)+`;
`, 10*time.Second)
			if strings.TrimSpace(out) == "0" {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errors.New("the standby was removed, but its replication slot is still in use; it is dropped when the database restarts")
		}
		time.Sleep(3 * time.Second)
	}
}

// deleteServiceNow deletes a service (a standby) without the final backup a database gets.
func (s *Server) deleteServiceNow(ctx context.Context, sv Service, _ uuid.UUID) error {
	return s.store.SoftDeleteService(ctx, sv.ID)
}

// promoteSafeAfter is how long the database's server must have been disconnected before its standby
// may be promoted: longer than an agent restart, so a reconnecting server is never mistaken for a
// lost one.
const promoteSafeAfter = 30 * time.Second

type promoteStandbyRequest struct {
	serviceEnvParams
	ConfirmName string `json:"confirmName" description:"The database's name, to confirm promotion."`
}

type promoteStandbyResponse struct {
	Node           string    `json:"node"`
	Replayed       string    `json:"replayed"`
	PreviousVolume string    `json:"previousVolume"`
	Deployment     uuid.UUID `json:"deployment"`
}

// POST /services/{id}/standby/promote {confirmName}: the database's server is lost; its standby
// becomes the database (installation owner). The person confirms that the server is really off.
func (s *Server) promoteStandby(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	t, err := s.standbyTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in promoteStandbyRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.ConfirmName != t.sv.Name {
		writeError(w, http.StatusUnprocessableEntity, "type the database's name to confirm")
		return
	}
	res, err := s.failoverToStandby(r.Context(), t)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.standby.promote", "service", &t.sv.ID, res)
	writeJSON(w, http.StatusOK, res)
}

// failoverToStandby promotes the standby and hands its volume to the database, which then runs on the
// standby's server with its usual settings, name and address. The lost server's volume is kept as the
// database's previous data. It refuses while the database's server is connected: two primaries must
// never take writes. With automatic takeover on, it goes through the register (ADR 0033): refused
// while the database may commit without its standby, and promoted through the standby's gate.
func (s *Server) failoverToStandby(ctx context.Context, t *dbTarget) (*promoteStandbyResponse, error) {
	sb, err := s.store.StandbyOf(ctx, t.sv.ID, t.env.ID)
	if err != nil {
		return nil, errors.New("this database has no standby")
	}
	prev, err := s.store.ActiveDeployment(ctx, t.sv.ID, t.env.ID)
	if err != nil || prev.NodeID == nil {
		return nil, errors.New("the database has no deployment to take over from")
	}
	lost := *prev.NodeID
	if off := s.hub.OfflineFor(lost); off < promoteSafeAfter {
		return nil, errors.New("the database's server is connected: promoting now would make two primaries. Promotion is for a server that is lost")
	}
	sdep, err := s.store.ActiveDeployment(ctx, sb.ID, t.env.ID)
	if err != nil || sdep.NodeID == nil || sdep.Status != StatusActive || !s.hub.Online(*sdep.NodeID) {
		return nil, errors.New("the standby is not running")
	}
	t.dep = prev
	if r, err := s.store.ActiveTakeover(ctx, t.sv.ID, t.env.ID); err == nil {
		if !s.waitTakeover(ctx, r.ID) {
			return nil, errors.New("a takeover of this database is under way")
		}
		defer s.releaseTakeover(r.ID)
		res, err := s.takeoverClient(r).Do(ctx, takeover.TakeOver(lost.String(), sdep.NodeID.String()))
		if err != nil {
			return nil, fmt.Errorf("the voters did not answer: %w", err)
		}
		if res.Value.Primary != sdep.NodeID.String() {
			return nil, errors.New("the database was allowed to commit without its standby when it was lost: the standby may lack its last writes, and is not promoted. Turn automatic takeover off to promote it anyway")
		}
		_ = s.store.RecordTakeoverRead(ctx, r.ID, res.Value)
		return s.finishTakeover(ctx, r, t, res.Value, "failover")
	}
	st := &dbTarget{sv: sb, env: t.env, dep: sdep, engine: "postgres"}
	if _, _, err := s.pgRun(ctx, st, `SELECT pg_promote(true, 60);
`, 2*time.Minute); err != nil {
		return nil, fmt.Errorf("promote the standby: %w", err)
	}
	return s.completeTakeover(ctx, t, sb, st, "failover")
}

// completeTakeover follows the promotion of the standby st (ADR 0032): it forgets the primary it
// followed, hands its volume to the database t, whose old deployment and volume stay with the lost
// server, and runs the database on the standby's server, unchanged.
func (s *Server) completeTakeover(ctx context.Context, t *dbTarget, sb Service, st *dbTarget, trigger string) (*promoteStandbyResponse, error) {
	prev := t.dep
	target := *st.dep.NodeID
	// 1. What the standby has: the last write it received and replayed.
	info, _, _ := s.pgRun(ctx, st, `\pset tuples_only on
SELECT coalesce(pg_last_wal_replay_lsn()::text, '') || ' ' || coalesce(pg_last_xact_replay_timestamp()::text, '');
`, 10*time.Second)

	// 2. Forget the primary it followed. Commits must not wait for a standby it does not have (the
	// copy may carry the old primary's synchronous_standby_names).
	if _, _, err := s.pgRun(ctx, st, `ALTER SYSTEM RESET primary_conninfo;
ALTER SYSTEM RESET primary_slot_name;
ALTER SYSTEM RESET synchronous_standby_names;
ALTER SYSTEM RESET max_slot_wal_keep_size;
ALTER SYSTEM RESET wal_sender_timeout;
SELECT pg_reload_conf();
`, 2*time.Minute); err != nil {
		return nil, fmt.Errorf("reset the promoted standby: %w", err)
	}
	if out, _, err := s.pgRun(ctx, st, `\pset tuples_only on
SELECT pg_is_in_recovery();
`, 10*time.Second); err != nil || strings.TrimSpace(out) != "f" {
		return nil, errors.New("the standby did not become a primary; nothing else was changed")
	}

	// 3. The handover: the database's old deployment and volume stay with the lost server, its new
	// volume is the standby's, on the standby's server.
	previous, err := s.store.HandOverStandby(ctx, t.sv, sb, t.env.ID, target, prev.ID)
	if err != nil {
		return nil, fmt.Errorf("hand the standby's data to the database: %w", err)
	}
	// Only the latest previous data stays on each server (ADR 0076); the hourly clean-up retries.
	if n, err := s.store.SupersedePreviousData(ctx); err != nil {
		s.log.Warn("takeover: delete older previous data", "err", err)
	} else if n > 0 {
		s.log.Info("takeover: older previous data deleted", "copies", n)
	}
	// 4. The database runs on its new server, unchanged: same image, settings, name and address.
	d, err := s.runElsewhere(ctx, prev, target, nil, trigger)
	if err != nil {
		return nil, err
	}
	s.deployer.logf(d.ID, "build", "Failover: the standby on this server was promoted (it had replayed up to %s); the database's previous data stays on the lost server as %s",
		strings.TrimSpace(info), previous)
	s.hub.PushAll(ctx)
	go s.baseBackupAfterFailover(context.Background(), d.ID, t.sv.ID, t.env.ID)
	name := target.String()
	if n, err := s.store.GetNode(ctx, target); err == nil {
		name = n.Name
	}
	return &promoteStandbyResponse{
		Node: name, Replayed: strings.TrimSpace(info), PreviousVolume: previous, Deployment: d.ID,
	}, nil
}

// failoverBaseWait is how long the database may take to run on its new server before the base
// backup after a failover is given up (the daily one takes over).
const failoverBaseWait = 30 * time.Minute

// baseBackupAfterFailover takes a base backup as soon as the promoted database runs. Point-in-time
// recovery starts from a base backup and the WAL archived after it: the last base backup and the
// archive were on the lost server, and the new server archives only from the promotion on. Without
// this, recovery to a time after the failover would wait for the next daily base backup.
func (s *Server) baseBackupAfterFailover(ctx context.Context, depID, serviceID, envID uuid.UUID) {
	deadline := time.Now().Add(failoverBaseWait)
	for {
		d, err := s.store.GetDeployment(ctx, depID)
		if err != nil {
			return
		}
		switch {
		case d.Status == StatusActive:
			b, err := s.runBackupKind(ctx, serviceID, envID, "base", "failover")
			if err != nil {
				s.deployer.logf(depID, "build", "The base backup after the failover failed (%v): point-in-time recovery reaches times after the failover from the next daily base backup", err)
				return
			}
			s.deployer.logf(depID, "build", "Took a base backup on this server (%s): point-in-time recovery reaches every time from now on", b.CreatedAt.UTC().Format(time.RFC3339))
			return
		case slices.Contains(endedStatuses(), d.Status):
			return
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(5 * time.Second)
	}
}

// previousData lists the volumes failovers of this database left behind.
func (s *Server) previousData(ctx context.Context, t *dbTarget) []PreviousData {
	out := []PreviousData{}
	rows, err := s.store.db.Query(ctx, `SELECT v.id, v.name, coalesce(n.name, '') FROM volumes v LEFT JOIN nodes n ON n.id = v.node_id
		WHERE v.service_id IS NULL AND v.environment_id = $1 AND v.deleted_at IS NULL AND v.name LIKE $2 ORDER BY v.created_at`,
		t.env.ID, t.sv.Slug+"-previous-%")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var p PreviousData
		if rows.Scan(&id, &p.Name, &p.Node) == nil {
			p.Docker = Volume{ID: id}.DockerName()
			out = append(out, p)
		}
	}
	return out
}
