package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/internal/ids"
	"github.com/tayfunerbilen/servera/internal/model"
	"github.com/tayfunerbilen/servera/internal/offsite"
	"github.com/tayfunerbilen/servera/internal/protocol"
)

// Durability: backups, off-site copies, WAL archiving and point-in-time recovery.
// See docs/adr/0007-data-durability.md and docs/guides/backups.md.

const (
	settingBackupTarget   = "backup_target"   // sealed offsite.Target JSON
	settingBackupIdentity = "backup_identity" // sealed age identity (recovery key)
	walArchiveDir         = "/var/lib/postgresql/wal-archive"
)

type sealedSetting struct {
	Sealed []byte `json:"sealed"`
}

func (s *Server) loadSealed(ctx context.Context, key string, v any) (bool, error) {
	var ss sealedSetting
	if err := s.store.GetSetting(ctx, key, &ss); err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	raw, err := s.store.box.Open(ss.Sealed, []byte(key))
	if err != nil {
		return false, fmt.Errorf("decrypt setting %s: %w", key, err)
	}
	return true, json.Unmarshal(raw, v)
}

func (s *Server) saveSealed(ctx context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.store.SetSetting(ctx, key, sealedSetting{Sealed: s.store.box.Seal(raw, []byte(key))})
}

// backupTarget returns the configured off-site target, or nil.
func (s *Server) backupTarget(ctx context.Context) (*offsite.Target, error) {
	var t offsite.Target
	ok, err := s.loadSealed(ctx, settingBackupTarget, &t)
	if err != nil || !ok {
		return nil, err
	}
	return &t, nil
}

// backupIdentity returns the age identity, creating the key pair on first use.
var identityMu sync.Mutex

func (s *Server) backupIdentity(ctx context.Context) (identity, recipient string, err error) {
	identityMu.Lock()
	defer identityMu.Unlock()
	var kp struct{ Identity, Recipient string }
	ok, err := s.loadSealed(ctx, settingBackupIdentity, &kp)
	if err != nil {
		return "", "", err
	}
	if ok {
		return kp.Identity, kp.Recipient, nil
	}
	kp.Identity, kp.Recipient, err = offsite.NewKeyPair()
	if err != nil {
		return "", "", err
	}
	if err := s.saveSealed(ctx, settingBackupIdentity, kp); err != nil {
		return "", "", err
	}
	return kp.Identity, kp.Recipient, nil
}

func offsiteKey(b Backup) string {
	return fmt.Sprintf("backups/%s/%s/%s.age", b.EnvironmentID, b.ServiceID, strings.TrimPrefix(b.Location[strings.LastIndex(b.Location, "/")+1:], "/"))
}

func walPrefix(serviceID, envID uuid.UUID) string {
	return fmt.Sprintf("wal/%s/%s", envID, serviceID)
}

// ---- backups -----------------------------------------------------------------------------

// runBackup takes a backup of a database service and records it. kind is "logical"
// (a portable dump) or "base" (a physical Postgres backup for point-in-time recovery).
// With an off-site target configured, an encrypted copy is uploaded right away.
func (s *Server) runBackup(ctx context.Context, serviceID, envID uuid.UUID, trigger string) (Backup, error) {
	return s.runBackupKind(ctx, serviceID, envID, "logical", trigger)
}

func (s *Server) runBackupKind(ctx context.Context, serviceID, envID uuid.UUID, kind, trigger string) (Backup, error) {
	sv, err := s.store.GetService(ctx, serviceID)
	if err != nil {
		return Backup{}, err
	}
	engine := engineOf(sv.Template)
	if engine == "" {
		// An app: its volume is what is backed up (ADR 0035).
		return s.runVolumeBackup(ctx, sv, envID, trigger)
	}
	if kind == "base" {
		if engine != "postgres" {
			return Backup{}, errors.New("base backups are available for Postgres")
		}
		engine = "postgres-base"
	}
	dep, err := s.store.ActiveDeployment(ctx, serviceID, envID)
	if err != nil || dep.NodeID == nil {
		return Backup{}, errors.New("the database is not running")
	}
	b, err := s.store.CreateBackup(ctx, serviceID, envID, kind, trigger)
	if err != nil {
		return b, err
	}
	_ = s.store.SetBackupRunning(ctx, b.ID, *dep.NodeID)
	env, err := s.store.DeploymentEnv(ctx, dep.ID)
	if err != nil {
		return b, err
	}
	ext := map[string]string{"postgres": "dump", "postgres-base": "base.tar.gz", "mysql": "sql.gz", "mongo": "archive.gz", "redis": "rdb"}[engine]
	// The full backup id makes the name unique; a time prefix alone is not (UUIDv7 prefixes are timestamps).
	target := fmt.Sprintf("%s/%s/%s-%s.%s", envID, serviceID, time.Now().UTC().Format("20060102T150405Z"), b.ID, ext)
	b.Location = target
	req := protocol.BackupRequest{BackupID: b.ID.String(), Engine: engine, Container: workloadName(sv.Slug, dep.ID, 0), Env: env, Target: target}
	if t, err := s.backupTarget(ctx); err == nil && t != nil {
		req.Offsite, req.OffsiteKey = t, offsiteKey(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	var res protocol.BackupResult
	if err := s.hub.RequestOK(ctx, *dep.NodeID, protocol.RequestBackup, req, nil, &res); err != nil {
		_ = s.store.FinishBackup(context.Background(), b.ID, "failed", err.Error(), "", "", 0)
		b.Status, b.StatusDetail = "failed", err.Error()
		s.emitBackupFailed(b, err.Error())
		return b, err
	}
	_ = s.store.FinishBackup(context.Background(), b.ID, "succeeded", "", res.Location, res.SHA256, res.SizeBytes)
	if res.BinlogFile != "" {
		// Where the dump stands in the binary log: replaying starts there (ADR 0036).
		_, _ = s.store.db.Exec(context.Background(), `UPDATE backups SET binlog_file=$2, binlog_pos=$3 WHERE id=$1`, b.ID, res.BinlogFile, res.BinlogPos)
	}
	if kind == "base" {
		// The cluster it belongs to: point-in-time recovery reads it with this image and this WAL.
		_ = s.store.SetBackupCluster(context.Background(), b.ID, dep.Image, pgDataOf(env), s.store.WALPrefix(context.Background(), serviceID, envID))
	}
	if req.Offsite != nil {
		status, detail := "uploaded", ""
		if res.OffsiteError != "" {
			status, detail = "failed", res.OffsiteError
			s.log.Warn("off-site copy failed, will retry", "backup", b.ID, "err", res.OffsiteError)
			s.emitBackupFailed(b, "the backup succeeded but its off-site copy failed (will retry): "+res.OffsiteError)
		}
		_ = s.store.SetBackupOffsite(context.Background(), b.ID, req.OffsiteKey, status, detail)
	}
	return s.store.GetBackup(context.Background(), b.ID)
}

// scheduledBackup runs a service's scheduled backups. Postgres gets a logical dump
// (portable) and, once a day whatever the schedule, a base backup (the starting point for
// point-in-time recovery, which covers the time in between: a base backup every hour would copy the
// whole cluster each hour for nothing).
func (s *Server) scheduledBackup(ctx context.Context, si ServiceInstance) {
	if _, err := s.runBackupKind(ctx, si.ServiceID, si.EnvironmentID, "logical", "schedule"); err != nil {
		s.log.Warn("scheduled backup failed", "service", si.ServiceID, "err", err)
	}
	var lastBase *time.Time
	_ = s.store.db.QueryRow(ctx, `SELECT max(created_at) FROM backups WHERE service_id=$1 AND environment_id=$2
		AND kind='base' AND trigger='schedule' AND status='succeeded'`, si.ServiceID, si.EnvironmentID).Scan(&lastBase)
	if lastBase != nil && time.Since(*lastBase) < 20*time.Hour {
		return
	}
	// Base backups serve point-in-time recovery only (ADR 0047).
	if sv, err := s.store.GetService(ctx, si.ServiceID); err == nil && engineOf(sv.Template) == "postgres" && pitrOn(sv, si.Config) {
		// (An app's scheduled backup above was its volume: runBackupKind sends it there.)
		if _, err := s.runBackupKind(ctx, si.ServiceID, si.EnvironmentID, "base", "schedule"); err != nil {
			s.log.Warn("scheduled base backup failed", "service", si.ServiceID, "err", err)
		}
	}
}

// offsiteRef returns where an off-site copy of b lives, with the key to decrypt it.
func (s *Server) offsiteRef(ctx context.Context, b Backup) *protocol.OffsiteRef {
	if b.OffsiteStatus != "uploaded" || b.OffsiteKey == "" {
		return nil
	}
	t, err := s.backupTarget(ctx)
	if err != nil || t == nil {
		return nil
	}
	identity, _, err := s.backupIdentity(ctx)
	if err != nil {
		return nil
	}
	return &protocol.OffsiteRef{Target: *t, Key: b.OffsiteKey, Identity: identity}
}

// restoreBackup takes a safety backup first, then restores the chosen one. The local
// file is used when present; otherwise the off-site copy is downloaded and verified.
func (s *Server) restoreBackup(ctx context.Context, b Backup) error {
	if b.Status == "succeeded" && b.Kind == "volume" {
		return s.restoreVolumeBackup(ctx, b)
	}
	if b.Status != "succeeded" || b.Kind != "logical" {
		return errors.New("only successful logical backups can be restored in place; use point-in-time recovery for base backups")
	}
	sv, err := s.store.GetService(ctx, b.ServiceID)
	if err != nil {
		return err
	}
	if _, err := s.runBackup(ctx, b.ServiceID, b.EnvironmentID, "pre-restore"); err != nil {
		return fmt.Errorf("safety backup before restore failed, restore aborted: %w", err)
	}
	dep, err := s.store.ActiveDeployment(ctx, b.ServiceID, b.EnvironmentID)
	if err != nil || dep.NodeID == nil {
		return errors.New("the database is not running")
	}
	env, err := s.store.DeploymentEnv(ctx, dep.ID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	return s.hub.RequestOK(ctx, *dep.NodeID, protocol.RequestRestore, protocol.RestoreRequest{
		BackupID: b.ID.String(), Engine: engineOf(sv.Template), Container: workloadName(sv.Slug, dep.ID, 0),
		Env: env, Location: b.Location, SHA256: b.SHA256, Offsite: s.offsiteRef(ctx, b),
	}, nil, nil)
}

// pruneBackups removes scheduled backups past their retention, locally and off-site.
// Manual, pre-delete and pre-restore backups are never pruned automatically.
func (s *Server) pruneBackups(ctx context.Context) {
	expired, err := s.store.ExpiredBackups(ctx)
	if err != nil {
		return
	}
	target, _ := s.backupTarget(ctx)
	for _, b := range expired {
		node := s.backupNode(ctx, b)
		if node == uuid.Nil {
			continue
		}
		req := protocol.DeleteBackupRequest{Location: b.Location}
		if target != nil && b.OffsiteKey != "" {
			req.Offsite, req.OffsiteKey = target, b.OffsiteKey
		}
		if err := s.hub.RequestOK(ctx, node, protocol.RequestDeleteBackup, req, nil, nil); err != nil {
			continue
		}
		_ = s.store.DeleteBackupRow(ctx, b.ID)
	}
	s.pruneBinlogs(ctx)
}

// backupNode is the node holding a backup's local file (older backups: the service's node).
func (s *Server) backupNode(ctx context.Context, b Backup) uuid.UUID {
	if b.NodeID != nil {
		return *b.NodeID
	}
	return s.anyNodeFor(ctx, b.ServiceID, b.EnvironmentID)
}

// anyNodeFor returns the node of a service's active deployment, else any online node.
func (s *Server) anyNodeFor(ctx context.Context, serviceID, envID uuid.UUID) uuid.UUID {
	if dep, err := s.store.ActiveDeployment(ctx, serviceID, envID); err == nil && dep.NodeID != nil && s.hub.Online(*dep.NodeID) {
		return *dep.NodeID
	}
	if on := s.hub.OnlineNodes(); len(on) > 0 {
		return on[0]
	}
	return uuid.Nil
}

// ---- periodic: off-site retries and WAL shipping ------------------------------------------

var durabilityRunning sync.Mutex

func (s *Server) durabilityTick(ctx context.Context) {
	if !durabilityRunning.TryLock() {
		return // the previous tick is still working
	}
	defer durabilityRunning.Unlock()
	target, err := s.backupTarget(ctx)
	if err != nil {
		s.log.Error("load backup target", "err", err)
	}
	if target != nil {
		s.retryOffsite(ctx, *target)
	}
	s.shipWAL(ctx, target)
	s.shipBinlogs(ctx, target)
}

func (s *Server) retryOffsite(ctx context.Context, target offsite.Target) {
	pending, err := s.store.PendingOffsite(ctx)
	if err != nil {
		return
	}
	for _, b := range pending {
		node := s.backupNode(ctx, b)
		if node == uuid.Nil || !s.hub.Online(node) {
			continue // the node holding the file is offline; retry later
		}
		key := b.OffsiteKey
		if key == "" {
			key = offsiteKey(b)
		}
		err := s.hub.RequestOK(ctx, node, protocol.RequestOffsiteUpload, protocol.OffsiteUploadRequest{Location: b.Location, Key: key, Target: target}, nil, nil)
		if err != nil {
			_ = s.store.SetBackupOffsite(ctx, b.ID, key, "failed", err.Error())
			continue
		}
		_ = s.store.SetBackupOffsite(ctx, b.ID, key, "uploaded", "")
	}
}

// walShippers is how many databases ship their WAL at the same time: one slow database (a large
// backlog, a slow link) must not hold back the others' recovery point.
const walShippers = 4

// shipWAL asks every node running a Postgres service to copy new WAL segments off-site
// and prune old ones.
func (s *Server) shipWAL(ctx context.Context, target *offsite.Target) {
	deps, err := s.store.DeploymentsByStatus(ctx, "active")
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, walShippers)
	for _, d := range deps {
		if d.NodeID == nil || !s.hub.Online(*d.NodeID) {
			continue
		}
		sv, err := s.store.GetService(ctx, d.ServiceID)
		if err != nil || engineOf(sv.Template) != "postgres" {
			continue
		}
		if sv.StandbyOf != nil {
			if strings.Contains(d.Config.Deploy.StartCommand, "archive_mode=always") {
				wg.Add(1)
				slots <- struct{}{}
				go func(d Deployment, sv Service) {
					defer func() { <-slots; wg.Done() }()
					s.pruneStandbyArchive(ctx, d, sv, target)
				}(d, sv)
			}
			continue
		}
		if !strings.Contains(d.Config.Deploy.StartCommand, "archive_mode=on") {
			// Point-in-time recovery turned off (ADR 0047): what it archived goes, once.
			if strings.Contains(d.Config.Deploy.StartCommand, startEntrypoint) {
				if ws, err := s.store.GetWALShipping(ctx, d.ServiceID, d.EnvironmentID); err == nil && (ws == nil || ws.ArchiveBytes == nil || *ws.ArchiveBytes > 0) {
					wg.Add(1)
					slots <- struct{}{}
					go func(d Deployment, sv Service) {
						defer func() { <-slots; wg.Done() }()
						s.clearWALArchive(ctx, d, sv)
					}(d, sv)
				}
			}
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func(d Deployment, sv Service) {
			defer func() { <-slots; wg.Done() }()
			// The recovery window decides what is kept (ADR 0047); an agent from before it prunes
			// by age, a day past the window.
			// The window is read from the settings: changing it needs no deploy.
			window := d.Config.Defaults().Backup.PITRDays
			if inst, err := s.store.GetInstance(ctx, d.ServiceID, d.EnvironmentID); err == nil {
				window = inst.Config.Defaults().Backup.PITRDays
			}
			req := protocol.ShipWALRequest{Container: workloadName(sv.Slug, d.ID, 0), ArchiveDir: walArchiveDir,
				Prefix: s.store.WALPrefix(ctx, d.ServiceID, d.EnvironmentID), RetainDays: window + 1, WindowDays: window, Offsite: target}
			var res protocol.ShipWALResult
			cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			err := s.hub.RequestOK(cctx, *d.NodeID, protocol.RequestShipWAL, req, nil, &res)
			cancel()
			msg := ""
			if err != nil {
				msg = err.Error()
				s.log.Warn("WAL shipping failed", "service", sv.Name, "err", err)
			}
			var size *int64
			if res.ArchiveBytes > 0 {
				size = &res.ArchiveBytes
			}
			if target != nil || err != nil || size != nil {
				_ = s.store.SetWALShipping(ctx, d.ServiceID, d.EnvironmentID, res.LastShipped, msg, size)
			}
		}(d, sv)
	}
	wg.Wait()
}

// clearWALArchive deletes the WAL archive of a database whose point-in-time recovery is off
// (ADR 0047), and records that it is empty, so the next rounds leave it alone.
func (s *Server) clearWALArchive(ctx context.Context, d Deployment, sv Service) {
	req := protocol.ShipWALRequest{Container: workloadName(sv.Slug, d.ID, 0), ArchiveDir: walArchiveDir, PruneThrough: "FFFFFFFFFFFFFFFFFFFFFFFF"}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var res protocol.ShipWALResult
	if err := s.hub.RequestOK(cctx, *d.NodeID, protocol.RequestShipWAL, req, nil, &res); err != nil {
		s.log.Warn("WAL archive: clearing failed", "service", sv.Name, "err", err)
		return
	}
	if res.Pruned > 0 {
		s.log.Info("WAL archive cleared: point-in-time recovery is off", "service", sv.Name, "segments", res.Pruned)
	}
	empty := res.ArchiveBytes
	if empty < 64<<10 { // what is left is a few labels at most
		empty = 0
	}
	_ = s.store.SetWALShipping(ctx, d.ServiceID, d.EnvironmentID, "", "", &empty)
}

// pitrEarliest is the earliest time point-in-time recovery reaches (ADR 0047): the newest base
// backup taken before the recovery window began, or the oldest one when the archive is younger
// than the window. Nil when there is no base backup.
func (s *Server) pitrEarliest(ctx context.Context, serviceID, envID uuid.UUID, days int) *time.Time {
	var earliest *time.Time
	_ = s.store.db.QueryRow(ctx, `SELECT coalesce(
		  (SELECT max(created_at) FROM backups WHERE service_id=$1 AND environment_id=$2 AND kind='base' AND status='succeeded'
		     AND created_at <= now() - make_interval(days => $3)),
		  (SELECT min(created_at) FROM backups WHERE service_id=$1 AND environment_id=$2 AND kind='base' AND status='succeeded'))`,
		serviceID, envID, days).Scan(&earliest)
	return earliest
}

// pruneStandbyArchive keeps a standby's archive (ADR 0032) to what its database has not shipped
// off-site yet: the WAL a takeover must still ship, so that recovery to times before it has no gap.
// Without off-site storage there is nothing to fill, and the archive is emptied. Two days is the
// limit either way (an older agent prunes by age only).
func (s *Server) pruneStandbyArchive(ctx context.Context, d Deployment, sv Service, target *offsite.Target) {
	req := protocol.ShipWALRequest{Container: workloadName(sv.Slug, d.ID, 0), ArchiveDir: walArchiveDir, RetainDays: 2}
	switch {
	case target == nil:
		req.PruneThrough = "FFFFFFFFFFFFFFFFFFFFFFFF"
	default:
		if ws, err := s.store.GetWALShipping(ctx, *sv.StandbyOf, d.EnvironmentID); err == nil && ws != nil {
			req.PruneThrough = ws.LastShipped
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var res protocol.ShipWALResult
	if err := s.hub.RequestOK(cctx, *d.NodeID, protocol.RequestShipWAL, req, nil, &res); err != nil {
		s.log.Warn("standby archive: prune failed", "standby", sv.Name, "err", err)
	}
}

// ---- point-in-time recovery ----------------------------------------------------------------

// pointInTimeRestore creates a new Postgres service in the same environment whose data is
// the source database as it was at target. The source is never modified.
func (s *Server) pointInTimeRestore(ctx context.Context, src Service, envID uuid.UUID, target time.Time, by *uuid.UUID) (Service, error) {
	if engineOf(src.Template) == "mysql" {
		return s.mysqlPointInTimeRestore(ctx, src, envID, target, by)
	}
	if engineOf(src.Template) != "postgres" {
		return Service{}, validationError{errors.New("point-in-time recovery is available for Postgres")}
	}
	if target.After(time.Now()) {
		return Service{}, validationError{errors.New("the target time is in the future")}
	}
	if inst, err := s.store.GetInstance(ctx, src.ID, envID); err == nil {
		if !pitrOn(src, inst.Config) {
			return Service{}, validationError{errors.New("point-in-time recovery is off for this database; turn it on in its Backups tab")}
		}
		if earliest := s.pitrEarliest(ctx, src.ID, envID, inst.Config.Defaults().Backup.PITRDays); earliest != nil && target.Before(*earliest) {
			return Service{}, validationError{fmt.Errorf("the target time is before the recovery window, which starts at %s UTC", earliest.UTC().Format("2006-01-02 15:04:05"))}
		}
	}
	base, err := s.store.LatestBaseBackup(ctx, src.ID, envID, target)
	if err != nil {
		return Service{}, validationError{errors.New("no base backup exists before the target time; take one (Backups → Base backup) and try a later time")}
	}
	tpl, _ := templateByKey("postgres")

	// The new service gets the source's variables (same credentials and database name).
	vars, err := s.store.ListVariables(ctx, envID, &src.ID, false)
	if err != nil {
		return Service{}, err
	}
	values := map[string]string{}
	for _, v := range vars {
		values[v.Key] = v.Value
	}
	name := fmt.Sprintf("%s (restored %s)", src.Name, target.UTC().Format("2006-01-02 15:04"))
	if len(name) > 64 {
		name = name[:64]
	}
	inst, err := s.store.GetInstance(ctx, src.ID, envID)
	if err != nil {
		return Service{}, err
	}
	// The source's own image: a base backup is files of one PostgreSQL build, and they must be read
	// by the same major with the same collation library (ADR 0027).
	cfg := inst.Config
	image := cfg.Source.Image
	if dep, err := s.store.ActiveDeployment(ctx, src.ID, envID); err == nil && dep.Image != "" {
		image = dep.Image
	}
	if image == "" {
		image = s.postgresImage(pgLatest)
	}
	// A base backup taken before a rebuild belongs to the previous cluster: its image, its data
	// directory and its WAL.
	curPrefix := s.store.WALPrefix(ctx, src.ID, envID)
	sameCluster := base.WALPrefix == "" || base.WALPrefix == curPrefix
	prefix := curPrefix
	if base.PGImage != "" {
		image = base.PGImage
	}
	if base.WALPrefix != "" {
		prefix = base.WALPrefix
	}
	if base.PGData != "" {
		values["PGDATA"] = base.PGData
	}
	cfg.Source = model.SourceConfig{Type: model.SourceImage, Image: image}
	if !strings.Contains(cfg.Deploy.StartCommand, "archive_mode=on") {
		cfg.Deploy.StartCommand = tpl.command
	}
	nsv, err := s.store.CreateService(ctx, NewService{ProjectID: src.ProjectID, Name: name, Kind: "database", Template: "postgres",
		Icon: tpl.Icon, Config: cfg, Variables: nil, VolumeMount: tpl.MountPath, CanvasX: 0, CanvasY: 0}) // next free grid slot
	if err != nil {
		return Service{}, err
	}
	s.announceService(ctx)
	// Variables only in this environment: references to the source's slug are rewritten.
	for k, v := range values {
		values[k] = strings.ReplaceAll(v, "${{"+src.Slug+".", "${{"+nsv.Slug+".")
	}
	if err := s.store.UpsertVariables(ctx, src.ProjectID, envID, &nsv.ID, values, nil); err != nil {
		return nsv, err
	}

	// Restore on the source's node: the base backup file and the WAL archive are there.
	if dep, err := s.store.ActiveDeployment(ctx, src.ID, envID); err == nil && dep.NodeID != nil {
		_ = s.store.SetInstanceNode(ctx, nsv.ID, envID, *dep.NodeID)
	} else if inst.NodeID != nil {
		_ = s.store.SetInstanceNode(ctx, nsv.ID, envID, *inst.NodeID)
	}
	node, err := s.placeService(ctx, nsv.ID, envID)
	if err != nil {
		return nsv, err
	}
	vols, err := s.store.ServiceVolumes(ctx, nsv.ID, envID)
	if err != nil || len(vols) == 0 {
		return nsv, errors.New("the restored service has no volume")
	}
	offTarget, _ := s.backupTarget(ctx)
	identity, _, _ := s.backupIdentity(ctx)
	req := protocol.PITRRequest{
		Image: image, Volume: vols[0].DockerName(), MountPath: tpl.MountPath, PGData: pgDataOf(values),
		TargetTime: target.UTC().Format(time.RFC3339), BaseLocation: base.Location, BaseSHA256: base.SHA256,
		BaseOffsite: s.offsiteRef(ctx, base), SourceArchiveDir: walArchiveDir, Identity: identity,
	}
	if base.NodeID != nil && *base.NodeID != node {
		req.BaseLocation = "" // the local file is on another node: use the off-site copy
		if req.BaseOffsite == nil {
			return nsv, errors.New("the base backup is on another node and has no off-site copy; configure off-site storage or restore on that node")
		}
	}
	if dep, err := s.store.ActiveDeployment(ctx, src.ID, envID); err == nil && dep.NodeID != nil && *dep.NodeID == node && sameCluster {
		req.SourceContainer = workloadName(src.Slug, dep.ID, 0)
	}
	if offTarget != nil {
		req.WALOffsite, req.WALPrefix = offTarget, prefix
	}
	if req.SourceContainer == "" && req.WALOffsite == nil {
		if !sameCluster {
			return nsv, errors.New("that time is before the database was rebuilt: its WAL is only off-site, and no off-site storage is configured")
		}
		return nsv, errors.New("the WAL archive is not reachable: the source database is not running on this node and no off-site storage is configured")
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	var res protocol.PITRResult
	if err := s.hub.RequestOK(cctx, node, protocol.RequestPITR, req, nil, &res); err != nil {
		return nsv, fmt.Errorf("prepare recovery: %w", err)
	}
	if _, err := s.enqueueDeployment(ctx, nsv.ID, envID, "restore", by); err != nil {
		return nsv, err
	}
	return nsv, nil
}

const postgresPGData = "/var/lib/postgresql/18/docker"

// pgDataOf is a Postgres service's data directory, from its variables (16 and 17 live in their own
// /var/lib/postgresql/<major>/docker, ADR 0027).
func pgDataOf(vars map[string]string) string {
	if v := vars["PGDATA"]; v != "" {
		return v
	}
	return postgresPGData
}

// ---- API ---------------------------------------------------------------------------------

// isInstanceAdmin: the user who administers the installation (ADR 0042), not merely the owner of a
// workspace, which anyone can create.
func (s *Server) isInstanceAdmin(r *http.Request) bool {
	p := principal(r.Context())
	if p == nil || p.Scope.restricted() {
		return false // restricted tokens never administer the installation
	}
	admin, err := s.store.IsAdmin(r.Context(), p.UserID)
	return err == nil && admin
}

// redactedTarget hides secrets when a target is shown in the UI.
func redactedTarget(t offsite.Target) offsite.Target {
	if t.SFTP != nil {
		c := *t.SFTP
		if c.Password != "" {
			c.Password = "********"
		}
		if c.PrivateKey != "" {
			c.PrivateKey = "********"
		}
		t.SFTP = &c
	}
	if t.S3 != nil {
		c := *t.S3
		c.SecretKey = "********"
		t.S3 = &c
	}
	return t
}

func (s *Server) getBackupTarget(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	t, err := s.backupTarget(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if t == nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "target": redactedTarget(*t)})
}

// putBackupTarget saves the target after proving it works (write, read back, delete).
// Secrets left as "********" keep their stored value.
func (s *Server) putBackupTarget(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	if !s.requireSession(w, r) {
		return
	}
	var in offsite.Target
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if cur, _ := s.backupTarget(r.Context()); cur != nil {
		if in.SFTP != nil && cur.SFTP != nil {
			if in.SFTP.Password == "********" {
				in.SFTP.Password = cur.SFTP.Password
			}
			if in.SFTP.PrivateKey == "********" {
				in.SFTP.PrivateKey = cur.SFTP.PrivateKey
			}
		}
		if in.S3 != nil && cur.S3 != nil && in.S3.SecretKey == "********" {
			in.S3.SecretKey = cur.S3.SecretKey
		}
	}
	_, recipient, err := s.backupIdentity(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	in.Recipient = recipient
	if err := in.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.testTarget(r.Context(), in); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "the target did not pass the write/read test: "+err.Error())
		return
	}
	if err := s.saveSealed(r.Context(), settingBackupTarget, in); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "settings.backup_target.update", "settings", nil, map[string]string{"type": in.Type})
	// Existing local backups get uploaded by the retry loop.
	_, _ = s.store.db.Exec(r.Context(), `UPDATE backups SET offsite_status='pending' WHERE status='succeeded' AND offsite_status='none' AND created_at > now() - interval '14 days'`)
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "target": redactedTarget(in)})
}

// testTarget writes, reads back and deletes a small encrypted object.
func (s *Server) testTarget(ctx context.Context, t offsite.Target) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	st, err := offsite.Open(ctx, t)
	if err != nil {
		return err
	}
	defer st.Close()
	identity, _, err := s.backupIdentity(ctx)
	if err != nil {
		return err
	}
	key := "servera-write-test/" + uuid.NewString()
	want := "servera off-site test " + time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := offsite.Upload(ctx, st, t.Recipient, key, strings.NewReader(want)); err != nil {
		return err
	}
	var got strings.Builder
	if _, err := offsite.Download(ctx, st, identity, key, &got); err != nil {
		return err
	}
	if got.String() != want {
		return errors.New("read-back mismatch")
	}
	return st.Delete(ctx, key)
}

func (s *Server) deleteBackupTarget(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	if !s.requireSession(w, r) {
		return
	}
	if _, err := s.store.db.Exec(r.Context(), `DELETE FROM settings WHERE key=$1`, settingBackupTarget); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "settings.backup_target.delete", "settings", nil, nil)
	w.WriteHeader(http.StatusNoContent)
}

// getRecoveryKey reveals the age identity needed to decrypt off-site backups without
// this installation (e.g. after losing the server). Owners only; audited.
func (s *Server) getRecoveryKey(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	if !s.requireSession(w, r) {
		return
	}
	identity, recipient, err := s.backupIdentity(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "settings.recovery_key.reveal", "settings", nil, nil)
	writeJSON(w, http.StatusOK, map[string]string{"identity": identity, "recipient": recipient})
}

func (s *Server) createBaseBackup(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if engineOf(sv.Template) != "postgres" {
		writeError(w, http.StatusConflict, "base backups are available for Postgres")
		return
	}
	s.audit(r, &sv.ProjectID, "backup.base.create", "service", &sv.ID, nil)
	if r.URL.Query().Get("wait") != "true" {
		go func() {
			if _, err := s.runBackupKind(context.Background(), sv.ID, env.ID, "base", "manual"); err != nil {
				s.log.Warn("base backup failed", "service", sv.ID, "err", err)
			}
		}()
		writeJSON(w, http.StatusAccepted, pendingResponse{Status: "pending"})
		return
	}
	b, err := s.runBackupKind(r.Context(), sv.ID, env.ID, "base", "manual")
	if err != nil && b.ID == uuid.Nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

type pitrRequest struct {
	serviceEnvParams
	TargetTime time.Time `json:"targetTime"`
}

func (s *Server) pitr(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var in pitrRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	uid := principal(r.Context()).UserID
	s.audit(r, &sv.ProjectID, "database.pitr", "service", &sv.ID, map[string]string{"targetTime": in.TargetTime.UTC().Format(time.RFC3339)})
	nsv, err := s.pointInTimeRestore(r.Context(), sv, env.ID, in.TargetTime, &uid)
	if err != nil {
		var ve validationError
		if errors.As(err, &ve) {
			s.fail(w, err)
			return
		}
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, nsv)
}

// The double pointers distinguish fields absent for some engines from fields present as null.
type recoveryInfo struct {
	PITR        bool           `json:"pitr" description:"Whether point-in-time recovery is enabled."`
	PITRSetting *bool          `json:"pitrSetting,omitempty" description:"Postgres: whether point-in-time recovery is enabled in the settings."`
	PITRDays    *int           `json:"pitrDays,omitempty" description:"Postgres: how far back recovery reaches, in days."`
	Archiving   *bool          `json:"archiving,omitempty" description:"Postgres: whether the running deployment archives WAL."`
	Earliest    **time.Time    `json:"earliest,omitempty"`
	WALShipping **WALStatus    `json:"walShipping,omitempty"`
	Offsite     bool           `json:"offsite"`
	Latest      **time.Time    `json:"latest,omitempty" description:"MySQL or MariaDB: the last binary log event copied out."`
	Binlog      *MySQLRecovery `json:"binlog,omitempty"`
}

// recoveryInfo tells the UI how far back a Postgres service can be restored.
func (s *Server) recoveryInfo(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	var out recoveryInfo
	if engineOf(sv.Template) == "postgres" {
		inst, _ := s.store.GetInstance(r.Context(), sv.ID, env.ID)
		days := inst.Config.Defaults().Backup.PITRDays
		// pitr: the settings ask for it; running: the deployment archives (a change waits for a deploy).
		out.PITR = pitrOn(sv, inst.Config)
		pitrSetting := inst.Config.Backup.PITROn()
		out.PITRSetting, out.PITRDays = &pitrSetting, &days
		if d, err := s.store.ActiveDeployment(r.Context(), sv.ID, env.ID); err == nil {
			archiving := strings.Contains(d.Config.Deploy.StartCommand, "archive_mode=on")
			out.Archiving = &archiving
		}
		earliest := s.pitrEarliest(r.Context(), sv.ID, env.ID, days)
		wal, _ := s.store.GetWALShipping(r.Context(), sv.ID, env.ID)
		out.Earliest, out.WALShipping = &earliest, &wal
	}
	if engineOf(sv.Template) == "mysql" {
		rec := s.mysqlRecovery(r.Context(), sv.ID, env.ID)
		out.PITR, out.Earliest, out.Latest, out.Binlog = rec.Enabled, &rec.Earliest, &rec.Latest, &rec
	}
	t, _ := s.backupTarget(r.Context())
	out.Offsite = t != nil
	writeJSON(w, http.StatusOK, out)
}

// ---- control-plane backups -----------------------------------------------------------------

// The control plane's own database (projects, configuration, encrypted variables) is backed
// up daily like a user database: dumped on the node that runs it, kept 14 days, and copied
// off-site. Restoring it on a new server also needs SERVERA_SECRET_KEY from the old .env.

const settingControlPlaneBackups = "control_plane_backups"

type controlPlaneBackup struct {
	Location   string    `json:"location"`
	OffsiteKey string    `json:"offsiteKey,omitempty"`
	Offsite    string    `json:"offsite"` // none | uploaded | failed
	SizeBytes  int64     `json:"sizeBytes"`
	SHA256     string    `json:"sha256"`
	CreatedAt  time.Time `json:"createdAt"`
	Error      string    `json:"error,omitempty"`
}

func (s *Server) controlPlaneBackup(ctx context.Context) (*controlPlaneBackup, error) {
	nodes := s.hub.OnlineNodes()
	if len(nodes) == 0 {
		return nil, errors.New("no node online")
	}
	node := nodes[0]
	if n, err := s.store.NodeByName(ctx, s.cfg.BootstrapNodeName); err == nil && s.hub.Online(n.ID) {
		node = n.ID // the node that runs the control plane
	}
	now := time.Now().UTC()
	name := now.Format("20060102T150405Z") + "-" + uuid.NewString() + ".dump"
	req := protocol.BackupRequest{Engine: "postgres", Container: s.cfg.ControlPlaneDBContainer, Target: "control-plane/" + name}
	if t, err := s.backupTarget(ctx); err == nil && t != nil {
		req.Offsite, req.OffsiteKey = t, "control-plane/"+name+".age"
	}
	var res protocol.BackupResult
	cctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	b := &controlPlaneBackup{CreatedAt: now, Location: req.Target, Offsite: "none"}
	if err := s.hub.RequestOK(cctx, node, protocol.RequestBackup, req, nil, &res); err != nil {
		b.Error = err.Error()
		s.recordControlPlaneBackup(ctx, b, node)
		return b, err
	}
	b.SizeBytes, b.SHA256 = res.SizeBytes, res.SHA256
	if req.Offsite != nil {
		b.OffsiteKey, b.Offsite = req.OffsiteKey, "uploaded"
		if res.OffsiteError != "" {
			b.Offsite, b.Error = "failed", res.OffsiteError
		}
	}
	s.recordControlPlaneBackup(ctx, b, node)
	return b, nil
}

// recordControlPlaneBackup keeps the newest 14 records and deletes older backup files.
func (s *Server) recordControlPlaneBackup(ctx context.Context, b *controlPlaneBackup, node uuid.UUID) {
	var list []controlPlaneBackup
	_ = s.store.GetSetting(ctx, settingControlPlaneBackups, &list)
	list = append([]controlPlaneBackup{*b}, list...)
	if len(list) > 14 {
		target, _ := s.backupTarget(ctx)
		for _, old := range list[14:] {
			req := protocol.DeleteBackupRequest{Location: old.Location}
			if target != nil && old.OffsiteKey != "" {
				req.Offsite, req.OffsiteKey = target, old.OffsiteKey
			}
			_ = s.hub.RequestOK(ctx, node, protocol.RequestDeleteBackup, req, nil, nil)
		}
		list = list[:14]
	}
	_ = s.store.SetSetting(ctx, settingControlPlaneBackups, list)
}

func (s *Server) runControlPlaneBackups(ctx context.Context) {
	for {
		// Daily at 03:47 UTC, plus once shortly after startup if the last one is older than a day.
		var list []controlPlaneBackup
		_ = s.store.GetSetting(ctx, settingControlPlaneBackups, &list)
		next := time.Now().UTC().Truncate(24 * time.Hour).Add(3*time.Hour + 47*time.Minute)
		if !next.After(time.Now()) {
			next = next.Add(24 * time.Hour)
		}
		if len(list) == 0 || time.Since(list[0].CreatedAt) > 25*time.Hour {
			next = time.Now().Add(2 * time.Minute)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		if _, err := s.controlPlaneBackup(ctx); err != nil {
			s.log.Error("control-plane backup failed", "err", err)
			s.dispatchChannels(ctx, &Event{ID: ids.New(), Type: EventControlPlaneBkp, Timestamp: time.Now().UTC(), URL: s.publicURL() + "/settings",
				Message: "🔴 The daily backup of Servera's own database failed: " + truncate(err.Error(), 200) + ". Without it, projects and settings cannot be recovered after losing the server."})
		}
	}
}

func (s *Server) listControlPlaneBackups(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	list := []controlPlaneBackup{}
	_ = s.store.GetSetting(r.Context(), settingControlPlaneBackups, &list)
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) createControlPlaneBackup(w http.ResponseWriter, r *http.Request) {
	if !s.isInstanceAdmin(r) {
		s.fail(w, errForbidden)
		return
	}
	s.audit(r, nil, "control_plane.backup", "settings", nil, nil)
	b, err := s.controlPlaneBackup(r.Context())
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, b)
}
