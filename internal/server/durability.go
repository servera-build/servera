package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/offsite"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/words"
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
	sb, err := s.beginBackup(ctx, serviceID, envID, kind, trigger)
	if err != nil {
		return Backup{}, err
	}
	return sb.finish(ctx)
}

// startedBackup is a backup that is on record and still has to be made: whoever asked for it knows its
// id at once, and need not hold a request open until it is there.
type startedBackup struct {
	made   []uuid.UUID
	finish func(ctx context.Context) (Backup, error)
}

func (s *Server) beginBackup(ctx context.Context, serviceID, envID uuid.UUID, kind, trigger string) (*startedBackup, error) {
	sv, err := s.store.GetService(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	engine := engineOf(sv.Template)
	if engine == "" {
		// An app: its volumes are what is backed up (ADR 0035).
		return s.beginVolumeBackups(ctx, sv, envID, nil, trigger)
	}
	if kind == "base" {
		if engine != "postgres" {
			return nil, errors.New("base backups are available for Postgres")
		}
		engine = "postgres-base"
	}
	dep, err := s.store.ActiveDeployment(ctx, serviceID, envID)
	if err != nil || dep.NodeID == nil {
		return nil, errors.New("the database is not running")
	}
	b, err := s.store.CreateBackup(ctx, serviceID, envID, kind, trigger)
	if err != nil {
		return nil, err
	}
	return &startedBackup{made: []uuid.UUID{b.ID}, finish: func(ctx context.Context) (Backup, error) {
		return s.makeBackup(ctx, sv, b, dep, engine)
	}}, nil
}

// makeBackup makes the backup b of a database, which is on record already.
func (s *Server) makeBackup(ctx context.Context, sv Service, b Backup, dep Deployment, engine string) (Backup, error) {
	serviceID, envID := b.ServiceID, b.EnvironmentID
	_ = s.store.SetBackupRunning(ctx, b.ID, *dep.NodeID)
	failed := func(err error) (Backup, error) {
		err = errors.New(backupFailure(err.Error()))
		_ = s.store.FinishBackup(context.Background(), b.ID, "failed", err.Error(), "", "", 0)
		b.Status, b.StatusDetail = "failed", err.Error()
		s.emitBackupFailed(b, err.Error())
		return b, err
	}
	env, err := s.store.DeploymentEnv(ctx, dep.ID)
	if err != nil {
		return failed(err)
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
		return failed(err)
	}
	_ = s.store.FinishBackup(context.Background(), b.ID, "succeeded", "", res.Location, res.SHA256, res.SizeBytes)
	if res.BinlogFile != "" {
		// Where the dump stands in the binary log: replaying starts there (ADR 0036).
		_ = s.store.SetBackupBinlog(context.Background(), b.ID, res.BinlogFile, res.BinlogPos)
	}
	if b.Kind == "base" {
		// The cluster it belongs to: point-in-time recovery reads it with this image and this WAL.
		_ = s.store.SetBackupCluster(context.Background(), b.ID, dep.Image, pgDataOf(env), s.store.WALPrefix(context.Background(), serviceID, envID))
	}
	if req.Offsite != nil {
		status, detail := "uploaded", ""
		if res.OffsiteError != "" {
			status, detail = "failed", res.OffsiteError
			s.log.Warn("off-site copy failed, will retry", "backup", b.ID, "err", res.OffsiteError)
			s.emitBackupFailed(b, "the backup succeeded, but copying it elsewhere failed and is tried again: "+res.OffsiteError)
		}
		_ = s.store.SetBackupOffsite(context.Background(), b.ID, req.Offsite.Place(), req.OffsiteKey, status, detail)
	}
	return s.store.GetBackup(context.Background(), b.ID)
}

// noContainer is what Docker answers for a container that is gone, stopped or starting over.
var noContainer = regexp.MustCompile(`(?i)no such container|container \S+ is (not running|restarting)`)

// backupFailure is why a backup of a database failed, in words that say something to whoever reads
// them: its container's name is Servera's own.
func backupFailure(why string) string {
	if noContainer.MatchString(why) {
		return "the database was not running on its server"
	}
	return why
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
		// (An app's scheduled backup above was its volumes: runBackupKind sends it there.)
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
	return s.restoreInto(ctx, b, sv, b.EnvironmentID)
}

// restoreInto restores a logical backup into a database's active deployment in envID, which may
// be another environment than the backup's (a preview started from it, ADR 0087): that database
// keeps its own accounts and password. It takes no safety backup. The local file is used when
// present; otherwise the off-site copy is downloaded and verified.
func (s *Server) restoreInto(ctx context.Context, b Backup, sv Service, envID uuid.UUID) error {
	dep, err := s.store.ActiveDeployment(ctx, sv.ID, envID)
	if err != nil || dep.NodeID == nil {
		return errors.New("the database is not running")
	}
	env, err := s.store.DeploymentEnv(ctx, dep.ID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	defer s.holdCensus(ctx, sv.ID, envID)() // tables go and come while it is restored (ADR 0107)
	return s.hub.RequestOK(ctx, *dep.NodeID, protocol.RequestRestore, protocol.RestoreRequest{
		BackupID: b.ID.String(), Engine: engineOf(sv.Template), Container: workloadName(sv.Slug, dep.ID, 0),
		Env: env, Location: b.Location, SHA256: b.SHA256, Offsite: s.offsiteRef(ctx, b),
		KeepAccounts: envID != b.EnvironmentID,
	}, nil, nil)
}

// pruneBackups removes scheduled backups past their retention, locally and off-site.
// Manual, pre-delete and pre-restore backups are never pruned automatically.
func (s *Server) pruneBackups(ctx context.Context) {
	expired, err := s.store.ExpiredBackups(ctx)
	if err != nil {
		s.log.Error("prune backups", "err", err)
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
		if target == nil && b.OffsiteKey != "" && s.leaveCopy(ctx, b.OffsiteKey) != nil {
			continue
		}
		_ = s.store.DeleteBackupRow(ctx, b.ID)
	}
	if target != nil {
		s.pruneLeftCopies(ctx, *target)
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
		s.retryOffsite(ctx, func(node uuid.UUID, location, key string, target offsite.Target) error {
			return s.copyElsewhere(ctx, node, location, key, target)
		})
		if node, ok := s.ownBackupNode(ctx); ok {
			s.copyOwnBackup(ctx, target.Place(), func(location, key string) error {
				var list []controlPlaneBackup
				_ = s.store.GetSetting(ctx, settingControlPlaneBackups, &list)
				if i := slices.IndexFunc(list, func(b controlPlaneBackup) bool { return b.Location == location }); i >= 0 {
					node = list[i].holder(node)
				}
				return s.copyElsewhere(ctx, node, location, key, *target)
			})
		}
	}
	s.shipWAL(ctx, target)
	s.shipBinlogs(ctx, target)
}

// copyElsewhere has a server send a file of its backup directory to the storage.
func (s *Server) copyElsewhere(ctx context.Context, node uuid.UUID, location, key string, target offsite.Target) error {
	return s.hub.RequestOK(ctx, node, protocol.RequestOffsiteUpload, protocol.OffsiteUploadRequest{Location: location, Key: key, Target: target}, nil, nil)
}

// retryOffsite copies elsewhere the backups that are not there. The storage is read anew for each: it
// can change while the ones before are on their way.
func (s *Server) retryOffsite(ctx context.Context, upload func(node uuid.UUID, location, key string, target offsite.Target) error) {
	pending, err := s.store.PendingOffsite(ctx)
	if err != nil {
		return
	}
	for _, b := range pending {
		node := s.backupNode(ctx, b)
		if node == uuid.Nil || !s.hub.Online(node) {
			continue // the node holding the file is offline; retry later
		}
		target, err := s.backupTarget(ctx)
		if err != nil || target == nil {
			return
		}
		key, status, detail := b.OffsiteKey, "uploaded", ""
		if key == "" {
			key = offsiteKey(b)
		}
		if err := upload(node, b.Location, key, *target); err != nil {
			status, detail = "failed", err.Error()
		}
		_ = s.store.SetBackupOffsite(ctx, b.ID, target.Place(), key, status, detail)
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
				// Off-site WAL is looked at once per database after the server starts: a database
				// turned off before off-site WAL was deleted with it still has its copy there.
				_, offsiteDone := offsiteWALCleared.Load(d.ServiceID.String() + "/" + d.EnvironmentID.String())
				if ws, err := s.store.GetWALShipping(ctx, d.ServiceID, d.EnvironmentID); err == nil && (ws == nil || ws.ArchiveBytes == nil || *ws.ArchiveBytes > 0 || (target != nil && !offsiteDone)) {
					wg.Add(1)
					slots <- struct{}{}
					go func(d Deployment, sv Service) {
						defer func() { <-slots; wg.Done() }()
						s.clearWALArchive(ctx, d, sv, target)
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
			backup := d.Config.Defaults().Backup
			if inst, err := s.store.GetInstance(ctx, d.ServiceID, d.EnvironmentID); err == nil {
				backup = inst.Config.Defaults().Backup
			}
			window := backup.PITRDays
			s.startRecovery(context.WithoutCancel(ctx), d, backup.Schedule != "")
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
			switch key := d.ServiceID.String() + "/" + d.EnvironmentID.String(); {
			case err != nil:
			case res.WholeSince == nil:
				s.wholeSince.Delete(key)
			default:
				if _, known := s.wholeSince.Swap(key, *res.WholeSince); !known {
					s.log.Warn("a part of the WAL archive is missing", "service", sv.Name, "whole since", *res.WholeSince)
				}
			}
			if res.OffsitePruned > 0 {
				s.log.Info("off-site WAL outside the recovery window deleted", "service", sv.Name, "files", res.OffsitePruned)
			}
			if res.OffsitePruneError != "" {
				s.log.Warn("off-site WAL pruning stopped", "service", sv.Name, "err", res.OffsitePruneError)
			}
			if target != nil {
				s.pruneOldClusterWAL(ctx, d, sv, window, *target)
			}
			var size *int64
			if res.ArchiveBytes > 0 {
				size = &res.ArchiveBytes
			}
			if target != nil || err != nil || size != nil {
				place := ""
				if target != nil {
					place = target.Place()
				}
				_ = s.store.SetWALShipping(ctx, d.ServiceID, d.EnvironmentID, place, res.LastShipped, msg, size)
			}
		}(d, sv)
	}
	wg.Wait()
}

// clearWALArchive deletes the WAL archive of a database whose point-in-time recovery is off
// (ADR 0047), on its server and off-site, and records that it is empty, so the next rounds leave
// it alone. While the off-site copy could not be deleted it is tried again on the next round.
func (s *Server) clearWALArchive(ctx context.Context, d Deployment, sv Service, target *offsite.Target) {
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
	if target != nil {
		// Every cluster's WAL: the database's own prefix and the folders of rebuilt clusters
		// under it. No time can be recovered with point-in-time recovery off.
		n, err := deleteOffsite(ctx, *target, walPrefix(d.ServiceID, d.EnvironmentID), nil)
		if n > 0 {
			s.log.Info("off-site WAL deleted: point-in-time recovery is off", "service", sv.Name, "files", n)
		}
		if err != nil {
			s.log.Warn("off-site WAL: deleting failed", "service", sv.Name, "err", err)
			return // not recorded as empty: the next round tries again
		}
		offsiteWALCleared.Store(d.ServiceID.String()+"/"+d.EnvironmentID.String(), true)
	}
	_ = s.store.SetWALShipping(ctx, d.ServiceID, d.EnvironmentID, "", "", "", &empty)
}

// offsiteWALCleared remembers, by service/environment, the databases with point-in-time recovery
// off whose off-site WAL this server has deleted since it started.
var offsiteWALCleared sync.Map

// deleteOffsite deletes the objects under prefix; with del, only those del picks.
func deleteOffsite(ctx context.Context, target offsite.Target, prefix string, del func(key string) bool) (int, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	st, err := offsite.Open(cctx, target)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	keys, err := st.List(cctx, prefix)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, k := range keys {
		if del != nil && !del(k) {
			continue
		}
		if err := st.Delete(cctx, k); err != nil {
			return n, fmt.Errorf("delete %s: %w", k, err)
		}
		n++
	}
	return n, nil
}

// oldClusterChecked limits how often a rebuilt database's former clusters are looked at: they
// change only when a rebuild switches or the recovery window moves past one.
var oldClusterChecked sync.Map // service/environment → time.Time

// pruneOldClusterWAL deletes the off-site WAL of a rebuilt database's former clusters once no
// time inside its recovery window was spent on them (ADR 0047, off-site amendment): the agent
// prunes only the cluster the database runs on now. Each former cluster's WAL is the files
// directly under its prefix; the current cluster and any cluster in use since the earliest
// recoverable time are kept.
func (s *Server) pruneOldClusterWAL(ctx context.Context, d Deployment, sv Service, window int, target offsite.Target) {
	key := d.ServiceID.String() + "/" + d.EnvironmentID.String()
	if v, ok := oldClusterChecked.Load(key); ok && time.Since(v.(time.Time)) < time.Hour {
		return
	}
	oldClusterChecked.Store(key, time.Now())
	rbs, err := s.store.SwitchedRebuildHistory(ctx, d.ServiceID, d.EnvironmentID)
	if err != nil || len(rbs) == 0 {
		return
	}
	since := time.Now().AddDate(0, 0, -window)
	if e := s.pitrEarliest(ctx, d.ServiceID, d.EnvironmentID, window); e != nil && e.Before(since) {
		since = *e
	}
	drop := formerClusters(rbs, s.store.WALPrefix(ctx, d.ServiceID, d.EnvironmentID), s.store.walPrefixAt(ctx, d.ServiceID, d.EnvironmentID, since), since)
	for _, p := range drop {
		n, err := deleteOffsite(ctx, target, p, func(k string) bool { return isDirectChild(k, p) })
		if n > 0 {
			s.log.Info("off-site WAL of a former cluster deleted", "service", sv.Name, "prefix", p, "files", n)
		}
		if err != nil {
			s.log.Warn("off-site WAL of a former cluster: deleting failed", "service", sv.Name, "prefix", p, "err", err)
			oldClusterChecked.Delete(key)
		}
	}
}

// formerClusters are the WAL prefixes of a rebuilt database's clusters that no recoverable time
// needs: every prefix its rebuilds name except the current one, the one it ran on at since, any
// it switched to or rolled back to after since, and the one an unfinished rebuild can roll back to.
func formerClusters(rbs []Rebuild, current, atSince string, since time.Time) []string {
	keep := map[string]bool{current: true, atSince: true}
	all := []string{}
	seen := map[string]bool{}
	for _, rb := range rbs {
		for _, p := range []string{rb.Doc.FromPrefix, rb.Doc.ToPrefix} {
			if p != "" && !seen[p] {
				seen[p] = true
				all = append(all, p)
			}
		}
		if rb.SwitchedAt != nil && rb.SwitchedAt.After(since) {
			keep[rb.Doc.FromPrefix], keep[rb.Doc.ToPrefix] = true, true
		}
		// A rebuild not finished yet can still be rolled back onto its former cluster, which
		// then goes on from its own WAL.
		if rb.Status == "switched" {
			keep[rb.Doc.FromPrefix] = true
		}
		if rb.Status == "rolled-back" && rb.FinishedAt != nil && rb.FinishedAt.After(since) {
			keep[rb.Doc.FromPrefix], keep[rb.Doc.ToPrefix] = true, true
		}
	}
	var out []string
	for _, p := range all {
		if !keep[p] {
			out = append(out, p)
		}
	}
	return out
}

// isDirectChild says whether key is an object directly under prefix, not in a folder below it.
func isDirectChild(key, prefix string) bool {
	name, ok := strings.CutPrefix(key, strings.TrimSuffix(prefix, "/")+"/")
	return ok && name != "" && !strings.Contains(name, "/")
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

// pastMoment is the moment asked for, which is never still to come. A little ahead of this clock is
// now: a browser chose it, and its clock runs ahead.
func pastMoment(target, now time.Time) (time.Time, error) {
	if target.After(now.Add(time.Minute)) {
		return target, validationError{errors.New("the target time is in the future")}
	}
	if target.After(now) {
		return now.Truncate(time.Second), nil
	}
	return target, nil
}

// pointInTimeRestore creates a new database service in the same environment whose data is
// the source database as it was at target. The source is never modified.
func (s *Server) pointInTimeRestore(ctx context.Context, src Service, envID uuid.UUID, target time.Time, name string, by *uuid.UUID) (Service, error) {
	return s.recoverBeside(ctx, src, envID, recoverTo{target: target, name: name, by: by})
}

// recoverTo is what a database is recovered to.
type recoverTo struct {
	target time.Time
	lsn    string // the first record that is not replayed, when it is known (ADR 0107)
	name   string
	by     *uuid.UUID
	made   func(Service) error // called when the new service exists, before it has data
}

// canRecover is the moment a database is recovered to, or why it cannot go back there, as far as that is
// known without asking its server.
func (s *Server) canRecover(ctx context.Context, src Service, envID uuid.UUID, target time.Time) (time.Time, error) {
	if src.StandbyOf != nil {
		return target, validationError{errors.New("this is a standby, a copy of its database: restore the database")}
	}
	if src.Database == nil || !src.Database.PointInTimeRecovery {
		return target, validationError{errors.New("point-in-time recovery is available for Postgres, MySQL and MariaDB")}
	}
	target, err := pastMoment(target, time.Now())
	if err != nil {
		return target, err
	}
	if src.Database.Engine == dbengine.MySQL {
		// While its log is off, or was never copied, that is the reason to give, and its server knows it.
		if s.mysqlRecovery(ctx, src.ID, envID).Enabled {
			if _, _, _, err := s.mysqlBase(ctx, src.ID, envID, target); errors.Is(err, pgx.ErrNoRows) {
				return target, validationError{errNoBase}
			}
		}
		return target, nil
	}
	if inst, err := s.store.GetInstance(ctx, src.ID, envID); err == nil {
		if !pitrOn(src, inst.Config) {
			return target, validationError{errors.New("point-in-time recovery is off for this database: turn it on under Backups")}
		}
		if earliest := s.pitrEarliest(ctx, src.ID, envID, inst.Config.Defaults().Backup.PITRDays); earliest != nil && target.Before(*earliest) {
			return target, validationError{fmt.Errorf("the target time is before the first moment it can go back to, %s UTC", earliest.UTC().Format("2006-01-02 15:04:05"))}
		}
	}
	if _, err := s.baseFor(ctx, src.ID, envID, target); errors.Is(err, errNoBase) {
		return target, validationError{err}
	}
	return target, nil
}

func (s *Server) recoverBeside(ctx context.Context, src Service, envID uuid.UUID, to recoverTo) (Service, error) {
	name, by := to.name, to.by
	target, err := s.canRecover(ctx, src, envID, to.target)
	if err != nil {
		return Service{}, err
	}
	if src.Database.Engine == dbengine.MySQL {
		return s.mysqlPointInTimeRestore(ctx, src, envID, to)
	}
	base, err := s.baseFor(ctx, src.ID, envID, target)
	if err != nil {
		return Service{}, err
	}
	offTarget, _ := s.backupTarget(ctx)
	if _, err := s.store.ActiveDeployment(ctx, src.ID, envID); err != nil && offTarget == nil {
		// Said before the new service is made: its WAL is only in its own volume.
		return Service{}, validationError{errors.New("the database is not running, and its log is kept nowhere else: start it, then restore")}
	}
	tpl, _ := templateByKey("postgres")

	// The new service gets the source's variables (same credentials and database name).
	services, vars, err := s.store.servicesAndVariables(ctx, src.ProjectID, envID)
	if err != nil {
		return Service{}, err
	}
	values := map[string]string{}
	var sealed []string // a sealed credential stays sealed on the copy (ADR 0051)
	for _, v := range vars {
		if v.ServiceID == nil || *v.ServiceID != src.ID {
			continue
		}
		values[v.Key] = asOwn(v.Value, services, src) // what it says of the source is of the copy
		if v.Sealed {
			sealed = append(sealed, v.Key)
		}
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
	nsv, err := s.store.CreateService(ctx, NewService{ProjectID: src.ProjectID, Name: restoredName(name, src, target), Kind: "database", Template: "postgres",
		Icon: tpl.Icon, Config: cfg, Variables: nil, VolumeMount: tpl.MountPath, RestoredFrom: &src.ID, RestoringTo: &target, RestoringIn: &envID})
	if err != nil {
		return Service{}, err
	}
	s.announceService(ctx)
	if to.made != nil {
		if err := to.made(nsv); err != nil {
			return nsv, err
		}
	}
	// Variables only in this environment.
	if err := s.store.UpsertVariablesSealing(ctx, src.ProjectID, envID, &nsv.ID, values, nil, sealed); err != nil {
		return nsv, err
	}

	// Restore on the source's node: the base backup file and the WAL archive are there.
	if dep, err := s.store.ActiveDeployment(ctx, src.ID, envID); err == nil && dep.NodeID != nil {
		_ = s.store.SetInstanceNode(ctx, nsv.ID, envID, *dep.NodeID)
	} else if inst.NodeID != nil {
		_ = s.store.SetInstanceNode(ctx, nsv.ID, envID, *inst.NodeID)
	}
	node, err := s.placeService(ctx, nsv.ID, envID, time.Now())
	if err != nil {
		return nsv, err
	}
	vols, err := s.store.ServiceVolumes(ctx, nsv.ID, envID)
	if err != nil || len(vols) == 0 {
		return nsv, errors.New("the restored service has no volume")
	}
	identity, _, _ := s.backupIdentity(ctx)
	req := protocol.PITRRequest{
		Image: image, Volume: vols[0].DockerName(), MountPath: tpl.MountPath, PGData: pgDataOf(values),
		TargetTime: target.UTC().Format(time.RFC3339Nano), TargetLSN: to.lsn, BaseLocation: base.Location, BaseSHA256: base.SHA256,
		BaseOffsite: s.offsiteRef(ctx, base), SourceArchiveDir: walArchiveDir, Identity: identity,
	}
	if base.NodeID != nil && *base.NodeID != node {
		req.BaseLocation = "" // the local file is on another node: use the off-site copy
		if req.BaseOffsite == nil {
			return nsv, errors.New("the backup it starts from is on another server, and no copy of it is kept elsewhere")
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
			return nsv, errors.New("that time is before the database was rebuilt: its log is only in the copies elsewhere, and no storage is set up for them")
		}
		return nsv, errors.New("its log cannot be read: the database does not run on this server, and no copy of it is kept elsewhere")
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	var res protocol.PITRResult
	if err := s.hub.RequestOK(cctx, node, protocol.RequestPITR, req, nil, &res); err != nil {
		return nsv, err
	}
	if res.Short {
		s.restores.short(src.ID, envID, res.Reached)
		if req.SourceContainer != "" {
			// Replay does not pass the gap from the base backups before it: a new one starts after it.
			go func() {
				if _, err := s.runBackupKind(ctx, src.ID, envID, "base", "schedule"); err != nil {
					s.log.Warn("base backup after a gap in the WAL failed", "service", src.ID, "err", err)
				}
			}()
		}
	}
	if _, err := s.enqueueDeployment(ctx, nsv.ID, envID, "restore", by); err != nil {
		return nsv, err
	}
	return s.store.Restored(ctx, nsv.ID)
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

type backupTargetOptions struct {
	Type   string              `json:"type" enum:"sftp,s3"`
	SFTP   *offsite.SFTPConfig `json:"sftp,omitempty"`
	S3     *offsite.S3Config   `json:"s3,omitempty"`
	Prefix string              `json:"prefix,omitempty"`
}

type putBackupTargetRequest struct {
	backupTargetOptions
	Recipient string `json:"recipient,omitempty" description:"The installation supplies its own backup encryption key."`
}

type backupTarget struct {
	backupTargetOptions
	Recipient string `json:"recipient"`
}

type backupTargetState struct {
	Configured bool          `json:"configured"`
	Target     *backupTarget `json:"target,omitempty"`
}

type recoveryKey struct {
	Identity  string `json:"identity"`
	Recipient string `json:"recipient"`
}

// redactedTarget hides secrets when a target is shown in the UI.
func redactedTarget(t offsite.Target) *backupTarget {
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
	return &backupTarget{
		backupTargetOptions: backupTargetOptions{Type: t.Type, SFTP: t.SFTP, S3: t.S3, Prefix: t.Prefix},
		Recipient:           t.Recipient,
	}
}

func (s *Server) getBackupTarget(w http.ResponseWriter, r *http.Request) {
	t, err := s.backupTarget(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if t == nil {
		writeJSON(w, http.StatusOK, backupTargetState{})
		return
	}
	writeJSON(w, http.StatusOK, backupTargetState{Configured: true, Target: redactedTarget(*t)})
}

// putBackupTarget saves the target after proving it works (write, read back, delete).
// Secrets left as "********" keep their stored value.
func (s *Server) putBackupTarget(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r) {
		return
	}
	var req putBackupTargetRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	in := offsite.Target{Type: req.Type, SFTP: req.SFTP, S3: req.S3, Prefix: req.Prefix}
	cur, _ := s.backupTarget(r.Context())
	if cur != nil {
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
	if err := s.startPlace(r.Context(), in, cur); err != nil {
		s.log.Error("could not mark the backups to copy", "err", err)
	}
	writeJSON(w, http.StatusOK, backupTargetState{Configured: true, Target: redactedTarget(in)})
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
	if !s.requireSession(w, r) {
		return
	}
	if cur, _ := s.backupTarget(r.Context()); cur != nil {
		_ = s.store.SetSetting(r.Context(), settingBackupPlace, cur.Place())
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
	if !s.requireSession(w, r) {
		return
	}
	identity, recipient, err := s.backupIdentity(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "settings.recovery_key.reveal", "settings", nil, nil)
	writeJSON(w, http.StatusOK, recoveryKey{Identity: identity, Recipient: recipient})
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
	sb, err := s.beginBackup(r.Context(), sv.ID, env.ID, "base", "manual")
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, &sv.ProjectID, "backup.base.create", "service", &sv.ID, nil)
	s.answerBackup(w, r, sv, sb)
}

// answerBackup makes a backup that was asked for and says which it is, at once or with wait=true when
// it is there. It is made to its end either way: who asked can leave, and a proxy can give up waiting.
func (s *Server) answerBackup(w http.ResponseWriter, r *http.Request, sv Service, sb *startedBackup) {
	ctx := context.WithoutCancel(r.Context())
	if r.URL.Query().Get("wait") != "true" {
		go func() {
			if _, err := sb.finish(ctx); err != nil {
				s.log.Warn("manual backup failed", "service", sv.ID, "err", err)
			}
		}()
		writeJSON(w, http.StatusAccepted, startedBackupResponse{Status: "pending", Backups: sb.made})
		return
	}
	b, err := sb.finish(ctx)
	if err != nil && b.ID == uuid.Nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

type pitrRequest struct {
	serviceEnvParams
	Wait       bool      `query:"wait" json:"-" description:"Set to true to be answered when it has ended, which can take hours."`
	TargetTime time.Time `json:"targetTime"`
	Name       string    `json:"name,omitempty" description:"Name of the new database. By default the target time in UTC, then the source's name."`
}

// restoredAt is what the name of a restored database begins with, here and in the dashboard.
var restoredAt = regexp.MustCompile(`^(\d{1,2} [A-Z][a-z]{2} )?\d{2}:\d{2} (UTC )?`)

// restoredName is what the new database of a restore is called: first what tells it from the one it is of.
func restoredName(name string, src Service, target time.Time) string {
	if name = strings.TrimSpace(name); name == "" {
		name = target.UTC().Format("2 Jan 15:04 UTC ") + restoredAt.ReplaceAllString(src.Name, "")
	}
	if r := []rune(name); len(r) > serviceNameMax {
		name = string(r[:serviceNameMax])
	}
	return name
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
	// What cannot work is refused here: after a 202 only the recovery says why it failed.
	if _, err := s.canRecover(r.Context(), sv, env.ID, in.TargetTime); err != nil {
		s.fail(w, err)
		return
	}
	uid := principal(r.Context()).UserID
	s.audit(r, &sv.ProjectID, "database.pitr", "service", &sv.ID, map[string]string{"targetTime": in.TargetTime.UTC().Format(time.RFC3339)})
	var nsv Service
	do := func(ctx context.Context) (err error) {
		if nsv, err = s.pointInTimeRestore(ctx, sv, env.ID, in.TargetTime, in.Name, &uid); err != nil && nsv.ID != uuid.Nil {
			// Its data did not come: beside the database, it would be taken for the restored one.
			if derr := s.store.SoftDeleteService(ctx, nsv.ID, nil); derr != nil {
				s.log.Error("remove the database of a failed restore", "service", nsv.ID, "err", derr)
			}
			s.announceService(ctx)
		}
		if err == nil {
			s.restores.made(sv.ID, env.ID, nsv.ID)
		}
		return err
	}
	if s.startsRestore(w, r, sv.ID, env.ID, "moment", &in.TargetTime, do) {
		return
	}
	if err = s.restores.run(r.Context(), sv.ID, env.ID, "moment", &in.TargetTime, do); err != nil {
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
	WholeSince  *time.Time     `json:"wholeSince,omitempty" description:"Postgres: a part of the log from before this moment is missing, so recovery starts after it."`
	Latest      **time.Time    `json:"latest,omitempty" description:"MySQL or MariaDB: the last binary log event copied out."`
	Binlog      *MySQLRecovery `json:"binlog,omitempty"`
	Restore     *RestoreState  `json:"restore,omitempty" description:"The restore that runs now, or how the last one ended. One that a restart of the control plane broke off says so; other than that a restart forgets it."`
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
		if since, ok := s.wholeSince.Load(sv.ID.String() + "/" + env.ID.String()); ok && out.PITR {
			at := since.(time.Time)
			out.WholeSince = &at
		}
	}
	if engineOf(sv.Template) == "mysql" {
		rec := s.mysqlRecovery(r.Context(), sv.ID, env.ID)
		out.PITR, out.Earliest, out.Latest, out.Binlog = rec.Enabled, &rec.Earliest, &rec.Latest, &rec
		copies, _ := s.store.GetWALShipping(r.Context(), sv.ID, env.ID)
		out.WALShipping = &copies
	}
	t, _ := s.backupTarget(r.Context())
	out.Offsite = t != nil
	out.Restore = s.restores.of(sv.ID, env.ID)
	writeJSON(w, http.StatusOK, out)
}

// ---- control-plane backups -----------------------------------------------------------------

// The control plane's own database (projects, configuration, encrypted variables) is backed
// up daily like a user database: dumped on the node that runs it, the newest 14 kept, and copied
// off-site. Restoring it on a new server also needs SERVERA_SECRET_KEY from the old .env.

const (
	settingControlPlaneBackups = "control_plane_backups"
	controlPlaneBackupsKept    = 14
)

type controlPlaneBackup struct {
	Location   string    `json:"location"`
	OffsiteKey string    `json:"offsiteKey,omitempty"`
	Offsite    string    `json:"offsite" enum:"none,uploaded,failed"`
	SizeBytes  int64     `json:"sizeBytes"`
	SHA256     string    `json:"sha256"`
	CreatedAt  time.Time `json:"createdAt"`
	Error      string    `json:"error,omitempty"`
	// NodeID is the server that keeps the file.
	NodeID *uuid.UUID `json:"nodeId,omitempty"`
}

// holder is the server that keeps the file; home where the record does not say.
func (b controlPlaneBackup) holder(home uuid.UUID) uuid.UUID {
	if b.NodeID != nil {
		return *b.NodeID
	}
	return home
}

// good is whether it can be restored: one that only did not reach the storage elsewhere is whole here.
func (b controlPlaneBackup) good() bool { return b.Error == "" || b.Offsite == "failed" }

// ownBackupNode is the node that dumps the control plane's database and keeps the files.
func (s *Server) ownBackupNode(ctx context.Context) (uuid.UUID, bool) {
	if n, err := s.store.NodeByName(ctx, s.cfg.BootstrapNodeName); err == nil && s.hub.Online(n.ID) {
		return n.ID, true
	}
	if nodes := s.hub.OnlineNodes(); len(nodes) > 0 {
		return nodes[0], true
	}
	return uuid.Nil, false
}

var errOwnBackupRuns = conflictError{errors.New("Servera is being backed up already")}

// beginOwnBackup says at once why Servera's own database cannot be backed up now. What it gives back
// makes the backup, one at a time and to its end: who asked for it can leave meanwhile.
func (s *Server) beginOwnBackup(ctx context.Context) (func() (*controlPlaneBackup, error), error) {
	node, ok := s.ownBackupNode(ctx)
	if !ok {
		return nil, errors.New("no server is online")
	}
	if s.held() {
		return nil, errors.New(errHeldText)
	}
	now := time.Now().UTC()
	if !s.ownBackup.CompareAndSwap(nil, &now) {
		return nil, errOwnBackupRuns
	}
	return func() (*controlPlaneBackup, error) {
		defer s.ownBackup.Store(nil)
		return s.controlPlaneBackup(context.WithoutCancel(ctx), node, now)
	}, nil
}

func (s *Server) controlPlaneBackup(ctx context.Context, node uuid.UUID, now time.Time) (*controlPlaneBackup, error) {
	name := now.Format("20060102T150405Z") + "-" + uuid.NewString() + ".dump"
	req := protocol.BackupRequest{Engine: "postgres", Container: s.cfg.ControlPlaneDBContainer, Target: "control-plane/" + name}
	if t, err := s.backupTarget(ctx); err == nil && t != nil {
		req.Offsite, req.OffsiteKey = t, "control-plane/"+name+".age"
	}
	var res protocol.BackupResult
	cctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	b := &controlPlaneBackup{CreatedAt: now, Location: req.Target, Offsite: "none", NodeID: &node}
	if err := s.hub.RequestOK(cctx, node, protocol.RequestBackup, req, nil, &res); err != nil {
		b.Error = err.Error()
		s.recordControlPlaneBackup(ctx, b, node, "")
		return b, err
	}
	b.SizeBytes, b.SHA256 = res.SizeBytes, res.SHA256
	place := ""
	if req.Offsite != nil {
		place = req.Offsite.Place()
		b.OffsiteKey, b.Offsite = req.OffsiteKey, "uploaded"
		if res.OffsiteError != "" {
			b.Offsite, b.Error = "failed", res.OffsiteError
		}
	}
	s.recordControlPlaneBackup(ctx, b, node, place)
	return b, nil
}

// recordControlPlaneBackup adds a record, with its copy when that is in the storage that is set still,
// and deletes the files of the backups that are not kept any more.
func (s *Server) recordControlPlaneBackup(ctx context.Context, b *controlPlaneBackup, node uuid.UUID, place string) {
	var old []controlPlaneBackup
	if err := s.store.inPlace(ctx, place, func(tx pgx.Tx, still bool) error {
		if !still && b.Offsite != "none" {
			b.Offsite, b.OffsiteKey, b.Error = "none", "", ""
		}
		return s.changeOwnBackupsIn(ctx, tx, func(list []controlPlaneBackup) []controlPlaneBackup {
			list, old = keepOwnBackups(append([]controlPlaneBackup{*b}, list...))
			return list
		})
	}); err != nil {
		s.log.Error("record Servera's own backup", "err", err)
		return
	}
	if len(old) > 0 {
		target, _ := s.backupTarget(ctx)
		for _, o := range old {
			req := protocol.DeleteBackupRequest{Location: o.Location}
			if target != nil && o.OffsiteKey != "" {
				req.Offsite, req.OffsiteKey = target, o.OffsiteKey
			} else if o.OffsiteKey != "" {
				_ = s.leaveCopy(ctx, o.OffsiteKey)
			}
			dctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			_ = s.hub.RequestOK(dctx, o.holder(node), protocol.RequestDeleteBackup, req, nil, nil)
			cancel()
		}
	}
}

// changeOwnBackups changes the records of Servera's own backups, one change at a time.
func (s *Server) changeOwnBackups(ctx context.Context, change func([]controlPlaneBackup) []controlPlaneBackup) error {
	return s.store.tx(ctx, func(tx pgx.Tx) error { return s.changeOwnBackupsIn(ctx, tx, change) })
}

func (s *Server) changeOwnBackupsIn(ctx context.Context, tx pgx.Tx, change func([]controlPlaneBackup) []controlPlaneBackup) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, settingControlPlaneBackups); err != nil {
		return err
	}
	var list []controlPlaneBackup
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, settingControlPlaneBackups).Scan(&raw); err == nil {
		err = json.Unmarshal(raw, &list)
		if err != nil {
			return err
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if list = change(list); len(list) == 0 {
		return nil
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_at=now()`, settingControlPlaneBackups, raw)
	return err
}

// copyOwnBackup copies the newest good one elsewhere when it is not there: it is from before there
// was a storage, or the storage did not take it. Without it a new server has the copies of every
// database and volume, and does not know what they belong to.
func (s *Server) copyOwnBackup(ctx context.Context, place string, upload func(location, key string) error) {
	var list []controlPlaneBackup
	_ = s.store.GetSetting(ctx, settingControlPlaneBackups, &list)
	i := slices.IndexFunc(list, controlPlaneBackup.good)
	if i < 0 || list[i].Offsite == "uploaded" {
		return
	}
	location, key := list[i].Location, list[i].Location+".age"
	failed := upload(location, key)
	if errors.Is(failed, ErrNodeOffline) {
		return
	}
	if err := s.store.inPlace(ctx, place, func(tx pgx.Tx, still bool) error {
		if !still {
			return nil // it went to the storage before this one; the next round copies it here
		}
		return s.changeOwnBackupsIn(ctx, tx, func(list []controlPlaneBackup) []controlPlaneBackup {
			for i := range list {
				if b := &list[i]; b.Location == location {
					b.Offsite, b.OffsiteKey, b.Error = "uploaded", key, ""
					if failed != nil {
						b.Offsite, b.Error = "failed", failed.Error()
					}
				}
			}
			return list
		})
	}); err != nil {
		s.log.Error("record the copy of Servera's own backup", "err", err)
	}
}

// keepOwnBackups splits the records, newest first, into what stays and what goes. The newest 14 good
// backups stay, however many have failed since: two weeks of failures must not delete the last ones
// that can be restored. A failure holds nothing, and stays only among the newest records.
func keepOwnBackups(list []controlPlaneBackup) (keep, old []controlPlaneBackup) {
	good := 0
	for i, b := range list {
		if !b.good() && i < controlPlaneBackupsKept || b.good() && good < controlPlaneBackupsKept {
			keep = append(keep, b)
		} else {
			old = append(old, b)
		}
		if b.good() {
			good++
		}
	}
	return keep, old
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
		// A new home has none on its own server yet.
		moved := s.home().MovedAt
		// And none that opens with the new key, once the secrets were replaced (ADR 0116).
		var rotated secretsRotated
		_ = s.store.GetSetting(ctx, settingSecretsRotated, &rotated)
		if len(list) == 0 || time.Since(list[0].CreatedAt) > 25*time.Hour || moved != nil && list[0].CreatedAt.Before(*moved) || list[0].CreatedAt.Before(rotated.At) {
			next = time.Now().Add(2 * time.Minute)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		for s.held() { // Servera is about to move, or stays after all
			sleepCtx(ctx, 5*time.Second)
		}
		run, err := s.beginOwnBackup(ctx)
		if errors.Is(err, errOwnBackupRuns) {
			continue // somebody asked for one just now: it is today's
		}
		if err == nil {
			_, err = run()
		}
		if err != nil {
			s.log.Error("control-plane backup failed", "err", err)
			s.dispatchChannels(ctx, &Event{ID: ids.New(), Type: EventControlPlaneBkp, Timestamp: time.Now().UTC(), URL: s.publicURL() + "/settings",
				Message: "Servera's own backup failed: " + words.Cut(words.Why(err.Error()).String(), 200) + " Without it, projects and settings are lost with the server."})
		}
	}
}

func (s *Server) listControlPlaneBackups(w http.ResponseWriter, r *http.Request) {
	list := []controlPlaneBackup{}
	_ = s.store.GetSetting(r.Context(), settingControlPlaneBackups, &list)
	writeJSON(w, http.StatusOK, list)
}

type ownBackupParams struct {
	Wait bool `query:"wait" json:"-" default:"true" description:"Set to false to be answered at once. While it is made, ownBackupSince of GET /settings/backups/overview says since when."`
}

// createControlPlaneBackup waits for the backup unless told not to: apps from before that was possible
// read it from the answer.
func (s *Server) createControlPlaneBackup(w http.ResponseWriter, r *http.Request) {
	run, err := s.beginOwnBackup(r.Context())
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, nil, "control_plane.backup", "settings", nil, nil)
	if r.URL.Query().Get("wait") == "false" {
		go func() {
			if _, err := run(); err != nil {
				s.log.Warn("backup of Servera's own database failed", "err", err)
			}
		}()
		writeJSON(w, http.StatusAccepted, pendingResponse{Status: "pending"})
		return
	}
	b, err := run()
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, b)
}
