package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/moby/moby/api/types/build"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/wire"
)

func TestPruneCPUSamples(t *testing.T) {
	cpuMu.Lock()
	orig := cpuSamples
	cpuSamples = map[string]cpuSample{
		"alive-1": {total: 100, system: 1000},
		"dead-1":  {total: 200, system: 2000},
		"dead-2":  {total: 300, system: 3000},
	}
	cpuMu.Unlock()
	t.Cleanup(func() {
		cpuMu.Lock()
		cpuSamples = orig
		cpuMu.Unlock()
	})

	pruneCPUSamples(map[string]bool{"alive-1": true})

	cpuMu.Lock()
	defer cpuMu.Unlock()
	if len(cpuSamples) != 1 {
		t.Fatalf("expected 1 sample after prune, got %d: %+v", len(cpuSamples), cpuSamples)
	}
	if _, ok := cpuSamples["alive-1"]; !ok {
		t.Fatalf("alive-1 was pruned")
	}
}

func TestRuntimeStatusParallelAndOneShot(t *testing.T) {
	const numContainers = 32
	const perCallDelay = 10 * time.Millisecond

	var oneShotSeen atomic.Int32
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			items := make([]map[string]any, numContainers)
			for i := 0; i < numContainers; i++ {
				items[i] = map[string]any{
					"Id":    fmt.Sprintf("cid-%02d", i),
					"Names": []string{fmt.Sprintf("/srv-app-%02d", i)},
					"State": "running",
					"Labels": map[string]string{
						LabelManaged:    "true",
						LabelKind:       "workload",
						LabelDeployment: "dep-1",
					},
				}
			}
			_ = json.NewEncoder(w).Encode(items)
		case strings.HasSuffix(r.URL.Path, "/stats"):
			if v := r.URL.Query().Get("one-shot"); v == "1" || v == "true" {
				oneShotSeen.Add(1)
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(perCallDelay)
			inFlight.Add(-1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cpu_stats": map[string]any{
					"cpu_usage":        map[string]any{"total_usage": 1000},
					"system_cpu_usage": 10000,
					"online_cpus":      2,
				},
				"memory_stats": map[string]any{
					"usage": 64 << 20,
					"stats": map[string]any{"inactive_file": 4 << 20},
				},
				"networks": map[string]any{
					"eth0": map[string]any{"rx_bytes": 1234, "tx_bytes": 5678},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/json"):
			time.Sleep(perCallDelay)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":           "cid",
				"RestartCount": 0,
				"State":        map[string]any{"Running": true, "StartedAt": time.Now().UTC().Format(time.RFC3339Nano)},
				"NetworkSettings": map[string]any{
					"Networks": map[string]any{
						"servera-env-test": map[string]any{"IPAddress": "10.200.0.5"},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli, err := client.New(client.WithHost(srv.URL), client.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}
	defer cli.Close()

	rt := NewRuntime(cli, nil, nil)
	start := time.Now()
	ws, err := rt.Status(context.Background())
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(ws) != numContainers {
		t.Fatalf("got %d workloads, want %d", len(ws), numContainers)
	}
	if got := oneShotSeen.Load(); got != numContainers {
		t.Fatalf("expected one-shot=1 on all %d stats calls, got %d", numContainers, got)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected parallel stats collection, max in-flight was %d", maxInFlight.Load())
	}
	for _, w := range ws {
		if w.IP != "10.200.0.5" || w.MemoryBytes != 60<<20 || w.NetRxBytes != 1234 || w.NetTxBytes != 5678 {
			t.Fatalf("unexpected workload status: %+v", w)
		}
	}
	t.Logf("Status(%d containers, %v/call) completed in %v (max concurrent stats=%d; sequential baseline >= %v)",
		numContainers, perCallDelay, elapsed, maxInFlight.Load(), time.Duration(numContainers)*2*perCallDelay)
}

func TestSortDiskUse(t *testing.T) {
	vol := func(name string, size int64, labels map[string]string) volume.Volume {
		return volume.Volume{Name: name, Labels: labels, UsageData: &volume.UsageData{Size: size}}
	}
	own := func(name string) map[string]string {
		return map[string]string{"com.docker.compose.project": "servera", "com.docker.compose.volume": name}
	}
	var du client.DiskUsageResult
	du.Images.TotalSize = 100
	du.BuildCache.Items = []build.CacheRecord{{Size: 1}, {Size: 60, Shared: true}}
	du.Volumes.Items = []volume.Volume{
		vol("servera-vol-x", 1000, nil), // a service's: reported with its own size
		vol("servera_servera-buildkit", 40, own("servera-buildkit")),
		vol("servera_servera-db", 7, own("servera-db")),
		vol("somebody-else", 3, nil),
		vol("unknown", -1, nil), // Docker could not measure it
	}
	du.Containers.Items = []container.Summary{{Names: []string{"/srv-web"}, SizeRw: 9}, {Names: []string{"/srv-idle"}}}
	got := sortDiskUse(du)
	want := &protocol.DiskUse{Images: 100, BuildCache: 41, System: 7, OtherVolumes: 3, Containers: map[string]int64{"srv-web": 9}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// What is no workload is told on its own: a workload is in the other list.
func TestOtherContainers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/stats") {
			_, _ = w.Write([]byte(`{"memory_stats":{"usage":500}}`))
			return
		}
		_, _ = fmt.Fprintf(w, `[{"Id":"a","Names":["/servera-edge"],"State":"running"},{"Id":"b","Names":["/srv-web"],"State":"running","Labels":{%q:"workload"}},{"Id":"c","Names":["/srv-addr-web"],"State":"running","Labels":{%q:%q}}]`, LabelKind, LabelKind, kindAddress)
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost(srv.URL), client.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	r := NewRuntime(cli, nil, nil)
	r.measureOthers(t.Context())
	got := r.OtherContainers()
	if len(got) != 1 || got[0].Name != "servera-edge" || got[0].State != "running" || got[0].MemoryBytes != 500 {
		t.Errorf("got %+v, want only servera-edge", got)
	}
}

// limits shortens how long Docker is waited for.
func limits(t *testing.T, stats, disk time.Duration) {
	s, d := statsLimit, diskLimit
	statsLimit, diskLimit = stats, disk
	t.Cleanup(func() { statsLimit, diskLimit = s, d })
}

// One container that does not answer keeps the figures it had; the others go on being measured.
func TestOtherContainersKeepWhatDoesNotAnswer(t *testing.T) {
	limits(t, 100*time.Millisecond, time.Minute)
	var stuck, gone atomic.Bool
	var used atomic.Int64
	used.Store(500)
	r := NewRuntime(answeringDocker(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/a/stats") && stuck.Load():
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/stats"):
			_, _ = fmt.Fprintf(w, `{"memory_stats":{"usage":%d}}`, used.Load())
		case gone.Load():
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte(`[{"Id":"a","Names":["/a"],"State":"running"},{"Id":"b","Names":["/b"],"State":"running"}]`))
		}
	}), nil, nil)
	want := func(when string, a, b uint64) {
		t.Helper()
		r.measureOthers(t.Context())
		if got := r.OtherContainers(); len(got) != 2 || got[0].MemoryBytes != a || got[1].MemoryBytes != b {
			t.Errorf("%s: %+v, want %d and %d", when, got, a, b)
		}
	}
	want("both answer", 500, 500)
	stuck.Store(true)
	used.Store(700)
	want("a is stuck", 500, 700)
	gone.Store(true)
	want("Docker lists nothing", 500, 700)
}

// A container that is no workload and never answers holds up neither the status nor a new desired state.
func TestStatusDoesNotWaitForOtherContainers(t *testing.T) {
	limits(t, time.Minute, time.Minute)
	asked := make(chan struct{}, 1)
	cli := answeringDocker(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/stats"):
			select {
			case asked <- struct{}{}:
			default:
			}
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/containers/json") && strings.Contains(r.URL.RawQuery, "workload"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[{"Id":"a","Names":["/somebodys-own"],"State":"running"}]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	status := make(chan struct{}, 1)
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for c := wire.New(ws); ; {
			env, err := c.Recv(r.Context())
			if err != nil {
				return
			}
			if env.Type == protocol.TypeNodeStatus {
				select {
				case status <- struct{}{}:
				default:
				}
			}
		}
	}))
	t.Cleanup(cp.Close)
	ws, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(cp.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	a := &Agent{cfg: Config{DataDir: t.TempDir()}, log: log, docker: cli, runtime: NewRuntime(cli, log, nil), access: NewAccessLog("", log), kick: make(chan struct{}, 1)}
	a.takeover = &takeoverSvc{a: a, log: log}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wait := func(what string, c <-chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: still waiting after 10 s", what)
		}
	}
	wg.Go(func() { a.runtime.RunContainerMeter(ctx) })
	wait("the container is asked", asked)
	wg.Go(func() { a.statusLoop(ctx, wire.New(ws)) })
	wait("the status", status)
	set := make(chan struct{})
	go func() { a.setDesired(&protocol.DesiredState{Revision: 7}); close(set) }()
	wait("a new desired state", set)
}

// Images that Docker does not finish measuring leave the volumes their sizes, and the next round comes.
func TestMeasureVolumesEnds(t *testing.T) {
	limits(t, time.Minute, 200*time.Millisecond)
	r := NewRuntime(answeringDocker(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("type") != "volume" {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(`{"VolumeUsage":{"Items":[{"Name":"servera-vol-ends","UsageData":{"Size":7}}]}}`))
	}), nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	r.measureVolumes(ctx)
	if ctx.Err() != nil {
		t.Error("it ended only with its context")
	}
	if got := r.VolumeSizes()["servera-vol-ends"]; got != 7 {
		t.Errorf("the volume has %d bytes, want 7", got)
	}
}

// What was freed is measured at once, and told: the list would show it for five minutes more.
func TestFreedSpaceIsMeasuredAtOnce(t *testing.T) {
	var removed atomic.Bool
	var measured atomic.Int32
	r := NewRuntime(answeringDocker(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			removed.Store(true)
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/images/json"):
			_, _ = w.Write([]byte(`[{"Id":"old","RepoTags":["servera/6f1c1a0e-8a55-4f0b-9b6e-0d4f7a3c2b11:0b7f2f0a-3f3c-4b1e-8d55-5a1c9e6d7f22"],"Created":1,"Size":40}]`))
		case r.URL.Query().Get("type") == "volume":
			_, _ = w.Write([]byte(`{}`))
		default:
			size := 60
			if removed.Load() {
				size = 20
			}
			measured.Add(1)
			_, _ = fmt.Fprintf(w, `{"ImageUsage":{"TotalSize":%d}}`, size)
		}
	}), slog.New(slog.DiscardHandler), nil)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() { r.RunVolumeMeter(ctx) })
	images := func(want int64) {
		t.Helper()
		select {
		case <-r.statusKick:
		case <-time.After(10 * time.Second):
			t.Fatal("no new measurement was told")
		}
		if d := r.DiskUse(); d == nil || d.Images != want {
			t.Errorf("images: %+v, want %d", d, want)
		}
	}
	images(60)
	res, err := r.ImageGC(ctx, protocol.ImageGCRequest{Keep: []string{"servera/web:new"}})
	if err != nil || len(res.Removed) != 1 {
		t.Fatalf("removed %+v, %v", res, err)
	}
	images(20)
}

func answeringDocker(t *testing.T, answer http.HandlerFunc) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		answer(w, r)
	}))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}
