package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/words"
)

// brokenOff names the work under way that a restart of Servera breaks off: it is carried out by the
// control plane and does not go on afterwards, as a deploy does. An update waits for it (ADR 0104).
func (s *Server) brokenOff(ctx context.Context) ([]string, error) {
	out := s.restores.running(ctx, s.store)
	if s.ownBackup.Load() != nil {
		out = append(out, "the backup of Servera itself")
	}
	// A backup that says it runs since yesterday was left behind by a restart: it does not. A cron job
	// that takes long, or starts again within minutes, would stop updates for ever: it is waited for less
	// long than the shortest window, an hour, and not at all when the run before it began just before. A
	// rebuild that still switches after half an hour waits for its server, and goes on after a restart.
	rows, err := s.store.db.Query(ctx, `
		SELECT 'the restore of ' || sv.name FROM bucket_instances b JOIN services sv ON sv.id = b.service_id WHERE b.restore_state = 'running'
		UNION ALL SELECT 'the rebuild of ' || sv.name FROM rebuilds r JOIN services sv ON sv.id = r.service_id WHERE r.status = 'running'
			AND (r.step <> 'switching' OR r.updated_at > now() - interval '30 minutes')
		UNION ALL SELECT 'the move of ' || sv.name || ' to another server' FROM deployments d JOIN services sv ON sv.id = d.service_id WHERE d.status = 'moving'
		UNION ALL SELECT 'the backup of ' || sv.name FROM backups b JOIN services sv ON sv.id = b.service_id
			WHERE b.status IN ('pending', 'running') AND b.created_at > now() - interval '1 day'
		UNION ALL SELECT 'the run of ' || sv.name FROM cron_runs c JOIN services sv ON sv.id = c.service_id
			WHERE c.status = 'running' AND c.started_at > now() - interval '50 minutes' AND NOT EXISTS (
				SELECT 1 FROM cron_runs e WHERE e.service_id = c.service_id AND e.environment_id = c.environment_id AND e.status <> 'skipped'
					AND e.started_at < c.started_at AND e.started_at > c.started_at - interval '10 minutes')`)
	if err != nil {
		return nil, err
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	projects, err := s.store.UnfinishedMigrations(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range projects {
		m, err := s.store.ProjectMigration(ctx, id)
		if err != nil {
			return nil, err
		}
		if m != nil && m.busy() {
			out = append(out, "the move of "+m.SourceProjectName+" from "+sourceNames[m.Source])
		}
	}
	return append(out, stored...), nil
}

// busy: data is being copied from Railway, or the domains are being switched.
func (m *Migration) busy() bool {
	for _, e := range m.Environments {
		if e.Cutover != nil && (e.Cutover.State == "running" || e.Cutover.State == "moving-back") {
			return true
		}
		for _, c := range e.Copies {
			if c.State == "running" {
				return true
			}
		}
	}
	return false
}

// running names the restores under way.
func (rs *restores) running(ctx context.Context, store *Store) []string {
	rs.mu.Lock()
	kinds := map[uuid.UUID]string{}
	for key, st := range rs.by {
		service, _, _ := strings.Cut(key, "/")
		if id, err := uuid.Parse(service); err == nil && st.FinishedAt == nil {
			kinds[id] = st.Kind
		}
	}
	rs.mu.Unlock()
	var out []string
	for id, kind := range kinds {
		name := "a database"
		if sv, err := store.GetService(ctx, id); err == nil {
			name = sv.Name
		}
		if kind == "import" {
			out = append(out, "the import into "+name)
		} else {
			out = append(out, "the restore of "+name)
		}
	}
	return out
}

// updateWaits is why an update does not start now, or "".
func updateWaits(under []string) string {
	switch len(under) {
	case 0:
		return ""
	case 1:
		return sentence(under[0]) + " is still running, and an update would break it off. Try again when it has finished."
	}
	return sentence(under[0]) + " and " + words.Count(len(under)-1) + " more are still running, and an update would break them off. Try again when they have finished."
}

// waitsForWork answers a person who starts an update now with what it would break off.
func (s *Server) waitsForWork(w http.ResponseWriter, r *http.Request) bool {
	under, err := s.brokenOff(r.Context())
	if err != nil {
		s.fail(w, err)
		return true
	}
	if len(under) > 0 {
		writeError(w, http.StatusConflict, updateWaits(under))
	}
	return len(under) > 0
}
