package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tayfunerbilen/servera/internal/catalog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tayfunerbilen/servera/internal/ids"
	"github.com/tayfunerbilen/servera/internal/model"
	"github.com/tayfunerbilen/servera/internal/protocol"
)

// Rebuilds move a Postgres database to another image, major or collation (ADR 0027): the database
// is made read-only, a new cluster is initialised in a new directory on the same volume and loaded
// with every database, role and grant, the rows of every table are counted on both sides, and the
// service is switched to the new directory. The previous directory, its WAL and its image stay
// until the person finishes the rebuild: Roll Back is a restart onto them.

type rebuildDoc struct {
	FromImage     string `json:"fromImage"`
	ToImage       string `json:"toImage"`
	FromMajor     string `json:"fromMajor"`
	ToMajor       string `json:"toMajor"`
	FromVersion   string `json:"fromVersion"`
	ToVersion     string `json:"toVersion,omitempty"`
	FromPGData    string `json:"fromPgdata"`
	ToPGData      string `json:"toPgdata"`
	FromInitDB    string `json:"fromInitdb"`
	ToInitDB      string `json:"toInitdb"`
	FromCollation string `json:"fromCollation"`
	ToCollation   string `json:"toCollation"`
	FromPrefix    string `json:"fromPrefix"`
	ToPrefix      string `json:"toPrefix"`
	// Archive is where the previous cluster's local WAL archive waits (on the volume).
	Archive   string                 `json:"archive"`
	SizeBytes int64                  `json:"sizeBytes"`
	Tables    int                    `json:"tables"`
	Rows      int64                  `json:"rows"`
	Counts    []protocol.ImportCount `json:"counts,omitempty"`
	// Writes are the rows written since the switch, known when a Roll Back is asked for.
	Deployment *uuid.UUID `json:"deployment,omitempty"`
}

type Rebuild struct {
	ID            uuid.UUID  `json:"id"`
	ServiceID     uuid.UUID  `json:"serviceId"`
	EnvironmentID uuid.UUID  `json:"environmentId"`
	Status        string     `json:"status" enum:"running,failed,switched,rolled-back,finished"`
	Step          string     `json:"step" enum:"checking,read-only,copying,verifying,switching,rolling-back,"`
	Detail        string     `json:"detail"`
	Doc           rebuildDoc `json:"doc"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	SwitchedAt    *time.Time `json:"switchedAt"`
	FinishedAt    *time.Time `json:"finishedAt"`
}

// ---- store --------------------------------------------------------------------------------

const rebuildCols = `id,service_id,environment_id,status,step,detail,doc,created_at,updated_at,switched_at,finished_at`

func scanRebuild(r pgx.Row) (Rebuild, error) {
	var rb Rebuild
	var doc []byte
	err := r.Scan(&rb.ID, &rb.ServiceID, &rb.EnvironmentID, &rb.Status, &rb.Step, &rb.Detail, &doc, &rb.CreatedAt, &rb.UpdatedAt, &rb.SwitchedAt, &rb.FinishedAt)
	if err == nil {
		_ = json.Unmarshal(doc, &rb.Doc)
	}
	return rb, mapErr(err)
}

func (s *Store) CreateRebuild(ctx context.Context, id, serviceID, envID uuid.UUID, doc rebuildDoc, by *uuid.UUID) (Rebuild, error) {
	raw, _ := json.Marshal(doc)
	rb, err := scanRebuild(s.db.QueryRow(ctx, `INSERT INTO rebuilds (id,service_id,environment_id,step,doc,created_by) VALUES ($1,$2,$3,'checking',$4,$5) RETURNING `+rebuildCols,
		id, serviceID, envID, raw, by))
	if err != nil && strings.Contains(err.Error(), "rebuilds_open_idx") {
		return rb, conflictError{errors.New("this database already has a rebuild in progress: finish or roll it back first")}
	}
	return rb, err
}

func (s *Store) UpdateRebuild(ctx context.Context, rb Rebuild) error {
	raw, _ := json.Marshal(rb.Doc)
	_, err := s.db.Exec(ctx, `UPDATE rebuilds SET status=$2, step=$3, detail=$4, doc=$5, updated_at=now(),
		switched_at=CASE WHEN $2='switched' AND switched_at IS NULL THEN now() ELSE switched_at END,
		finished_at=CASE WHEN $2 IN ('failed','rolled-back','finished') THEN now() ELSE finished_at END
		WHERE id=$1`, rb.ID, rb.Status, rb.Step, rb.Detail, raw)
	return err
}

// LatestRebuild is a database's newest rebuild.
func (s *Store) LatestRebuild(ctx context.Context, serviceID, envID uuid.UUID) (Rebuild, error) {
	return scanRebuild(s.db.QueryRow(ctx, `SELECT `+rebuildCols+` FROM rebuilds WHERE service_id=$1 AND environment_id=$2 ORDER BY created_at DESC LIMIT 1`, serviceID, envID))
}

// walPrefixAt is the WAL prefix of the cluster a database ran on at t: rebuilds switch it, Roll
// Backs switch it back. "" when the database was never rebuilt (every backup is of its cluster).
func (s *Store) walPrefixAt(ctx context.Context, serviceID, envID uuid.UUID, t time.Time) string {
	rows, err := s.db.Query(ctx, `SELECT `+rebuildCols+` FROM rebuilds WHERE service_id=$1 AND environment_id=$2
		AND switched_at IS NOT NULL AND status IN ('switched','finished','rolled-back') ORDER BY switched_at`, serviceID, envID)
	if err != nil {
		return ""
	}
	rbs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Rebuild, error) { return scanRebuild(r) })
	if err != nil || len(rbs) == 0 {
		return ""
	}
	prefix := rbs[0].Doc.FromPrefix
	for _, rb := range rbs {
		if rb.SwitchedAt.After(t) {
			break
		}
		prefix = rb.Doc.ToPrefix
		if rb.Status == "rolled-back" && rb.FinishedAt != nil && !rb.FinishedAt.After(t) {
			prefix = rb.Doc.FromPrefix
		}
	}
	return prefix
}

// SwitchedRebuilds are an environment's rebuilds that are switched and not finished, by service.
func (s *Store) SwitchedRebuilds(ctx context.Context, envID uuid.UUID) map[uuid.UUID]Rebuild {
	out := map[uuid.UUID]Rebuild{}
	rows, err := s.db.Query(ctx, `SELECT `+rebuildCols+` FROM rebuilds WHERE environment_id=$1 AND status='switched'`, envID)
	if err != nil {
		return out
	}
	rbs, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Rebuild, error) { return scanRebuild(r) })
	for _, rb := range rbs {
		out[rb.ServiceID] = rb
	}
	return out
}

// RebuildsByStatus lists the rebuilds in a status, every database.
func (s *Store) RebuildsByStatus(ctx context.Context, status string) ([]Rebuild, error) {
	rows, err := s.db.Query(ctx, `SELECT `+rebuildCols+` FROM rebuilds WHERE status=$1 ORDER BY created_at`, status)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Rebuild, error) { return scanRebuild(r) })
}

// ---- what the database runs ---------------------------------------------------------------

// PGVersionInfo is what a running Postgres is and what it can become.
type PGVersionInfo struct {
	Major   string `json:"major"`
	Version string `json:"version"` // server_version, e.g. 18.1
	Image   string `json:"image"`
	// Support is how long the running release is supported (ADR 0029), when the catalog knows it.
	Support      *catalog.Support `json:"support,omitempty"`
	ServeraImage bool             `json:"serveraImage"`
	Collation    string           `json:"collation"`                // e.g. C.UTF-8 (builtin), en_US.utf8
	CodePoint    bool             `json:"codePoint"`                // sorts by code point (builtin or C, or any locale on Alpine's musl)
	KeepLocale   string           `json:"keepLocale"`               // a libc locale a rebuild can keep, else ""
	SizeBytes    int64            `json:"sizeBytes"`                // every database
	FreeBytes    int64            `json:"freeBytes"`                // on the volume
	NeedBytes    int64            `json:"needBytes"`                // free space a rebuild needs
	Targets      []string         `json:"targets" nullable:"false"` // majors it can be rebuilt to
	UpdateImage  string           `json:"updateImage"`              // a newer Servera image of the same major, else ""
	Rebuild      *Rebuild         `json:"rebuild"`                  // the open rebuild, or the last one
	PGData       string           `json:"pgdata"`
}

var pgVersionRe = regexp.MustCompile(`^(\d+)`)

func (s *Server) pgVersionInfo(ctx context.Context, t *dbTarget) (*PGVersionInfo, error) {
	out, _, err := s.pgRun(ctx, t, `\pset format unaligned
\pset tuples_only on
\pset fieldsep '|'
select current_setting('server_version'), (select sum(pg_database_size(datname)) from pg_database)::bigint,
  d.datlocprovider::text, d.datcollate, coalesce(to_jsonb(d)->>'datlocale', to_jsonb(d)->>'daticulocale', ''), current_setting('data_directory')
from pg_database d where d.datname = current_database();`, 30*time.Second)
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) < 6 {
		return nil, fmt.Errorf("unexpected answer from the database: %q", out)
	}
	info := &PGVersionInfo{Version: strings.Fields(f[0] + " ")[0], Image: imageName(t.dep.Image), PGData: f[5]} // "18.1 (Debian 18.1-1.pgdg13+1)" → 18.1
	info.Major = pgVersionRe.FindString(f[0])
	info.SizeBytes, _ = strconv.ParseInt(f[1], 10, 64)
	info.ServeraImage = serveraPostgres(info.Image)
	alpine := strings.Contains(info.Image, "alpine")
	switch f[2] {
	case "b":
		info.Collation, info.CodePoint = f[4]+" (builtin)", true
	case "i":
		info.Collation = f[4] + " (ICU)"
	default:
		info.Collation = f[3]
		info.CodePoint = alpine || f[3] == "C" || f[3] == "POSIX" || strings.EqualFold(f[3], "C.UTF-8") || strings.EqualFold(f[3], "C.utf8")
		if !info.CodePoint {
			info.KeepLocale = f[3]
		}
	}
	if res, err := s.dbExec(ctx, t, []string{"sh", "-c", `df -Pk /var/lib/postgresql | awk 'NR==2 { print $4 }'`}, nil, "", 30*time.Second); err == nil {
		kb, _ := strconv.ParseInt(strings.TrimSpace(res.Stdout), 10, 64)
		info.FreeBytes = kb << 10
	}
	info.NeedBytes = info.SizeBytes + info.SizeBytes/5 + 512<<20
	tpl, _ := templateByKey("postgres")
	for _, v := range tpl.Versions {
		// The same major only when there is something to change: the image, or a sorting to leave.
		if pgMajorAtLeast(v, mustAtoi(info.Major)+1) || (v == info.Major && (!info.ServeraImage || info.KeepLocale != "")) {
			info.Targets = append(info.Targets, v)
		}
	}
	if info.Targets == nil {
		info.Targets = []string{}
	}
	if info.ServeraImage {
		if img := s.postgresImage(info.Major); img != info.Image {
			info.UpdateImage = img
		}
	}
	if rb, err := s.store.LatestRebuild(ctx, t.sv.ID, t.env.ID); err == nil {
		info.Rebuild = &rb
	}
	info.Support = supportOf("postgres", info.Version)
	return info, nil
}

func mustAtoi(s string) int { n, _ := strconv.Atoi(s); return n }

var pgReleaseRe = regexp.MustCompile(`(\d+)\.(\d+)`)

// olderMinor reports whether an image's PostgreSQL (postgres --version) is an older release of the
// same major than the database's (server_version), and the image's release. A dump can carry
// what only the newer release knows (17.12's pg_attver column options, for one).
func olderMinor(imageVersion, dbVersion string) (bool, string) {
	img := pgReleaseRe.FindStringSubmatch(strings.TrimPrefix(imageVersion, "postgres (PostgreSQL) "))
	db := pgReleaseRe.FindStringSubmatch(dbVersion)
	if img == nil || db == nil || img[1] != db[1] {
		return false, ""
	}
	return mustAtoi(img[2]) < mustAtoi(db[2]), img[1] + "." + img[2]
}

// ---- starting a rebuild ----------------------------------------------------------------------

type dbRebuildRequest struct {
	serviceEnvParams
	Version   string `json:"version,omitempty"`                          // the major to run, e.g. "18"
	Collation string `json:"collation,omitempty" enum:"codepoint,keep,"` // "codepoint" (default) or "keep"
	// Image is a custom image to rebuild onto instead of Servera's (ADR 0027): its own major
	// decides, and Version, when given, must match it.
	Image string `json:"image,omitempty"`
}

// GET /services/{id}/database/version
func (s *Server) dbVersion(w http.ResponseWriter, r *http.Request) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if t.engine == "mysql" {
		info, err := s.mysqlVersionInfo(r.Context(), t)
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, info)
		return
	}
	if t.engine == "redis" {
		info, err := s.redisVersionInfo(r.Context(), t)
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, info)
		return
	}
	if err := needEngine(t, "postgres"); err != nil {
		s.fail(w, err)
		return
	}
	info, err := s.pgVersionInfo(r.Context(), t)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// POST /services/{id}/database/rebuild
func (s *Server) dbRebuild(w http.ResponseWriter, r *http.Request) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := needEngine(t, "postgres"); err != nil {
		s.fail(w, err)
		return
	}
	var in dbRebuildRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	uid := principal(r.Context()).UserID
	rb, err := s.startRebuild(r.Context(), t, in, &uid)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.rebuild", "service", &t.sv.ID, map[string]string{"from": rb.Doc.FromImage, "to": rb.Doc.ToImage, "collation": rb.Doc.ToCollation})
	writeJSON(w, http.StatusAccepted, rb)
}

func (s *Server) startRebuild(ctx context.Context, t *dbTarget, in dbRebuildRequest, by *uuid.UUID) (Rebuild, error) {
	if t.sv.StandbyOf != nil {
		return Rebuild{}, conflictError{errors.New("a standby is rebuilt from its database, not on its own")}
	}
	if _, err := s.store.StandbyOf(ctx, t.sv.ID, t.env.ID); err == nil {
		// A rebuild makes a new data directory; the standby follows the old one (ADR 0032).
		return Rebuild{}, conflictError{errors.New("this database has a standby: remove it, rebuild, then add a standby again")}
	}
	info, err := s.pgVersionInfo(ctx, t)
	if err != nil {
		return Rebuild{}, err
	}
	if info.Rebuild != nil && (info.Rebuild.Status == "running" || info.Rebuild.Status == "switched") {
		return Rebuild{}, conflictError{errors.New("this database already has a rebuild in progress: finish or roll it back first")}
	}
	in.Image = strings.TrimSpace(in.Image)
	var custom *protocol.PGProbeResult
	if in.Image != "" {
		if strings.ContainsAny(in.Image, " \t\n") {
			return Rebuild{}, validationError{errors.New("the image is a reference such as ghcr.io/acme/postgres:18")}
		}
		probe, err := s.pgProbe(ctx, *t.dep.NodeID, protocol.PGProbeRequest{Image: in.Image})
		if err != nil {
			return Rebuild{}, validationError{fmt.Errorf("check %s: %w", in.Image, err)}
		}
		if in.Version != "" && in.Version != probe.Major {
			return Rebuild{}, validationError{fmt.Errorf("%s runs PostgreSQL %s, not %s", in.Image, probe.Major, in.Version)}
		}
		if !probe.Bash || probe.PGData == "" {
			return Rebuild{}, validationError{fmt.Errorf("%s does not keep the official PostgreSQL image's contract (bash, its entrypoint and PGDATA)", in.Image)}
		}
		if facts := s.pgDataFactsOf(ctx, t, protocol.PGProbeResult{}); facts != nil && len(probe.Extensions) > 0 {
			var missing []string
			for _, e := range facts.Extensions {
				if !slices.Contains(probe.Extensions, e) {
					missing = append(missing, e)
				}
			}
			if len(missing) > 0 {
				return Rebuild{}, validationError{fmt.Errorf("the database uses %s, which %s does not include", strings.Join(missing, ", "), in.Image)}
			}
		}
		if older, has := olderMinor(probe.Version, info.Version); older {
			return Rebuild{}, validationError{fmt.Errorf("%s ships PostgreSQL %s, older than the database's %s: a copy only loads into the same or a newer release. Use a newer tag of the image",
				in.Image, has, info.Version)}
		}
		custom = &probe
		in.Version = probe.Major
	}
	if in.Version == "" {
		in.Version = info.Major
	}
	switch {
	case custom != nil:
		if pgMajorAtLeast(info.Major, mustAtoi(in.Version)+1) {
			return Rebuild{}, validationError{fmt.Errorf("%s runs PostgreSQL %s, and PostgreSQL %s cannot move back: a dump only loads into the same or a newer major", in.Image, in.Version, info.Major)}
		}
	case !slices.Contains(info.Targets, in.Version):
		if in.Version == info.Major {
			return Rebuild{}, validationError{errors.New("the database already runs that image, major and collation: nothing to rebuild")}
		}
		if pgMajorAtLeast(info.Major, mustAtoi(in.Version)+1) {
			return Rebuild{}, validationError{fmt.Errorf("PostgreSQL %s cannot move back to %s: a dump only loads into the same or a newer major", info.Major, in.Version)}
		}
		return Rebuild{}, validationError{fmt.Errorf("PostgreSQL %s is not offered", in.Version)}
	}
	locale := ""
	switch in.Collation {
	case "", "codepoint":
	case "keep":
		if info.KeepLocale == "" {
			return Rebuild{}, validationError{fmt.Errorf("the database sorts by code point already (%s): there is no other collation to keep", info.Collation)}
		}
		locale = info.KeepLocale
	default:
		return Rebuild{}, validationError{errors.New(`collation is "codepoint" or "keep"`)}
	}
	if info.FreeBytes > 0 && info.FreeBytes < info.NeedBytes {
		return Rebuild{}, validationError{fmt.Errorf("the volume has %s free; the rebuild needs about %s (the data, copied once). Grow the volume or free space first",
			humanBytes(info.FreeBytes), humanBytes(info.NeedBytes))}
	}
	if t.sv.Kind != "database" || engineOf(t.sv.Template) != "postgres" {
		return Rebuild{}, validationError{errors.New("rebuilds are for Postgres databases")}
	}
	vars, err := s.store.ListVariables(ctx, t.env.ID, &t.sv.ID, false)
	if err != nil {
		return Rebuild{}, err
	}
	fromInit := ""
	for _, v := range vars {
		if v.Key == "POSTGRES_INITDB_ARGS" {
			fromInit = v.Value
		}
	}
	toImage := s.postgresImage(in.Version)
	if custom != nil {
		toImage = in.Image
	}
	// A directory of its own, never the image's default: the official 18+ entrypoint refuses to
	// initialise its default directory while another cluster's data is on the volume, and the
	// current cluster is always there during a rebuild.
	id := ids.New()
	compact := strings.ReplaceAll(id.String(), "-", "")
	short := compact[len(compact)-12:] // the random end of the UUIDv7
	toPGData := "/var/lib/postgresql/" + in.Version + "/rebuild-" + short
	toCollation := "C.UTF-8 (builtin)"
	if locale != "" {
		toCollation = locale
	} else if !pgMajorAtLeast(in.Version, 17) {
		toCollation = "C.UTF-8"
	}
	doc := rebuildDoc{
		FromImage: info.Image, ToImage: toImage, FromMajor: info.Major, ToMajor: in.Version, FromVersion: info.Version,
		FromPGData: info.PGData, ToPGData: toPGData, FromInitDB: fromInit, ToInitDB: pgInitDBArgs(in.Version, locale),
		FromCollation: info.Collation, ToCollation: toCollation,
		FromPrefix: s.store.WALPrefix(ctx, t.sv.ID, t.env.ID), ToPrefix: walPrefix(t.sv.ID, t.env.ID) + "/" + short,
		Archive: walArchiveDir + "-" + short, SizeBytes: info.SizeBytes,
	}
	if doc.FromImage == doc.ToImage && doc.FromInitDB == doc.ToInitDB && info.CodePoint == (locale == "") {
		return Rebuild{}, validationError{errors.New("the database already runs that image, major and collation: nothing to rebuild")}
	}
	rb, err := s.store.CreateRebuild(ctx, id, t.sv.ID, t.env.ID, doc, by)
	if err != nil {
		return rb, err
	}
	go s.runRebuild(rb, *t, by)
	return rb, nil
}

// runRebuild copies, verifies and switches. Until the switch the running database is only made
// read-only; any failure makes it writable again and removes the new directory.
func (s *Server) runRebuild(rb Rebuild, t dbTarget, by *uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()
	step := func(st string) {
		rb.Step = st
		_ = s.store.UpdateRebuild(ctx, rb)
	}
	fail := func(err error) {
		s.log.Warn("database rebuild failed", "service", t.sv.Name, "err", err)
		s.pgWritable(ctx, &t)
		rb.Status, rb.Detail = "failed", err.Error()
		_ = s.store.UpdateRebuild(context.WithoutCancel(ctx), rb)
		s.emitRebuild(EventRebuildFailed, rb, "the rebuild failed and the database runs as before: "+err.Error())
	}

	step("read-only")
	if err := s.pgReadOnly(ctx, &t); err != nil {
		fail(fmt.Errorf("could not make the database read-only: %w", err))
		return
	}

	step("copying")
	exts := []string{}
	if inst, err := s.store.GetInstance(ctx, t.sv.ID, t.env.ID); err == nil && inst.Config.Database != nil {
		exts = inst.Config.Database.Extensions
	}
	var probe *protocol.PGProbeResult
	if !serveraPostgres(rb.Doc.ToImage) { // a custom image: keep the libraries it loads itself
		if p, err := s.pgProbe(ctx, *t.dep.NodeID, protocol.PGProbeRequest{Image: rb.Doc.ToImage}); err == nil {
			probe = &p
		}
	}
	var res protocol.PGRebuildResult
	err := s.hub.RequestOK(ctx, *t.dep.NodeID, protocol.RequestPGRebuild, protocol.PGRebuildRequest{
		Container: workloadName(t.sv.Slug, t.dep.ID, 0), Image: rb.Doc.ToImage, PGData: rb.Doc.ToPGData,
		InitDBArgs: rb.Doc.ToInitDB, Args: pgStartArgsWith(rb.Doc.ToImage, exts, probe),
	}, nil, &res)
	if err != nil {
		if strings.Contains(err.Error(), "unknown request kind") {
			err = errors.New("this server's agent is older than rebuilds: upgrade Servera on it")
		}
		fail(err)
		return
	}

	step("verifying")
	rb.Doc.Counts = res.Counts
	rb.Doc.Tables, rb.Doc.Rows = 0, 0
	var bad []string
	for _, c := range res.Counts {
		rb.Doc.Tables++
		if c.Target > 0 {
			rb.Doc.Rows += c.Target
		}
		if c.Source != c.Target || c.Target < 0 {
			bad = append(bad, fmt.Sprintf("%s (%d here, %d copied)", c.Name, c.Source, c.Target))
		}
	}
	if len(bad) > 0 {
		s.pgRemoveDir(ctx, &t, rb.Doc.ToPGData)
		if len(bad) > 5 {
			bad = append(bad[:5], fmt.Sprintf("and %d more", len(bad)-5))
		}
		fail(fmt.Errorf("the copy does not match: %s", strings.Join(bad, ", ")))
		return
	}

	step("switching")
	if err := s.switchCluster(ctx, &t, rb.Doc, true, by, "rebuild"); err != nil {
		// The new cluster did not come up: back onto the previous one.
		s.log.Warn("switching to the rebuilt cluster failed; back to the previous one", "service", t.sv.Name, "err", err)
		if berr := s.switchCluster(ctx, &t, rb.Doc, false, by, "rebuild"); berr != nil {
			rb.Status, rb.Detail = "failed", fmt.Sprintf("the rebuilt database did not start (%v), and going back failed too (%v): deploy the database to retry", err, berr)
			_ = s.store.UpdateRebuild(context.WithoutCancel(ctx), rb)
			return
		}
		s.pgRemoveDir(ctx, &t, rb.Doc.ToPGData)
		fail(fmt.Errorf("the rebuilt database did not start: %w", err))
		return
	}
	rb.Status, rb.Step, rb.Detail = "switched", "", ""
	rb.Doc.Deployment = &t.dep.ID
	_ = s.store.UpdateRebuild(ctx, rb)
	s.emitRebuild(EventRebuildSwitched, rb, fmt.Sprintf("runs PostgreSQL %s on the rebuilt data: %d tables, %d rows verified", rb.Doc.ToMajor, rb.Doc.Tables, rb.Doc.Rows))
	s.afterSwitch(ctx, t, rb.Doc)
}

// afterSwitch starts the new cluster's recovery chain: the previous cluster's last WAL goes
// off-site under its own prefix, and a base backup of the new cluster is taken.
func (s *Server) afterSwitch(ctx context.Context, t dbTarget, doc rebuildDoc) {
	if target, _ := s.backupTarget(ctx); target != nil {
		req := protocol.ShipWALRequest{Container: workloadName(t.sv.Slug, t.dep.ID, 0), ArchiveDir: doc.Archive, Prefix: doc.FromPrefix, Offsite: target}
		var res protocol.ShipWALResult
		if err := s.hub.RequestOK(ctx, *t.dep.NodeID, protocol.RequestShipWAL, req, nil, &res); err != nil {
			s.log.Warn("shipping the previous cluster's WAL failed", "service", t.sv.Name, "err", err)
		}
	}
	if _, err := s.runBackupKind(ctx, t.sv.ID, t.env.ID, "base", "rebuild"); err != nil {
		s.log.Warn("base backup after a rebuild failed", "service", t.sv.Name, "err", err)
	}
}

// switchCluster points the service at one cluster (the rebuilt one with toNew, else the previous
// one) and deploys it: image, data directory and its initialisation, WAL prefix, and the local WAL
// archive, which moves aside before the deploy (the old container stops before the new one starts,
// so neither cluster ever archives into the other's directory). t.dep becomes the new deployment.
func (s *Server) switchCluster(ctx context.Context, t *dbTarget, doc rebuildDoc, toNew bool, by *uuid.UUID, trigger string) error {
	image, pgdata, initdb, prefix := doc.ToImage, doc.ToPGData, doc.ToInitDB, doc.ToPrefix
	if !toNew {
		image, pgdata, initdb, prefix = doc.FromImage, doc.FromPGData, doc.FromInitDB, doc.FromPrefix
	}
	if toNew {
		// Base backups so far belong to the previous cluster.
		_ = s.store.StampBaseBackups(ctx, t.sv.ID, t.env.ID, doc.FromImage, doc.FromPGData, doc.FromPrefix)
	}
	// The running cluster's archive moves aside: the previous one's is kept for Roll Back and for
	// shipping, the rebuilt one's is discarded on Roll Back.
	aside := doc.Archive
	if !toNew {
		aside = doc.Archive + "-rolled-back"
	}
	if cur, err := s.store.ActiveDeployment(ctx, t.sv.ID, t.env.ID); err == nil && cur.NodeID != nil {
		t.dep = cur
		mv := fmt.Sprintf(`[ ! -d %[1]s ] || { rm -rf %[2]s && mv %[1]s %[2]s; }`, walArchiveDir, aside)
		if res, err := s.dbExec(ctx, t, []string{"sh", "-c", mv}, nil, "", time.Minute); err != nil || res.ExitCode != 0 {
			return fmt.Errorf("could not move the WAL archive aside: %v %s", err, resStderr(res))
		}
	}
	inst, err := s.store.GetInstance(ctx, t.sv.ID, t.env.ID)
	if err != nil {
		return err
	}
	cfg := inst.Config
	cfg.Source = model.SourceConfig{Type: model.SourceImage, Image: image}
	if err := s.store.UpdateInstanceConfig(ctx, t.sv.ID, t.env.ID, cfg); err != nil {
		return err
	}
	set := map[string]string{"PGDATA": pgdata}
	var remove []string
	if initdb != "" {
		set["POSTGRES_INITDB_ARGS"] = initdb
	} else {
		remove = append(remove, "POSTGRES_INITDB_ARGS")
	}
	if err := s.store.UpsertVariables(ctx, t.sv.ProjectID, t.env.ID, &t.sv.ID, set, remove); err != nil {
		return err
	}
	if err := s.store.SetWALPrefix(ctx, t.sv.ID, t.env.ID, prefix); err != nil {
		return err
	}
	dep, err := s.enqueueDeployment(ctx, t.sv.ID, t.env.ID, trigger, by)
	if err != nil {
		return err
	}
	if err := s.waitDeployment(ctx, dep.ID, 15*time.Minute); err != nil {
		return err
	}
	cur, err := s.store.ActiveDeployment(ctx, t.sv.ID, t.env.ID)
	if err != nil || cur.NodeID == nil {
		return errors.New("the database has no running deployment")
	}
	t.dep = cur
	if !toNew {
		// The previous cluster was left read-only, and its WAL waits aside: back where it belongs
		// (its own segments only, so nothing is overwritten).
		s.pgWritable(ctx, t)
		merge := fmt.Sprintf(`set -e; a=%[1]s; d=%[2]s; [ -d "$a" ] || exit 0; mkdir -p "$d/.shipped"
for f in "$a"/.shipped/* "$a"/*; do [ -f "$f" ] || continue; case "$f" in */.shipped/*) t="$d/.shipped/${f##*/}";; *) t="$d/${f##*/}";; esac; [ -e "$t" ] || mv "$f" "$t"; done
chown -R postgres:postgres "$d"; rm -rf "$a"`, doc.Archive, walArchiveDir)
		if res, err := s.dbExec(ctx, t, []string{"sh", "-c", merge}, nil, "", 10*time.Minute); err != nil || res.ExitCode != 0 {
			s.log.Warn("putting the WAL archive back failed", "service", t.sv.Name, "err", err, "stderr", resStderr(res))
		}
	}
	return nil
}

func resStderr(res *protocol.ExecCaptureResult) string {
	if res == nil {
		return ""
	}
	return strings.TrimSpace(res.Stderr)
}

// waitDeployment waits for a deployment to run, or reports how it ended.
func (s *Server) waitDeployment(ctx context.Context, id uuid.UUID, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		d, err := s.store.GetDeployment(ctx, id)
		if err == nil {
			switch {
			case d.Status == StatusActive:
				return nil
			case slices.Contains(endedStatuses(), d.Status):
				if d.StatusDetail != "" {
					return fmt.Errorf("the deployment %s: %s", d.Status, d.StatusDetail)
				}
				return fmt.Errorf("the deployment %s", d.Status)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the deployment did not finish within %s", limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// pgReadOnly makes every new transaction read-only and ends the sessions that are writing (their
// open transactions roll back, so nothing commits after the copy's snapshot). Reads keep working.
func (s *Server) pgReadOnly(ctx context.Context, t *dbTarget) error {
	_, _, err := s.pgRun(ctx, t, `ALTER SYSTEM SET default_transaction_read_only = on;
SELECT pg_reload_conf();
SELECT pg_sleep(1);
SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND backend_xid IS NOT NULL;`, time.Minute)
	return err
}

// pgWritable undoes pgReadOnly.
func (s *Server) pgWritable(ctx context.Context, t *dbTarget) {
	if _, _, err := s.pgRun(context.WithoutCancel(ctx), t, `ALTER SYSTEM RESET default_transaction_read_only;
SELECT pg_reload_conf();`, time.Minute); err != nil {
		s.log.Warn("making the database writable again failed", "service", t.sv.Name, "err", err)
	}
}

// pgRemoveDir removes a data directory that no cluster runs on (a failed copy, a rolled-back or
// finished rebuild).
func (s *Server) pgRemoveDir(ctx context.Context, t *dbTarget, dir string) {
	if !strings.HasPrefix(dir, "/var/lib/postgresql/") || dir == walArchiveDir {
		return
	}
	if res, err := s.dbExec(context.WithoutCancel(ctx), t, []string{"rm", "-rf", dir}, nil, "", 30*time.Minute); err != nil || res.ExitCode != 0 {
		s.log.Warn("removing a data directory failed", "dir", dir, "err", err, "stderr", resStderr(res))
	}
}

// ---- Roll Back and Finish -------------------------------------------------------------------

// POST /services/{id}/database/rebuild/rollback
func (s *Server) dbRebuildRollback(w http.ResponseWriter, r *http.Request) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	rb, err := s.store.LatestRebuild(r.Context(), t.sv.ID, t.env.ID)
	if err != nil || rb.Status != "switched" {
		s.fail(w, conflictError{errors.New("there is no rebuild to roll back")})
		return
	}
	uid := principal(r.Context()).UserID
	s.audit(r, &t.sv.ProjectID, "database.rebuild.rollback", "service", &t.sv.ID, nil)
	rb.Step = "rolling-back"
	_ = s.store.UpdateRebuild(r.Context(), rb)
	go func(t dbTarget) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		if err := s.switchCluster(ctx, &t, rb.Doc, false, &uid, "rollback"); err != nil {
			rb.Step, rb.Detail = "", "Roll Back failed: "+err.Error()
			_ = s.store.UpdateRebuild(ctx, rb)
			return
		}
		s.pgRemoveDir(ctx, &t, rb.Doc.ToPGData)
		s.pgRemoveDir(ctx, &t, rb.Doc.Archive+"-rolled-back")
		rb.Status, rb.Step, rb.Detail = "rolled-back", "", ""
		_ = s.store.UpdateRebuild(ctx, rb)
	}(*t)
	writeJSON(w, http.StatusAccepted, rb)
}

// POST /services/{id}/database/rebuild/finish
func (s *Server) dbRebuildFinish(w http.ResponseWriter, r *http.Request) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	rb, err := s.store.LatestRebuild(r.Context(), t.sv.ID, t.env.ID)
	if err != nil || rb.Status != "switched" || rb.Step != "" {
		s.fail(w, conflictError{errors.New("there is no rebuild to finish")})
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.rebuild.finish", "service", &t.sv.ID, nil)
	s.pgRemoveDir(r.Context(), t, rb.Doc.FromPGData)
	s.pgRemoveDir(r.Context(), t, rb.Doc.Archive)
	rb.Status = "finished"
	if err := s.store.UpdateRebuild(r.Context(), rb); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rb)
}

// POST /services/{id}/database/update-image: a newer Servera image of the same major, as a change
// to deploy.
func (s *Server) dbUpdateImage(w http.ResponseWriter, r *http.Request) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if t.engine == "mysql" {
		s.mysqlUpgradeImage(w, r, t)
		return
	}
	if t.engine == "redis" {
		s.redisUpdateImage(w, r, t)
		return
	}
	info, err := s.pgVersionInfo(r.Context(), t)
	if err != nil {
		s.fail(w, err)
		return
	}
	if info.UpdateImage == "" {
		s.fail(w, conflictError{errors.New("the database runs the current image")})
		return
	}
	inst, err := s.store.GetInstance(r.Context(), t.sv.ID, t.env.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	cfg := inst.Config
	cfg.Source = model.SourceConfig{Type: model.SourceImage, Image: info.UpdateImage}
	if err := s.store.UpdateInstanceConfig(r.Context(), t.sv.ID, t.env.ID, cfg); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.update_image", "service", &t.sv.ID, map[string]string{"image": info.UpdateImage})
	writeJSON(w, http.StatusOK, dbUpdateImageResponse{Image: info.UpdateImage})
}

// recoverRebuilds runs at start: a rebuild that was copying when the server stopped did not
// switch, so its database is made writable again and the half-written directory removed. A
// rebuild started by this process (after started) is running and is left alone.
func (s *Server) recoverRebuilds(ctx context.Context, started time.Time) {
	rbs, err := s.store.RebuildsByStatus(ctx, "running")
	if err != nil {
		return
	}
	for _, rb := range rbs {
		if !rb.CreatedAt.Before(started) {
			continue
		}
		sv, err := s.store.GetService(ctx, rb.ServiceID)
		if err != nil {
			continue
		}
		env, err := s.store.GetEnvironment(ctx, rb.EnvironmentID)
		if err != nil {
			continue
		}
		dep, err := s.store.ActiveDeployment(ctx, rb.ServiceID, rb.EnvironmentID)
		if err == nil && dep.NodeID != nil {
			t := &dbTarget{sv: sv, env: env, dep: dep, engine: "postgres"}
			if dep.Image == rb.Doc.FromImage || rb.Step != "switching" {
				s.pgWritable(ctx, t)
				if rb.Step == "copying" || rb.Step == "verifying" {
					s.pgRemoveDir(ctx, t, rb.Doc.ToPGData)
				}
			}
		}
		rb.Status, rb.Detail = "failed", "Servera restarted during the rebuild; the database runs as before"
		_ = s.store.UpdateRebuild(ctx, rb)
	}
}
