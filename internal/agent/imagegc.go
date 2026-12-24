package agent

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"

	"github.com/servera-build/servera/internal/protocol"
)

// Image garbage collection (ADR 0031). Every deploy of a built service leaves an image
// (servera/<service>:<deployment>), and with several nodes a copy too; nothing removed them. The
// control plane says which built images to keep; the rest go once they are old enough. Only images
// Servera built are touched: registry images, Servera's own, and anything else on the node stay.

// builtTag reports whether a tag is an image Servera built: servera/<uuid>:<uuid>.
func builtTag(tag string) bool {
	rest, ok := strings.CutPrefix(tag, "servera/")
	if !ok {
		return false
	}
	svc, dep, ok := strings.Cut(rest, ":")
	if !ok {
		return false
	}
	_, err1 := uuid.Parse(svc)
	_, err2 := uuid.Parse(dep)
	return err1 == nil && err2 == nil
}

type gcCandidate struct {
	tag  string
	size int64
}

// removableImages picks the built tags not kept and older than minAge.
func removableImages(images []image.Summary, keep map[string]bool, minAge time.Duration, now time.Time) (out []gcCandidate, kept int) {
	for _, im := range images {
		for _, tag := range im.RepoTags {
			if !builtTag(tag) {
				continue
			}
			if keep[tag] || now.Sub(time.Unix(im.Created, 0)) < minAge {
				kept++
				continue
			}
			out = append(out, gcCandidate{tag: tag, size: im.Size})
		}
	}
	return out, kept
}

// ImageGC removes the built images the control plane does not keep. An image a container uses,
// running or stopped, is refused by Docker and stays.
func (r *Runtime) ImageGC(ctx context.Context, req protocol.ImageGCRequest) (*protocol.ImageGCResult, error) {
	list, err := r.docker.ImageList(ctx, client.ImageListOptions{Filters: client.Filters{}.Add("reference", "servera/*")})
	if err != nil {
		return nil, err
	}
	if len(req.Keep) == 0 {
		// A control plane that keeps nothing more likely lost track than means it: never empty a
		// node on that word. Images stay until a list names what to keep.
		return &protocol.ImageGCResult{Removed: []string{}}, nil
	}
	keep := map[string]bool{}
	for _, k := range req.Keep {
		keep[k] = true
	}
	minAge := time.Duration(req.MinAgeSeconds) * time.Second
	if minAge <= 0 {
		minAge = time.Hour
	}
	candidates, kept := removableImages(list.Items, keep, minAge, time.Now())
	res := &protocol.ImageGCResult{Removed: []string{}, Kept: kept}
	for _, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		// Not forced: Docker refuses an image a container still uses.
		if _, err := r.docker.ImageRemove(ctx, c.tag, client.ImageRemoveOptions{PruneChildren: true}); err != nil {
			r.log.Info("image kept: in use", "image", c.tag, "reason", err)
			res.Kept++
			continue
		}
		res.Removed = append(res.Removed, c.tag)
		res.Bytes += c.size
	}
	if len(res.Removed) > 0 {
		r.measureSoon()
		r.log.Info("removed unused images", "count", len(res.Removed), "bytes", res.Bytes)
	}
	return res, nil
}
