package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
)

type cpuSample struct{ total, system uint64 }

var (
	cpuMu      sync.Mutex
	cpuSamples = map[string]cpuSample{}
)

// usageStats is what one container uses right now.
type usageStats struct {
	cpu    float64 // percent, 100 = one full core
	mem    uint64  // bytes, without the reclaimable page cache
	rx, tx uint64  // bytes received and sent since the container started
}

// A Docker that is stuck may never answer. statsLimit is how long one container is waited for, diskLimit
// how long a measurement of the disk may take: it walks every file of the volumes.
var (
	statsLimit = 3 * time.Second
	diskLimit  = 10 * time.Minute
)

// usage returns CPU percent (100 = one full core) since the previous call for the same
// container, memory in use excluding the page cache (what the kernel can reclaim), and the
// container's network counters. It is false for a container Docker says nothing of in time.
func (r *Runtime) usage(ctx context.Context, id string) (usageStats, bool) {
	ctx, cancel := context.WithTimeout(ctx, statsLimit)
	defer cancel()
	res, err := r.docker.ContainerStats(ctx, id, client.ContainerStatsOptions{Stream: false, IncludePreviousSample: false})
	if err != nil {
		return usageStats{}, false
	}
	defer res.Body.Close()
	var s container.StatsResponse
	if err := json.NewDecoder(res.Body).Decode(&s); err != nil {
		return usageStats{}, false
	}
	var u usageStats
	for _, n := range s.Networks {
		u.rx += n.RxBytes
		u.tx += n.TxBytes
	}
	mem := s.MemoryStats.Usage
	if inactive, ok := s.MemoryStats.Stats["inactive_file"]; ok && inactive < mem {
		mem -= inactive // cgroup v2
	}

	u.mem = mem

	cpuMu.Lock()
	defer cpuMu.Unlock()
	prev, ok := cpuSamples[id]
	cur := cpuSample{total: s.CPUStats.CPUUsage.TotalUsage, system: s.CPUStats.SystemUsage}
	cpuSamples[id] = cur
	if !ok || cur.system <= prev.system || cur.total < prev.total {
		return u, true
	}
	cpus := float64(s.CPUStats.OnlineCPUs)
	if cpus == 0 {
		cpus = 1
	}
	u.cpu = float64(cur.total-prev.total) / float64(cur.system-prev.system) * cpus * 100
	return u, true
}

// pruneCPUSamples removes cached samples for containers that are no longer present.
func pruneCPUSamples(alive map[string]bool) {
	cpuMu.Lock()
	defer cpuMu.Unlock()
	for id := range cpuSamples {
		if !alive[id] {
			delete(cpuSamples, id)
		}
	}
}

// OtherContainers returns what the running containers that are no workload used when they were measured
// last: Servera's own, its jobs, and what somebody else runs on the server. It never waits for Docker.
func (r *Runtime) OtherContainers() []protocol.OtherContainer {
	if l := r.others.Load(); l != nil {
		return *l // replaced as a whole, never changed
	}
	return nil
}

// RunContainerMeter measures the containers that are no workload every few seconds until ctx ends. It is
// apart from the status: one of them that is stuck must not hold up what the control plane waits for.
func (r *Runtime) RunContainerMeter(ctx context.Context) {
	for {
		r.measureOthers(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// measureOthers keeps what was known of a container that does not answer, and all of it when Docker does
// not list them.
func (r *Runtime) measureOthers(ctx context.Context) {
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := r.docker.ContainerList(lctx, client.ContainerListOptions{})
	if err != nil {
		return
	}
	known := map[string]protocol.OtherContainer{}
	for _, o := range r.OtherContainers() {
		known[o.Name] = o
	}
	alive := make(map[string]bool, len(res.Items))
	for _, c := range res.Items {
		alive[c.ID] = true
	}
	pruneCPUSamples(alive)
	list := slices.DeleteFunc(res.Items, func(c container.Summary) bool {
		// An address holder uses next to nothing, and every service has one: they would hide the rest.
		return c.Labels[LabelKind] == "workload" || c.Labels[LabelKind] == kindAddress || len(c.Names) == 0
	})
	out := make([]protocol.OtherContainer, len(list))
	sem := make(chan struct{}, statusConcurrency)
	var wg sync.WaitGroup
	for i, c := range list {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			name := strings.TrimPrefix(c.Names[0], "/")
			o := known[name]
			if u, ok := r.usage(ctx, c.ID); ok {
				o.CPUPercent, o.MemoryBytes = u.cpu, u.mem
			}
			o.Name, o.State = name, string(c.State)
			out[i] = o
		})
	}
	wg.Wait()
	r.others.Store(&out)
}

// Volume sizes are measured every few minutes (walking a volume's files is not free) and
// reported with every status.
var (
	volumeMu    sync.Mutex
	volumeSizes = map[string]int64{}
	diskUse     *protocol.DiskUse
)

func (r *Runtime) measureVolumes(ctx context.Context) {
	du, err := r.diskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
	if err != nil {
		return
	}
	sizes := map[string]int64{}
	for _, v := range du.Volumes.Items {
		if strings.HasPrefix(v.Name, "servera-vol-") && v.UsageData != nil && v.UsageData.Size >= 0 {
			sizes[v.Name] = v.UsageData.Size
		}
	}
	volumeMu.Lock()
	volumeSizes = sizes
	volumeMu.Unlock()

	// Asked for on its own: the volumes are known also where Docker cannot say the rest.
	rest, err := r.diskUsage(ctx, client.DiskUsageOptions{Images: true, Containers: true, BuildCache: true, Verbose: true})
	if err != nil {
		return
	}
	rest.Volumes = du.Volumes
	use := sortDiskUse(rest)
	volumeMu.Lock()
	diskUse = use
	volumeMu.Unlock()
}

func (r *Runtime) diskUsage(ctx context.Context, opts client.DiskUsageOptions) (client.DiskUsageResult, error) {
	ctx, cancel := context.WithTimeout(ctx, diskLimit)
	defer cancel()
	return r.docker.DiskUsage(ctx, opts)
}

// sortDiskUse says what takes the disk beside the volumes of services.
func sortDiskUse(du client.DiskUsageResult) *protocol.DiskUse {
	use := &protocol.DiskUse{Images: du.Images.TotalSize, Containers: map[string]int64{}}
	for _, b := range du.BuildCache.Items {
		if !b.Shared { // what an image has too is counted there
			use.BuildCache += b.Size
		}
	}
	for _, v := range du.Volumes.Items {
		if v.UsageData == nil || v.UsageData.Size < 0 || strings.HasPrefix(v.Name, "servera-vol-") {
			continue
		}
		switch project := v.Labels["com.docker.compose.project"]; {
		case project == "servera" && v.Labels["com.docker.compose.volume"] == "servera-buildkit":
			use.BuildCache += v.UsageData.Size
		case project == "servera" || strings.HasPrefix(v.Name, "servera"):
			use.System += v.UsageData.Size
		default:
			use.OtherVolumes += v.UsageData.Size
		}
	}
	for _, c := range du.Containers.Items {
		if len(c.Names) > 0 && c.SizeRw > 0 {
			use.Containers[strings.TrimPrefix(c.Names[0], "/")] = c.SizeRw
		}
	}
	return use
}

// DiskUse returns what was measured last beside the volumes; nil until it was.
func (r *Runtime) DiskUse() *protocol.DiskUse {
	volumeMu.Lock()
	defer volumeMu.Unlock()
	return diskUse // replaced as a whole, never changed
}

// VolumeSizes returns the last measured size of each Servera volume on this node.
func (r *Runtime) VolumeSizes() map[string]int64 {
	volumeMu.Lock()
	defer volumeMu.Unlock()
	out := make(map[string]int64, len(volumeSizes))
	for k, v := range volumeSizes {
		out[k] = v
	}
	return out
}

// measureSoon asks for the disk to be measured now: something was removed from it.
func (r *Runtime) measureSoon() {
	select {
	case r.measureKick <- struct{}{}:
	default:
	}
}

// RunVolumeMeter measures what takes the disk now, every five minutes and when it is asked to, until
// ctx ends.
func (r *Runtime) RunVolumeMeter(ctx context.Context) {
	for {
		r.measureVolumes(ctx)
		r.kickStatus()
		select {
		case <-ctx.Done():
			return
		case <-r.measureKick:
		case <-time.After(5 * time.Minute):
		}
	}
}
