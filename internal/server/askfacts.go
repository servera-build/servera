package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/words"
)

// What a question says (ADR 0108): measured by the server when it is asked, one line each. A line says
// what is known, or that it could not be known; it never guesses, and holds nothing the caller wrote
// except the names of things. A name that was changed lately says what it was before: renaming the
// database to "test" is the one way a caller could dress up a question.

// measureFor is what one measurement on a server may take. What Servera knows itself does not wait for it.
const measureFor = 5 * time.Second

// inDatabase is what a database holds at this moment.
type inDatabase struct {
	bytes int64
	n     int    // its tables, collections or keys
	of    string // "table", "collection" or "key"
	empty bool   // it was read, and holds nothing
	known bool
}

func (d inDatabase) String() string {
	switch {
	case !d.known:
		return ""
	case d.empty:
		return "It is empty"
	}
	return words.Bytes(float64(d.bytes)) + ", " + words.Plural(d.n, d.of, d.of+"s")
}

// pgHolds counts what a cluster holds: every database's size, and in the database the service uses and
// in "postgres" the tables and large objects, and how many other databases there are.
const pgHolds = `\pset tuples_only on
\pset format unaligned
select coalesce(sum(pg_database_size(oid)), 0) || ' ' || count(*) filter (where datname not in ('postgres', current_database()))
  from pg_database where datallowconn and not datistemplate;
select count(*) || ' ' || (select count(*) from pg_largeobject_metadata)
  from pg_class c join pg_namespace n on n.oid = c.relnamespace
  where c.relkind in ('r', 'p', 'm', 'f') and not c.relispartition and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_toast';
\connect postgres
select count(*) || ' ' || (select count(*) from pg_largeobject_metadata)
  from pg_class c join pg_namespace n on n.oid = c.relnamespace
  where c.relkind in ('r', 'p', 'm', 'f') and not c.relispartition and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_toast';
`

// databaseHolds reads what a database holds; known is false when it does not run or does not answer.
func (s *Server) databaseHolds(ctx context.Context, sv Service, env Environment) inDatabase {
	dep, err := s.store.ActiveDeployment(ctx, sv.ID, env.ID)
	if err != nil || dep.NodeID == nil || dep.Status != StatusActive || s.hub == nil {
		return inDatabase{}
	}
	ctx, cancel := context.WithTimeout(ctx, measureFor)
	defer cancel()
	t := &dbTarget{sv: sv, env: env, dep: dep, engine: engineOf(sv.Template)}
	switch t.engine {
	case "postgres":
		out, _, err := s.pgRun(ctx, t, pgHolds, measureFor)
		if err != nil {
			return inDatabase{}
		}
		return parsePgHolds(out)
	case "mysql", "mongo":
		tables, of := s.myTables, "table"
		if t.engine == "mongo" {
			tables, of = s.mongoTables, "collection"
		}
		ts, err := tables(ctx, t)
		if err != nil {
			return inDatabase{}
		}
		d := inDatabase{of: of, known: true}
		for _, tb := range ts {
			d.bytes += tb.Bytes
			if tb.Kind == "table" {
				d.n++
			}
		}
		d.empty = d.n == 0
		return d
	case "redis":
		h, err := s.redisHealth(ctx, t)
		if err != nil || h.Info["server"] == nil {
			return inDatabase{}
		}
		d := inDatabase{of: "key", known: true, bytes: infoInt(h, "memory", "used_memory")}
		for _, v := range h.Info["keyspace"] { // db0: keys=12,expires=0,avg_ttl=0
			var keys int
			if _, err := fmt.Sscanf(v, "keys=%d", &keys); err != nil {
				return inDatabase{}
			}
			d.n += keys
		}
		d.empty = d.n == 0
		return d
	}
	return inDatabase{}
}

// parsePgHolds reads pgHolds' three lines. Anything else is not known.
func parsePgHolds(out string) inDatabase {
	var lines [][2]int64
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		var v [2]int64
		if n, err := fmt.Sscanf(l, "%d %d", &v[0], &v[1]); err != nil || n != 2 {
			return inDatabase{}
		}
		lines = append(lines, v)
	}
	if len(lines) != 3 {
		return inDatabase{}
	}
	size, here, admin := lines[0], lines[1], lines[2]
	return inDatabase{bytes: size[0], n: int(here[0]), of: "table", known: true,
		empty: size[1] == 0 && here == [2]int64{} && admin == [2]int64{}}
}

// holds is one line about what a service keeps in an environment: "2.1 GB, 41 tables". Empty: it
// keeps nothing there and never did.
func (s *Server) holds(ctx context.Context, sv Service, env Environment) string {
	switch sv.Kind {
	case "database":
		if line := s.databaseHolds(ctx, sv, env).String(); line != "" {
			return line
		}
	case "bucket":
		b, err := s.store.GetBucketInstance(ctx, sv.ID, env.ID)
		if errors.Is(err, ErrNotFound) {
			return ""
		}
		if err == nil && s.garage != nil && s.storageEnabled() {
			ctx, cancel := context.WithTimeout(ctx, measureFor)
			defer cancel()
			if info, err := s.garage.bucketInfo(ctx, b.GarageBucketID); err == nil {
				if info.Objects == 0 {
					return "It is empty"
				}
				return words.Bytes(float64(info.Bytes)) + ", " + words.Plural(int(info.Objects), "file", "files")
			}
		}
		return "How much is in it could not be read"
	}
	vols, err := s.store.OwnVolumes(ctx, sv.ID, env.ID) // another service's is that one's to tell of
	if err != nil {
		return "What it holds could not be read"
	}
	if len(vols) == 0 {
		return ""
	}
	var bytes int64
	for _, v := range vols {
		bytes += v.UsedBytes
	}
	switch {
	case bytes == 0 && sv.Kind == "database": // not measured yet: a database is never nothing on disk
		return "What is in it could not be read"
	case bytes == 0:
		return "A volume at " + vols[0].MountPath + ", not measured yet"
	case sv.Kind == "database":
		return words.Bytes(float64(bytes)) + " on disk; what is in it could not be read"
	}
	return words.Bytes(float64(bytes)) + " at " + vols[0].MountPath
}

// usedBy names the services whose variables lead to a database or a bucket, or that share an app's volume.
func (s *Server) usedBy(ctx context.Context, sv Service, env Environment) string {
	const unknown = "Which services use it could not be read"
	if sv.Kind != "database" && sv.Kind != "bucket" {
		shared, err := s.store.sharings(ctx, `v.service_id=$1 AND v.environment_id=$2`, sv.ID, env.ID)
		if err != nil {
			return unknown
		}
		users := make([]string, len(shared))
		for i, sh := range shared {
			use := " use "
			if len(sh.others) == 1 {
				use = " uses "
			}
			users[i] = listed(sh.others) + use + sh.volume + " too"
		}
		return strings.Join(users, "; ")
	}
	services, err := s.store.ListServices(ctx, sv.ProjectID)
	if err != nil {
		return unknown
	}
	vars, err := s.store.ListVariables(ctx, env.ID, nil, true)
	if err != nil {
		return unknown
	}
	names := map[uuid.UUID]string{}
	for _, o := range services {
		if o.StandbyOf == nil || *o.StandbyOf != sv.ID { // its own standby is not a user of it
			names[o.ID] = o.Name
		}
	}
	var users []string
	for _, c := range serviceConnections(services, vars) {
		if c.To == sv.ID && names[c.From] != "" {
			users = append(users, names[c.From])
		}
	}
	slices.Sort(users)
	users = slices.Compact(users)
	switch {
	case len(users) == 0:
		return "No service here uses it"
	case len(users) == 1:
		return users[0] + " uses it"
	case len(users) <= 3:
		return listed(users) + " use it"
	}
	return fmt.Sprintf("%d services use it", len(users))
}

// lastBackup says when a database's data was last safe somewhere else, and whether that was tried.
func (s *Server) lastBackup(ctx context.Context, sv Service, env Environment) string {
	now := time.Now()
	drills, err := s.store.ListDrills(ctx, sv.ID, env.ID, 10)
	if err != nil {
		return "Its backups could not be read"
	}
	for _, d := range drills {
		if d.Status == "succeeded" && d.BackupID != nil {
			at := d.StartedAt
			if b, err := s.store.GetBackup(ctx, *d.BackupID); err == nil {
				at = b.CreatedAt
			}
			return "Last tested backup: " + words.Ago(at, now)
		}
	}
	backups, err := s.store.ListBackups(ctx, sv.ID, env.ID)
	if err != nil {
		return "Its backups could not be read"
	}
	for _, b := range backups {
		if b.Status == "succeeded" {
			return "Last backup: " + words.Ago(b.CreatedAt, now) + ", never tested"
		}
	}
	return "It has no backup"
}

// kept says what becomes of something deleted.
func (s *Server) kept() string {
	d := s.cfg.KeepDeleted
	switch {
	case d <= 0:
		return "It cannot be put back"
	case d < 48*time.Hour:
		return "It can be put back for " + words.Plural(int(d/time.Hour), "hour", "hours")
	}
	return "It can be put back for " + words.Plural(int(d/(24*time.Hour)), "day", "days")
}

// calledBefore says what something was called before it was renamed in the last day.
func (s *Server) calledBefore(ctx context.Context, id uuid.UUID, now string) string {
	var was string
	var at time.Time
	err := s.store.db.QueryRow(ctx, `SELECT data->>'was', created_at FROM audit_log
		WHERE target_id=$1 AND action IN ('service.update','environment.rename','project.update') AND data->>'was' <> '' AND created_at > now() - interval '1 day'
		ORDER BY created_at LIMIT 1`, id).Scan(&was, &at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "Whether " + now + " had another name could not be read"
	}
	if err != nil || was == now {
		return ""
	}
	return now + " was called " + was + " until " + words.Ago(at, time.Now())
}

// holdsNow is holds, said also when there is nothing.
func (s *Server) holdsNow(ctx context.Context, sv Service, env Environment) string {
	if h := s.holds(ctx, sv, env); h != "" {
		return h
	}
	return "It has never held data"
}

// aboutDatabase is what a question about a database says in one environment.
func (s *Server) aboutDatabase(ctx context.Context, sv Service, env Environment) []string {
	return []string{s.calledBefore(ctx, sv.ID, sv.Name), s.calledBefore(ctx, env.ID, env.Name), s.holdsNow(ctx, sv, env), s.usedBy(ctx, sv, env), s.lastBackup(ctx, sv, env)}
}

// dataAt is a service in an environment, under the name a question gives it.
type dataAt struct {
	sv    Service
	env   Environment
	label string
}

// inEnv are services in one environment, under their own names.
func inEnv(services []Service, env Environment) []dataAt {
	out := make([]dataAt, len(services))
	for i, sv := range services {
		out[i] = dataAt{sv, env, sv.Name}
	}
	return out
}

// keepsData reports whether a service has a place for data in an environment. Servera knows this
// itself, whether or not the server that holds the data answers.
func (s *Server) keepsData(ctx context.Context, d dataAt) (bool, error) {
	if d.sv.StandbyOf != nil { // a copy of its database
		return false, nil
	}
	if d.sv.Kind == "bucket" {
		_, err := s.store.GetBucketInstance(ctx, d.sv.ID, d.env.ID)
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return err == nil, err
	}
	vols, err := s.store.OwnVolumes(ctx, d.sv.ID, d.env.ID)
	return len(vols) > 0, err
}

// dataIn has a line for each service that holds data, after its label: "postgres: 2.1 GB, 41 tables; last
// tested backup: 5 hr ago". The first few are measured, all at once; the others are counted.
func (s *Server) dataIn(ctx context.Context, all []dataAt) []string {
	const most = 5
	var full []dataAt
	for _, d := range all {
		if keeps, err := s.keepsData(ctx, d); err != nil {
			return []string{"What it holds could not be read"}
		} else if keeps {
			full = append(full, d)
		}
	}
	out := make([]string, min(len(full), most))
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() {
			d := full[i]
			out[i] = s.holds(ctx, d.sv, d.env)
			if d.sv.Kind == "database" {
				out[i] += "; " + lower(s.lastBackup(ctx, d.sv, d.env))
			} else if users := s.usedBy(ctx, d.sv, d.env); d.sv.Kind == "app" && users != "" {
				out[i] += "; " + users
			}
			if d.label != "" {
				out[i] = d.label + ": " + lower(out[i])
			}
		})
	}
	wg.Wait()
	if len(full) > most {
		out = append(out, fmt.Sprintf("and %d more with data", len(full)-most))
	}
	return out
}

// lower starts a line in small letters, to follow a label.
func lower(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// atMost keeps a question short: the first lines, and how many more there are.
func atMost(lines []string, n int, more string) []string {
	if len(lines) <= n {
		return lines
	}
	return append(slices.Clone(lines[:n]), fmt.Sprintf("and %d more %s", len(lines)-n, more))
}

// isPreview reports whether an environment is a pull request's preview: a copy, made to be thrown away.
func (s *Server) isPreview(ctx context.Context, env uuid.UUID) (bool, error) {
	var preview bool
	err := s.store.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM previews WHERE environment_id=$1)`, env).Scan(&preview)
	return preview, err
}

// heldBack is what was deleted and can still be put back.
type heldBack struct {
	name  string
	kind  string
	bytes int64
	at    time.Time
}

func (h heldBack) String() string {
	out := h.name + ", deleted " + words.Ago(h.at, time.Now())
	if h.bytes > 0 {
		out += ", " + words.Bytes(float64(h.bytes))
	}
	return out
}

func (s *Store) heldBack(ctx context.Context, where string, args ...any) ([]heldBack, error) {
	rows, err := s.db.Query(ctx, `SELECT d.name, d.kind, coalesce((SELECT sum(v.used_bytes) FROM volumes v WHERE v.deletion_id=d.id),0)::bigint, d.deleted_at
		FROM deletions d WHERE d.restored_at IS NULL AND d.gone_at IS NULL AND d.keep_until > now() AND `+where+` ORDER BY d.deleted_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (heldBack, error) {
		var h heldBack
		return h, r.Scan(&h.name, &h.kind, &h.bytes, &h.at)
	})
}

// lostProtection names an address of a service that only its team could open and that a token deleted in
// the last day, and when: a public one after that is the same as opening it.
func (s *Store) lostProtection(ctx context.Context, service, env uuid.UUID) (host string, at time.Time, err error) {
	err = s.db.QueryRow(ctx, `SELECT data->>'hostname', created_at FROM audit_log
		WHERE action='domain.delete' AND created_at > now() - interval '1 day' AND token_id IS NOT NULL
			AND data->>'service'=$1 AND data->>'environment'=$2 AND data->'protected'='true'
		ORDER BY created_at DESC LIMIT 1`, service.String(), env.String()).Scan(&host, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return host, at, err
}
