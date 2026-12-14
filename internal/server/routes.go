package server

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tayfunerbilen/servera/docs"
	"github.com/tayfunerbilen/servera/internal/model"
	"github.com/tayfunerbilen/servera/internal/protocol"
)

// A described route is declared once, in declaredRoutes: the router mounts it from there and the
// OpenAPI document (docs/api/openapi.json) is built from the same list (ADR 0046). TestOpenAPI
// keeps the document in step; TestRoutesDescribed fails on a route under /api/v1 that is neither
// declared nor on its allowlist.

// access is who may call a declared route. A project role is checked by the handler, which loads
// the resource to find its project: it takes the role from routeAccess(r) and never writes it again.
type access string

const (
	accessPublic access = "public"
	accessViewer access = "viewer"
	accessMember access = "member"
	accessAdmin  access = "admin" // the project's admin
)

type route struct {
	Method string
	Path   string // under /api/v1
	Access access
	// Description says what the path does not: a stricter check that depends on the request, an
	// error a client branches on.
	Description        string
	Request            any    // a value of the request type: its path, query and body
	Response           any    // a value of the response type; nil for an empty body
	Status             int    // the status of a success; 0 means 200
	OptionalBody       bool   // the handler also accepts an empty request
	RequestContentType string // a binary upload instead of JSON
	WaitStatus         int    // a second success when the caller asks for wait=true
	WaitResponse       any
	Handler            func(*Server, http.ResponseWriter, *http.Request)
}

func (rt route) status() int {
	if rt.Status == 0 {
		return http.StatusOK
	}
	return rt.Status
}

var declaredRoutes = []route{
	{Method: http.MethodGet, Path: "/openapi.json", Access: accessPublic,
		Description: "The OpenAPI 3.1 document for this version of Servera.",
		Request:     struct{}{}, Response: openAPISpec{}, Handler: (*Server).getOpenAPI},

	// Services.
	{Method: http.MethodPost, Path: "/projects/{projectID}/services", Access: accessMember,
		Description: "A database or a bucket is deployed at once in every environment; an app when deploy is true.",
		Request:     createServiceRequest{}, Response: Service{}, Status: http.StatusCreated, Handler: (*Server).createService},
	{Method: http.MethodGet, Path: "/services/{serviceID}", Access: accessViewer,
		Request: serviceParams{}, Response: Service{}, Handler: (*Server).getService},
	{Method: http.MethodPatch, Path: "/services/{serviceID}", Access: accessMember,
		Request: updateServiceRequest{}, Response: Service{}, Handler: (*Server).updateService},
	{Method: http.MethodDelete, Path: "/services/{serviceID}", Access: accessAdmin,
		Description: "A running database is backed up first. When that backup fails, nothing is deleted: 409 with the code final_backup_failed.",
		Request:     deleteServiceRequest{}, Status: http.StatusNoContent, Handler: (*Server).deleteService},

	// Service config.
	{Method: http.MethodGet, Path: "/services/{serviceID}/config", Access: accessViewer,
		Request: serviceEnvParams{}, Response: model.ServiceConfig{}, Handler: (*Server).getConfig},
	{Method: http.MethodPut, Path: "/services/{serviceID}/config", Access: accessMember,
		Description: "Changing a database's image or start command needs the project's admin.",
		Request:     putConfigRequest{}, Response: model.ServiceConfig{}, Handler: (*Server).putConfig},

	// Deployments.
	{Method: http.MethodGet, Path: "/services/{serviceID}/deployments", Access: accessViewer,
		Request: listDeploymentsRequest{}, Response: []Deployment{}, Handler: (*Server).listDeployments},
	{Method: http.MethodPost, Path: "/services/{serviceID}/deployments", Access: accessMember,
		Request: deployRequest{}, OptionalBody: true, Response: Deployment{}, Status: http.StatusCreated, Handler: (*Server).deploy},
	{Method: http.MethodGet, Path: "/deployments/{deploymentID}", Access: accessViewer,
		Request: deploymentParams{}, Response: deploymentDetail{}, Handler: (*Server).getDeployment},
	{Method: http.MethodPost, Path: "/deployments/{deploymentID}/redeploy", Access: accessMember,
		Request: redeployRequest{}, Response: Deployment{}, Status: http.StatusCreated, Handler: (*Server).redeploy},
	{Method: http.MethodPost, Path: "/deployments/{deploymentID}/cancel", Access: accessMember,
		Description: "Stops a deployment on its way, or takes a running one offline. 409 when it is neither.",
		Request:     deploymentParams{}, Status: http.StatusNoContent, Handler: (*Server).cancelDeployment},
	{Method: http.MethodPost, Path: "/deployments/{deploymentID}/restart", Access: accessMember,
		Description: "Restarts a running deployment's containers without building. 409 when it is not running.",
		Request:     deploymentParams{}, Status: http.StatusNoContent, Handler: (*Server).restartDeployment},

	// Variables and changes.
	{Method: http.MethodGet, Path: "/services/{serviceID}/variables", Access: accessMember,
		Request: serviceEnvParams{}, Response: serviceVariables{}, Handler: (*Server).getVariables},
	{Method: http.MethodPatch, Path: "/services/{serviceID}/variables", Access: accessMember,
		Request: patchVariablesRequest{}, Status: http.StatusNoContent, Handler: (*Server).patchVariables},
	{Method: http.MethodGet, Path: "/services/{serviceID}/changes", Access: accessMember,
		Request: serviceEnvParams{}, Response: ServiceChanges{}, Handler: (*Server).getServiceChanges},
	{Method: http.MethodPost, Path: "/services/{serviceID}/changes/discard", Access: accessMember,
		Description: "Restores the service's own variables and settings to their deployed values. An empty or omitted body discards both.",
		Request:     discardServiceChangesRequest{}, OptionalBody: true, Response: ServiceChanges{}, Handler: (*Server).discardServiceChanges},

	// Domains.
	{Method: http.MethodGet, Path: "/services/{serviceID}/domains", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []Domain{}, Handler: (*Server).listDomains},
	{Method: http.MethodPost, Path: "/services/{serviceID}/domains", Access: accessMember,
		Description: "Choosing a custom hostname under the installation's base domain requires an instance admin.",
		Request:     createDomainRequest{}, Response: Domain{}, Status: http.StatusCreated, Handler: (*Server).createDomain},

	// Volumes.
	{Method: http.MethodGet, Path: "/services/{serviceID}/volumes", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []Volume{}, Handler: (*Server).listVolumes},
	{Method: http.MethodPost, Path: "/services/{serviceID}/volumes", Access: accessMember,
		Request: createVolumeRequest{}, Response: Volume{}, Status: http.StatusCreated, Handler: (*Server).createVolume},
	{Method: http.MethodDelete, Path: "/services/{serviceID}/volumes/{volumeID}", Access: accessAdmin,
		Description: "Stops exposing the volume to the service. 409 while the service is running.",
		Request:     deleteVolumeRequest{}, Status: http.StatusNoContent, Handler: (*Server).deleteVolume},

	// Backups and data import.
	{Method: http.MethodGet, Path: "/services/{serviceID}/backups", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []Backup{}, Handler: (*Server).listBackups},
	{Method: http.MethodPost, Path: "/services/{serviceID}/backups", Access: accessMember,
		Description: "Starts a background backup, or returns the completed backup with wait=true.",
		Request:     serviceWaitParams{}, Response: pendingResponse{}, Status: http.StatusAccepted,
		WaitStatus: http.StatusCreated, WaitResponse: Backup{}, Handler: (*Server).createBackup},
	{Method: http.MethodPost, Path: "/services/{serviceID}/import-data", Access: accessAdmin,
		Description: "Replaces the database with a copy from a connection URL after taking a safety backup.",
		Request:     importDataRequest{}, Response: protocol.ImportDBResult{}, Handler: (*Server).importData},

	// Service operations.
	{Method: http.MethodPost, Path: "/services/{serviceID}/image-update", Access: accessMember,
		Description: "Updating a database image requires the project's admin.",
		Request:     serviceEnvParams{}, Response: Deployment{}, Status: http.StatusAccepted, Handler: (*Server).applyImageUpdate},
	{Method: http.MethodPost, Path: "/services/{serviceID}/move", Access: accessAdmin,
		Description: "Moving to a node that takes no new services requires an instance admin.",
		Request:     moveServiceRequest{}, Response: moveServiceResponse{}, Status: http.StatusAccepted, Handler: (*Server).moveService},
	{Method: http.MethodPost, Path: "/services/{serviceID}/uploads", Access: accessMember,
		Description: "Queues a source deployment from a gzipped tar archive up to 1 GiB.",
		Request:     createUploadRequest{}, RequestContentType: "application/gzip",
		Response: Deployment{}, Status: http.StatusCreated, Handler: (*Server).createUpload},
	{Method: http.MethodPost, Path: "/services/{serviceID}/cron/run", Access: accessMember,
		Request: serviceEnvParams{}, Response: runCronResponse{}, Status: http.StatusAccepted, Handler: (*Server).runCronNow},

	// Standbys and automatic takeover.
	{Method: http.MethodGet, Path: "/services/{serviceID}/standby", Access: accessViewer,
		Request: serviceEnvParams{}, Response: StandbyStatus{}, Handler: (*Server).getStandby},
	{Method: http.MethodPost, Path: "/services/{serviceID}/standby", Access: accessAdmin,
		Description: "Also requires an instance admin.",
		Request:     addStandbyRequest{}, OptionalBody: true, Response: StandbyStatus{}, Status: http.StatusCreated, Handler: (*Server).addStandby},
	{Method: http.MethodDelete, Path: "/services/{serviceID}/standby", Access: accessAdmin,
		Description: "Also requires an instance admin.",
		Request:     serviceEnvParams{}, Response: StandbyStatus{}, Handler: (*Server).removeStandby},
	{Method: http.MethodPost, Path: "/services/{serviceID}/standby/promote", Access: accessAdmin,
		Description: "Also requires an instance admin. Promotion is refused while the primary is connected.",
		Request:     promoteStandbyRequest{}, Response: (*promoteStandbyResponse)(nil), Handler: (*Server).promoteStandby},
	{Method: http.MethodPost, Path: "/services/{serviceID}/standby/takeover", Access: accessAdmin,
		Description: "Also requires an instance admin.",
		Request:     setTakeoverRequest{}, Response: StandbyStatus{}, Handler: (*Server).setTakeover},

	// Point-in-time recovery and restore drills.
	{Method: http.MethodPost, Path: "/services/{serviceID}/base-backups", Access: accessMember,
		Description: "Starts a Postgres base backup in the background. With wait=true, waits for the backup record.",
		Request:     serviceWaitParams{}, Response: pendingResponse{}, Status: http.StatusAccepted,
		WaitResponse: Backup{}, WaitStatus: http.StatusCreated, Handler: (*Server).createBaseBackup},
	{Method: http.MethodPost, Path: "/services/{serviceID}/pitr", Access: accessAdmin,
		Description: "Restores a database into a new service at the requested time.",
		Request:     pitrRequest{}, Response: Service{}, Status: http.StatusCreated, Handler: (*Server).pitr},
	{Method: http.MethodGet, Path: "/services/{serviceID}/recovery", Access: accessViewer,
		Request: serviceEnvParams{}, Response: recoveryInfo{}, Handler: (*Server).recoveryInfo},
	{Method: http.MethodGet, Path: "/services/{serviceID}/backups/drills", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []RestoreDrill{}, Handler: (*Server).listDrills},
	{Method: http.MethodPost, Path: "/services/{serviceID}/backups/drills", Access: accessMember,
		Description: "Starts a restore drill in the background. With wait=true, waits for the drill record.",
		Request:     serviceWaitParams{}, Response: drillAccepted{}, Status: http.StatusAccepted,
		WaitResponse: RestoreDrill{}, WaitStatus: http.StatusOK, Handler: (*Server).createDrill},

	// Database password rotation.
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/reset-password", Access: accessAdmin,
		Request: serviceEnvParams{}, Response: passwordRotation{}, Status: http.StatusAccepted, Handler: (*Server).resetDatabasePassword},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/password-rotation", Access: accessViewer,
		Request: serviceEnvParams{}, Response: passwordRotation{}, Handler: (*Server).passwordRotationStatus},

	// Object storage buckets.
	{Method: http.MethodGet, Path: "/services/{serviceID}/bucket", Access: accessViewer,
		Description: "Credentials are returned only to project members and admins.",
		Request:     serviceEnvParams{}, Response: bucketInfo{}, Handler: (*Server).getBucket},
	{Method: http.MethodPost, Path: "/services/{serviceID}/bucket/credentials", Access: accessAdmin,
		Request: serviceEnvParams{}, Response: resetBucketCredentialsResponse{}, Handler: (*Server).resetBucketCredentials},
	{Method: http.MethodPost, Path: "/services/{serviceID}/bucket/mirror", Access: accessAdmin,
		Request: serviceEnvParams{}, Response: mirrorStats{}, Handler: (*Server).mirrorBucketNow},
	{Method: http.MethodPost, Path: "/services/{serviceID}/bucket/restore", Access: accessAdmin,
		Request: serviceEnvParams{}, Status: http.StatusAccepted, Handler: (*Server).restoreBucketNow},

	// Database browser and engine management.
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/tables", Access: accessMember,
		Request: serviceEnvParams{}, Response: []pgTable{}, Handler: (*Server).dbTables},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/rows", Access: accessMember,
		Request: dbRowsRequest{}, Response: RowsPage{}, Handler: (*Server).dbRows},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/rows", Access: accessAdmin,
		Request: dbApplyRowsRequest{}, Response: dbApplyRowsResponse{}, Handler: (*Server).dbApplyRows},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/query", Access: accessMember,
		Description: "The result shape depends on the database engine. Enabling writes needs the project's admin.",
		Request:     dbQueryRequest{}, Response: dbQueryResponse{}, Handler: (*Server).dbQuery},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/health", Access: accessMember,
		Description: "The health report depends on the database engine.",
		Request:     serviceEnvParams{}, Response: dbHealthResponse{}, Handler: (*Server).dbHealth},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/actions", Access: accessAdmin,
		Request: dbActionRequest{}, Response: dbActionResponse{}, Handler: (*Server).dbAction},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/extensions", Access: accessMember,
		Request: serviceEnvParams{}, Response: []pgExtension{}, Handler: (*Server).dbExtensions},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/extensions", Access: accessAdmin,
		Request: dbSetExtensionRequest{}, Response: dbActionResponse{}, Handler: (*Server).dbSetExtension},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/keys", Access: accessMember,
		Request: dbKeysRequest{}, Response: RedisKeys{}, Handler: (*Server).dbKeys},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/key", Access: accessMember,
		Request: dbKeyRequest{}, Response: RedisKeyDetail{}, Handler: (*Server).dbKey},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/key", Access: accessAdmin,
		Request: dbWriteKeyRequest{}, Status: http.StatusNoContent, Handler: (*Server).dbWriteKey},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/version", Access: accessMember,
		Description: "The version and upgrade information depends on the database engine.",
		Request:     serviceEnvParams{}, Response: dbVersionResponse{}, Handler: (*Server).dbVersion},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/rebuild", Access: accessAdmin,
		Request: dbRebuildRequest{}, Response: Rebuild{}, Status: http.StatusAccepted, Handler: (*Server).dbRebuild},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/rebuild/rollback", Access: accessAdmin,
		Request: serviceEnvParams{}, Response: Rebuild{}, Status: http.StatusAccepted, Handler: (*Server).dbRebuildRollback},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/rebuild/finish", Access: accessAdmin,
		Request: serviceEnvParams{}, Response: Rebuild{}, Handler: (*Server).dbRebuildFinish},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/update-image", Access: accessAdmin,
		Description: "Stages a database image change for the next deploy. MySQL and MariaDB require a version in the body.",
		Request:     dbUpdateImageRequest{}, OptionalBody: true, Response: dbUpdateImageResponse{}, Handler: (*Server).dbUpdateImage},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/databases", Access: accessMember,
		Request: serviceEnvParams{}, Response: []string{}, Handler: (*Server).dbDatabases},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/documents", Access: accessMember,
		Request: dbDocumentsRequest{}, Response: MongoPage{}, Handler: (*Server).dbDocuments},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/document", Access: accessMember,
		Request: dbDocumentRequest{}, Response: mongoDocumentResponse{}, Handler: (*Server).dbDocument},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/documents", Access: accessAdmin,
		Request: dbWriteDocumentRequest{}, Response: dbWriteDocumentResponse{}, Handler: (*Server).dbWriteDocument},

	// Service observability.
	{Method: http.MethodGet, Path: "/services/{serviceID}/metrics", Access: accessViewer,
		Request: serviceMetricsRequest{}, Response: MetricSeries{}, Handler: (*Server).serviceMetrics},
	{Method: http.MethodGet, Path: "/services/{serviceID}/http-logs", Access: accessViewer,
		Request: httpLogsRequest{}, Response: HTTPLogs{}, Handler: (*Server).httpLogs},
	{Method: http.MethodGet, Path: "/services/{serviceID}/http-metrics", Access: accessViewer,
		Request: httpMetricsRequest{}, Response: HTTPMetrics{}, Handler: (*Server).httpMetrics},
	{Method: http.MethodGet, Path: "/services/{serviceID}/monitors", Access: accessViewer,
		Request: serviceEnvParams{}, Response: listMonitorsResponse{}, Handler: (*Server).listMonitors},
	{Method: http.MethodPost, Path: "/services/{serviceID}/monitors", Access: accessMember,
		Request: createMonitorRequest{}, Response: Monitor{}, Status: http.StatusCreated, Handler: (*Server).createMonitor},

	// TCP proxies.
	{Method: http.MethodGet, Path: "/services/{serviceID}/tcp-proxies", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []TCPProxy{}, Handler: (*Server).listTCPProxies},
	{Method: http.MethodPost, Path: "/services/{serviceID}/tcp-proxies", Access: accessMember,
		Request: createTCPProxyRequest{}, Response: TCPProxy{}, Status: http.StatusCreated, Handler: (*Server).createTCPProxy},
}

// The document is a JSON object served verbatim. Only tests import the generator.
type openAPISpec map[string]json.RawMessage

func (s *Server) getOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(docs.OpenAPI)
}

// The addresses the declared routes take. Their fields are not in the body (json:"-"): the handler
// reads them from the URL, and decode still refuses them in a body.
type (
	projectParams struct {
		ProjectID uuid.UUID `path:"projectID" json:"-"`
	}
	serviceParams struct {
		ServiceID uuid.UUID `path:"serviceID" json:"-"`
	}
	// serviceEnvParams is a service in one of its project's environments.
	serviceEnvParams struct {
		serviceParams
		Environment uuid.UUID `query:"environment" required:"true" json:"-"`
	}
	deploymentParams struct {
		DeploymentID uuid.UUID `path:"deploymentID" json:"-"`
	}
)

type routeAccessKey struct{}

// declaredHandler serves a declared route, with its access in the request's context.
type declaredHandler struct {
	s  *Server
	rt route
}

func (h declaredHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.rt.Handler(h.s, w, r.WithContext(context.WithValue(r.Context(), routeAccessKey{}, h.rt.Access)))
}

// Only routes explicitly declared public may run without requireAuth.
func (s *Server) mountDeclared(public, authenticated chi.Router) {
	for _, rt := range declaredRoutes {
		r := authenticated
		if rt.Access == accessPublic {
			r = public
		}
		r.Method(rt.Method, rt.Path, declaredHandler{s, rt})
	}
}

// routeAccess gives resource loaders the project role the declared route needs.
// Outside a declared route it is empty, which no role satisfies.
func routeAccess(r *http.Request) string {
	a, _ := r.Context().Value(routeAccessKey{}).(access)
	return string(a)
}
