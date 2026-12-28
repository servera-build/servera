package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/servera-build/servera/docs"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// A described route is declared once, in declaredRoutes: the router mounts it from there and the
// OpenAPI document (docs/api/openapi.json) is built from the same list (ADR 0046). TestOpenAPI
// keeps the document in step; TestRoutesDescribed fails on a route under /api/v1 that is neither
// declared nor one of the streams in routesOutOfScope.

// access is who may call a declared route. The handler checks project and workspace roles after
// loading the resource. It takes the required role from routeAccess(r).
type access string

const (
	accessPublic        access = "public"
	accessSignedIn      access = "signed-in"
	accessInstanceAdmin access = "instance-admin"
	accessOwner         access = "owner"
	accessViewer        access = "viewer"
	accessMember        access = "member"
	accessAdmin         access = "admin"
)

type route struct {
	OperationID string // only for aliases that share a handler
	Method      string
	Path        string // under /api/v1
	Access      access
	// Description says what the path does not: a stricter check that depends on the request, an
	// error a client branches on.
	Description  string
	Request      any  // a value of the request type: its path, query and body
	Response     any  // a value of the response type; nil for an empty body
	Status       int  // the status of a success; 0 means 200
	OptionalBody bool // the handler also accepts an empty request
	// Binary bodies list their media types, separated by commas.
	RequestContentType  string
	ResponseContentType string
	AlternateStatus     int // a second success when the operation has two outcomes
	AlternateResponse   any
	// CrossSite: another site posts here by design (a SAML identity provider's response), so the
	// Origin check of public routes does not apply; the handler binds the request itself.
	CrossSite bool
	Handler   func(*Server, http.ResponseWriter, *http.Request)
	// Ask and NoAsk are the decision every route that changes something carries (ADR 0108): Ask says
	// when a call made with an API token waits for a person's yes, NoAsk why none ever does.
	// TestEveryRouteDecidesWhetherItAsks fails on a route with neither.
	Ask   askFunc
	NoAsk string
}

// Why a route never asks (ADR 0108): nothing it does loses data or opens it to strangers.
const (
	onlyAdds     = "it only adds something"
	changesBack  = "it can be changed back, and loses nothing"
	shipsCode    = "it runs the project's own code, as a push does"
	worksOnCopy  = "it removes or moves a copy; the original stays"
	changesNone  = "it changes nothing that is kept"
	ownAccount   = "it is about the caller's own account"
	personOnly   = "it refuses every API token itself"
	runsSchedule = "it does now what happens by itself on a schedule"
	enteredAgain = "what it removes can be entered or connected again"
	serverGone   = "it is for a database whose server is gone; what is on that server stays there"
)

var declaredRoutes = slices.Concat(serviceRoutes, projectRoutes, projectToolRoutes, observabilityRoutes, workspaceRoutes,
	registryRoutes, projectTemplateRoutes, auditRoutes, cronRoutes, needsRoutes, accountRoutes, systemRoutes, settingsRoutes, integrationRoutes, resourceRoutes,
	changeSetRoutes, envSyncRoutes, domainRoutes, poolingRoutes, bucketCORSRoutes, signInRoutes, administratorRoutes, passkeyRoutes, confirmRoutes, scimRoutes, sleepRoutes, deletionRoutes, approvalRoutes,
	publicVariableRoutes, planRoutes, lossRoutes, extensionClientRoutes, extensionLifeRoutes)

var serviceRoutes = []route{
	{Method: http.MethodGet, Path: "/openapi.json", Access: accessPublic,
		Description: "The OpenAPI 3.1 document for this version of Servera.",
		Request:     struct{}{}, Response: openAPISpec{}, Handler: (*Server).getOpenAPI},

	// Services.
	{Method: http.MethodPost, Path: "/projects/{projectID}/services", Access: accessMember, NoAsk: onlyAdds,
		Description: "A database or a bucket is deployed at once in every environment; an app when deploy is true.",
		Request:     createServiceRequest{}, Response: Service{}, Status: http.StatusCreated, Handler: (*Server).createService},
	{Method: http.MethodGet, Path: "/services/{serviceID}", Access: accessViewer,
		Request: serviceParams{}, Response: Service{}, Handler: (*Server).getService},
	{Method: http.MethodPatch, Path: "/services/{serviceID}", Access: accessMember, NoAsk: changesBack,
		Request: updateServiceRequest{}, Response: Service{}, Handler: (*Server).updateService},
	{Method: http.MethodDelete, Path: "/services/{serviceID}", Access: accessAdmin, Ask: askDeleteService,
		Description: "A running database is backed up first. When that backup fails, nothing is deleted: 409 with the code final_backup_failed.",
		Request:     deleteServiceRequest{}, Status: http.StatusNoContent, Handler: (*Server).deleteService},

	// Service config.
	{Method: http.MethodGet, Path: "/services/{serviceID}/config", Access: accessViewer,
		Description: "The header X-Servera-Settings names these settings, to be sent back when they are saved.",
		Request:     serviceEnvParams{}, Response: model.ServiceConfig{}, Handler: (*Server).getConfig},
	{Method: http.MethodPut, Path: "/services/{serviceID}/config", Access: accessMember, Ask: askConfig,
		Description: "Changing a database's image, a command it runs (start, health check, pre-deploy, cron), or its user or working directory needs the project's admin, and so does keeping less of its backups. Saves all settings. Send back the header X-Servera-Settings they were read with, and what somebody else changed since is not undone: the answer is then 412.",
		Request:     putConfigRequest{}, Response: model.ServiceConfig{}, Handler: (*Server).putConfig},

	// Functions (ADR 0067).
	{Method: http.MethodGet, Path: "/functions/runtimes", Access: accessSignedIn,
		Description: "The runtimes a function can run on, with each one's starter files.",
		Response:    []FunctionRuntime{}, Handler: (*Server).listFunctionRuntimes},
	{Method: http.MethodGet, Path: "/services/{serviceID}/code", Access: accessViewer,
		Description: "A function's files in the environment, as its config names them.",
		Request:     serviceEnvParams{}, Response: FunctionCode{}, Handler: (*Server).getFunctionCode},
	{Method: http.MethodPut, Path: "/services/{serviceID}/code", Access: accessMember, NoAsk: shipsCode,
		Description: "Saves a function's files as its config's in the environment; deploy them next.",
		Request:     putFunctionCodeRequest{}, Response: FunctionCode{}, Handler: (*Server).putFunctionCode},
	{Method: http.MethodPost, Path: "/services/{serviceID}/invoke", Access: accessMember, NoAsk: shipsCode,
		Description: "Sends one HTTP request to a function's running container, without a domain, and returns its answer.",
		Request:     invokeFunctionRequest{}, Response: FunctionAnswer{}, Handler: (*Server).invokeFunction},
	{Method: http.MethodGet, Path: "/services/{serviceID}/function-activity", Access: accessViewer,
		Description: "A serverless function's instances, requests in flight and recent invocations, from its gateway.",
		Request:     serviceEnvParams{}, Response: FunctionActivity{}, Handler: (*Server).getFunctionActivity},

	// Deployments.
	{Method: http.MethodGet, Path: "/services/{serviceID}/deployments", Access: accessViewer,
		Request: listDeploymentsRequest{}, Response: []Deployment{}, Handler: (*Server).listDeployments},
	{Method: http.MethodPost, Path: "/services/{serviceID}/deployments", Access: accessMember, NoAsk: shipsCode,
		Request: deployRequest{}, OptionalBody: true, Response: Deployment{}, Status: http.StatusCreated, Handler: (*Server).deploy},
	{Method: http.MethodGet, Path: "/deployments/{deploymentID}", Access: accessViewer,
		Request: deploymentParams{}, Response: deploymentDetail{}, Handler: (*Server).getDeployment},
	{Method: http.MethodPost, Path: "/deployments/{deploymentID}/redeploy", Access: accessMember, Ask: askRedeploy,
		Description: "Deploys the same commit or image again. unchecked=true runs the very image that was held back, in seconds, without opening its pages first; 409 when a newer deployment is live or on its way.",
		Request:     redeployRequest{}, Response: Deployment{}, Status: http.StatusCreated, Handler: (*Server).redeploy},
	{Method: http.MethodPost, Path: "/deployments/{deploymentID}/cancel", Access: accessMember, NoAsk: changesBack,
		Description: "Stops a deployment on its way, or takes a running one offline. 409 when it is neither.",
		Request:     deploymentParams{}, Status: http.StatusNoContent, Handler: (*Server).cancelDeployment},
	{Method: http.MethodPost, Path: "/deployments/{deploymentID}/restart", Access: accessMember, NoAsk: changesBack,
		Description: "Restarts a running deployment's containers without building. 409 when it is not running.",
		Request:     deploymentParams{}, Status: http.StatusNoContent, Handler: (*Server).restartDeployment},

	// Variables and changes.
	{Method: http.MethodGet, Path: "/services/{serviceID}/variables", Access: accessMember,
		Request: serviceEnvParams{}, Response: serviceVariables{}, Handler: (*Server).getVariables},
	{Method: http.MethodPatch, Path: "/services/{serviceID}/variables", Access: accessMember, Ask: askVariables,
		Request: patchVariablesRequest{}, Status: http.StatusNoContent, Handler: (*Server).patchVariables},
	{Method: http.MethodGet, Path: "/services/{serviceID}/changes", Access: accessMember,
		Request: serviceEnvParams{}, Response: ServiceChanges{}, Handler: (*Server).getServiceChanges},
	{Method: http.MethodPost, Path: "/services/{serviceID}/changes/discard", Access: accessMember, Ask: askDiscard,
		Description: "Restores the service's own variables and settings to their deployed values. An empty or omitted body discards both.",
		Request:     discardServiceChangesRequest{}, OptionalBody: true, Response: ServiceChanges{}, Handler: (*Server).discardServiceChanges},

	// Domains.
	{Method: http.MethodGet, Path: "/services/{serviceID}/domains", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []Domain{}, Handler: (*Server).listDomains},
	{Method: http.MethodPost, Path: "/services/{serviceID}/domains", Access: accessMember, Ask: askCreateDomain,
		Description: "Choosing a custom hostname under the installation's base domain requires an instance admin. Without a hostname, the service's generated domain: 200 with the one it has, 201 with a new one.",
		Request:     createDomainRequest{}, Response: Domain{}, Status: http.StatusCreated,
		AlternateStatus: http.StatusOK, AlternateResponse: Domain{}, Handler: (*Server).createDomain},

	// Volumes.
	{Method: http.MethodGet, Path: "/services/{serviceID}/volumes", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []Volume{}, Handler: (*Server).listVolumes},
	{Method: http.MethodPost, Path: "/services/{serviceID}/volumes", Access: accessMember, NoAsk: onlyAdds,
		Description: "Adds a new volume, or with volumeId one that another app of the environment already has. The service mounts it from its next deployment on.",
		Request:     createVolumeRequest{}, Response: Volume{}, Status: http.StatusCreated, Handler: (*Server).createVolume},
	{Method: http.MethodDelete, Path: "/services/{serviceID}/volumes/{volumeID}", Access: accessAdmin, Ask: askDeleteVolume,
		Description: "Deletes the service's volume, or takes a volume of another service away from it, which keeps the data. 409 while the service runs with it, and while other services use a volume that belongs to this one.",
		Request:     deleteVolumeRequest{}, Status: http.StatusNoContent, Handler: (*Server).deleteVolume},

	// Backups and data import.
	{Method: http.MethodGet, Path: "/services/{serviceID}/backups", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []Backup{}, Handler: (*Server).listBackups},
	{Method: http.MethodPost, Path: "/services/{serviceID}/backups", Access: accessMember, NoAsk: onlyAdds,
		Description: "Starts a background backup, or returns the completed backup with wait=true. Of an app each volume gets its own; wait=true returns the first of them, or the first that failed.",
		Request:     createBackupParams{}, Response: startedBackupResponse{}, Status: http.StatusAccepted,
		AlternateStatus: http.StatusCreated, AlternateResponse: Backup{}, Handler: (*Server).createBackup},
	{Method: http.MethodPost, Path: "/services/{serviceID}/import-data", Access: accessAdmin, Ask: askImportData,
		Description: "Replaces the database with a copy from a connection URL after taking a safety backup. Answered at once, and restore in the service's recovery says how it goes and what it copied. With wait=true, waits for the end.",
		Request:     importDataRequest{}, Response: restoreStarted{}, Status: http.StatusAccepted,
		AlternateStatus: http.StatusOK, AlternateResponse: protocol.ImportDBResult{}, Handler: (*Server).importData},

	// Service operations.
	{Method: http.MethodPost, Path: "/services/{serviceID}/image-update", Access: accessMember, NoAsk: changesBack,
		Description: "Updating a database image requires the project's admin.",
		Request:     serviceEnvParams{}, Response: Deployment{}, Status: http.StatusAccepted, Handler: (*Server).applyImageUpdate},
	{Method: http.MethodPost, Path: "/services/{serviceID}/move", Access: accessAdmin, NoAsk: worksOnCopy,
		Description: "Moving to a node that takes no new services requires an instance admin.",
		Request:     moveServiceRequest{}, Response: moveServiceResponse{}, Status: http.StatusAccepted, Handler: (*Server).moveService},
	{Method: http.MethodPost, Path: "/services/{serviceID}/uploads", Access: accessMember, NoAsk: shipsCode,
		Description: "Queues a source deployment from a gzipped tar archive up to 1 GiB.",
		Request:     createUploadRequest{}, RequestContentType: "application/gzip",
		Response: Deployment{}, Status: http.StatusCreated, Handler: (*Server).createUpload},
	{Method: http.MethodPost, Path: "/services/{serviceID}/cron/run", Access: accessMember, NoAsk: shipsCode,
		Request: serviceEnvParams{}, Response: runCronResponse{}, Status: http.StatusAccepted, Handler: (*Server).runCronNow},

	// Standbys and automatic takeover.
	{Method: http.MethodGet, Path: "/services/{serviceID}/standby", Access: accessViewer,
		Request: serviceEnvParams{}, Response: StandbyStatus{}, Handler: (*Server).getStandby},
	{Method: http.MethodPost, Path: "/services/{serviceID}/standby", Access: accessAdmin, NoAsk: onlyAdds,
		Description: "Also requires an instance admin.",
		Request:     addStandbyRequest{}, OptionalBody: true, Response: StandbyStatus{}, Status: http.StatusCreated, Handler: (*Server).addStandby},
	{Method: http.MethodDelete, Path: "/services/{serviceID}/standby", Access: accessAdmin, NoAsk: worksOnCopy,
		Description: "Also requires an instance admin.",
		Request:     serviceEnvParams{}, Response: StandbyStatus{}, Handler: (*Server).removeStandby},
	{Method: http.MethodPost, Path: "/services/{serviceID}/standby/promote", Access: accessAdmin, NoAsk: serverGone,
		Description: "Also requires an instance admin. Promotion is refused while the primary is connected.",
		Request:     promoteStandbyRequest{}, Response: (*promoteStandbyResponse)(nil), Handler: (*Server).promoteStandby},
	{Method: http.MethodPost, Path: "/services/{serviceID}/standby/takeover", Access: accessAdmin, NoAsk: changesBack,
		Description: "Also requires an instance admin.",
		Request:     setTakeoverRequest{}, Response: StandbyStatus{}, Handler: (*Server).setTakeover},

	// Point-in-time recovery and restore drills.
	{Method: http.MethodPost, Path: "/services/{serviceID}/base-backups", Access: accessMember, NoAsk: onlyAdds,
		Description: "Starts a Postgres base backup in the background. With wait=true, waits for the backup record.",
		Request:     serviceWaitParams{}, Response: startedBackupResponse{}, Status: http.StatusAccepted,
		AlternateResponse: Backup{}, AlternateStatus: http.StatusCreated, Handler: (*Server).createBaseBackup},
	{Method: http.MethodPost, Path: "/services/{serviceID}/pitr", Access: accessAdmin, NoAsk: onlyAdds,
		Description: "Restores a database into a new service at the requested time. Answered at once, and restore in the service's recovery says how it goes, why it failed, and which service it made. With wait=true, waits for that service.",
		Request:     pitrRequest{}, Response: restoreStarted{}, Status: http.StatusAccepted,
		AlternateStatus: http.StatusCreated, AlternateResponse: Service{}, Handler: (*Server).pitr},
	{Method: http.MethodPost, Path: "/services/{serviceID}/use-instead", Access: accessMember, NoAsk: changesBack,
		Description: "Points the services that use the database this one was restored from to this one. Only their variables change: each uses it from its next deployment.",
		Request:     serviceEnvParams{}, Response: repointed{}, Handler: (*Server).useInstead},
	{Method: http.MethodGet, Path: "/services/{serviceID}/recovery", Access: accessViewer,
		Request: serviceEnvParams{}, Response: recoveryInfo{}, Handler: (*Server).recoveryInfo},
	{Method: http.MethodGet, Path: "/services/{serviceID}/backups/drills", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []RestoreDrill{}, Handler: (*Server).listDrills},
	{Method: http.MethodPost, Path: "/services/{serviceID}/backups/drills", Access: accessMember, NoAsk: changesNone,
		Description: "Starts a restore drill in the background. With wait=true, waits for the drill record.",
		Request:     serviceWaitParams{}, Response: drillAccepted{}, Status: http.StatusAccepted,
		AlternateResponse: RestoreDrill{}, AlternateStatus: http.StatusOK, Handler: (*Server).createDrill},

	// Database password rotation.
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/reset-password", Access: accessAdmin, NoAsk: changesBack,
		Request: serviceEnvParams{}, Response: passwordRotation{}, Status: http.StatusAccepted, Handler: (*Server).resetDatabasePassword},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/password-rotation", Access: accessViewer,
		Request: serviceEnvParams{}, Response: passwordRotation{}, Handler: (*Server).passwordRotationStatus},

	// Object storage buckets.
	{Method: http.MethodGet, Path: "/services/{serviceID}/bucket", Access: accessViewer,
		Description: "Credentials are returned only to project members and admins.",
		Request:     serviceEnvParams{}, Response: bucketInfo{}, Handler: (*Server).getBucket},
	{Method: http.MethodPost, Path: "/services/{serviceID}/bucket/credentials", Access: accessAdmin, NoAsk: changesBack,
		Request: serviceEnvParams{}, Response: resetBucketCredentialsResponse{}, Handler: (*Server).resetBucketCredentials},
	{Method: http.MethodPost, Path: "/services/{serviceID}/bucket/mirror", Access: accessAdmin, Ask: askBucketMirror,
		Request: mirrorBucketRequest{}, Response: mirrorStats{}, Handler: (*Server).mirrorBucketNow},
	{Method: http.MethodPost, Path: "/services/{serviceID}/bucket/restore", Access: accessAdmin, Ask: askBucketRestore,
		Request: serviceEnvParams{}, Status: http.StatusAccepted, Handler: (*Server).restoreBucketNow},

	// Database browser and engine management.
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/tables", Access: accessMember,
		Request: serviceEnvParams{}, Response: []pgTable{}, Handler: (*Server).dbTables},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/rows", Access: accessMember,
		Request: dbRowsRequest{}, Response: RowsPage{}, Handler: (*Server).dbRows},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/rows", Access: accessAdmin, Ask: askDatabaseWrite,
		Description: "All of the changes are saved, or none.",
		Request:     dbApplyRowsRequest{}, Response: dbApplyRowsResponse{}, AlternateStatus: http.StatusConflict, AlternateResponse: rowsChanged{}, Handler: (*Server).dbApplyRows},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/query", Access: accessMember, Ask: askDatabaseQuery,
		Description: "The result shape depends on the database engine. Enabling writes needs the project's admin.",
		Request:     dbQueryRequest{}, Response: dbQueryResponse{}, Handler: (*Server).dbQuery},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/health", Access: accessMember,
		Description: "The health report depends on the database engine.",
		Request:     serviceEnvParams{}, Response: dbHealthResponse{}, Handler: (*Server).dbHealth},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/actions", Access: accessAdmin, Ask: askDatabaseAction,
		Request: dbActionRequest{}, Response: dbActionResponse{}, Handler: (*Server).dbAction},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/extensions", Access: accessMember,
		Request: serviceEnvParams{}, Response: []pgExtension{}, Handler: (*Server).dbExtensions},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/extensions", Access: accessAdmin, Ask: askDatabaseExtension,
		Request: dbSetExtensionRequest{}, Response: dbActionResponse{}, Handler: (*Server).dbSetExtension},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/keys", Access: accessMember,
		Request: dbKeysRequest{}, Response: RedisKeys{}, Handler: (*Server).dbKeys},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/key", Access: accessMember,
		Request: dbKeyRequest{}, Response: RedisKeyDetail{}, Handler: (*Server).dbKey},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/key", Access: accessAdmin, Ask: askDatabaseWrite,
		Request: dbWriteKeyRequest{}, Status: http.StatusNoContent, Handler: (*Server).dbWriteKey},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/version", Access: accessMember,
		Description: "The version and upgrade information depends on the database engine.",
		Request:     serviceEnvParams{}, Response: dbVersionResponse{}, Handler: (*Server).dbVersion},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/rebuild", Access: accessAdmin, Ask: askRebuild,
		Request: dbRebuildRequest{}, Response: Rebuild{}, Status: http.StatusAccepted, Handler: (*Server).dbRebuild},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/rebuild/rollback", Access: accessAdmin, Ask: askRebuildRollback,
		Request: serviceEnvParams{}, Response: Rebuild{}, Status: http.StatusAccepted, Handler: (*Server).dbRebuildRollback},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/rebuild/finish", Access: accessAdmin, NoAsk: worksOnCopy,
		Request: serviceEnvParams{}, Response: Rebuild{}, Handler: (*Server).dbRebuildFinish},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/update-image", Access: accessAdmin, NoAsk: changesBack,
		Description: "Stages a database image change for the next deploy. MySQL, MariaDB and MongoDB require a version in the body.",
		Request:     dbUpdateImageRequest{}, OptionalBody: true, Response: dbUpdateImageResponse{}, Handler: (*Server).dbUpdateImage},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/databases", Access: accessMember,
		Request: serviceEnvParams{}, Response: []string{}, Handler: (*Server).dbDatabases},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/documents", Access: accessMember,
		Request: dbDocumentsRequest{}, Response: MongoPage{}, Handler: (*Server).dbDocuments},
	{Method: http.MethodGet, Path: "/services/{serviceID}/database/document", Access: accessMember,
		Request: dbDocumentRequest{}, Response: mongoDocumentResponse{}, Handler: (*Server).dbDocument},
	{Method: http.MethodPost, Path: "/services/{serviceID}/database/documents", Access: accessAdmin, Ask: askDatabaseWrite,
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
	{Method: http.MethodPost, Path: "/services/{serviceID}/monitors", Access: accessMember, NoAsk: onlyAdds,
		Request: createMonitorRequest{}, Response: Monitor{}, Status: http.StatusCreated, Handler: (*Server).createMonitor},

	// TCP proxies.
	{Method: http.MethodGet, Path: "/services/{serviceID}/tcp-proxies", Access: accessViewer,
		Request: serviceEnvParams{}, Response: []TCPProxy{}, Handler: (*Server).listTCPProxies},
	{Method: http.MethodPost, Path: "/services/{serviceID}/tcp-proxies", Access: accessMember, Ask: askCreateTCPProxy,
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
	projectEnvParams struct {
		projectParams
		Environment uuid.UUID `query:"environment" required:"true" json:"-"`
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

// declaredHandler checks instance access and passes the declaration's role to the handler.
type declaredHandler struct {
	s  *Server
	rt route
}

func (h declaredHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.rt.Access == accessInstanceAdmin && !h.s.isInstanceAdmin(r) {
		h.s.fail(w, errForbidden)
		return
	}
	// A public route that changes something (signing in or out, setup, accepting an invitation)
	// refuses another site's request as requireAuth does for signed-in ones: a form on another site
	// could otherwise sign a visitor in to the attacker's account (login CSRF). Requests without an
	// Origin, such as webhooks and the CLI, pass.
	if h.rt.Access == accessPublic && !h.rt.CrossSite && r.Method != http.MethodGet && r.Method != http.MethodHead && !h.s.sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross-origin request rejected")
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), routeAccessKey{}, h.rt.Access))
	// What would lose data or open it to strangers waits for a person (ADR 0108).
	r, ok := h.s.askFirst(w, r, h.rt.Ask)
	if !ok {
		return
	}
	end, ok := h.s.beginLong(w, h.rt)
	if !ok {
		return
	}
	defer end()
	h.rt.Handler(h.s, w, r)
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

// routeAccess gives resource loaders the role the declared route needs.
// Outside a declared route it is empty, which no role satisfies.
func routeAccess(r *http.Request) string {
	a, _ := r.Context().Value(routeAccessKey{}).(access)
	return string(a)
}
