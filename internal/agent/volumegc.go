package agent

import (
	"context"
	"strings"

	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
)

// VolumeGC removes the Docker volumes the control plane names: those of deleted volumes, and the
// copies moves left behind. Nothing else is touched: a name that is not a Servera volume is
// refused, and Docker itself refuses a volume a container (even a stopped one) still uses.
func (r *Runtime) VolumeGC(ctx context.Context, req protocol.VolumeGCRequest) (*protocol.VolumeGCResult, error) {
	list, err := r.docker.VolumeList(ctx, client.VolumeListOptions{Filters: client.Filters{}.Add("name", "servera-vol-")})
	if err != nil {
		return nil, err
	}
	here := map[string]bool{}
	for _, v := range list.Items {
		here[v.Name] = true
	}
	sizes := r.VolumeSizes()
	res := &protocol.VolumeGCResult{Removed: []string{}, Missing: []string{}, Failed: map[string]string{}}
	for _, name := range req.Remove {
		if ctx.Err() != nil {
			break
		}
		if !strings.HasPrefix(name, "servera-vol-") {
			res.Failed[name] = "not a Servera volume"
			continue
		}
		if !here[name] {
			res.Missing = append(res.Missing, name)
			continue
		}
		if _, err := r.docker.VolumeRemove(ctx, name, client.VolumeRemoveOptions{}); err != nil {
			res.Failed[name] = err.Error()
			continue
		}
		res.Removed = append(res.Removed, name)
		res.Bytes += sizes[name]
	}
	if len(res.Removed) > 0 {
		r.measureSoon()
		r.log.Info("removed deleted volumes", "count", len(res.Removed), "bytes", res.Bytes)
	}
	return res, nil
}
