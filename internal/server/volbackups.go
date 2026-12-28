package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// Backups of app volumes (ADR 0035): a tar of the volume, stored, copied off-site, kept and
// restored like a database's dumps, in the same table (kind 'volume').

const (
	// volumeBackupSchedule is a new app volume's: daily, the dashboard's "Every day".
	volumeBackupSchedule  = "17 3 * * *"
	volumeBackupRetention = 7
)

// withVolumeBackups turns daily backups on for an app service that gets a volume, unless it
// already has a schedule. Databases keep their own backups.
func withVolumeBackups(cfg model.ServiceConfig, kind string) model.ServiceConfig {
	if kind == "database" || cfg.Backup.Schedule != "" {
		return cfg
	}
	cfg.Backup.Schedule = volumeBackupSchedule
	if cfg.Backup.RetentionDays == 0 {
		cfg.Backup.RetentionDays = volumeBackupRetention
	}
	return cfg
}

// enableVolumeBackups is withVolumeBackups for a service that exists, in one environment.
func (s *Server) enableVolumeBackups(ctx context.Context, sv Service, envID uuid.UUID) {
	_, _ = s.store.ChangeInstanceConfig(ctx, sv.ID, envID, func(cfg *model.ServiceConfig) error {
		*cfg = withVolumeBackups(*cfg, sv.Kind)
		return nil
	})
}

// volumesToBackUp are the volumes of a service in an environment that exist on a server; only the one
// asked for, when one is. A volume that several services use is backed up with the one it belongs to.
func (s *Server) volumesToBackUp(ctx context.Context, serviceID, envID uuid.UUID, only *uuid.UUID) ([]Volume, error) {
	vols, err := s.store.ServiceVolumes(ctx, serviceID, envID)
	if err != nil {
		return nil, err
	}
	if only != nil {
		vols = slices.DeleteFunc(vols, func(v Volume) bool { return v.ID != *only })
	}
	if len(vols) == 0 {
		return nil, errors.New("this service has no volume")
	}
	if v := vols[len(vols)-1]; !v.ownedBy(serviceID) { // its own come first
		vols = slices.DeleteFunc(vols, func(v Volume) bool { return !v.ownedBy(serviceID) })
		if len(vols) == 0 {
			owner, err := s.store.GetService(ctx, *v.ServiceID)
			if err != nil {
				return nil, err
			}
			return nil, conflictError{fmt.Errorf("%s is backed up with %s", v.Name, owner.Name)}
		}
	}
	vols = slices.DeleteFunc(vols, func(v Volume) bool { return v.NodeID == nil })
	if len(vols) == 0 {
		return nil, errors.New("the volume does not exist on a server yet: deploy the service first")
	}
	return vols, nil
}

// beginVolumeBackups puts a backup of every volume of a service on record, or only of the one asked for,
// and then makes them one after the other. One that fails keeps none of the others from being made; it is
// the one that is returned.
func (s *Server) beginVolumeBackups(ctx context.Context, sv Service, envID uuid.UUID, only *uuid.UUID, trigger string) (*startedBackup, error) {
	vols, err := s.volumesToBackUp(ctx, sv.ID, envID, only)
	if err != nil {
		return nil, err
	}
	of := func(v Volume, err error) error {
		if err != nil && len(vols) > 1 {
			return fmt.Errorf("%s: %w", v.Name, err)
		}
		return err
	}
	sb := &startedBackup{}
	var backups []Backup
	var begun []Volume
	var refused error
	for _, v := range vols {
		b, err := s.beginVolumeBackup(ctx, sv, v, envID, trigger)
		if err != nil {
			refused = errors.Join(refused, of(v, err))
			continue
		}
		sb.made, backups, begun = append(sb.made, b.ID), append(backups, b), append(begun, v)
	}
	if len(backups) == 0 {
		return nil, refused
	}
	sb.finish = func(ctx context.Context) (Backup, error) {
		var first Backup
		var failed error
		for i, b := range backups {
			b, err := s.makeVolumeBackup(ctx, sv, begun[i], b)
			if i == 0 || (failed == nil && err != nil) {
				first = b
			}
			failed = errors.Join(failed, of(begun[i], err))
		}
		return first, errors.Join(refused, failed)
	}
	return sb, nil
}

// runVolumeBackup backs up one volume.
func (s *Server) runVolumeBackup(ctx context.Context, sv Service, v Volume, envID uuid.UUID, trigger string) (Backup, error) {
	b, err := s.beginVolumeBackup(ctx, sv, v, envID, trigger)
	if err != nil {
		return Backup{}, err
	}
	return s.makeVolumeBackup(ctx, sv, v, b)
}

func (s *Server) beginVolumeBackup(ctx context.Context, sv Service, v Volume, envID uuid.UUID, trigger string) (Backup, error) {
	if !s.hub.Online(*v.NodeID) {
		return Backup{}, errors.New("the server that keeps the volume is offline")
	}
	return s.store.CreateVolumeBackup(ctx, v, sv.ID, envID, trigger)
}

// makeVolumeBackup archives one volume on the server that keeps it.
func (s *Server) makeVolumeBackup(ctx context.Context, sv Service, v Volume, b Backup) (Backup, error) {
	envID := b.EnvironmentID
	inst, err := s.store.GetInstance(ctx, sv.ID, envID)
	if err != nil {
		_ = s.store.FinishBackup(context.WithoutCancel(ctx), b.ID, "failed", err.Error(), "", "", 0)
		return b, err
	}
	_ = s.store.SetBackupRunning(ctx, b.ID, *v.NodeID)
	b.Location = fmt.Sprintf("%s/%s/%s-%s.tar.gz", envID, sv.ID, time.Now().UTC().Format("20060102T150405Z"), b.ID)
	req := protocol.VolumeBackupRequest{BackupID: b.ID.String(), Volume: v.DockerName(), Target: b.Location, Pause: inst.Config.Backup.Pause}
	if t, err := s.backupTarget(ctx); err == nil && t != nil {
		req.Offsite, req.OffsiteKey = t, offsiteKey(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()
	var res protocol.VolumeBackupResult
	if err := s.hub.RequestOK(ctx, *v.NodeID, protocol.RequestVolumeBackup, req, nil, &res); err != nil {
		msg := err.Error()
		if strings.Contains(msg, "unknown request kind") {
			msg = "this server's agent is older than volume backups: update Servera on it (Settings → Updates → Update Servers)"
		}
		_ = s.store.FinishBackup(context.Background(), b.ID, "failed", msg, "", "", 0)
		b.Status, b.StatusDetail = "failed", msg
		s.emitBackupFailed(b, msg)
		return b, errors.New(msg)
	}
	_ = s.store.FinishBackup(context.Background(), b.ID, "succeeded", changedNote(res.Changed), res.Location, res.SHA256, res.SizeBytes)
	if req.Offsite != nil {
		status, detail := "uploaded", ""
		if res.OffsiteError != "" {
			status, detail = "failed", res.OffsiteError
			s.emitBackupFailed(b, "the backup succeeded, but copying it elsewhere failed and is tried again: "+res.OffsiteError)
		}
		_ = s.store.SetBackupOffsite(context.Background(), b.ID, req.Offsite.Place(), req.OffsiteKey, status, detail)
	}
	return s.store.GetBackup(context.Background(), b.ID)
}

// changedNote says which files changed while a running app's volume was copied: their copies may
// not be whole (a database file mid-write), which pausing the app for the copy avoids.
func changedNote(changed []string) string {
	if len(changed) == 0 {
		return ""
	}
	shown := firstN(changed, 3)
	more := ""
	if len(changed) > len(shown) {
		more = fmt.Sprintf(" and %d more", len(changed)-len(shown))
	}
	return fmt.Sprintf("%s changed while copied: %s%s. Pause the app during backups to copy them whole.",
		plural(len(changed), "file"), strings.Join(shown, ", "), more)
}

// volumeOf is which of a service's volumes a backup belongs to now: the one it is of or, once that is
// gone, the one that is mounted where it was. Nil when there is none.
func (s *Store) volumeOf(ctx context.Context, b Backup, vols []Volume) (*Volume, error) {
	at := func(is func(Volume) bool) *Volume {
		if i := slices.IndexFunc(vols, is); i >= 0 {
			return &vols[i]
		}
		return nil
	}
	if b.VolumeID == nil {
		// Its volume is deleted for good, and nothing says which it was.
		if len(vols) == 1 {
			return &vols[0], nil
		}
		return nil, nil
	}
	if v := at(func(v Volume) bool { return v.ID == *b.VolumeID }); v != nil {
		return v, nil
	}
	var mount string
	if err := s.db.QueryRow(ctx, `SELECT mount_path FROM volumes WHERE id=$1`, *b.VolumeID).Scan(&mount); err != nil {
		return nil, mapErr(err)
	}
	return at(func(v Volume) bool { return v.MountPath == mount }), nil
}

// withVolumes says of each backup which volume of today it belongs to.
func (s *Store) withVolumes(ctx context.Context, serviceID, envID uuid.UUID, list []Backup) error {
	if !slices.ContainsFunc(list, func(b Backup) bool { return b.Kind == "volume" }) {
		return nil
	}
	vols, err := s.OwnVolumes(ctx, serviceID, envID)
	if err != nil {
		return err
	}
	known := map[uuid.UUID]*uuid.UUID{}
	for i, b := range list {
		if b.Kind != "volume" {
			continue
		}
		var of uuid.UUID
		if b.VolumeID != nil {
			of = *b.VolumeID
		}
		now, ok := known[of]
		if !ok {
			v, err := s.volumeOf(ctx, b, vols)
			if err != nil {
				return err
			}
			if v != nil {
				now = &v.ID
			}
			known[of] = now
		}
		if now != nil {
			list[i].VolumeID = now
		}
	}
	return nil
}

// restoreVolumeBackup backs up what the volume holds now, then replaces it with the backup; the app
// stops for the restore and starts again after it.
func (s *Server) restoreVolumeBackup(ctx context.Context, b Backup) error {
	sv, err := s.store.GetService(ctx, b.ServiceID)
	if err != nil {
		return err
	}
	vols, err := s.volumesToBackUp(ctx, b.ServiceID, b.EnvironmentID, nil)
	if err != nil {
		return err
	}
	v, err := s.store.volumeOf(ctx, b, vols)
	if err != nil {
		return err
	}
	if v == nil {
		return errors.New("the volume this backup is of is not here any more")
	}
	if _, err := s.runVolumeBackup(ctx, sv, *v, b.EnvironmentID, "pre-restore"); err != nil {
		return fmt.Errorf("the backup of the current contents failed, so nothing was restored: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()
	return s.hub.RequestOK(ctx, *v.NodeID, protocol.RequestVolumeRestore, protocol.VolumeRestoreRequest{
		BackupID: b.ID.String(), Volume: v.DockerName(), Location: b.Location, SHA256: b.SHA256, Offsite: s.offsiteRef(ctx, b),
	}, nil, nil)
}
