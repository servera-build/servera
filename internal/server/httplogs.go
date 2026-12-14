package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/internal/protocol"
)

// ---- HTTP logs and metrics ------------------------------------------------------------------
//
// Every node's edge can serve a service's domains, so both endpoints ask all online nodes
// and merge the answers. Nodes keep the data in memory (see agent.AccessLog).

// askAllNodes sends the same request to every online node in parallel; nodes that fail or
// time out are skipped and reported.
func (s *Server) askAllNodes(ctx context.Context, kind string, payload any) (map[uuid.UUID]json.RawMessage, []string) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := map[uuid.UUID]json.RawMessage{}
	var problems []string
	for _, id := range s.hub.OnlineNodes() {
		wg.Add(1)
		go func(id uuid.UUID) {
			defer wg.Done()
			res, err := s.hub.Request(ctx, id, kind, payload, nil)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				problems = append(problems, fmt.Sprintf("node %s: %v", id, err))
			case !res.OK:
				problems = append(problems, fmt.Sprintf("node %s: %s", id, res.Error))
			default:
				out[id] = res.Data
			}
		}(id)
	}
	wg.Wait()
	return out, problems
}

// parseStatusFilter accepts 404, 5xx, >=400, <500 and 500..599.
func parseStatusFilter(v string) (int, int, error) {
	v = strings.TrimSpace(strings.ToLower(v))
	switch {
	case v == "":
		return 0, 0, nil
	case len(v) == 3 && strings.HasSuffix(v, "xx"):
		c, err := strconv.Atoi(v[:1])
		return c * 100, c*100 + 99, err
	case strings.Contains(v, ".."):
		a, b, _ := strings.Cut(v, "..")
		lo, err1 := strconv.Atoi(a)
		hi, err2 := strconv.Atoi(b)
		if err1 != nil || err2 != nil {
			return 0, 0, fmt.Errorf("invalid status range %q", v)
		}
		return lo, hi, nil
	case strings.HasPrefix(v, ">="):
		n, err := strconv.Atoi(v[2:])
		return n, 0, err
	case strings.HasPrefix(v, ">"):
		n, err := strconv.Atoi(v[1:])
		return n + 1, 0, err
	case strings.HasPrefix(v, "<="):
		n, err := strconv.Atoi(v[2:])
		return 0, n, err
	case strings.HasPrefix(v, "<"):
		n, err := strconv.Atoi(v[1:])
		return 0, n - 1, err
	}
	n, err := strconv.Atoi(v)
	return n, n, err
}

// parseSince accepts RFC 3339 or a duration ago ("15m", "24h").
func parseSince(v string, def time.Duration) (time.Time, error) {
	if v == "" {
		return time.Now().Add(-def), nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return time.Time{}, fmt.Errorf("invalid time %q: use RFC 3339 or a duration like 30m", v)
	}
	return time.Now().Add(-d), nil
}

func (s *Server) nodeNames(ctx context.Context) map[uuid.UUID]string {
	names := map[uuid.UUID]string{}
	if ns, err := s.store.ListNodes(ctx); err == nil {
		for _, n := range ns {
			names[n.ID] = n.Name
		}
	}
	return names
}

type httpLogsRequest struct {
	serviceEnvParams
	Limit     int    `query:"limit" json:"-" minimum:"1" maximum:"5000" default:"200" description:"A limit outside 1-5000 gives the default."`
	Since     string `query:"since" json:"-" description:"An RFC 3339 timestamp or a duration ago, like 30m."`
	Until     string `query:"until" json:"-" description:"An RFC 3339 timestamp or a duration ago, like 5m."`
	Method    string `query:"method" json:"-"`
	Status    string `query:"status" json:"-" description:"A status code or filter like 404, 5xx, >=400, <500, or 500..599."`
	Path      string `query:"path" json:"-" description:"A substring of the request URI."`
	RequestID string `query:"requestId" json:"-"`
}

type HTTPLogs struct {
	Entries  []protocol.HTTPLogEntry `json:"entries" nullable:"false"`
	Warnings []string                `json:"warnings"`
}

func (s *Server) httpLogs(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	q := r.URL.Query()
	req := protocol.HTTPLogsRequest{ServiceID: sv.ID.String(), EnvironmentID: env.ID.String(), Method: q.Get("method"), Path: q.Get("path"), RequestID: q.Get("requestId")}
	req.Limit, _ = strconv.Atoi(q.Get("limit"))
	if req.Limit <= 0 || req.Limit > 5000 {
		req.Limit = 200
	}
	if req.StatusMin, req.StatusMax, err = parseStatusFilter(q.Get("status")); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if v := q.Get("since"); v != "" {
		if req.Since, err = parseSince(v, 0); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	if v := q.Get("until"); v != "" {
		if req.Until, err = parseSince(v, 0); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	answers, problems := s.askAllNodes(r.Context(), protocol.RequestHTTPLogs, req)
	names := s.nodeNames(r.Context())
	entries := []protocol.HTTPLogEntry{}
	for id, raw := range answers {
		var es []protocol.HTTPLogEntry
		if json.Unmarshal(raw, &es) == nil {
			for _, e := range es {
				e.Node = names[id]
				entries = append(entries, e)
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].TS.After(entries[j].TS) })
	if len(entries) > req.Limit {
		entries = entries[:req.Limit]
	}
	writeJSON(w, http.StatusOK, HTTPLogs{Entries: entries, Warnings: problems})
}

// HTTPMetricPoint is one step of the merged metrics series.
type HTTPMetricPoint struct {
	TS        time.Time `json:"ts"`
	Requests  int       `json:"requests"`
	Status2xx int       `json:"status2xx"`
	Status3xx int       `json:"status3xx"`
	Status4xx int       `json:"status4xx"`
	Status5xx int       `json:"status5xx"`
	ErrorRate float64   `json:"errorRate"` // 5xx share, 0..1
	AvgMS     float64   `json:"avgMs"`
	P50MS     float64   `json:"p50Ms"`
	P95MS     float64   `json:"p95Ms"`
	P99MS     float64   `json:"p99Ms"`
}

// histogramQuantile estimates a quantile from bucket counts by linear interpolation inside
// the bucket (the last, open bucket reports its lower bound).
func histogramQuantile(hist []int, q float64) float64 {
	total := 0
	for _, c := range hist {
		total += c
	}
	if total == 0 {
		return 0
	}
	rank := q * float64(total)
	seen := 0.0
	bounds := protocol.HTTPLatencyBoundsMS
	for i, c := range hist {
		if c == 0 {
			continue
		}
		if seen+float64(c) >= rank {
			lo := 0.0
			if i > 0 {
				lo = bounds[i-1]
			}
			if i >= len(bounds) {
				return lo
			}
			return lo + (bounds[i]-lo)*(rank-seen)/float64(c)
		}
		seen += float64(c)
	}
	return bounds[len(bounds)-1]
}

// mergeHTTPMetrics sums node buckets into steps of the given size, oldest first. Steps
// without requests are included so charts have a continuous time axis.
func mergeHTTPMetrics(buckets []protocol.HTTPMetricBucket, since time.Time, step time.Duration, now time.Time) (summary HTTPMetricPoint, points []HTTPMetricPoint) {
	type acc struct {
		b    protocol.HTTPMetricBucket
		hist []int
	}
	start := since.Truncate(step)
	n := int(now.Sub(start)/step) + 1
	steps := make([]acc, n)
	total := acc{hist: make([]int, len(protocol.HTTPLatencyBoundsMS)+1)}
	for i := range steps {
		steps[i].b.Minute = start.Add(time.Duration(i) * step)
		steps[i].hist = make([]int, len(protocol.HTTPLatencyBoundsMS)+1)
	}
	add := func(a *acc, b protocol.HTTPMetricBucket) {
		a.b.Requests += b.Requests
		for c := range b.Status {
			a.b.Status[c] += b.Status[c]
		}
		a.b.DurationSumMS += b.DurationSumMS
		for i := range b.Histogram {
			if i < len(a.hist) {
				a.hist[i] += b.Histogram[i]
			}
		}
	}
	for _, b := range buckets {
		if b.Minute.Before(start) {
			continue
		}
		i := int(b.Minute.Sub(start) / step)
		if i >= n {
			continue
		}
		add(&steps[i], b)
		add(&total, b)
	}
	point := func(a acc) HTTPMetricPoint {
		p := HTTPMetricPoint{TS: a.b.Minute, Requests: a.b.Requests, Status2xx: a.b.Status[2], Status3xx: a.b.Status[3], Status4xx: a.b.Status[4], Status5xx: a.b.Status[5]}
		if a.b.Requests > 0 {
			p.ErrorRate = float64(a.b.Status[5]) / float64(a.b.Requests)
			p.AvgMS = a.b.DurationSumMS / float64(a.b.Requests)
			p.P50MS, p.P95MS, p.P99MS = histogramQuantile(a.hist, 0.5), histogramQuantile(a.hist, 0.95), histogramQuantile(a.hist, 0.99)
		}
		return p
	}
	for _, a := range steps {
		points = append(points, point(a))
	}
	summary = point(total)
	summary.TS = start
	return summary, points
}

type httpMetricsRequest struct {
	serviceEnvParams
	Since string `query:"since" json:"-" default:"1h" description:"An RFC 3339 timestamp or a duration ago, like 30m. Limited to 24 hours of history."`
	Step  string `query:"step" json:"-" description:"A duration of at least 1m. Defaults to 1m for up to three hours of history and 5m for longer windows."`
}

type HTTPMetrics struct {
	Since    time.Time         `json:"since"`
	Step     string            `json:"step"`
	Summary  HTTPMetricPoint   `json:"summary"`
	Points   []HTTPMetricPoint `json:"points"`
	Warnings []string          `json:"warnings"`
}

func (s *Server) httpMetrics(w http.ResponseWriter, r *http.Request) {
	sv, env, err := s.serviceCtx(r, routeAccess(r), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	since, err := parseSince(r.URL.Query().Get("since"), time.Hour)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if time.Since(since) > 24*time.Hour {
		since = time.Now().Add(-24 * time.Hour)
	}
	step := time.Minute
	if v := r.URL.Query().Get("step"); v != "" {
		if step, err = time.ParseDuration(v); err != nil || step < time.Minute {
			writeError(w, http.StatusUnprocessableEntity, "step must be a duration of at least 1m")
			return
		}
	} else if time.Since(since) > 3*time.Hour {
		step = 5 * time.Minute
	}
	answers, problems := s.askAllNodes(r.Context(), protocol.RequestHTTPMetrics, protocol.HTTPMetricsRequest{ServiceID: sv.ID.String(), EnvironmentID: env.ID.String(), Since: since})
	var all []protocol.HTTPMetricBucket
	for _, raw := range answers {
		var bs []protocol.HTTPMetricBucket
		if json.Unmarshal(raw, &bs) == nil {
			all = append(all, bs...)
		}
	}
	summary, points := mergeHTTPMetrics(all, since, step, time.Now())
	writeJSON(w, http.StatusOK, HTTPMetrics{Since: since, Step: step.String(), Summary: summary, Points: points, Warnings: problems})
}
