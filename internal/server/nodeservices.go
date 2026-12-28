package server

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/protocol"
)

// NodeService is one service running on a server: what it is and where it belongs, and what its
// containers there use right now (a service with replicas on several servers counts only these).
type NodeService struct {
	ProjectID       uuid.UUID `json:"projectId"`
	ProjectName     string    `json:"projectName"`
	EnvironmentID   uuid.UUID `json:"environmentId"`
	EnvironmentName string    `json:"environmentName"`
	ServiceID       uuid.UUID `json:"serviceId"`
	ServiceName     string    `json:"serviceName"`
	ServiceKind     string    `json:"serviceKind"`
	ServiceTemplate string    `json:"serviceTemplate"`
	ServiceIcon     string    `json:"serviceIcon"`
	SourceType      string    `json:"sourceType"`
	Repo            string    `json:"repo,omitempty"`
	Image           string    `json:"image,omitempty"`
	// Containers is how many of the service's containers run on this server; Healthy how many of
	// them pass their health check.
	Containers  int     `json:"containers"`
	Healthy     int     `json:"healthy"`
	State       string  `json:"state" enum:"healthy,starting,exited,failed"`
	CPUPercent  float64 `json:"cpuPercent"`
	MemoryBytes uint64  `json:"memoryBytes"`
	// DiskBytes is what its containers here wrote outside its volumes.
	DiskBytes int64      `json:"diskBytes"`
	Restarts  int        `json:"restarts"`
	StartedAt *time.Time `json:"startedAt"`
}

// NodeContainer is a container on the server that belongs to no service of a project: Servera's own,
// a job it runs there, or one that somebody else started.
type NodeContainer struct {
	Name        string  `json:"name"`
	State       string  `json:"state"`
	CPUPercent  float64 `json:"cpuPercent"`
	MemoryBytes uint64  `json:"memoryBytes"`
	DiskBytes   int64   `json:"diskBytes"`
}

// NodeDisk is what takes the server's disk beside the volumes of services and what containers wrote, in bytes.
type NodeDisk struct {
	Images     int64 `json:"images"`
	BuildCache int64 `json:"buildCache"`
	// System is Servera's own data; OtherVolumes the volumes Servera did not make.
	System       int64 `json:"system"`
	OtherVolumes int64 `json:"otherVolumes"`
}

// NodeVolume is a volume kept on the server: it holds the server until it is moved away.
type NodeVolume struct {
	ID              uuid.UUID  `json:"id"`
	Name            string     `json:"name"`
	MountPath       string     `json:"mountPath"`
	UsedBytes       int64      `json:"usedBytes"`
	ProjectID       uuid.UUID  `json:"projectId"`
	ProjectName     string     `json:"projectName"`
	EnvironmentID   uuid.UUID  `json:"environmentId"`
	EnvironmentName string     `json:"environmentName"`
	ServiceID       *uuid.UUID `json:"serviceId"`
	ServiceName     string     `json:"serviceName"`
	ServiceKind     string     `json:"serviceKind"`
	ServiceTemplate string     `json:"serviceTemplate"`
	ServiceIcon     string     `json:"serviceIcon"`
	SourceType      string     `json:"sourceType"`
	Repo            string     `json:"repo,omitempty"`
	Image           string     `json:"image,omitempty"`
	// Users are the services of a shared volume (ADR 0138), the one it belongs to first.
	Users []NodeVolumeUser `json:"users,omitempty" description:"Every service that mounts the volume, the one it belongs to first. Only for a volume that more than one service uses."`
}

// NodeVolumeUser is one of the services that use a shared volume.
type NodeVolumeUser struct {
	ServiceID   uuid.UUID `json:"serviceId"`
	ServiceName string    `json:"serviceName"`
}

// NodeBuild is what a build server builds now, for a service that runs on another (ADR 0120).
type NodeBuild struct {
	DeploymentID    uuid.UUID `json:"deploymentId"`
	StartedAt       time.Time `json:"startedAt"`
	ProjectID       uuid.UUID `json:"projectId"`
	ProjectName     string    `json:"projectName"`
	EnvironmentID   uuid.UUID `json:"environmentId"`
	EnvironmentName string    `json:"environmentName"`
	ServiceID       uuid.UUID `json:"serviceId"`
	ServiceName     string    `json:"serviceName"`
	ServiceKind     string    `json:"serviceKind"`
	ServiceTemplate string    `json:"serviceTemplate"`
	ServiceIcon     string    `json:"serviceIcon"`
	SourceType      string    `json:"sourceType"`
	Repo            string    `json:"repo,omitempty"`
	Image           string    `json:"image,omitempty"`
}

// NodeContents is what GET /nodes/{nodeID}/services returns.
type NodeContents struct {
	Services []NodeService   `json:"services" nullable:"false"`
	Others   []NodeContainer `json:"others" nullable:"false" description:"The builds and jobs Servera runs on the server that belong to no known service. They are in containers too."`
	Volumes  []NodeVolume    `json:"volumes" nullable:"false"`
	// Containers is nil until the agent has measured them, and from an agent that does not.
	Containers []NodeContainer `json:"containers,omitempty" description:"Every running container that belongs to no service of a project: what others has, Servera's own, and what somebody else started. Missing while the server's agent does not say (an older one never does): others is then all that is known."`
	// Disk is missing until the server has measured it, and from an agent that does not.
	Disk *NodeDisk `json:"disk,omitempty"`
	// Building is what a build server builds now, the oldest first; BuildsFor names the services that are set
	// to build on a build server. Both are empty for any other server.
	Building  []NodeBuild `json:"building" nullable:"false"`
	BuildsFor []string    `json:"buildsFor" nullable:"false"`
	// Deleted names what was deleted, can still be put back, and has its data on this server: it goes
	// for good with the server.
	Deleted []string `json:"deleted" nullable:"false"`
	// OnlyBackups is how many backups have no copy anywhere but on this server.
	OnlyBackups int `json:"onlyBackups"`
	// Emptying is set once everything on the server was asked to move to another.
	Emptying *NodeEmptying `json:"emptying,omitempty"`
	// Reported is false for a server that has not said what runs on it since Servera started.
	Reported bool `json:"reported"`
}

// GET /nodes/{nodeID}/services: the services, other containers and volumes on one server, for the
// installation's administrator (servers and every workspace's workloads are theirs, ADR 0042).
func (s *Server) nodeServices(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "nodeID"))
	if err != nil {
		writeError(w, http.StatusNotFound, "no such server")
		return
	}
	if _, err := s.store.GetNode(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.nodeContents(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) nodeContents(ctx context.Context, nodeID uuid.UUID) (NodeContents, error) {
	out := NodeContents{Services: []NodeService{}, Others: []NodeContainer{}, Volumes: []NodeVolume{}, Building: []NodeBuild{}, BuildsFor: []string{}, Deleted: []string{}}
	st, ok := s.hub.NodeStatus(nodeID)
	out.Reported = ok
	if ok {
		services, others, err := s.servicesOn(ctx, nodeID, st)
		if err != nil {
			return out, err
		}
		out.Services, out.Others, out.Containers = services, others, otherContainers(others, st)
		if d := st.Disk; d != nil {
			out.Disk = &NodeDisk{Images: d.Images, BuildCache: d.BuildCache, System: d.System, OtherVolumes: d.OtherVolumes}
		}
	}
	vols, err := s.nodeVolumes(ctx, nodeID)
	if err != nil {
		return out, err
	}
	out.Volumes = vols
	if n, err := s.store.GetNode(ctx, nodeID); err != nil {
		return out, err
	} else if n.BuildServer {
		if out.Building, err = s.building(ctx, nodeID); err != nil {
			return out, err
		}
		if out.BuildsFor, err = s.store.buildsFor(ctx); err != nil {
			return out, err
		}
	}
	if e, err := s.emptying(ctx); err != nil {
		return out, err
	} else if e != nil && e.NodeID == nodeID {
		out.Emptying = &e.NodeEmptying
	}
	out.Deleted, out.OnlyBackups, err = s.store.onlyOnNode(ctx, nodeID)
	return out, err
}

// building is what a build server builds now, the oldest first.
func (s *Server) building(ctx context.Context, nodeID uuid.UUID) ([]NodeBuild, error) {
	now := s.builders.on(nodeID)
	deps, err := s.deploymentServices(ctx, slices.Collect(maps.Keys(now)))
	if err != nil {
		return nil, err
	}
	out := []NodeBuild{}
	for id, since := range now {
		if n, ok := deps[id.String()]; ok {
			out = append(out, NodeBuild{DeploymentID: id, StartedAt: since, ProjectID: n.ProjectID, ProjectName: n.ProjectName, EnvironmentID: n.EnvironmentID,
				EnvironmentName: n.EnvironmentName, ServiceID: n.ServiceID, ServiceName: n.ServiceName, ServiceKind: n.ServiceKind, ServiceTemplate: n.ServiceTemplate,
				ServiceIcon: n.ServiceIcon, SourceType: n.SourceType, Repo: n.Repo, Image: n.Image})
		}
	}
	slices.SortFunc(out, func(a, b NodeBuild) int { return a.StartedAt.Compare(b.StartedAt) })
	return out, nil
}

// onlyBackupsSQL picks the backups that a server's removal loses: finished, kept on it, and copied
// nowhere else. $1 is the server.
const onlyBackupsSQL = `node_id=$1 AND status='succeeded' AND offsite_status <> 'uploaded'`

// onlyOnNode says what else is lost with a server, beside what runs on it: the data of deleted things
// that can still be put back, and backups without a copy elsewhere.
func (s *Store) onlyOnNode(ctx context.Context, nodeID uuid.UUID) (deleted []string, backups int, err error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT d.name FROM deletions d JOIN volumes v ON v.deletion_id=d.id
		WHERE v.node_id=$1 AND v.purged_at IS NULL AND d.restored_at IS NULL AND d.gone_at IS NULL AND d.keep_until > now() ORDER BY d.name`, nodeID)
	if err != nil {
		return nil, 0, err
	}
	if deleted, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, 0, err
	}
	// The backups of what is gone for good lead nowhere.
	err = s.db.QueryRow(ctx, `SELECT count(*) FROM backups b WHERE `+onlyBackupsSQL+` AND EXISTS (SELECT 1 FROM services sv LEFT JOIN deletions d ON d.id=sv.deletion_id
		WHERE sv.id=b.service_id AND (sv.deleted_at IS NULL OR d.gone_at IS NULL AND d.keep_until > now()))`, nodeID).Scan(&backups)
	return deleted, backups, err
}

// servicesOn sorts what a server reported by service. One that is away goes on having what it said
// last: what was started on another server since is no longer on it.
func (s *Server) servicesOn(ctx context.Context, nodeID uuid.UUID, st protocol.NodeStatus) ([]NodeService, []NodeContainer, error) {
	ws := st.Workloads
	ids := make([]uuid.UUID, 0, len(ws))
	for _, w := range ws {
		if id, err := uuid.Parse(w.DeploymentID); err == nil {
			ids = append(ids, id)
		}
	}
	if !s.hub.Online(nodeID) && len(ids) > 0 {
		ended, err := s.store.endedDeployments(ctx, ids)
		if err != nil {
			return nil, nil, err
		}
		ws = slices.DeleteFunc(slices.Clone(ws), func(w protocol.WorkloadStatus) bool { return ended[w.DeploymentID] })
	}
	deps, err := s.deploymentServices(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	var wrote map[string]int64
	if st.Disk != nil {
		wrote = st.Disk.Containers
	}
	services, others := groupWorkloads(ws, deps, wrote)
	return services, others, nil
}

// otherContainers adds what the agent says of the containers that are no workload to those of no known
// service. NodeContents.Others stays without them: the apps people have call all of that "Builds and
// jobs". Nil where the agent does not say.
func otherContainers(others []NodeContainer, st protocol.NodeStatus) []NodeContainer {
	if len(st.Others) == 0 {
		return nil
	}
	var wrote map[string]int64
	if st.Disk != nil {
		wrote = st.Disk.Containers
	}
	out := slices.Clone(others)
	for _, o := range st.Others {
		out = append(out, NodeContainer{Name: o.Name, State: o.State, CPUPercent: o.CPUPercent, MemoryBytes: o.MemoryBytes, DiskBytes: wrote[o.Name]})
	}
	return out
}

// endedDeployments are those of the given that have ended: replaced, moved, stopped or failed.
func (s *Store) endedDeployments(ctx context.Context, ids []uuid.UUID) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT id FROM deployments WHERE id = ANY($1) AND NOT status = ANY($2)`, ids, inUseStatuses())
	if err != nil {
		return nil, err
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ended))
	for _, id := range ended {
		out[id.String()] = true
	}
	return out, nil
}

// deploymentServices names the service each deployment belongs to (deleted ones are left out).
func (s *Server) deploymentServices(ctx context.Context, ids []uuid.UUID) (map[string]NodeService, error) {
	out := map[string]NodeService{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.store.db.Query(ctx, `SELECT d.id, p.id, p.name, e.id, e.name, sv.id, sv.name, sv.kind, sv.template, sv.icon,
		coalesce(si.config->'source'->>'type',''), coalesce(si.config->'source'->>'repo',''), coalesce(si.config->'source'->>'image','')
		FROM deployments d
		JOIN services sv ON sv.id=d.service_id AND sv.deleted_at IS NULL
		JOIN projects p ON p.id=sv.project_id AND p.deleted_at IS NULL
		JOIN environments e ON e.id=d.environment_id AND e.deleted_at IS NULL
		LEFT JOIN service_instances si ON si.service_id=sv.id AND si.environment_id=d.environment_id
		WHERE d.id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var dep uuid.UUID
		var n NodeService
		if err := rows.Scan(&dep, &n.ProjectID, &n.ProjectName, &n.EnvironmentID, &n.EnvironmentName, &n.ServiceID, &n.ServiceName,
			&n.ServiceKind, &n.ServiceTemplate, &n.ServiceIcon, &n.SourceType, &n.Repo, &n.Image); err != nil {
			return nil, err
		}
		out[dep.String()] = n
	}
	return out, rows.Err()
}

// groupWorkloads folds a server's containers into one entry per service and environment (its
// replicas there added up), and lists the rest as they are. Busiest first: memory, then name. wrote is
// what each container wrote to the disk, by its name.
func groupWorkloads(ws []protocol.WorkloadStatus, deps map[string]NodeService, wrote map[string]int64) ([]NodeService, []NodeContainer) {
	byKey := map[string]*NodeService{}
	var order []string
	others := []NodeContainer{}
	for _, w := range ws {
		base, ok := deps[w.DeploymentID]
		if !ok {
			others = append(others, NodeContainer{Name: w.Name, State: w.State, CPUPercent: w.CPUPercent, MemoryBytes: w.MemoryBytes, DiskBytes: wrote[w.Name]})
			continue
		}
		key := base.ServiceID.String() + "/" + base.EnvironmentID.String()
		n := byKey[key]
		if n == nil {
			b := base
			n = &b
			byKey[key] = n
			order = append(order, key)
		}
		n.Containers++
		if w.State == protocol.StateHealthy {
			n.Healthy++
		}
		n.CPUPercent += w.CPUPercent
		n.MemoryBytes += w.MemoryBytes
		n.DiskBytes += wrote[w.Name]
		n.Restarts += w.Restarts
		if !w.StartedAt.IsZero() && (n.StartedAt == nil || w.StartedAt.Before(*n.StartedAt)) {
			t := w.StartedAt
			n.StartedAt = &t
		}
		n.State = worseState(n.State, w.State)
	}
	services := make([]NodeService, 0, len(order))
	for _, k := range order {
		services = append(services, *byKey[k])
	}
	slices.SortStableFunc(services, func(a, b NodeService) int {
		if a.MemoryBytes != b.MemoryBytes {
			if a.MemoryBytes > b.MemoryBytes {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ProjectName+"/"+a.ServiceName, b.ProjectName+"/"+b.ServiceName)
	})
	return services, others
}

// worseState keeps the state that needs attention most when a service's containers differ.
func worseState(current, next string) string {
	rank := map[string]int{"": 0, protocol.StateHealthy: 1, protocol.StateStarting: 2, protocol.StateExited: 3, protocol.StateFailed: 4}
	r, ok := rank[next]
	if !ok {
		r = 3
	}
	if r > rank[current] {
		return next
	}
	return current
}

func (s *Server) nodeVolumes(ctx context.Context, nodeID uuid.UUID) ([]NodeVolume, error) {
	rows, err := s.store.db.Query(ctx, `SELECT v.id, v.name, v.mount_path, v.used_bytes, p.id, p.name, e.id, e.name, sv.id, coalesce(sv.name,''),
		coalesce(sv.kind,''), coalesce(sv.template,''), coalesce(sv.icon,''),
		coalesce(si.config->'source'->>'type',''), coalesce(si.config->'source'->>'repo',''), coalesce(si.config->'source'->>'image',''),
		(SELECT json_agg(json_build_object('serviceId', u.id, 'serviceName', u.name) ORDER BY m.created_at, u.id)
			FROM volume_mounts m JOIN services u ON u.id=m.service_id AND u.deleted_at IS NULL WHERE m.volume_id=v.id)
		FROM volumes v
		JOIN projects p ON p.id=v.project_id AND p.deleted_at IS NULL
		JOIN environments e ON e.id=v.environment_id AND e.deleted_at IS NULL
		LEFT JOIN services sv ON sv.id=v.service_id AND sv.deleted_at IS NULL
		LEFT JOIN service_instances si ON si.service_id=sv.id AND si.environment_id=e.id
		WHERE v.node_id=$1 AND v.deleted_at IS NULL
		ORDER BY v.used_bytes DESC, v.name`, nodeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (NodeVolume, error) {
		var v NodeVolume
		err := r.Scan(&v.ID, &v.Name, &v.MountPath, &v.UsedBytes, &v.ProjectID, &v.ProjectName, &v.EnvironmentID, &v.EnvironmentName, &v.ServiceID, &v.ServiceName,
			&v.ServiceKind, &v.ServiceTemplate, &v.ServiceIcon, &v.SourceType, &v.Repo, &v.Image, &v.Users)
		if len(v.Users) > 0 && v.ServiceID != nil {
			v.Users = append([]NodeVolumeUser{{*v.ServiceID, v.ServiceName}}, v.Users...)
		}
		return v, err
	})
}

// volumesByNode counts the volumes kept on each server.
func (s *Store) volumesByNode(ctx context.Context) (map[uuid.UUID]int, error) {
	rows, err := s.db.Query(ctx, `SELECT node_id, count(*) FROM volumes WHERE node_id IS NOT NULL AND deleted_at IS NULL GROUP BY node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]int{}
	for rows.Next() {
		var id uuid.UUID
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
