package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/tayfunerbilen/servera/internal/offsite"
)

// Off-site copies of bucket contents (ADR 0017). Every hour, each bucket's new and changed
// objects are encrypted to the installation's backup key and stored on the backup target under
// buckets/<environment>/<service>/objects/<sha256 of the key>.age. An encrypted manifest maps
// object keys to those files, so a bucket can be restored from the off-site copy alone (with the
// recovery key). Objects deleted from the bucket stay in the copy for bucketMirrorKeepDeleted.

const (
	bucketMirrorInterval    = time.Hour
	bucketMirrorKeepDeleted = 30 * 24 * time.Hour
)

type bucketManifest struct {
	Bucket    string                    `json:"bucket"`
	UpdatedAt time.Time                 `json:"updatedAt"`
	Objects   map[string]mirroredObject `json:"objects"`
}

type mirroredObject struct {
	ETag        string     `json:"etag"`
	Size        int64      `json:"size"`
	ContentType string     `json:"contentType,omitempty"`
	File        string     `json:"file"`
	MirroredAt  time.Time  `json:"mirroredAt"`
	DeletedAt   *time.Time `json:"deletedAt,omitempty"`
}

func bucketMirrorPrefix(serviceID, envID uuid.UUID) string {
	return fmt.Sprintf("buckets/%s/%s", envID, serviceID)
}

func objectFile(prefix, key string) string {
	h := sha256.Sum256([]byte(key))
	return prefix + "/objects/" + hex.EncodeToString(h[:]) + ".age"
}

// bucketClient is an S3 client for one bucket with a temporary key (read, or read and write),
// and a function that revokes the key.
func (s *Server) bucketClient(ctx context.Context, b BucketInstance, purpose string) (*minio.Client, func(), error) {
	key, err := s.garage.createKey(ctx, "servera "+purpose+" "+b.BucketName)
	if err != nil {
		return nil, nil, err
	}
	done := func() { _ = s.garage.deleteKey(context.Background(), key.AccessKeyID) }
	if err := s.garage.allow(ctx, b.GarageBucketID, key.AccessKeyID); err != nil {
		done()
		return nil, nil, err
	}
	mc, err := minio.New(s.cfg.StorageS3Addr, &minio.Options{
		Creds: credentials.NewStaticV4(key.AccessKeyID, *key.SecretAccessKey, ""), Region: storageRegion,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		done()
		return nil, nil, err
	}
	return mc, done, nil
}

func loadManifest(ctx context.Context, st offsite.Store, identity, prefix string) (*bucketManifest, error) {
	m := &bucketManifest{Objects: map[string]mirroredObject{}}
	// List takes a directory: look for the manifest among the bucket's files.
	keys, err := st.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	found := false
	for _, k := range keys {
		if strings.HasSuffix(k, prefix+"/manifest.json.age") {
			found = true
			break
		}
	}
	if !found {
		return m, nil // first copy
	}
	var buf bytes.Buffer
	if _, err := offsite.Download(ctx, st, identity, prefix+"/manifest.json.age", &buf); err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	if err := json.Unmarshal(buf.Bytes(), m); err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	if m.Objects == nil {
		m.Objects = map[string]mirroredObject{}
	}
	return m, nil
}

func saveManifest(ctx context.Context, st offsite.Store, recipient, prefix string, m *bucketManifest) error {
	m.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = offsite.Upload(ctx, st, recipient, prefix+"/manifest.json.age", bytes.NewReader(raw))
	return err
}

type mirrorStats struct {
	Objects  int `json:"objects"`
	Uploaded int `json:"uploaded"`
	Deleted  int `json:"deleted"`
}

// mirrorBucket brings the off-site copy of one bucket up to date.
func (s *Server) mirrorBucket(ctx context.Context, st offsite.Store, identity, recipient string, b BucketInstance) (mirrorStats, error) {
	var stats mirrorStats
	prefix := bucketMirrorPrefix(b.ServiceID, b.EnvironmentID)
	m, err := loadManifest(ctx, st, identity, prefix)
	if err != nil {
		return stats, err
	}
	m.Bucket = b.BucketName
	mc, done, err := s.bucketClient(ctx, b, "mirror")
	if err != nil {
		return stats, err
	}
	defer done()

	seen := map[string]bool{}
	for o := range mc.ListObjects(ctx, b.BucketName, minio.ListObjectsOptions{Recursive: true}) {
		if o.Err != nil {
			return stats, o.Err
		}
		seen[o.Key] = true
		stats.Objects++
		if prev, ok := m.Objects[o.Key]; ok && prev.ETag == o.ETag && prev.DeletedAt == nil {
			continue
		}
		obj, err := mc.GetObject(ctx, b.BucketName, o.Key, minio.GetObjectOptions{})
		if err != nil {
			return stats, err
		}
		info, err := obj.Stat()
		if err != nil {
			obj.Close()
			return stats, err
		}
		file := objectFile(prefix, o.Key)
		_, err = offsite.Upload(ctx, st, recipient, file, obj)
		obj.Close()
		if err != nil {
			return stats, fmt.Errorf("copy %s: %w", o.Key, err)
		}
		// The listing's ETag is what the next run compares with.
		m.Objects[o.Key] = mirroredObject{ETag: o.ETag, Size: info.Size, ContentType: info.ContentType, File: file, MirroredAt: time.Now().UTC()}
		stats.Uploaded++
		// Save progress now and then, so a long first copy resumes where it stopped.
		if stats.Uploaded%500 == 0 {
			if err := saveManifest(ctx, st, recipient, prefix, m); err != nil {
				return stats, err
			}
		}
	}
	live := 0
	for _, o := range m.Objects {
		if o.DeletedAt == nil {
			live++
		}
	}
	if stats.Objects == 0 && live > 0 {
		// An empty bucket whose copy is not empty is more likely lost data (a new disk, a server
		// rebuilt from backups) than a deliberate cleanup: keep the copy intact for a restore.
		_ = saveManifest(ctx, st, recipient, prefix, m)
		return stats, fmt.Errorf("the bucket is empty but its off-site copy has %d object(s): not marking them deleted; restore from the copy, or delete them from the copy by emptying the bucket again after restoring", live)
	}
	now := time.Now().UTC()
	for key, o := range m.Objects {
		switch {
		case seen[key]:
		case o.DeletedAt == nil:
			o.DeletedAt = &now
			m.Objects[key] = o
		case now.Sub(*o.DeletedAt) > bucketMirrorKeepDeleted:
			if err := st.Delete(ctx, o.File); err == nil {
				delete(m.Objects, key)
				stats.Deleted++
			}
		}
	}
	return stats, saveManifest(ctx, st, recipient, prefix, m)
}

var bucketMirrorRunning sync.Mutex

// mirrorBuckets copies every live bucket off-site; with no backup target it does nothing.
func (s *Server) mirrorBuckets(ctx context.Context, only *BucketInstance) (map[string]mirrorStats, error) {
	if !s.storageEnabled() {
		return nil, errStorageDisabled
	}
	bucketMirrorRunning.Lock()
	defer bucketMirrorRunning.Unlock()
	target, err := s.backupTarget(ctx)
	if err != nil || target == nil {
		if err == nil {
			err = errors.New("no off-site backup target is configured (Settings → Backups)")
		}
		return nil, err
	}
	identity, recipient, err := s.backupIdentity(ctx)
	if err != nil {
		return nil, err
	}
	st, err := offsite.Open(ctx, *target)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	var buckets []BucketInstance
	if only != nil {
		buckets = []BucketInstance{*only}
	} else if buckets, err = s.store.LiveBuckets(ctx); err != nil {
		return nil, err
	}
	out := map[string]mirrorStats{}
	for _, b := range buckets {
		stats, err := s.mirrorBucket(ctx, st, identity, recipient, b)
		msg := ""
		if err != nil {
			msg = err.Error()
			s.log.Warn("buckets: off-site copy failed", "bucket", b.BucketName, "err", err)
		}
		_, _ = s.store.db.Exec(ctx, `UPDATE bucket_instances SET mirrored_at=CASE WHEN $3='' THEN now() ELSE mirrored_at END,
			mirror_error=$3, mirror_objects=CASE WHEN $3='' THEN $4 ELSE mirror_objects END WHERE service_id=$1 AND environment_id=$2`,
			b.ServiceID, b.EnvironmentID, msg, stats.Objects)
		if err != nil && only != nil {
			return nil, err
		}
		out[b.BucketName] = stats
	}
	return out, nil
}

func (s *Store) LiveBuckets(ctx context.Context) ([]BucketInstance, error) {
	rows, err := s.db.Query(ctx, `SELECT `+bucketCols+` FROM bucket_instances WHERE revoked_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BucketInstance
	for rows.Next() {
		b, err := s.scanBucket(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Server) runBucketMirror(ctx context.Context) {
	t := time.NewTicker(bucketMirrorInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if target, err := s.backupTarget(ctx); err == nil && target != nil && s.storageEnabled() {
				_, _ = s.mirrorBuckets(ctx, nil)
			}
		}
	}
}

// restoreBucket writes every object of the off-site copy (not deleted ones) back into the
// bucket, overwriting objects with the same key. Objects that exist only in the bucket stay.
func (s *Server) restoreBucket(ctx context.Context, b BucketInstance) (int, error) {
	target, err := s.backupTarget(ctx)
	if err != nil || target == nil {
		if err == nil {
			err = errors.New("no off-site backup target is configured")
		}
		return 0, err
	}
	identity, _, err := s.backupIdentity(ctx)
	if err != nil {
		return 0, err
	}
	st, err := offsite.Open(ctx, *target)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	prefix := bucketMirrorPrefix(b.ServiceID, b.EnvironmentID)
	m, err := loadManifest(ctx, st, identity, prefix)
	if err != nil {
		return 0, err
	}
	if len(m.Objects) == 0 {
		return 0, errors.New("the off-site copy of this bucket is empty or does not exist yet")
	}
	mc, done, err := s.bucketClient(ctx, b, "restore")
	if err != nil {
		return 0, err
	}
	defer done()
	n := 0
	for key, o := range m.Objects {
		if o.DeletedAt != nil {
			continue
		}
		var buf bytes.Buffer // objects are restored one at a time; large ones are streamed below
		if o.Size > 64<<20 {
			if err := restoreLarge(ctx, st, identity, mc, b.BucketName, key, o); err != nil {
				return n, err
			}
			n++
			continue
		}
		if _, err := offsite.Download(ctx, st, identity, o.File, &buf); err != nil {
			return n, fmt.Errorf("read %s: %w", key, err)
		}
		if _, err := mc.PutObject(ctx, b.BucketName, key, &buf, int64(buf.Len()), minio.PutObjectOptions{ContentType: o.ContentType}); err != nil {
			return n, fmt.Errorf("write %s: %w", key, err)
		}
		n++
	}
	return n, nil
}

// restoreLarge streams a large object from the off-site copy into the bucket.
func restoreLarge(ctx context.Context, st offsite.Store, identity string, mc *minio.Client, bucket, key string, o mirroredObject) error {
	pr, pw := io.Pipe()
	go func() {
		_, err := offsite.Download(ctx, st, identity, o.File, pw)
		pw.CloseWithError(err)
	}()
	_, err := mc.PutObject(ctx, bucket, key, pr, -1, minio.PutObjectOptions{ContentType: o.ContentType, PartSize: 64 << 20})
	_ = pr.CloseWithError(err)
	if err != nil {
		return fmt.Errorf("write %s: %w", key, err)
	}
	return nil
}

// ---- API ----------------------------------------------------------------------------------------

// POST /services/{id}/bucket/mirror?environment=  copies the bucket off-site now.
func (s *Server) mirrorBucketNow(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	b, err := s.store.GetBucketInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	stats, err := s.mirrorBuckets(r.Context(), &b)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, &sv.ProjectID, "bucket.mirror", "service", &sv.ID, map[string]any{"environment": env.ID})
	writeJSON(w, http.StatusOK, stats[b.BucketName])
}

// POST /services/{id}/bucket/restore?environment=  restores the bucket from its off-site copy in
// the background; GET /services/{id}/bucket shows the progress.
func (s *Server) restoreBucketNow(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	b, err := s.store.GetBucketInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// After a disaster recovery the control plane knows the bucket but storage does not: create it
	// again (same name, new key) and give the services that use it the new key.
	b, recreated, err := s.reprovisionBucket(r.Context(), b)
	if err != nil {
		s.fail(w, err)
		return
	}
	if recreated {
		s.redeployReferencing(r.Context(), sv, env.ID, "bucket-recreated")
	}
	tag, err := s.store.db.Exec(r.Context(), `UPDATE bucket_instances SET restore_state='running', restore_detail='Restoring from the off-site copy'
		WHERE service_id=$1 AND environment_id=$2 AND restore_state<>'running'`, sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusConflict, "a restore of this bucket is already running")
		return
	}
	s.audit(r, &sv.ProjectID, "bucket.restore", "service", &sv.ID, map[string]any{"environment": env.ID})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
		defer cancel()
		n, err := s.restoreBucket(ctx, b)
		state, detail := "succeeded", fmt.Sprintf("Restored %d object(s)", n)
		if err != nil {
			state, detail = "failed", fmt.Sprintf("Restored %d object(s), then: %v", n, err)
		}
		_, _ = s.store.db.Exec(context.Background(), `UPDATE bucket_instances SET restore_state=$3, restore_detail=$4 WHERE service_id=$1 AND environment_id=$2`,
			sv.ID, env.ID, state, detail)
	}()
	w.WriteHeader(http.StatusAccepted)
}

type bucketBackupInfo struct {
	MirroredAt      *time.Time `json:"mirroredAt"`
	MirrorError     string     `json:"mirrorError"`
	MirroredObjects int64      `json:"mirroredObjects"`
	RestoreState    string     `json:"restoreState" enum:"running,succeeded,failed,"`
	RestoreDetail   string     `json:"restoreDetail"`
}

// bucketBackupStatus adds the off-site copy and restore state to GET /services/{id}/bucket.
func (s *Store) bucketBackupStatus(ctx context.Context, serviceID, envID uuid.UUID) *bucketBackupInfo {
	var info bucketBackupInfo
	err := s.db.QueryRow(ctx, `SELECT mirrored_at, mirror_error, mirror_objects, restore_state, restore_detail FROM bucket_instances
		WHERE service_id=$1 AND environment_id=$2`, serviceID, envID).
		Scan(&info.MirroredAt, &info.MirrorError, &info.MirroredObjects, &info.RestoreState, &info.RestoreDetail)
	if err != nil {
		return nil
	}
	info.RestoreDetail = strings.TrimSpace(info.RestoreDetail)
	return &info
}

// reprovisionBucket creates a bucket again in storage when it is missing there (a new storage
// disk, or a control plane restored on a new server), with the same name and a new key.
func (s *Server) reprovisionBucket(ctx context.Context, b BucketInstance) (BucketInstance, bool, error) {
	if _, err := s.garage.bucketInfo(ctx, b.GarageBucketID); err == nil {
		return b, false, nil
	} else if !strings.Contains(err.Error(), "404") {
		return b, false, err
	}
	if err := s.garage.ensureLayout(ctx); err != nil {
		return b, false, err
	}
	id, err := s.garage.createBucket(ctx, b.BucketName)
	if err != nil {
		return b, false, err
	}
	key, err := s.garage.createKey(ctx, "servera "+b.BucketName)
	if err != nil {
		return b, false, err
	}
	if err := s.garage.allow(ctx, id, key.AccessKeyID); err != nil {
		return b, false, err
	}
	if _, err := s.store.db.Exec(ctx, `UPDATE bucket_instances SET garage_bucket_id=$3 WHERE service_id=$1 AND environment_id=$2`,
		b.ServiceID, b.EnvironmentID, id); err != nil {
		return b, false, err
	}
	if err := s.store.SetBucketKey(ctx, b.ServiceID, b.EnvironmentID, key.AccessKeyID, *key.SecretAccessKey); err != nil {
		return b, false, err
	}
	b.GarageBucketID, b.AccessKeyID, b.Secret = id, key.AccessKeyID, *key.SecretAccessKey
	return b, true, nil
}
