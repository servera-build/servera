package server

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/model"
)

// Shared volumes (ADR 0138): a volume belongs to one service, and other apps of its environment can use it
// beside that one, each at a path of its own.

// mountedBy says whether a deployment of a service mounts a volume the service has. Another service's comes
// with the first deployment after it was given, and is only on the server that holds it.
func (v Volume) mountedBy(d Deployment) bool {
	return v.since.IsZero() || !d.CreatedAt.Before(v.since) && v.NodeID != nil && d.NodeID != nil && *v.NodeID == *d.NodeID
}

// mounted are those of a service's volumes that a deployment of it mounts.
func mounted(vols []Volume, d Deployment) []Volume {
	waits := func(v Volume) bool { return !v.mountedBy(d) }
	if !slices.ContainsFunc(vols, waits) {
		return vols
	}
	return slices.DeleteFunc(slices.Clone(vols), waits)
}

// MountedVolumes lists the volumes a deployment mounts, in the order of ServiceVolumes.
func (s *Store) MountedVolumes(ctx context.Context, d Deployment) ([]Volume, error) {
	vols, err := s.ServiceVolumes(ctx, d.ServiceID, d.EnvironmentID)
	return mounted(vols, d), err
}

// ---- who may share --------------------------------------------------------------------

// mayShare says why a service cannot use another one's volume, or nil when it can. The volume's path is the
// one it would have in the service.
func (s *Server) mayShare(ctx context.Context, v Volume, sv Service, envID uuid.UUID) error {
	if v.ServiceID == nil {
		return validationError{errors.New("choose a volume of an app in this environment")}
	}
	vols, err := s.store.ServiceVolumes(ctx, sv.ID, envID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(vols, func(o Volume) bool { return o.ID == v.ID }) {
		return conflictError{fmt.Errorf("%s has the volume %s already", sv.Name, v.Name)}
	}
	if err := s.store.canShare(ctx, v, sv, vols); err != nil {
		return err
	}
	// Both will run where the volume is, or where the first of them is deployed.
	home, err := s.store.volumeHome(ctx, v)
	if err != nil {
		return err
	}
	if home == nil {
		inst, err := s.store.GetInstance(ctx, sv.ID, envID)
		if err != nil || inst.NodeID == nil {
			return err
		}
		home = inst.NodeID
	}
	n, err := s.store.GetNode(ctx, *home)
	if err != nil || n.Public {
		return err
	}
	owner, err := s.store.GetService(ctx, *v.ServiceID)
	if err != nil {
		return err
	}
	for _, of := range []Service{owner, sv} {
		if why := s.cannotRunWithoutPublicAddress(ctx, of, envID); why != "" {
			return conflictError{fmt.Errorf("both run on one server, %s, which has no public address, and %s", n.Name, why)}
		}
	}
	return nil
}

// canShare is what has to be so for a service to use another one's volume beside others, which are all it
// has: when it is given the volume, and when either of the two was deleted and comes back.
func (s *Store) canShare(ctx context.Context, v Volume, sv Service, others []Volume) error {
	owner, err := s.GetService(ctx, *v.ServiceID)
	if err != nil {
		return err
	}
	for _, of := range []Service{owner, sv} {
		if e, err := s.ownExtension(ctx, of.ID); err != nil {
			return err
		} else if e != nil {
			return conflictError{fmt.Errorf("%s belongs to an extension, which cannot share a volume", of.Name)}
		}
		inst, err := s.GetInstance(ctx, of.ID, v.EnvironmentID)
		if err != nil {
			return err
		}
		if is, instead := sharesNone(of, inst.Config); is != "" {
			return conflictError{fmt.Errorf("%s is %s, which cannot share a volume: %s", of.Name, is, instead)}
		}
		// What runs may be what it was before its settings were changed.
		if dep, err := s.ActiveDeployment(ctx, of.ID, v.EnvironmentID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		} else if is, _ := sharesNone(of, dep.Config); err == nil && is != "" {
			return conflictError{fmt.Errorf("%s still runs as %s, which cannot share a volume: deploy its changes first", of.Name, is)}
		}
	}
	if err := freeFolder(v.MountPath, sv, others); err != nil {
		return err
	}
	home, err := s.volumeHome(ctx, v)
	if err != nil || home == nil {
		return err
	}
	for _, o := range others {
		on, err := s.volumeHome(ctx, o)
		if err != nil {
			return err
		}
		if on != nil && *on != *home {
			return conflictError{fmt.Errorf("%s is on %s, and %s, which %s has too, is on %s. A service runs on one server: move one of the two first",
				v.Name, s.nodeName(ctx, *home), o.Name, sv.Name, s.nodeName(ctx, *on))}
		}
	}
	return nil
}

// settled refuses while a volume, or the service that would use it too, is on its way to another server.
func (s *Store) settled(ctx context.Context, v Volume, serviceID uuid.UUID) error {
	if err := s.notMoving(ctx, v, serviceID); err != nil {
		return err
	}
	late, err := s.notRunYet(ctx, v, serviceID)
	if err != nil || late == nil {
		return err
	}
	return late.refuses()
}

func (s *Store) notMoving(ctx context.Context, v Volume, serviceID uuid.UUID) error {
	for _, id := range []uuid.UUID{*v.ServiceID, serviceID} {
		_, err := s.MovingDeployment(ctx, id, v.EnvironmentID)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		sv, err := s.GetService(ctx, id)
		if err != nil {
			return err
		}
		return conflictError{fmt.Errorf("%s is moving to another server: try again once that is done", sv.Name)}
	}
	return nil
}

// movedService is one that has not run yet where it moved to.
type movedService struct{ Service }

func (m movedService) refuses() error {
	return conflictError{fmt.Errorf("%s has moved to another server and has not run there yet: deploy it first", m.Name)}
}

// notRunYet finds which of the two, the service of a volume or the one that would use it too, moved and has not
// run since; nil for neither. Until it has, the copy that the move left behind may be the one that counts again
// (ADR 0089), and its service goes back to it.
func (s *Store) notRunYet(ctx context.Context, v Volume, serviceID uuid.UUID) (*movedService, error) {
	its, err := s.OwnVolumes(ctx, serviceID, v.EnvironmentID)
	if err != nil {
		return nil, err
	}
	for _, v := range append([]Volume{v}, its...) {
		if v.MovedFromNode == nil {
			continue
		}
		if back, err := s.MoveBackable(ctx, v.ID, *v.MovedFromNode); err != nil {
			return nil, err
		} else if back {
			sv, err := s.GetService(ctx, *v.ServiceID)
			return &movedService{sv}, err
		}
	}
	return nil, nil
}

// sharesNone says what a service is that never shares a volume, and what helps instead; "" for an app that may.
func sharesNone(sv Service, cfg model.ServiceConfig) (is, instead string) {
	switch {
	case sv.Kind == "database", sv.StandbyOf != nil, cfg.Source.Type == model.SourceImage && compose.IsDatabaseImage(cfg.Source.Image):
		return "a database", "two programs in its files would destroy them. Connect to it instead"
	case sv.Kind != "app":
		return "a " + sv.Kind, "connect to it with its variables instead"
	case cfg.Source.Type == model.SourceCode:
		return "a function", "keep the files in a bucket instead"
	case cfg.Deploy.CronSchedule != "":
		return "a cron job", "remove its schedule first, or keep the files in a bucket"
	}
	return "", ""
}

// staysShared refuses settings that a service cannot have while it shares a volume.
func (s *Store) staysShared(ctx context.Context, sv Service, envID uuid.UUID, cfg model.ServiceConfig) error {
	is, _ := sharesNone(sv, cfg)
	if is == "" || sv.Kind != "app" { // others share none, whatever their settings
		return nil
	}
	sh, err := s.sharingOf(ctx, volumesOfService, sv.ID, envID)
	if err != nil || sh == nil {
		return err
	}
	with := slices.DeleteFunc(sh.everyone(), func(name string) bool { return name == sv.Name })
	return conflictError{fmt.Errorf("%s shares the volume %s with %s, which %s cannot do: remove it from %s first", sv.Name, sh.volume, listed(with), is, listed(sh.others))}
}

// mountable refuses a path that no volume can be mounted at.
func mountable(at string) error {
	if !strings.HasPrefix(at, "/") || strings.Contains(at, "..") || path.Clean(at) == "/" {
		return validationError{errors.New("the folder starts with a slash: /data")}
	}
	return nil
}

// freeFolder refuses a path at, inside or around one that a service has a volume at.
func freeFolder(at string, sv Service, vols []Volume) error {
	if err := mountable(at); err != nil {
		return err
	}
	folder := path.Clean(at) + "/"
	for _, v := range vols {
		if had := path.Clean(v.MountPath) + "/"; strings.HasPrefix(folder, had) || strings.HasPrefix(had, folder) {
			return conflictError{fmt.Errorf("%s has the volume %s at %s: choose a folder outside of it", sv.Name, v.Name, v.MountPath)}
		}
	}
	return nil
}

// ---- where they run -------------------------------------------------------------------

// volumeHome is the server that holds a volume or, before one does, that its service is placed on; nil for
// neither. A service that ran with a new volume before a deployment recorded its server left files there.
func (s *Store) volumeHome(ctx context.Context, v Volume) (*uuid.UUID, error) {
	if v.NodeID != nil || v.ServiceID == nil {
		return v.NodeID, nil
	}
	inst, err := s.GetInstance(ctx, *v.ServiceID, v.EnvironmentID)
	return inst.NodeID, err
}

func (s *Store) nodeName(ctx context.Context, id uuid.UUID) string {
	n, err := s.GetNode(ctx, id)
	if err != nil {
		return "another server"
	}
	return n.Name
}

// claimVolumes puts a service and all its volumes on one server, and returns which: the one that holds one of
// them already, or else node. Services that share a volume may deploy at the same moment. The rows of all the
// volumes that tie them together are held for it, so that the first decides for the others. One that was
// given to the service after made, when its deployment was, waits for the next. online are the servers that can
// take one now.
func (s *Store) claimVolumes(ctx context.Context, serviceID, envID, node uuid.UUID, made time.Time, online []uuid.UUID) (uuid.UUID, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH RECURSIVE uses AS (
				SELECT id AS volume_id, service_id FROM volumes WHERE environment_id=$2 AND service_id IS NOT NULL AND deleted_at IS NULL
				UNION ALL
				SELECT m.volume_id, m.service_id FROM volume_mounts m JOIN volumes v ON v.id=m.volume_id JOIN services s ON s.id=m.service_id
					WHERE v.environment_id=$2 AND v.deleted_at IS NULL AND s.deleted_at IS NULL AND (m.service_id<>$1 OR m.created_at <= $3)
			), tied AS (
				SELECT volume_id FROM uses WHERE service_id=$1
				UNION
				SELECT there.volume_id FROM tied JOIN uses here ON here.volume_id=tied.volume_id JOIN uses there ON there.service_id=here.service_id
			)
			SELECT volume_id, EXISTS (SELECT 1 FROM uses WHERE uses.volume_id=tied.volume_id AND uses.service_id=$1) FROM tied`, serviceID, envID, made)
		if err != nil {
			return err
		}
		var tied, its []uuid.UUID
		var id uuid.UUID
		var one bool
		if _, err := pgx.ForEachRow(rows, []any{&id, &one}, func() error {
			if tied = append(tied, id); one {
				its = append(its, id)
			}
			return nil
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT v.id, v.name, v.node_id, v.service_id, i.node_id FROM volumes v
			LEFT JOIN service_instances i ON i.service_id=v.service_id AND i.environment_id=v.environment_id
				AND (i.node_id = ANY($2) OR EXISTS (SELECT 1 FROM deployments d WHERE d.service_id=i.service_id AND d.environment_id=i.environment_id AND d.status = ANY($3)))
			WHERE v.id = ANY($1) AND v.deleted_at IS NULL ORDER BY v.id FOR UPDATE OF v`, tied, online, currentStatuses())
		if err != nil {
			return err
		}
		var name, first string
		var holds, runs, here, near, owners *uuid.UUID
		var owner uuid.UUID
		var apart string
		if _, err := pgx.ForEachRow(rows, []any{&id, &name, &holds, &owner, &runs}, func() error {
			switch {
			case holds == nil:
				// Where its own service runs already: that one stays, and this one comes to it.
				if owners == nil && owner != serviceID {
					owners = runs
				}
			case !slices.Contains(its, id):
				near = holds
			case here == nil:
				here, first = holds, name
			case *here != *holds:
				apart = name
			}
			return nil
		}); err != nil {
			return err
		}
		if apart != "" {
			return conflictError{fmt.Errorf("its volumes %s and %s are on different servers, and a service runs on one: remove one of them from it", first, apart)}
		}
		for _, decides := range []*uuid.UUID{here, near, owners} {
			if decides != nil {
				node = *decides
				break
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE volumes SET node_id=$2 WHERE id = ANY($1) AND node_id IS NULL`, its, node); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE service_instances SET node_id=$3 WHERE service_id=$1 AND environment_id=$2`, serviceID, envID, node)
		return err
	})
	return node, err
}

// stillMounts says whether a container of a service may still run with a volume: a stopped deployment goes on
// until its overlap is over and its server has said that it is gone.
func (s *Server) stillMounts(ctx context.Context, v Volume, serviceID uuid.UUID) (bool, error) {
	wanted, err := s.store.RunningDeployments(ctx)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(wanted, func(d Deployment) bool {
		return d.ServiceID == serviceID && d.EnvironmentID == v.EnvironmentID && v.mountedBy(d)
	}) {
		return true, nil
	}
	last, err := s.store.ListDeployments(ctx, serviceID, v.EnvironmentID, 20)
	return slices.ContainsFunc(last, func(d Deployment) bool { return v.mountedBy(d) && len(s.hub.WorkloadStatuses(d.ID)) > 0 }), err
}

// ---- what is refused while a volume is shared -----------------------------------------

// volumeSharing is a volume that several services use, in names.
type volumeSharing struct {
	volume, owner, env string
	others             []string // that use it beside its owner
}

func (sh volumeSharing) everyone() []string { return append([]string{sh.owner}, sh.others...) }

// volumesOfService picks, for sharings and holdVolumes, what a service ($1) has in an environment ($2).
const volumesOfService = `v.environment_id=$2 AND (v.service_id=$1 OR v.id IN (SELECT volume_id FROM volume_mounts WHERE service_id=$1))`

// sharings are those of the volumes v that where picks which several services use.
func (s *Store) sharings(ctx context.Context, where string, args ...any) ([]volumeSharing, error) {
	rows, err := s.db.Query(ctx, `SELECT v.name, o.name, e.name, array_agg(u.name ORDER BY m.created_at, u.id) FROM volumes v
		JOIN services o ON o.id=v.service_id JOIN environments e ON e.id=v.environment_id
		JOIN volume_mounts m ON m.volume_id=v.id JOIN services u ON u.id=m.service_id AND u.deleted_at IS NULL
		WHERE v.deleted_at IS NULL AND `+where+` GROUP BY v.id, o.name, e.name ORDER BY v.id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (volumeSharing, error) {
		var sh volumeSharing
		return sh, r.Scan(&sh.volume, &sh.owner, &sh.env, &sh.others)
	})
}

// sharingOf is the first of sharings; nil when there is none.
func (s *Store) sharingOf(ctx context.Context, where string, args ...any) (*volumeSharing, error) {
	all, err := s.sharings(ctx, where, args...)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return &all[0], nil
}

// holdVolumes keeps the volumes v that where picks as they are until the transaction in ctx ends: none of them
// is shared with one more service meanwhile (AttachVolume), or deleted.
func (s *Store) holdVolumes(ctx context.Context, where string, args ...any) error {
	_, err := s.db.Exec(ctx, `SELECT 1 FROM volumes v WHERE v.deleted_at IS NULL AND `+where+` ORDER BY v.id FOR UPDATE`, args...)
	return err
}

// usedByOthers refuses what would take a volume away under the services that use it beside its own.
func (s *Store) usedByOthers(ctx context.Context, where string, args ...any) error {
	sh, err := s.sharingOf(ctx, where, args...)
	if err != nil || sh == nil {
		return err
	}
	use, from := "uses", sh.others[0]
	if len(sh.others) > 1 {
		use, from = "use", "them"
	}
	return conflictError{fmt.Errorf("%s %s %s's volume %s in %s: remove it from %s first", listed(sh.others), use, sh.owner, sh.volume, sh.env, from)}
}

// holdUnshared is holdVolumes and usedByOthers in one, for whoever deletes the volumes in that transaction.
func (s *Store) holdUnshared(ctx context.Context, where string, args ...any) error {
	if err := s.holdVolumes(ctx, where, args...); err != nil {
		return err
	}
	return s.usedByOthers(ctx, where, args...)
}

// mayMove refuses to move a service with a shared volume: the other services would go on with the copy it
// leaves behind.
func (s *Store) mayMove(ctx context.Context, serviceID, envID uuid.UUID) error {
	sh, err := s.sharingOf(ctx, volumesOfService, serviceID, envID)
	if err != nil || sh == nil {
		return err
	}
	return conflictError{fmt.Errorf("%s is used by %s; a shared volume cannot move to another server yet. Remove it from %s, move %s, and add it again",
		sh.volume, listed(sh.everyone()), listed(sh.others), sh.owner)}
}

// listed writes names as a sentence has them: a, b and c.
func listed(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// ---- what comes back ------------------------------------------------------------------

// reviveSharing looks after what was shared, once a deleted thing and its volumes are back. A service whose
// folder is gone does not start without it.
func (o *restored) reviveSharing(ctx context.Context, s *Store, tx pgx.Tx, id, subject uuid.UUID, volumes []uuid.UUID) error {
	ctx = within(ctx, tx)
	// Nobody deletes one of them while a service that uses it comes back.
	if err := s.holdVolumes(ctx, `v.project_id=$1 AND EXISTS (SELECT 1 FROM volume_mounts m WHERE m.volume_id=v.id)`, o.ProjectID); err != nil {
		return err
	}
	// What ran without a volume meanwhile has it again with its next deployment, as if it were new. It may have
	// been deployed while this waited for the project's row, so now() is too early.
	if _, err := tx.Exec(ctx, `UPDATE volume_mounts SET created_at=clock_timestamp() WHERE volume_id = ANY($1)`, volumes); err != nil {
		return err
	}
	if err := o.withoutFolder(ctx, tx, id, subject); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT m.volume_id, v.environment_id, m.service_id FROM volume_mounts m
		JOIN volumes v ON v.id=m.volume_id AND v.deleted_at IS NULL JOIN services s ON s.id=m.service_id AND s.deleted_at IS NULL
		WHERE m.service_id=$1 OR m.volume_id = ANY($2) ORDER BY m.created_at, m.volume_id, m.service_id`, subject, volumes)
	if err != nil {
		return err
	}
	type use struct{ volume, env, service uuid.UUID }
	uses, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (use, error) {
		var u use
		return u, r.Scan(&u.volume, &u.env, &u.service)
	})
	if err != nil {
		return err
	}
	for _, u := range uses {
		sv, err := s.GetService(ctx, u.service)
		if err != nil {
			return err
		}
		vols, err := s.ServiceVolumes(ctx, u.service, u.env)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(vols, func(v Volume) bool { return v.ID == u.volume })
		if i < 0 {
			continue
		}
		v := vols[i]
		if err := s.notMoving(ctx, v, u.service); err != nil {
			return err // it would start beside the copy: nothing comes back until then
		}
		late, err := s.notRunYet(ctx, v, u.service)
		if err != nil {
			return err
		}
		switch {
		case late == nil:
			err = s.canShare(ctx, v, sv, slices.Delete(slices.Clone(vols), i, i+1))
		case u.service == subject && late.ID != subject:
			return late.refuses()
		default: // what comes back cannot be deployed before it is back
			err = late.refuses()
		}
		if err == nil {
			if u.service != subject && (o.Kind == deletedService || o.Kind == deletedVolume) {
				o.note("Deploy " + sv.Name + " to have " + v.Name + " in it again.")
			}
			continue
		}
		var conflict conflictError
		var invalid validationError
		if !errors.As(err, &conflict) && !errors.As(err, &invalid) {
			return err
		}
		// Either of the two has changed since.
		if _, err := tx.Exec(ctx, `DELETE FROM volume_mounts WHERE volume_id=$1 AND service_id=$2`, v.ID, sv.ID); err != nil {
			return err
		}
		note, starting := fmt.Sprintf("%s does not have the volume %s any more: %s.", sv.Name, v.Name, err), len(o.Live)
		if err := o.holdBack(ctx, tx, u.service, u.env); err != nil {
			return err
		}
		if len(o.Live) < starting {
			note += " " + sv.Name + " is not running."
		}
		o.note(note)
	}
	return nil
}

// withoutFolder finds what came back while a volume it used is still deleted: it is not started, and why is said.
func (o *restored) withoutFolder(ctx context.Context, tx pgx.Tx, id, subject uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT s.id, s.name, v.environment_id, v.name, w.name, coalesce(d.name, '')
		FROM volume_mounts m JOIN services s ON s.id=m.service_id AND s.deleted_at IS NULL
		JOIN volumes v ON v.id=m.volume_id AND v.deleted_at IS NOT NULL JOIN services w ON w.id=v.service_id
		JOIN environments e ON e.id=v.environment_id AND e.deleted_at IS NULL
		LEFT JOIN deletions d ON d.id=v.deletion_id AND d.id <> $3 AND d.restored_at IS NULL AND d.gone_at IS NULL AND d.keep_until > now() AND v.purged_at IS NULL
		WHERE (s.id=$1 OR EXISTS (SELECT 1 FROM deployments x WHERE x.id = ANY($2) AND x.service_id=s.id AND x.environment_id=v.environment_id))
			AND NOT EXISTS (SELECT 1 FROM deployments x WHERE x.service_id=s.id AND x.environment_id=v.environment_id AND x.created_at > v.deleted_at)
		ORDER BY 2, 4`, subject, o.Live, id) // one that was deployed since runs without it already
	if err != nil {
		return err
	}
	type lost struct {
		service, env                  uuid.UUID
		name, volume, owner, deletion string
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (lost, error) {
		var l lost
		return l, r.Scan(&l.service, &l.name, &l.env, &l.volume, &l.owner, &l.deletion)
	})
	if err != nil {
		return err
	}
	for _, l := range all {
		if err := o.holdBack(ctx, tx, l.service, l.env); err != nil {
			return err
		}
		note := fmt.Sprintf("%s used %s's volume %s, which has been deleted: %s is not running. ", l.name, l.owner, l.volume, l.name)
		if l.deletion != "" {
			note += fmt.Sprintf("Put %s back too, then deploy %s.", l.deletion, l.name)
		} else {
			note += "Deploy it to run it without that folder."
		}
		o.note(note)
	}
	return nil
}

// note adds one that is not there yet: what holds for a service often does in several environments.
func (o *restored) note(s string) {
	if !slices.Contains(o.Notes, s) {
		o.Notes = append(o.Notes, s)
	}
}

// holdBack keeps a service that came back from being started in an environment.
func (o *restored) holdBack(ctx context.Context, tx pgx.Tx, service, env uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT id FROM deployments WHERE id = ANY($1) AND service_id=$2 AND environment_id=$3`, o.Live, service, env)
	if err != nil {
		return err
	}
	its, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	o.Live = slices.DeleteFunc(o.Live, func(d uuid.UUID) bool { return slices.Contains(its, d) })
	return err
}
