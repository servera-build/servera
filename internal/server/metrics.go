package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/protocol"
)

// ---- resource metrics history -----------------------------------------------------------------
//
// Once a minute the control plane stores what nodes report about the host (CPU, memory, disk,
// load) and the summed usage of every running service. Seven days are kept; the dashboard and
// the API draw history from here instead of collecting it in the browser.

const metricsRetention = 7 * 24 * time.Hour

type MetricPoint struct {
	TS          time.Time `json:"ts"`
	CPUPercent  float64   `json:"cpuPercent"`
	MemoryBytes int64     `json:"memoryBytes"`
	MemoryTotal int64     `json:"memoryTotal"`
	DiskFree    *int64    `json:"diskFree,omitempty"`
	DiskTotal   *int64    `json:"diskTotal,omitempty"`
	Load1       *float64  `json:"load1,omitempty"`
	Replicas    *int      `json:"replicas,omitempty"`
}

type metricWindowParams struct {
	Since string `query:"since" json:"-" default:"1h" description:"An RFC 3339 timestamp or a duration ago, like 24h. Limited to seven days of history."`
}

type serviceMetricsRequest struct {
	serviceEnvParams
	metricWindowParams
}

type nodeMetricsRequest struct {
	nodeParams
	metricWindowParams
}

type MetricSeries struct {
	Since  time.Time     `json:"since"`
	Step   string        `json:"step"`
	Points []MetricPoint `json:"points" nullable:"false"`
}

func (s *Server) runMetricsSampler(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s.sampleMetrics(ctx, now.Truncate(time.Minute))
			if now.Minute() == 5 && now.Hour() == 3 {
				_, _ = s.store.db.Exec(ctx, `DELETE FROM metric_samples WHERE ts < $1`, now.Add(-metricsRetention))
				_ = s.store.DeleteExpiredSessions(ctx, sessionMaxAge)
			}
		}
	}
}

func (s *Server) sampleMetrics(ctx context.Context, ts time.Time) {
	batch := &pgx.Batch{}
	for _, id := range s.hub.OnlineNodes() {
		st, ok := s.hub.NodeStatus(id)
		if !ok {
			continue
		}
		c := st.Capacity
		batch.Queue(`INSERT INTO metric_samples (ts,kind,target_id,cpu_percent,memory_bytes,memory_total,disk_free,disk_total,load1) VALUES ($1,'node',$2,$3,$4,$5,$6,$7,$8)`,
			ts, id, c.CPUPercent, int64(c.MemoryUsed), int64(c.MemoryBytes), int64(c.DiskFree), int64(c.DiskBytes), c.Load1)
	}
	deps, err := s.store.DeploymentsByStatus(ctx, "active", "crashed")
	if err == nil {
		for _, d := range deps {
			ws := s.hub.WorkloadStatuses(d.ID)
			if len(ws) == 0 {
				continue
			}
			var cpu float64
			var mem, rx, tx uint64
			running := 0
			for _, w := range ws {
				cpu += w.CPUPercent
				mem += w.MemoryBytes
				rx += w.NetRxBytes
				tx += w.NetTxBytes
				if w.State == protocol.StateHealthy || w.State == protocol.StateStarting {
					running++
				}
			}
			limit := int64(d.Config.Defaults().Deploy.Resources.MemoryMB) << 20 * int64(len(ws))
			batch.Queue(`INSERT INTO metric_samples (ts,kind,target_id,environment_id,cpu_percent,memory_bytes,memory_total,replicas,net_rx_bytes,net_tx_bytes)
				VALUES ($1,'service',$2,$3,$4,$5,$6,$7,$8,$9)`,
				ts, d.ServiceID, d.EnvironmentID, cpu, int64(mem), limit, running, int64(rx), int64(tx))
		}
	}
	s.sampleVolumes(ctx, ts, batch)
	if batch.Len() == 0 {
		return
	}
	if err := s.store.db.SendBatch(ctx, batch).Close(); err != nil {
		s.log.Error("store metrics", "err", err)
	}
}

// sampleVolumes records the size nodes last measured for each volume, and keeps the volume's
// own used_bytes current for the canvas.
func (s *Server) sampleVolumes(ctx context.Context, ts time.Time, batch *pgx.Batch) {
	sizes := map[uuid.UUID]int64{}
	for _, id := range s.hub.OnlineNodes() {
		st, ok := s.hub.NodeStatus(id)
		if !ok {
			continue
		}
		for name, size := range st.VolumeSize {
			if vid, err := uuid.Parse(strings.TrimPrefix(name, "servera-vol-")); err == nil {
				sizes[vid] = size
			}
		}
	}
	if len(sizes) == 0 {
		return
	}
	ids := make([]uuid.UUID, 0, len(sizes))
	for id := range sizes {
		ids = append(ids, id)
	}
	// In the order in which claimVolumes holds them: two that wait for each other would end one of the two.
	rows, err := s.store.db.Query(ctx, `SELECT id, environment_id FROM volumes WHERE id = ANY($1) AND deleted_at IS NULL ORDER BY id`, ids)
	if err != nil {
		return
	}
	envs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]uuid.UUID, error) {
		var v [2]uuid.UUID
		return v, r.Scan(&v[0], &v[1])
	})
	if err != nil {
		return
	}
	for _, v := range envs {
		size := sizes[v[0]]
		batch.Queue(`INSERT INTO metric_samples (ts,kind,target_id,environment_id,disk_used) VALUES ($1,'volume',$2,$3,$4)`, ts, v[0], v[1], size)
		batch.Queue(`UPDATE volumes SET used_bytes=$2 WHERE id=$1`, v[0], size)
	}
}

// metricSeries returns samples averaged into steps.
func (s *Store) metricSeries(ctx context.Context, kind string, target uuid.UUID, env *uuid.UUID, since time.Time, step time.Duration) ([]MetricPoint, error) {
	rows, err := s.db.Query(ctx, `SELECT to_timestamp(floor(extract(epoch from ts) / $5) * $5) AS bucket,
			avg(cpu_percent), avg(memory_bytes)::bigint, max(memory_total), min(disk_free), max(disk_total), avg(load1), min(replicas)
		FROM metric_samples
		WHERE kind=$1 AND target_id=$2 AND ($3::uuid IS NULL OR environment_id=$3) AND ts >= $4
		GROUP BY bucket ORDER BY bucket`, kind, target, env, since, step.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (MetricPoint, error) {
		var p MetricPoint
		return p, r.Scan(&p.TS, &p.CPUPercent, &p.MemoryBytes, &p.MemoryTotal, &p.DiskFree, &p.DiskTotal, &p.Load1, &p.Replicas)
	})
}

func metricWindow(r *http.Request) (time.Time, time.Duration, error) {
	since, err := parseSince(r.URL.Query().Get("since"), time.Hour)
	if err != nil {
		return since, 0, err
	}
	if time.Since(since) > metricsRetention {
		since = time.Now().Add(-metricsRetention)
	}
	span := time.Since(since)
	step := time.Minute
	switch {
	case span > 48*time.Hour:
		step = time.Hour
	case span > 12*time.Hour:
		step = 15 * time.Minute
	case span > 3*time.Hour:
		step = 5 * time.Minute
	}
	return since, step, nil
}

func (s *Server) serviceMetrics(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	since, step, err := metricWindow(r)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	pts, err := s.store.metricSeries(r.Context(), "service", sv.ID, &env.ID, since, step)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, MetricSeries{Since: since, Step: step.String(), Points: pts})
}

// GET /nodes/{id}/metrics?since=24h
func (s *Server) nodeMetrics(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "nodeID")
	if err != nil {
		s.fail(w, err)
		return
	}
	since, step, err := metricWindow(r)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	pts, err := s.store.metricSeries(r.Context(), "node", id, nil, since, step)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, MetricSeries{Since: since, Step: step.String(), Points: pts})
}
