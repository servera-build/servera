package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/tayfunerbilen/servera/internal/model"
)

// Object storage (ADR 0017): a service of kind "bucket" gets, in every environment it is
// deployed to, its own Garage bucket and an access key limited to that bucket.

const (
	bucketTemplate = "bucket"
	storageRegion  = "servera" // s3_region in garage.toml
)

// bucketPurgeDelay is how long a deleted bucket's data is kept after its keys are revoked: 48
// hours, so a mistaken delete can be undone. SERVERA_BUCKET_PURGE_SECONDS shortens it in tests.
func bucketPurgeDelay() time.Duration {
	if v, err := strconv.Atoi(os.Getenv("SERVERA_BUCKET_PURGE_SECONDS")); err == nil && v >= 0 {
		return time.Duration(v) * time.Second
	}
	return 48 * time.Hour
}

var errStorageDisabled = errors.New("object storage is not enabled on this installation (SERVERA_STORAGE_ADMIN_TOKEN is not set)")

// ---- Garage admin API -------------------------------------------------------------------------

type garageClient struct {
	url, token string
	http       *http.Client

	layoutMu sync.Mutex
	layoutOK bool
}

type garageKey struct {
	AccessKeyID     string  `json:"accessKeyId"`
	SecretAccessKey *string `json:"secretAccessKey"`
}

type garageBucket struct {
	ID      string `json:"id"`
	Objects int64  `json:"objects"`
	Bytes   int64  `json:"bytes"`
}

func (g *garageClient) call(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	u := strings.TrimSuffix(g.url, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return fmt.Errorf("object storage unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("object storage: %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// ensureLayout gives a fresh Garage node its storage role once: a new cluster has no layout
// and refuses every write until one is applied.
func (g *garageClient) ensureLayout(ctx context.Context) error {
	g.layoutMu.Lock()
	defer g.layoutMu.Unlock()
	if g.layoutOK {
		return nil
	}
	var st struct {
		LayoutVersion int64 `json:"layoutVersion"`
		Nodes         []struct {
			ID            string `json:"id"`
			DataPartition *struct {
				Total int64 `json:"total"`
			} `json:"dataPartition"`
		} `json:"nodes"`
	}
	if err := g.call(ctx, http.MethodGet, "/v2/GetClusterStatus", nil, nil, &st); err != nil {
		return err
	}
	if st.LayoutVersion > 0 {
		g.layoutOK = true
		return nil
	}
	if len(st.Nodes) == 0 {
		return errors.New("object storage has no node yet")
	}
	n := st.Nodes[0]
	capacity := int64(1 << 40) // a weight between nodes; the data partition size when known
	if n.DataPartition != nil && n.DataPartition.Total > 0 {
		capacity = n.DataPartition.Total
	}
	roles := map[string]any{"roles": []map[string]any{{"id": n.ID, "zone": "servera", "capacity": capacity, "tags": []string{}}}}
	if err := g.call(ctx, http.MethodPost, "/v2/UpdateClusterLayout", nil, roles, nil); err != nil {
		return err
	}
	if err := g.call(ctx, http.MethodPost, "/v2/ApplyClusterLayout", nil, map[string]int64{"version": st.LayoutVersion + 1}, nil); err != nil {
		return err
	}
	g.layoutOK = true
	return nil
}

func (g *garageClient) createBucket(ctx context.Context, name string) (string, error) {
	var b garageBucket
	err := g.call(ctx, http.MethodPost, "/v2/CreateBucket", nil, map[string]string{"globalAlias": name}, &b)
	return b.ID, err
}

func (g *garageClient) createKey(ctx context.Context, name string) (garageKey, error) {
	var k garageKey
	if err := g.call(ctx, http.MethodPost, "/v2/CreateKey", nil, map[string]any{"name": name, "neverExpires": true}, &k); err != nil {
		return k, err
	}
	if k.SecretAccessKey == nil || *k.SecretAccessKey == "" {
		return k, errors.New("object storage returned a key without its secret")
	}
	return k, nil
}

func (g *garageClient) allow(ctx context.Context, bucketID, keyID string) error {
	return g.call(ctx, http.MethodPost, "/v2/AllowBucketKey", nil, map[string]any{
		"bucketId": bucketID, "accessKeyId": keyID,
		"permissions": map[string]bool{"read": true, "write": true, "owner": true},
	}, nil)
}

func (g *garageClient) deleteKey(ctx context.Context, keyID string) error {
	err := g.call(ctx, http.MethodPost, "/v2/DeleteKey", url.Values{"id": {keyID}}, nil, nil)
	if err != nil && strings.Contains(err.Error(), "404") {
		return nil // already gone
	}
	return err
}

func (g *garageClient) bucketInfo(ctx context.Context, id string) (garageBucket, error) {
	var b garageBucket
	err := g.call(ctx, http.MethodGet, "/v2/GetBucketInfo", url.Values{"id": {id}}, nil, &b)
	return b, err
}

func (g *garageClient) deleteBucket(ctx context.Context, id string) error {
	_ = g.call(ctx, http.MethodPost, "/v2/CleanupIncompleteUploads", nil, map[string]any{"bucketId": id, "olderThanSecs": 0}, nil)
	err := g.call(ctx, http.MethodPost, "/v2/DeleteBucket", url.Values{"id": {id}}, nil, nil)
	if err != nil && strings.Contains(err.Error(), "404") {
		return nil
	}
	return err
}

// ---- store ------------------------------------------------------------------------------------

// BucketInstance is one environment's bucket of a bucket service.
type BucketInstance struct {
	ServiceID      uuid.UUID
	EnvironmentID  uuid.UUID
	BucketName     string
	GarageBucketID string
	AccessKeyID    string
	Secret         string
	CreatedAt      time.Time
}

func bucketAAD(serviceID, envID uuid.UUID) []byte {
	return append(append([]byte{}, serviceID[:]...), envID[:]...)
}

const bucketCols = `service_id, environment_id, bucket_name, garage_bucket_id, access_key_id, secret_enc, created_at`

func (s *Store) scanBucket(r pgx.Row) (BucketInstance, error) {
	var b BucketInstance
	var enc []byte
	if err := r.Scan(&b.ServiceID, &b.EnvironmentID, &b.BucketName, &b.GarageBucketID, &b.AccessKeyID, &enc, &b.CreatedAt); err != nil {
		return b, mapErr(err)
	}
	pt, err := s.box.Open(enc, bucketAAD(b.ServiceID, b.EnvironmentID))
	if err != nil {
		return b, err
	}
	b.Secret = string(pt)
	return b, nil
}

func (s *Store) GetBucketInstance(ctx context.Context, serviceID, envID uuid.UUID) (BucketInstance, error) {
	return s.scanBucket(s.db.QueryRow(ctx, `SELECT `+bucketCols+` FROM bucket_instances
		WHERE service_id=$1 AND environment_id=$2 AND revoked_at IS NULL`, serviceID, envID))
}

// EnvironmentBuckets returns the live bucket instances of an environment by service.
func (s *Store) EnvironmentBuckets(ctx context.Context, envID uuid.UUID) (map[uuid.UUID]BucketInstance, error) {
	rows, err := s.db.Query(ctx, `SELECT `+bucketCols+` FROM bucket_instances WHERE environment_id=$1 AND revoked_at IS NULL`, envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]BucketInstance{}
	for rows.Next() {
		b, err := s.scanBucket(rows)
		if err != nil {
			return nil, err
		}
		out[b.ServiceID] = b
	}
	return out, rows.Err()
}

func (s *Store) CreateBucketInstance(ctx context.Context, b BucketInstance) error {
	_, err := s.db.Exec(ctx, `INSERT INTO bucket_instances (service_id, environment_id, bucket_name, garage_bucket_id, access_key_id, secret_enc)
		VALUES ($1,$2,$3,$4,$5,$6)`, b.ServiceID, b.EnvironmentID, b.BucketName, b.GarageBucketID, b.AccessKeyID,
		s.box.Seal([]byte(b.Secret), bucketAAD(b.ServiceID, b.EnvironmentID)))
	return err
}

func (s *Store) SetBucketKey(ctx context.Context, serviceID, envID uuid.UUID, keyID, secret string) error {
	_, err := s.db.Exec(ctx, `UPDATE bucket_instances SET access_key_id=$3, secret_enc=$4 WHERE service_id=$1 AND environment_id=$2`,
		serviceID, envID, keyID, s.box.Seal([]byte(secret), bucketAAD(serviceID, envID)))
	return err
}

// ---- provisioning -----------------------------------------------------------------------------

func (s *Server) storageEnabled() bool { return s.cfg.StorageAdminToken != "" }

// storageHost is the public S3 endpoint's host name.
func (s *Server) storageHost() string { return "s3." + s.cfg.BaseDomain }

// storageEndpoint is the S3 endpoint apps use, through the edge.
func (s *Server) storageEndpoint() string {
	if s.cfg.StoragePublicURL != "" {
		return strings.TrimSuffix(s.cfg.StoragePublicURL, "/")
	}
	scheme := "https"
	if s.tlsMode(s.storageHost()) == "none" {
		scheme = "http"
	}
	return scheme + "://" + s.storageHost()
}

var bucketNameRe = regexp.MustCompile(`[^a-z0-9-]+`)

// newBucketName is a valid, unique S3 bucket name: the service slug and a random suffix.
func newBucketName(slug string) string {
	base := strings.Trim(bucketNameRe.ReplaceAllString(strings.ToLower(slug), "-"), "-")
	if len(base) > 40 {
		base = strings.Trim(base[:40], "-")
	}
	if len(base) < 3 {
		base = "bucket"
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return base + "-" + string(b)
}

// ensureBucket returns the environment's bucket of a bucket service, creating the bucket and
// its key on first use.
func (s *Server) ensureBucket(ctx context.Context, sv Service, envID uuid.UUID) (BucketInstance, bool, error) {
	if b, err := s.store.GetBucketInstance(ctx, sv.ID, envID); err == nil {
		return b, false, nil
	} else if !errors.Is(err, ErrNotFound) {
		return b, false, err
	}
	if !s.storageEnabled() {
		return BucketInstance{}, false, errStorageDisabled
	}
	if err := s.garage.ensureLayout(ctx); err != nil {
		return BucketInstance{}, false, err
	}
	name := newBucketName(sv.Slug)
	id, err := s.garage.createBucket(ctx, name)
	if err != nil {
		return BucketInstance{}, false, err
	}
	key, err := s.garage.createKey(ctx, "servera "+name)
	if err != nil {
		_ = s.garage.deleteBucket(ctx, id)
		return BucketInstance{}, false, err
	}
	if err := s.garage.allow(ctx, id, key.AccessKeyID); err != nil {
		_ = s.garage.deleteKey(ctx, key.AccessKeyID)
		_ = s.garage.deleteBucket(ctx, id)
		return BucketInstance{}, false, err
	}
	b := BucketInstance{ServiceID: sv.ID, EnvironmentID: envID, BucketName: name, GarageBucketID: id,
		AccessKeyID: key.AccessKeyID, Secret: *key.SecretAccessKey}
	if err := s.store.CreateBucketInstance(ctx, b); err != nil {
		_ = s.garage.deleteKey(ctx, key.AccessKeyID)
		_ = s.garage.deleteBucket(ctx, id)
		return BucketInstance{}, false, err
	}
	return b, true, nil
}

// bucketVariables are the provided variables of a bucket service, named like Railway's.
func (s *Server) bucketVariables(b BucketInstance) map[string]string {
	return map[string]string{
		"BUCKET":              b.BucketName,
		"ACCESS_KEY_ID":       b.AccessKeyID,
		"SECRET_ACCESS_KEY":   b.Secret,
		"REGION":              storageRegion,
		"ENDPOINT":            s.storageEndpoint(),
		"SERVERA_BUCKET_NAME": b.BucketName,
		"RAILWAY_BUCKET_NAME": b.BucketName,
	}
}

// deployBucket is a bucket service's whole deployment: the bucket exists, nothing runs.
func (d *deployer) deployBucket(ctx context.Context, dep Deployment, sv Service) {
	b, created, err := d.srv.ensureBucket(ctx, sv, dep.EnvironmentID)
	if err != nil {
		d.fail(dep, err)
		return
	}
	if created {
		d.logf(dep.ID, "deploy", "Created bucket %s", b.BucketName)
	} else {
		d.logf(dep.ID, "deploy", "Bucket %s is ready", b.BucketName)
	}
	if err := d.srv.store.ActivateDeployment(ctx, dep); err != nil {
		d.fail(dep, err)
		return
	}
	d.srv.reportStatus(dep, "success", "Bucket "+b.BucketName)
	d.srv.emitDeployment(dep, EventDeploymentSucceeded, "Bucket "+b.BucketName+" is ready")
}

// ---- deletion ---------------------------------------------------------------------------------

// reconcileBuckets revokes the keys of buckets whose service, environment or project was
// deleted, and removes their data once bucketPurgeDelay has passed.
func (s *Server) reconcileBuckets(ctx context.Context) {
	if !s.storageEnabled() {
		return
	}
	rows, err := s.store.db.Query(ctx, `SELECT bi.service_id, bi.environment_id, bi.access_key_id FROM bucket_instances bi
		JOIN services sv ON sv.id=bi.service_id JOIN environments e ON e.id=bi.environment_id JOIN projects p ON p.id=sv.project_id
		WHERE bi.revoked_at IS NULL AND (sv.deleted_at IS NOT NULL OR e.deleted_at IS NOT NULL OR p.deleted_at IS NOT NULL)`)
	if err != nil {
		s.log.Error("buckets: list deleted", "err", err)
		return
	}
	type rev struct {
		svc, env uuid.UUID
		key      string
	}
	revoke, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rev, error) {
		var x rev
		return x, r.Scan(&x.svc, &x.env, &x.key)
	})
	if err != nil {
		s.log.Error("buckets: list deleted", "err", err)
		return
	}
	for _, x := range revoke {
		if err := s.garage.deleteKey(ctx, x.key); err != nil {
			s.log.Warn("buckets: revoke key", "err", err)
			continue
		}
		_, _ = s.store.db.Exec(ctx, `UPDATE bucket_instances SET revoked_at=now() WHERE service_id=$1 AND environment_id=$2`, x.svc, x.env)
	}

	rows, err = s.store.db.Query(ctx, `SELECT bucket_name, garage_bucket_id FROM bucket_instances
		WHERE revoked_at IS NOT NULL AND revoked_at <= now()-make_interval(secs => $1)`, bucketPurgeDelay().Seconds())
	if err != nil {
		s.log.Error("buckets: list purgeable", "err", err)
		return
	}
	type purge struct{ name, id string }
	purges, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (purge, error) {
		var p purge
		return p, r.Scan(&p.name, &p.id)
	})
	for _, p := range purges {
		if err := s.purgeBucket(ctx, p.name, p.id); err != nil {
			s.log.Warn("buckets: purge", "bucket", p.name, "err", err)
			continue
		}
		_, _ = s.store.db.Exec(ctx, `DELETE FROM bucket_instances WHERE bucket_name=$1`, p.name)
		s.log.Info("buckets: removed deleted bucket", "bucket", p.name)
	}
}

// purgeBucket empties and deletes a bucket with a temporary key (its own key is gone).
func (s *Server) purgeBucket(ctx context.Context, name, id string) error {
	key, err := s.garage.createKey(ctx, "servera purge "+name)
	if err != nil {
		return err
	}
	defer func() { _ = s.garage.deleteKey(context.Background(), key.AccessKeyID) }()
	if err := s.garage.allow(ctx, id, key.AccessKeyID); err != nil {
		return err
	}
	mc, err := minio.New(s.cfg.StorageS3Addr, &minio.Options{
		Creds: credentials.NewStaticV4(key.AccessKeyID, *key.SecretAccessKey, ""), Region: storageRegion,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		return err
	}
	// Garage has no object versioning: a plain listing covers every object.
	var listErr error
	objects := make(chan minio.ObjectInfo)
	go func() {
		defer close(objects)
		for o := range mc.ListObjects(ctx, name, minio.ListObjectsOptions{Recursive: true}) {
			if o.Err != nil {
				listErr = o.Err
				return
			}
			objects <- o
		}
	}()
	for e := range mc.RemoveObjects(ctx, name, objects, minio.RemoveObjectsOptions{}) {
		if e.Err != nil {
			return e.Err
		}
	}
	if listErr != nil {
		return listErr
	}
	return s.garage.deleteBucket(ctx, id)
}

func (s *Server) runBucketJanitor(ctx context.Context) {
	s.reconcileBuckets(ctx) // catch up on what happened while the control plane was down
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.reconcileBuckets(ctx)
		}
	}
}

// ---- API ----------------------------------------------------------------------------------------

type bucketInfo struct {
	Bucket          string            `json:"bucket"`
	Endpoint        string            `json:"endpoint"`
	Region          string            `json:"region"`
	URLStyle        string            `json:"urlStyle" enum:"path"`
	CreatedAt       time.Time         `json:"createdAt"`
	AccessKeyID     *string           `json:"accessKeyId,omitempty" description:"Available to project members and admins."`
	SecretAccessKey *string           `json:"secretAccessKey,omitempty" description:"Available to project members and admins."`
	Objects         *int64            `json:"objects,omitempty"`
	SizeBytes       *int64            `json:"sizeBytes,omitempty"`
	Backup          *bucketBackupInfo `json:"backup,omitempty" description:"The off-site copy and the last restore from it."`
}

type resetBucketCredentialsResponse struct {
	AccessKeyID     string   `json:"accessKeyId"`
	SecretAccessKey string   `json:"secretAccessKey"`
	Redeployed      []string `json:"redeployed"`
}

// GET /services/{id}/bucket?environment=  credentials (members) and usage.
func (s *Server) getBucket(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if sv.Kind != "bucket" {
		writeError(w, http.StatusUnprocessableEntity, "this service is not a bucket")
		return
	}
	b, err := s.store.GetBucketInstance(r.Context(), sv.ID, env.ID)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "the bucket is not created in this environment yet: deploy it")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	out := bucketInfo{
		Bucket: b.BucketName, Endpoint: s.storageEndpoint(), Region: storageRegion,
		URLStyle: "path", CreatedAt: b.CreatedAt,
	}
	if s.authorizeProject(r, sv.ProjectID, "member") == nil {
		out.AccessKeyID, out.SecretAccessKey = &b.AccessKeyID, &b.Secret
	}
	if info, err := s.garage.bucketInfo(r.Context(), b.GarageBucketID); err == nil {
		out.Objects, out.SizeBytes = &info.Objects, &info.Bytes
	}
	out.Backup = s.store.bucketBackupStatus(r.Context(), sv.ID, env.ID)
	writeJSON(w, http.StatusOK, out)
}

// POST /services/{id}/bucket/credentials?environment=  issues a new key, revokes the old one
// and redeploys the services that reference the bucket.
func (s *Server) resetBucketCredentials(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if sv.Kind != "bucket" {
		writeError(w, http.StatusUnprocessableEntity, "this service is not a bucket")
		return
	}
	b, err := s.store.GetBucketInstance(r.Context(), sv.ID, env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	key, err := s.garage.createKey(r.Context(), "servera "+b.BucketName)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.garage.allow(r.Context(), b.GarageBucketID, key.AccessKeyID); err != nil {
		_ = s.garage.deleteKey(r.Context(), key.AccessKeyID)
		s.fail(w, err)
		return
	}
	if err := s.store.SetBucketKey(r.Context(), sv.ID, env.ID, key.AccessKeyID, *key.SecretAccessKey); err != nil {
		_ = s.garage.deleteKey(r.Context(), key.AccessKeyID)
		s.fail(w, err)
		return
	}
	if err := s.garage.deleteKey(r.Context(), b.AccessKeyID); err != nil {
		s.log.Warn("buckets: revoke old key", "err", err)
	}
	redeployed := s.redeployReferencing(r.Context(), sv, env.ID, "bucket-credentials")
	s.audit(r, &sv.ProjectID, "bucket.credentials.reset", "service", &sv.ID, map[string]any{"environment": env.ID, "redeployed": redeployed})
	writeJSON(w, http.StatusOK, resetBucketCredentialsResponse{
		AccessKeyID: key.AccessKeyID, SecretAccessKey: *key.SecretAccessKey, Redeployed: redeployed,
	})
}

// redeployReferencing redeploys the active services whose variables reference sv.
func (s *Server) redeployReferencing(ctx context.Context, sv Service, envID uuid.UUID, trigger string) []string {
	vars, err := s.store.ListVariables(ctx, envID, nil, true)
	if err != nil {
		return nil
	}
	svcs, _ := s.store.ListServices(ctx, sv.ProjectID)
	refRe := regexp.MustCompile(`(?i)\$\{\{\s*["']?\s*(` + regexp.QuoteMeta(sv.Slug) + `|` + regexp.QuoteMeta(sv.Name) + `)\s*["']?\s*\.`)
	dependents := map[uuid.UUID]bool{}
	for _, v := range vars {
		if !refRe.MatchString(v.Value) {
			continue
		}
		if v.ServiceID != nil {
			dependents[*v.ServiceID] = true
			continue
		}
		for _, o := range svcs { // a shared variable reaches every service
			dependents[o.ID] = true
		}
	}
	var out []string
	for _, o := range svcs {
		if o.ID == sv.ID || !dependents[o.ID] {
			continue
		}
		if err := s.redeployActive(ctx, o.ID, envID, trigger); err == nil {
			out = append(out, o.Name)
		}
	}
	return out
}

// bucketConfig is a bucket service's configuration: no source, nothing to build or run.
func bucketConfig() model.ServiceConfig { return model.ServiceConfig{} }
