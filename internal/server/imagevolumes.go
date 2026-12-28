package server

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/model"
)

// keepImageData gives a service the volumes its image asks for: what the image declares as its data
// (VOLUME) would otherwise be gone with the next deployment, and nobody is told. Only for a service that
// never had a volume here, of its own or shared: one somebody chose, or deleted, stays their choice. With several replicas
// there is none either, since a volume belongs to one container.
func (d *deployer) keepImageData(ctx context.Context, dep Deployment, sv Service, cfg model.ServiceConfig, nodeID uuid.UUID, declared []string) error {
	paths := dataPaths(declared)
	if len(paths) == 0 || sv.Kind != "app" || cfg.Deploy.Replicas > 1 || cfg.Deploy.CronSchedule != "" {
		return nil
	}
	var had bool
	if err := d.srv.store.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM volumes WHERE service_id=$1 AND environment_id=$2)
		OR EXISTS(SELECT 1 FROM volume_mounts m JOIN volumes v ON v.id=m.volume_id WHERE m.service_id=$1 AND v.environment_id=$2)`,
		sv.ID, dep.EnvironmentID).Scan(&had); err != nil || had {
		return err
	}
	for i, p := range paths {
		name := sv.Slug + "-volume"
		if i > 0 {
			name = fmt.Sprintf("%s-%d", name, i+1)
		}
		v, err := d.srv.store.CreateVolume(ctx, sv.ProjectID, dep.EnvironmentID, sv.ID, name, p)
		if err != nil {
			return err
		}
		if err := d.srv.store.SetVolumeNode(ctx, v.ID, nodeID); err != nil {
			return err
		}
		d.logf(dep.ID, "build", "The image keeps its data in %s: it has a volume now, so that deployments do not empty it", p)
	}
	d.srv.enableVolumeBackups(ctx, sv, dep.EnvironmentID)
	return nil
}

// passing are folders whose contents are no loss, whatever an image declares.
var passing = []string{"/tmp", "/run", "/dev", "/proc", "/sys", "/var/run", "/var/tmp", "/var/cache", "/var/log"}

// dataPaths are the folders among those an image declares that hold data, without the ones inside others.
func dataPaths(declared []string) []string {
	var out []string
	within := func(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
	all := make([]string, len(declared))
	for i, p := range declared {
		all[i] = path.Clean(p)
	}
	slices.Sort(all)
	for _, p := range all {
		if !path.IsAbs(p) || p == "/" || slices.ContainsFunc(append(passing, out...), func(dir string) bool { return within(p, dir) }) {
			continue
		}
		out = append(out, p)
	}
	return out
}
