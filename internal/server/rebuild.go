package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/servera-build/servera/internal/catalog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/words"
)

// Rebuilds move a Postgres database to another image, major or collation (ADR 0027): the database
// is made read-only, a new cluster is initialised in a new directory on the same volume and loaded
// with every database, role and grant, the rows of every table are counted on both sides, and the
// service is switched to the new directory. The previous directory, its WAL and its image stay
// until the person finishes the rebuild: Put Back is a restart onto them.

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
	// ReadOnly is set when the rebuild, or going back, ended with the old data still read-only: what the
	// detail says once it takes writes again.
	ReadOnly string `json:"readOnly,omitempty" description:"Set while the old data takes no writes although the rebuild failed: why it failed."`
	// Writes are the rows written since the switch, known when a Put Back is asked for.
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
		return rb, conflictError{errors.New("this database has a rebuild that is not finished: finish it, or put the old data back, first")}
	}
	return rb, err
}

func (s *Store) UpdateRebuild(ctx context.Context, rb Rebuild) error {
	raw, _ := json.Marshal(rb.Doc)
	_, err := s.db.Exec(ctx, `UPDATE rebuilds SET status=$2, step=$3, detail=$4, doc=$5, updated_at=now(),
		switched_at=CASE WHEN $2='switched' AND switched_at IS NULL THEN now() ELSE switched_at END,
		finished_at=CASE WHEN $2 IN ('failed','rolled-back','finished') THEN coalesce(finished_at, now()) ELSE finished_at END
		WHERE id=$1`, rb.ID, rb.Status, rb.Step, rb.Detail, raw)
	return err
}

func (s *Store) GetRebuild(ctx context.Context, id uuid.UUID) (Rebuild, error) {
	return scanRebuild(s.db.QueryRow(ctx, `SELECT `+rebuildCols+` FROM rebuilds WHERE id=$1`, id))
}

// LatestRebuild is a database's newest rebuild.
func (s *Store) LatestRebuild(ctx context.Context, serviceID, envID uuid.UUID) (Rebuild, error) {
	return scanRebuild(s.db.QueryRow(ctx, `SELECT `+rebuildCols+` FROM rebuilds WHERE service_id=$1 AND environment_id=$2 ORDER BY created_at DESC LIMIT 1`, serviceID, envID))
}

// walPrefixAt is the WAL prefix of the cluster a database ran on at t: rebuilds switch it, Put
// Backs switch it back. "" when the database was never rebuilt (every backup is of its cluster).
func (s *Store) walPrefixAt(ctx context.Context, serviceID, envID uuid.UUID, t time.Time) string {
	rbs, err := s.SwitchedRebuildHistory(ctx, serviceID, envID)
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

// SwitchedRebuildHistory is every rebuild of a database that switched it to a new cluster, oldest
// switch first: what its WAL prefixes were, and when.
func (s *Store) SwitchedRebuildHistory(ctx context.Context, serviceID, envID uuid.UUID) ([]Rebuild, error) {
	rows, err := s.db.Query(ctx, `SELECT `+rebuildCols+` FROM rebuilds WHERE service_id=$1 AND environment_id=$2
		AND switched_at IS NOT NULL AND status IN ('switched','finished','rolled-back') ORDER BY switched_at`, serviceID, envID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Rebuild, error) { return scanRebuild(r) })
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

// UnsettledRebuilds lists the rebuilds that are on their way, or ended without the old data taking
// writes again, every database.
func (s *Store) UnsettledRebuilds(ctx context.Context) ([]Rebuild, error) {
	rows, err := s.db.Query(ctx, `SELECT `+rebuildCols+` FROM rebuilds
		WHERE status='running' OR (status='switched' AND step<>'') OR doc->>'readOnly'<>'' ORDER BY created_at`)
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
	if t.engine == "mongo" {
		info, err := s.mongoVersionInfo(r.Context(), t)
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
		return Rebuild{}, conflictError{errors.New("this database has a rebuild that is not finished: finish it, or put the old data back, first")}
	}
	if info.Rebuild != nil && info.Rebuild.Doc.ReadOnly != "" {
		// What makes it writable again would do so in the middle of the new copy.
		return Rebuild{}, conflictError{errors.New("the last rebuild of this database is still being undone: try again in a minute")}
	}
	in.Image = strings.TrimSpace(in.Image)
	var custom *protocol.PGProbeResult
	if in.Image != "" {
		if strings.ContainsAny(in.Image, " \t\n") {
			return Rebuild{}, validationError{errors.New("the image is a reference such as ghcr.io/acme/postgres:18")}
		}
		if err := mayRunImage(in.Image, t.sv.ID); err != nil {
			return Rebuild{}, validationError{err}
		}
		in.Image = model.NamedImage(in.Image)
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
			words.Bytes(float64(info.FreeBytes)), words.Bytes(float64(info.NeedBytes)))}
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
	fail := func(err error) { s.failRebuild(ctx, rb, err.Error()) }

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
			err = errors.New("this server's agent is older than rebuilds: update Servera on it")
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
		s.unswitch(ctx, rb, &t, by, "switching to the copy failed: "+err.Error())
		return
	}
	s.rebuilt(ctx, rb, t)
}

// rebuilt ends a rebuild whose database runs on the copy.
func (s *Server) rebuilt(ctx context.Context, rb Rebuild, t dbTarget) {
	rb.Status, rb.Step, rb.Detail = "switched", "", ""
	rb.Doc.Deployment = &t.dep.ID
	_ = s.store.UpdateRebuild(ctx, rb)
	s.emitRebuild(EventRebuildSwitched, rb, fmt.Sprintf("runs PostgreSQL %s on the rebuilt data: %d tables, %d rows verified", rb.Doc.ToMajor, rb.Doc.Tables, rb.Doc.Rows))
	s.afterSwitch(ctx, t, rb.Doc)
}

// unswitch runs the database on the previous cluster again after a switch that did not succeed.
func (s *Server) unswitch(ctx context.Context, rb Rebuild, t *dbTarget, by *uuid.UUID, why string) {
	ctx = context.WithoutCancel(ctx)
	if err := s.switchCluster(ctx, t, rb.Doc, false, by, "rebuild"); err != nil {
		rb.Status, rb.Doc.ReadOnly = "failed", why
		rb.Detail = fmt.Sprintf("%s, and going back failed too (%v): deploy the database to retry", why, err)
		_ = s.store.UpdateRebuild(ctx, rb)
		s.emitRebuild(EventRebuildFailed, rb, "the rebuild failed: "+rb.Detail)
		s.untilWritable(ctx, rb)
		return
	}
	s.failRebuild(ctx, rb, why)
}

// rebuildPatience is how long a failed rebuild tries to make its database writable before it says
// that it is not: an agent that restarted, or a lost connection, is back within seconds.
var (
	rebuildPatience = time.Minute
	rebuildRetry    = 3 * time.Second
)

// failRebuild ends a rebuild whose database runs on the previous cluster. It was made read-only, which
// outlasts restarts, and what broke the rebuild off can keep that from being undone just now: it is
// tried until it is, and nothing else is said meanwhile.
func (s *Server) failRebuild(ctx context.Context, rb Rebuild, why string) {
	s.log.Warn("database rebuild failed", "service", rb.ServiceID, "err", why)
	ctx = context.WithoutCancel(ctx)
	err := s.undoReadOnly(ctx, rb, rebuildPatience)
	if errors.Is(err, errRebuildOver) {
		return // its database was deleted
	}
	rb.Status, rb.Detail = "failed", why
	if err == nil {
		_ = s.store.UpdateRebuild(ctx, rb)
		s.emitRebuild(EventRebuildFailed, rb, "the rebuild failed and the database runs as before: "+why)
		return
	}
	rb.Doc.ReadOnly = why
	rb.Detail += "; the database takes no writes until it can be reached"
	_ = s.store.UpdateRebuild(ctx, rb)
	s.emitRebuild(EventRebuildFailed, rb, "the rebuild failed, and the database takes no writes until it can be reached: "+why)
	s.untilWritable(ctx, rb)
}

// untilWritable waits until the previous cluster takes writes again, however long, and ends the rebuild.
func (s *Server) untilWritable(ctx context.Context, rb Rebuild) {
	if s.undoReadOnly(ctx, rb, 0) != nil {
		return
	}
	rb.Detail, rb.Doc.ReadOnly = rb.Doc.ReadOnly, ""
	if rb.Status == "switched" { // the deployment that going back waited for in vain came up after all
		rb.Status, rb.Detail = "rolled-back", ""
	}
	_ = s.store.UpdateRebuild(ctx, rb)
}

var errRebuildOver = errors.New("the rebuild is over")

// rebuildPause waits before something is tried again that began at that time: soon at first, then less
// often, since a server can stay away for good. It fails when Servera stops.
func rebuildPause(ctx context.Context, began time.Time) error {
	pause := rebuildRetry
	if time.Since(began) > rebuildPatience {
		pause *= 5
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(pause):
		return nil
	}
}

// undoReadOnly makes the previous cluster writable, trying until the database answers on it, for as
// long as patience says (0: for good). It fails when that ran out or the rebuild went another way.
func (s *Server) undoReadOnly(ctx context.Context, rb Rebuild, patience time.Duration) error {
	for began, said := time.Now(), ""; ; {
		now, err := s.store.GetRebuild(ctx, rb.ID)
		if errors.Is(err, ErrNotFound) || err == nil && rb.Status == "switched" && (now.Status != rb.Status || now.Step != rb.Step) {
			return errRebuildOver
		}
		if err == nil {
			err = s.previousWritable(ctx, rb)
		}
		if err == nil {
			return nil
		}
		if err.Error() != said {
			said = err.Error()
			s.log.Warn("making the database writable again failed; trying again", "service", rb.ServiceID, "err", err)
		}
		if patience > 0 && time.Since(began) >= patience {
			return err
		}
		if err := rebuildPause(ctx, began); err != nil {
			return err
		}
	}
}

// previousWritable undoes, once, what a rebuild did to the previous cluster: it takes writes, its WAL is
// back where it belongs, and the copy is gone. It fails while the database does not run on it.
func (s *Server) previousWritable(ctx context.Context, rb Rebuild) error {
	t, err := s.rebuildTarget(ctx, rb)
	if err != nil {
		return err
	}
	if t.dep.NodeID == nil {
		return errors.New("the database does not run")
	}
	if on, err := s.runsOn(ctx, t.dep, rb.Doc.ToPGData); err != nil || on {
		return cmp.Or(err, errors.New("the database runs on the copy"))
	}
	if err := s.pgWritable(ctx, t); err != nil {
		return err
	}
	// Its own segments only, so nothing is overwritten.
	merge := fmt.Sprintf(`set -e; a=%[1]s; d=%[2]s; [ -d "$a" ] || exit 0; mkdir -p "$d/.shipped"
for f in "$a"/.shipped/* "$a"/*; do [ -f "$f" ] || continue; case "$f" in */.shipped/*) t="$d/.shipped/${f##*/}";; *) t="$d/${f##*/}";; esac; [ -e "$t" ] || mv "$f" "$t"; done
chown -R postgres:postgres "$d"; rm -rf "$a"`, rb.Doc.Archive, walArchiveDir)
	res, err := s.dbExec(ctx, t, []string{"sh", "-c", merge}, nil, "", 10*time.Minute)
	if cutOff(err) {
		return err
	}
	if err != nil || res.ExitCode != 0 {
		s.log.Warn("putting the WAL archive back failed", "service", t.sv.Name, "err", err, "stderr", resStderr(res))
	}
	s.pgRemoveDir(ctx, t, rb.Doc.ToPGData)
	s.pgRemoveDir(ctx, t, rb.Doc.Archive+"-rolled-back")
	return nil
}

// rebuildTarget is a rebuild's database with the deployment it runs now, if any.
func (s *Server) rebuildTarget(ctx context.Context, rb Rebuild) (*dbTarget, error) {
	sv, err := s.store.GetService(ctx, rb.ServiceID)
	if err != nil {
		return nil, err
	}
	env, err := s.store.GetEnvironment(ctx, rb.EnvironmentID)
	if err != nil {
		return nil, err
	}
	t := &dbTarget{sv: sv, env: env, engine: "postgres"}
	if t.dep, err = s.store.ActiveDeployment(ctx, sv.ID, env.ID); err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	return t, nil
}

// runsOn says whether a deployment's data directory is dir.
func (s *Server) runsOn(ctx context.Context, dep Deployment, dir string) (bool, error) {
	env, err := s.store.DeploymentEnv(ctx, dep.ID)
	return env["PGDATA"] == dir, err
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
	// The running cluster's archive moves aside: the previous one's is kept for Put Back and for
	// shipping, the rebuilt one's is discarded on Put Back.
	aside := doc.Archive
	if !toNew {
		aside = doc.Archive + "-rolled-back"
	}
	for began := time.Now(); ; {
		cur, err := s.store.ActiveDeployment(ctx, t.sv.ID, t.env.ID)
		if err != nil || cur.NodeID == nil {
			break
		}
		t.dep = cur
		// Asked twice when the answer was lost: what the first time moved is added to.
		mv := fmt.Sprintf(`[ ! -d %[1]s ] || if [ -d %[2]s ]; then cp -a %[1]s/. %[2]s/ && rm -rf %[1]s; else mv %[1]s %[2]s; fi`, walArchiveDir, aside)
		if !toNew {
			if on, err := s.runsOn(ctx, cur, doc.ToPGData); err == nil && (!on || cur.Status == StatusCrashed) {
				break // it never left the previous cluster, whose archive this is, or nothing runs to ask
			}
			mv = fmt.Sprintf(`[ ! -d %[1]s ] || { rm -rf %[2]s && mv %[1]s %[2]s; }`, walArchiveDir, aside)
		}
		res, err := s.dbExec(ctx, t, []string{"sh", "-c", mv}, nil, "", time.Minute)
		if err == nil && res.ExitCode == 0 {
			break
		}
		if !cutOff(err) {
			return fmt.Errorf("could not move the WAL archive aside: %v %s", err, resStderr(res))
		}
		// Its data is on that server and nowhere else: the switch goes on when it is back.
		if rebuildPause(ctx, began) != nil {
			return fmt.Errorf("could not move the WAL archive aside: %w", err)
		}
	}
	if _, err := s.store.ChangeInstanceConfig(ctx, t.sv.ID, t.env.ID, func(cfg *model.ServiceConfig) error {
		cfg.Source = model.SourceConfig{Type: model.SourceImage, Image: image}
		return nil
	}); err != nil {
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
	if err := s.waitDeployment(ctx, dep.ID, 15*time.Minute, true); err != nil {
		return err
	}
	cur, err := s.store.ActiveDeployment(ctx, t.sv.ID, t.env.ID)
	if err != nil || cur.NodeID == nil {
		return errors.New("the database has no running deployment")
	}
	t.dep = cur
	return nil
}

func resStderr(res *protocol.ExecCaptureResult) string {
	if res == nil {
		return ""
	}
	return strings.TrimSpace(res.Stderr)
}

// waitDeployment waits for a deployment to run, or reports how it ended. With away, the time its server
// is away does not count.
func (s *Server) waitDeployment(ctx context.Context, id uuid.UUID, limit time.Duration, away bool) error {
	deadline := time.Now().Add(limit)
	for {
		d, err := s.store.GetDeployment(ctx, id)
		if err == nil {
			if away && d.StatusDetail == waitingForServer {
				deadline = time.Now().Add(limit)
			}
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
func (s *Server) pgWritable(ctx context.Context, t *dbTarget) error {
	_, _, err := s.pgRun(ctx, t, `ALTER SYSTEM RESET default_transaction_read_only;
SELECT pg_reload_conf();`, time.Minute)
	return err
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

// ---- Put Back and Finish --------------------------------------------------------------------

// POST /services/{id}/database/rebuild/rollback
func (s *Server) dbRebuildRollback(w http.ResponseWriter, r *http.Request) {
	t, err := s.dbTarget(r, routeAccess(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	rb, err := s.store.LatestRebuild(r.Context(), t.sv.ID, t.env.ID)
	if err != nil || rb.Status != "switched" || rb.Step != "" {
		s.fail(w, conflictError{errors.New("there is no old data to put back")})
		return
	}
	uid := principal(r.Context()).UserID
	s.audit(r, &t.sv.ProjectID, "database.rebuild.rollback", "service", &t.sv.ID, nil)
	rb.Step, rb.Doc.ReadOnly = "rolling-back", ""
	_ = s.store.UpdateRebuild(r.Context(), rb)
	go s.putBack(context.Background(), rb, *t, &uid)
	writeJSON(w, http.StatusAccepted, rb)
}

// putBack runs the database on the previous cluster again. Done twice, after a restart of Servera in the
// middle of it, it comes to the same.
func (s *Server) putBack(ctx context.Context, rb Rebuild, t dbTarget, by *uuid.UUID) {
	if err := s.switchCluster(ctx, &t, rb.Doc, false, by, "rollback"); err != nil {
		rb.Step, rb.Detail = "", "Going back failed: "+err.Error()
		rb.Doc.ReadOnly = rb.Detail
		_ = s.store.UpdateRebuild(ctx, rb)
		s.untilWritable(ctx, rb)
		return
	}
	if s.undoReadOnly(ctx, rb, 0) != nil {
		return
	}
	rb.Status, rb.Step, rb.Detail = "rolled-back", "", ""
	_ = s.store.UpdateRebuild(ctx, rb)
}

// staysOnCopy says whether the database runs on the rebuilt data and will after its next deployment. A
// Put Back that failed on its way has pointed its settings at the old data already.
func (s *Server) staysOnCopy(ctx context.Context, t *dbTarget, rb Rebuild) (bool, error) {
	vars, err := s.store.ListVariables(ctx, t.env.ID, &t.sv.ID, false)
	if err != nil {
		return false, err
	}
	for _, v := range vars {
		if v.Key == "PGDATA" && v.Value != rb.Doc.ToPGData {
			return false, nil
		}
	}
	return s.runsOn(ctx, t.dep, rb.Doc.ToPGData)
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
	switch kept, err := s.staysOnCopy(r.Context(), t, rb); {
	case err != nil:
		s.fail(w, err)
		return
	case !kept:
		s.fail(w, conflictError{errors.New("the way back to the old data has begun: finish it first, or the database would lose its data")})
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.rebuild.finish", "service", &t.sv.ID, nil)
	s.pgRemoveDir(r.Context(), t, rb.Doc.FromPGData)
	s.pgRemoveDir(r.Context(), t, rb.Doc.Archive)
	rb.Status, rb.Doc.ReadOnly = "finished", ""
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
	if t.engine == "mongo" {
		s.mongoUpgradeImage(w, r, t)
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
	if _, err := s.store.ChangeInstanceConfig(r.Context(), t.sv.ID, t.env.ID, func(cfg *model.ServiceConfig) error {
		cfg.Source = model.SourceConfig{Type: model.SourceImage, Image: info.UpdateImage}
		return nil
	}); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.update_image", "service", &t.sv.ID, map[string]string{"image": info.UpdateImage})
	writeJSON(w, http.StatusOK, dbUpdateImageResponse{Image: info.UpdateImage})
}

// recoverRebuilds runs at start: what a restart broke off is brought to its end, each rebuild on its own,
// since one can wait for its server. One that this process works on (touched after started) is left alone.
func (s *Server) recoverRebuilds(ctx context.Context, started time.Time) {
	rbs, err := s.store.UnsettledRebuilds(ctx)
	if err != nil {
		s.log.Error("read the rebuilds a restart broke off", "err", err)
		return
	}
	for _, rb := range rbs {
		if rb.UpdatedAt.Before(started) {
			go s.recoverRebuild(ctx, rb)
		}
	}
}

func (s *Server) recoverRebuild(ctx context.Context, rb Rebuild) {
	const why = "Servera restarted during the rebuild"
	switching := rb.Status == "running" && rb.Step == "switching"
	switch {
	case rb.Doc.ReadOnly != "":
		s.untilWritable(ctx, rb)
		return
	case rb.Status == "running" && !switching: // it did not switch
		s.failRebuild(ctx, rb, why)
		return
	}
	t, onCopy, err := s.settledTarget(ctx, rb)
	switch {
	case err != nil:
	case !switching:
		s.putBack(ctx, rb, *t, nil)
	case onCopy && t.dep.Status == StatusActive:
		s.rebuilt(ctx, rb, *t)
	default:
		s.unswitch(ctx, rb, t, nil, why)
	}
}

// settledTarget waits for the deployment that was on its way, which goes on by itself after a restart,
// and says where the database runs then. It fails when the rebuild is gone, or Servera stops.
func (s *Server) settledTarget(ctx context.Context, rb Rebuild) (t *dbTarget, onCopy bool, err error) {
	for began := time.Now(); ; {
		if _, err := s.store.GetRebuild(ctx, rb.ID); errors.Is(err, ErrNotFound) {
			return nil, false, err
		}
		busy, err := s.store.deploymentUnderWay(ctx, rb.ServiceID, rb.EnvironmentID)
		if err == nil && !busy {
			if t, err = s.rebuildTarget(ctx, rb); err == nil && t.dep.NodeID != nil {
				onCopy, err = s.runsOn(ctx, t.dep, rb.Doc.ToPGData)
			}
			if err == nil {
				return t, onCopy, nil
			}
		}
		if err := rebuildPause(ctx, began); err != nil {
			return nil, false, err
		}
	}
}

// deploymentUnderWay says whether a service has a deployment that is queued, building or starting.
func (s *Store) deploymentUnderWay(ctx context.Context, serviceID, envID uuid.UUID) (busy bool, err error) {
	err = s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE service_id=$1 AND environment_id=$2 AND status `+sqlIn(inProgressStatuses())+`)`,
		serviceID, envID).Scan(&busy)
	return busy, err
}
