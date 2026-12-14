// The only module that talks to the Servera HTTP API. Everything else goes through
// the typed functions exported here (usually via the TanStack Query hooks in queries.ts).
import type { components, operations } from './openapi.gen'
import type { References } from './references'
import type {
  AccountSecurity,
  GitConnection,
  Invitation,
  Invite,
  Member,
  Role,
  Workspace,
  PreviewSettings,
  ProjectPreviews,
  TwoStepSetup,
  DashboardBlock,
  LogHistogram,
  LogPage,
  LogRecord,
  EnvironmentUsage,
  ObsHTTPLogEntry,
  ObsMetric,
  SeriesResult,
  ServiceChanges,
  Backup,
  BackupAccepted,
  BackupTarget,
  BackupTargetState,
  ControlPlaneBackup,
  DrainResult,
  Canvas,
  ClusterNode,
  CreateServiceInput,
  Deployment,
  DeploymentDetail,
  Domain,
  TCPProxy,
  ComposePreview,
  ComposeRequest,
  NotificationChannel,
  NotificationSettings,
  MetricSeries,
  RestoreDrill,
  APIToken,
  Webhook,
  WebhookDelivery,
  WebhookEventInfo,
  WebhookInput,
  Monitor,
  PasswordRotation,
  HTTPMetrics,
  Environment,
  ImportPlan,
  ImportRequest,
  ImportResult,
  Me,
  MoveResult,
  NodeJoin,
  Project,
  ProjectDetail,
  ProjectListItem,
  RailwayProject,
  DBTable,
  DBRowsPage,
  DBFilter,
  DBRowChange,
  MongoDocument,
  MongoPage,
  DBActionResult,
  DBExtension,
  DBRebuild,
  PGVersionInfo,
  RedisVersionInfo,
  MySQLVersionInfo,
  ImageUpdate,
  RedisKeys,
  RedisKeyDetail,
  Migration,
  CutoverPlan,
  RecoveryInfo,
  RecoveryKey,
  Service,
  ServiceConfig,
  ServiceVariables,
  SharedVariables,
  Template,
  User,
  UUID,
  VariablesPatch,
  Volume,
  GitHubManifest,
  GitHubRepo,
  GitHubStatus,
  BucketInfo, VersionInfo, UpgradeInfo, Stack, CloudflareStatus, CloudflarePlan, SetupChecklist, StandbyStatus } from './types'

type Schemas = components['schemas']

export const API_BASE = '/api/v1'

export class ApiError extends Error {
  readonly status: number
  /** Names the error where clients tell it apart (`final_backup_failed`); the message may change, the code does not. */
  readonly code?: string

  constructor(status: number, message: string, code?: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

export function isApiError(err: unknown): err is ApiError {
  return err instanceof ApiError
}

/**
 * Why a delete stopped when a database's final backup failed (code `final_backup_failed`), without
 * the sentence around it (the whole message if that sentence changes); null for any other error.
 * Nothing was deleted, and the delete can be sent again without that backup.
 */
export function finalBackupFailure(err: unknown): string | null {
  if (!isApiError(err) || err.code !== 'final_backup_failed') return null
  return err.message.replace(/^final backup failed, nothing was deleted: /, '')
}

/** A human-readable message for any thrown value. */
export function errorMessage(err: unknown): string {
  if (err instanceof Error) return err.message
  if (typeof err === 'string') return err
  return 'Something went wrong'
}

type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'
type Query = Record<string, string | number | boolean | undefined>

function buildUrl(path: string, query?: Query): string {
  const url = API_BASE + path
  if (!query) return url
  const params = new URLSearchParams()
  for (const [k, v] of Object.entries(query)) {
    if (v !== undefined) params.set(k, String(v))
  }
  const qs = params.toString()
  return qs ? `${url}?${qs}` : url
}

let unauthorizedHandler: (() => void) | null = null

/** Registers a callback for 401 responses (the session expired or was revoked). */
export function onUnauthorized(fn: () => void) {
  unauthorizedHandler = fn
}

async function request<T>(method: Method, path: string, opts: { body?: unknown; query?: Query; blob?: Blob } = {}): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  let body: string | Blob | undefined
  if (opts.blob) {
    // Bytes as they are (a workspace logo), with their own type.
    headers['Content-Type'] = opts.blob.type || 'application/octet-stream'
    body = opts.blob
  } else if (opts.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify(opts.body)
  }
  let res: Response
  try {
    res = await fetch(buildUrl(path, opts.query), { method, headers, body, credentials: 'include' })
  } catch {
    throw new ApiError(0, 'Cannot reach the Servera API. Check your connection.')
  }
  if (res.status === 204) return undefined as T
  const text = await res.text()
  let data: unknown = undefined
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = undefined
    }
  }
  if (!res.ok) {
    const msg =
      data && typeof data === 'object' && 'error' in data && typeof data.error === 'string'
        ? data.error
        : `Request failed (${res.status})`
    const code = data && typeof data === 'object' && 'code' in data && typeof data.code === 'string' ? data.code : undefined
    if (res.status === 401 && !path.startsWith('/auth/') && unauthorizedHandler) unauthorizedHandler()
    throw new ApiError(res.status, msg, code)
  }
  return data as T
}

const env = (environmentId: UUID) => ({ environment: environmentId })

export const api = {
  // setup & auth
  getSetup: () => request<{ needsSetup: boolean; setupTokenRequired?: boolean }>('GET', '/setup'),
  setup: (input: { email: string; name: string; password: string; setupToken: string }) =>
    request<User>('POST', '/setup', { body: input }),
  /** A password sign-in: the user, or a challenge when the account asks for a second step (ADR 0034). */
  login: (input: { email: string; password: string }) =>
    request<User | { twoStep: true; challenge: string }>('POST', '/auth/login', { body: input }),
  loginTwoStep: (input: { challenge: string; code: string }) => request<User>('POST', '/auth/login/two-step', { body: input }),
  accountSecurity: () => request<AccountSecurity>('GET', '/me/security'),
  changePassword: (input: { current: string; new: string }) => request<void>('POST', '/me/password', { body: input }),
  twoStepSetup: () => request<TwoStepSetup>('POST', '/me/two-step/setup'),
  twoStepEnable: (code: string) => request<{ recoveryCodes: string[] }>('POST', '/me/two-step/enable', { body: { code } }),
  twoStepDisable: (input: { password: string; code: string }) => request<void>('POST', '/me/two-step/disable', { body: input }),
  twoStepRecoveryCodes: (input: { password: string; code: string }) =>
    request<{ recoveryCodes: string[] }>('POST', '/me/two-step/recovery-codes', { body: input }),
  /** Signs out one session, or every other one ("others"). */
  endSession: (id: string) => request<void>('DELETE', `/me/sessions/${id}`),
  logout: () => request<void>('POST', '/auth/logout'),
  me: () => request<Me>('GET', '/me'),
  cliLoginInfo: (code: string) =>
    request<{
      userCode: string
      client: string
      createdAt: string
      ip: string
      userAgent: string
      requestedFromHere: boolean
      approved: boolean
    }>('GET', '/cli/login-info', {
      query: { code },
    }),
  cliLoginApprove: (input: { userCode: string; approve: boolean }) =>
    request<void>('POST', '/cli/login/approve', { body: input }),

  // catalog
  templates: () => request<Template[]>('GET', '/templates'),
  nodes: () => request<ClusterNode[]>('GET', '/nodes'),
  createNode: (name: string) => request<NodeJoin>('POST', '/nodes', { body: { name } }),
  updateNode: (id: UUID, input: { schedulable: boolean }) =>
    request<ClusterNode>('PATCH', `/nodes/${id}`, { body: input }),
  /** Cordons the node and redeploys its stateless services elsewhere. */
  drainNode: (id: UUID) => request<DrainResult>('POST', `/nodes/${id}/drain`),
  rotateNodeToken: (id: UUID) => request<NodeJoin>('POST', `/nodes/${id}/token`),
  deleteNode: (id: UUID) => request<void>('DELETE', `/nodes/${id}`),

  // projects
  projects: () => request<ProjectListItem[]>('GET', '/projects'),
  createProject: (input: { name: string; description?: string; workspaceId?: UUID }) =>
    request<{ project: Project; environment: Environment }>('POST', '/projects', { body: input }),
  moveProject: (id: UUID, workspaceId: UUID) => request<void>('POST', `/projects/${id}/move`, { body: { workspaceId } }),
  // workspaces (ADR 0042)
  createWorkspace: (name: string, github: string[] = []) => request<Workspace>('POST', '/workspaces', { body: { name, github } }),
  renameWorkspace: (id: UUID, name: string) => request<void>('PATCH', `/workspaces/${id}`, { body: { name } }),
  deleteWorkspace: (id: UUID) => request<void>('DELETE', `/workspaces/${id}`),
  setWorkspaceLogo: (id: UUID, png: Blob) => request<void>('PUT', `/workspaces/${id}/logo`, { blob: png }),
  deleteWorkspaceLogo: (id: UUID) => request<void>('DELETE', `/workspaces/${id}/logo`),
  // members and invitations (ADR 0043)
  members: (id: UUID) => request<{ members: Member[]; invites: Invite[] }>('GET', `/workspaces/${id}/members`),
  setMemberRole: (id: UUID, userId: UUID, role: Role) => request<void>('PATCH', `/workspaces/${id}/members/${userId}`, { body: { role } }),
  removeMember: (id: UUID, userId: UUID) => request<void>('DELETE', `/workspaces/${id}/members/${userId}`),
  createInvite: (id: UUID, email: string, role: Role) =>
    request<{ invite: Invite; token: string; emailed: boolean; emailError?: string }>('POST', `/workspaces/${id}/invites`, { body: { email, role } }),
  revokeInvite: (id: UUID, inviteId: UUID) => request<void>('DELETE', `/workspaces/${id}/invites/${inviteId}`),
  invitation: (token: string) => request<Invitation>('GET', `/invites/${encodeURIComponent(token)}`),
  acceptInvitation: (token: string, input?: { name: string; password: string }) =>
    request<{ workspaceId: UUID }>('POST', `/invites/${encodeURIComponent(token)}/accept`, { body: input ?? {} }),
  project: (id: UUID) => request<ProjectDetail>('GET', `/projects/${id}`),
  updateProject: (id: UUID, input: { name?: string; description?: string }) =>
    request<Project>('PATCH', `/projects/${id}`, { body: input }),
  setFavorite: (id: UUID, on: boolean) => request<void>(on ? 'PUT' : 'DELETE', `/projects/${id}/favorite`),
  deleteProject: (id: UUID, confirmName: string, skipFinalBackup = false) =>
    request<void>('DELETE', `/projects/${id}`, { body: { confirmName, skipFinalBackup } }),
  createEnvironment: (projectId: UUID, input: { name: string; from?: UUID }) =>
    request<Environment>('POST', `/projects/${projectId}/environments`, { body: input }),
  previews: (projectId: UUID) => request<ProjectPreviews>('GET', `/projects/${projectId}/previews`),
  setPreviews: (projectId: UUID, settings: PreviewSettings) =>
    request<ProjectPreviews>('PUT', `/projects/${projectId}/previews`, { body: settings }),
  syncPreviews: (projectId: UUID) => request<ProjectPreviews>('POST', `/projects/${projectId}/previews/sync`),
  canvas: (projectId: UUID, environmentId: UUID) =>
    request<Canvas>('GET', `/projects/${projectId}/canvas`, { query: env(environmentId) }),
  createService: (projectId: UUID, input: CreateServiceInput) =>
    request<Service>('POST', `/projects/${projectId}/services`, { body: input }),
  sharedVariables: (projectId: UUID, environmentId: UUID) =>
    request<SharedVariables>('GET', `/projects/${projectId}/shared-variables`, { query: env(environmentId) }),
  patchSharedVariables: (projectId: UUID, environmentId: UUID, patch: VariablesPatch) =>
    request<void>('PATCH', `/projects/${projectId}/shared-variables`, { query: env(environmentId), body: patch }),

  // services
  service: (id: UUID) => request<Service>('GET', `/services/${id}`),
  references: (projectId: UUID, environmentId: UUID) =>
    request<References>('GET', `/projects/${projectId}/references`, { query: env(environmentId) }),
  arrangeCanvas: (projectId: UUID, environmentId: UUID) =>
    request<{ before: Record<UUID, { x: number; y: number }> }>('POST', `/projects/${projectId}/arrange`, { query: env(environmentId) }),
  updateService: (id: UUID, input: Schemas['UpdateServiceRequest']) =>
    request<Service>('PATCH', `/services/${id}`, { body: input }),
  deleteService: (id: UUID, confirmName: string, skipFinalBackup = false) =>
    request<void>('DELETE', `/services/${id}`, {
      body: { confirmName, skipFinalBackup } satisfies Schemas['DeleteServiceRequest'],
    }),
  config: (id: UUID, environmentId: UUID) =>
    request<ServiceConfig>('GET', `/services/${id}/config`, { query: env(environmentId) }),
  observability: (projectId: UUID, environmentId: UUID, metric: ObsMetric, since: string, services?: UUID[]) =>
    request<SeriesResult>('GET', `/projects/${projectId}/observability`, {
      query: { ...env(environmentId), metric, since, services: services?.join(',') || undefined },
    }),
  environmentUsage: (projectId: UUID, environmentId: UUID, since: string) =>
    request<EnvironmentUsage>('GET', `/projects/${projectId}/observability/usage`, { query: { ...env(environmentId), since } }),
  observabilityHTTPLogs: (
    projectId: UUID,
    environmentId: UUID,
    opts: { services?: UUID[]; status?: string; since?: string; limit?: number },
  ) =>
    request<{ entries: ObsHTTPLogEntry[]; warnings: string[] }>('GET', `/projects/${projectId}/observability/http-logs`, {
      query: {
        ...env(environmentId),
        services: opts.services?.join(',') || undefined,
        status: opts.status || undefined,
        since: opts.since,
        limit: opts.limit,
      },
    }),
  logs: (
    projectId: UUID,
    environmentId: UUID,
    opts: { q?: string; from: string; until?: string; limit?: number; before?: string; after?: string; services?: UUID[] },
  ) =>
    request<LogPage>('GET', `/projects/${projectId}/logs`, {
      query: {
        ...env(environmentId),
        q: opts.q || undefined,
        from: opts.from,
        until: opts.until,
        limit: opts.limit,
        before: opts.before,
        after: opts.after,
        services: opts.services?.join(',') || undefined,
      },
    }),
  logHistogram: (projectId: UUID, environmentId: UUID, opts: { q?: string; from: string; until?: string }) =>
    request<LogHistogram>('GET', `/projects/${projectId}/logs/histogram`, {
      query: { ...env(environmentId), q: opts.q || undefined, from: opts.from, until: opts.until },
    }),
  logAttributes: (projectId: UUID, environmentId: UUID) =>
    request<{ attributes: string[] }>('GET', `/projects/${projectId}/logs/attributes`, { query: env(environmentId) }),
  logContext: (projectId: UUID, environmentId: UUID, id: number) =>
    request<{ entries: LogRecord[]; focus: number }>('GET', `/projects/${projectId}/logs/${id}/context`, { query: env(environmentId) }),
  dashboard: (projectId: UUID, environmentId: UUID) =>
    request<{ blocks: DashboardBlock[] }>('GET', `/projects/${projectId}/dashboard`, { query: env(environmentId) }),
  saveDashboard: (projectId: UUID, environmentId: UUID, blocks: DashboardBlock[]) =>
    request<{ blocks: DashboardBlock[] }>('PUT', `/projects/${projectId}/dashboard`, { query: env(environmentId), body: { blocks } }),
  serviceChanges: (id: UUID, environmentId: UUID) =>
    request<ServiceChanges>('GET', `/services/${id}/changes`, { query: env(environmentId) }),
  discardChanges: (id: UUID, environmentId: UUID, what?: Schemas['DiscardServiceChangesRequest']) =>
    request<ServiceChanges>('POST', `/services/${id}/changes/discard`, { query: env(environmentId), body: what ?? {} }),
  /** A cron job's run outside its schedule. */
  runCron: (id: UUID, environmentId: UUID) => request<Schemas['RunCronResponse']>('POST', `/services/${id}/cron/run`, { query: env(environmentId) }),
  putConfig: (id: UUID, environmentId: UUID, config: ServiceConfig) =>
    request<ServiceConfig>('PUT', `/services/${id}/config`, { query: env(environmentId), body: config }),
  variables: (id: UUID, environmentId: UUID) =>
    request<ServiceVariables>('GET', `/services/${id}/variables`, { query: env(environmentId) }),
  patchVariables: (id: UUID, environmentId: UUID, patch: VariablesPatch) =>
    request<void>('PATCH', `/services/${id}/variables`, { query: env(environmentId), body: patch }),
  deployments: (id: UUID, environmentId: UUID, limit = 30) =>
    request<Deployment[]>('GET', `/services/${id}/deployments`, { query: { ...env(environmentId), limit } }),
  deploy: (id: UUID, environmentId: UUID) =>
    request<Deployment>('POST', `/services/${id}/deployments`, { query: env(environmentId) }),
  domains: (id: UUID, environmentId: UUID) =>
    request<Domain[]>('GET', `/services/${id}/domains`, { query: env(environmentId) }),
  createDomain: (id: UUID, environmentId: UUID, input: Schemas['CreateDomainRequest']) =>
    request<Domain>('POST', `/services/${id}/domains`, { query: env(environmentId), body: input }),
  deleteDomain: (domainId: UUID) => request<void>('DELETE', `/domains/${domainId}`),
  version: () => request<VersionInfo>('GET', '/system/version'),
  checkVersion: () => request<VersionInfo>('POST', '/system/version/check'),
  upgradeInfo: () => request<UpgradeInfo>('GET', '/system/upgrade'),
  startUpgrade: (version: string, password: string) => request<void>('POST', '/system/upgrade', { body: { version, password } }),
  upgradeNodes: (password: string) => request<void>('POST', '/system/upgrade/nodes', { body: { password } }),
  checklist: () => request<SetupChecklist>('GET', '/setup/checklist'),
  setChecklistDismissed: (dismissed: boolean) => request<SetupChecklist>('PUT', '/setup/checklist', { body: { dismissed } }),
  standby: (id: UUID, environmentId: UUID) => request<StandbyStatus>('GET', `/services/${id}/standby`, { query: env(environmentId) }),
  addStandby: (id: UUID, environmentId: UUID, nodeId?: UUID) =>
    request<StandbyStatus>('POST', `/services/${id}/standby`, {
      query: env(environmentId),
      body: (nodeId ? { nodeId } : {}) satisfies Schemas['AddStandbyRequest'],
    }),
  removeStandby: (id: UUID, environmentId: UUID) => request<StandbyStatus>('DELETE', `/services/${id}/standby`, { query: env(environmentId) }),
  setTakeover: (id: UUID, environmentId: UUID, automatic: boolean) =>
    request<StandbyStatus>('POST', `/services/${id}/standby/takeover`, {
      query: env(environmentId),
      body: { automatic } satisfies Schemas['SetTakeoverRequest'],
    }),
  promoteStandby: (id: UUID, environmentId: UUID, confirmName: string) =>
    request<operations['promoteStandby']['responses'][200]['content']['application/json']>('POST', `/services/${id}/standby/promote`, {
      query: env(environmentId),
      body: { confirmName } satisfies Schemas['PromoteStandbyRequest'],
    }),
  setOffsiteNoticeDismissed: (dismissed: boolean) =>
    request<SetupChecklist>('PUT', '/setup/checklist', { body: { offsiteNoticeDismissed: dismissed } }),
  cloudflare: () => request<CloudflareStatus>('GET', '/settings/cloudflare'),
  saveCloudflare: (token: string) => request<CloudflareStatus>('PUT', '/settings/cloudflare', { body: { token } }),
  disconnectCloudflare: () => request<void>('DELETE', '/settings/cloudflare'),
  domainCloudflarePlan: (domainId: string) => request<CloudflarePlan>('GET', `/domains/${domainId}/cloudflare`),
  applyDomainCloudflare: (domainId: string, hash: string) => request<Domain>('POST', `/domains/${domainId}/cloudflare`, { body: { hash } }),
  revertDomainCloudflare: (domainId: string) => request<Domain>('POST', `/domains/${domainId}/cloudflare/revert`),
  proxyDomainCloudflare: (domainId: string, proxied: boolean) =>
    request<Domain>('POST', `/domains/${domainId}/cloudflare/proxy`, { body: { proxied } }),
  recheckDomain: (domainId: UUID) => request<Domain>('POST', `/domains/${domainId}/check`),
  httpMetrics: (id: UUID, environmentId: UUID, since: string) =>
    request<HTTPMetrics>('GET', `/services/${id}/http-metrics`, { query: { ...env(environmentId), since } }),
  httpLogs: (id: UUID, environmentId: UUID, limit = 50) =>
    request<Schemas['HTTPLogs']>('GET', `/services/${id}/http-logs`, {
      query: { ...env(environmentId), limit: String(limit) },
    }),
  webhooks: (projectId: UUID) =>
    request<{ webhooks: Webhook[]; events: string[]; catalog: WebhookEventInfo[] }>('GET', `/projects/${projectId}/webhooks`),
  createWebhook: (projectId: UUID, input: WebhookInput & { url: string }) =>
    request<{ webhook: Webhook; secret: string }>('POST', `/projects/${projectId}/webhooks`, { body: input }),
  updateWebhook: (id: UUID, input: WebhookInput) => request<Webhook>('PATCH', `/webhooks/${id}`, { body: input }),
  webhookDeliveries: (id: UUID) => request<WebhookDelivery[]>('GET', `/webhooks/${id}/deliveries`),
  renameEnvironment: (projectId: UUID, envId: UUID, name: string) =>
    request<Environment>('PATCH', `/projects/${projectId}/environments/${envId}`, { body: { name } }),
  deleteEnvironment: (projectId: UUID, envId: UUID, confirmName: string) =>
    request<void>('DELETE', `/projects/${projectId}/environments/${envId}`, { body: { confirmName } }),
  deleteWebhook: (id: UUID) => request<void>('DELETE', `/webhooks/${id}`),
  testWebhook: (id: UUID) => request<WebhookDelivery>('POST', `/webhooks/${id}/test`),
  monitors: (id: UUID, environmentId: UUID) =>
    request<Schemas['ListMonitorsResponse']>('GET', `/services/${id}/monitors`, { query: env(environmentId) }),
  createMonitor: (id: UUID, environmentId: UUID, input: Schemas['CreateMonitorRequest']) =>
    request<Monitor>('POST', `/services/${id}/monitors`, { query: env(environmentId), body: input }),
  updateMonitor: (id: UUID, input: Partial<{ enabled: boolean; threshold: number; durationMinutes: number }>) =>
    request<Monitor>('PATCH', `/monitors/${id}`, { body: input }),
  deleteMonitor: (id: UUID) => request<void>('DELETE', `/monitors/${id}`),
  resetDatabasePassword: (id: UUID, environmentId: UUID) =>
    request<PasswordRotation>('POST', `/services/${id}/database/reset-password`, { query: env(environmentId) }),
  bucket: (id: UUID, environmentId: UUID) => request<BucketInfo>('GET', `/services/${id}/bucket`, { query: env(environmentId) }),
  resetBucketCredentials: (id: UUID, environmentId: UUID) =>
    request<Schemas['ResetBucketCredentialsResponse']>(
      'POST',
      `/services/${id}/bucket/credentials`,
      { query: env(environmentId) },
    ),
  mirrorBucket: (id: UUID, environmentId: UUID) =>
    request<Schemas['MirrorStats']>('POST', `/services/${id}/bucket/mirror`, {
      query: env(environmentId),
    }),
  restoreBucket: (id: UUID, environmentId: UUID) =>
    request<void>('POST', `/services/${id}/bucket/restore`, { query: env(environmentId) }),
  passwordRotation: (id: UUID, environmentId: UUID) =>
    request<PasswordRotation>('GET', `/services/${id}/database/password-rotation`, { query: env(environmentId) }),
  tokens: () => request<APIToken[]>('GET', '/tokens'),
  createToken: (input: { name: string; role: string; projects: string[]; expiresInDays: number }) =>
    request<{ id: UUID; token: string }>('POST', '/tokens', { body: input }),
  deleteToken: (id: UUID) => request<void>('DELETE', `/tokens/${id}`),
  drills: (id: UUID, environmentId: UUID) =>
    request<RestoreDrill[]>('GET', `/services/${id}/backups/drills`, { query: env(environmentId) }),
  runDrill: (id: UUID, environmentId: UUID) =>
    request<Schemas['DrillAccepted']>('POST', `/services/${id}/backups/drills`, { query: env(environmentId) }),
  serviceMetrics: (id: UUID, environmentId: UUID, since: string) =>
    request<MetricSeries>('GET', `/services/${id}/metrics`, { query: { ...env(environmentId), since } }),
  nodeMetrics: (id: UUID, since: string) => request<MetricSeries>('GET', `/nodes/${id}/metrics`, { query: { since } }),
  notifications: () => request<NotificationSettings>('GET', '/settings/notifications'),
  createNotificationChannel: (input: Record<string, unknown>) =>
    request<{ channel: NotificationChannel; secret?: string }>('POST', '/settings/notifications', { body: input }),
  updateNotificationChannel: (id: UUID, input: Record<string, unknown>) =>
    request<NotificationChannel>('PATCH', `/settings/notifications/${id}`, { body: input }),
  deleteNotificationChannel: (id: UUID) => request<void>('DELETE', `/settings/notifications/${id}`),
  testNotificationChannel: (id: UUID) => request<{ error: string; durationMs: number }>('POST', `/settings/notifications/${id}/test`),
  putSMTP: (input: Record<string, unknown>) => request<void>('PUT', '/settings/smtp', { body: input }),
  tcpProxies: (id: UUID, environmentId: UUID) =>
    request<TCPProxy[]>('GET', `/services/${id}/tcp-proxies`, { query: env(environmentId) }),
  createTCPProxy: (id: UUID, environmentId: UUID, applicationPort?: number) =>
    request<TCPProxy>('POST', `/services/${id}/tcp-proxies`, {
      query: env(environmentId),
      body: { applicationPort } satisfies Schemas['CreateTCPProxyRequest'],
    }),
  updateTCPProxy: (proxyId: UUID, body: { requireTls: boolean }) => request<TCPProxy>('PATCH', `/tcp-proxies/${proxyId}`, { body }),
  deleteTCPProxy: (proxyId: UUID) => request<void>('DELETE', `/tcp-proxies/${proxyId}`),
  volumes: (id: UUID, environmentId: UUID) =>
    request<Volume[]>('GET', `/services/${id}/volumes`, { query: env(environmentId) }),
  createVolume: (id: UUID, environmentId: UUID, mountPath: string) =>
    request<Volume>('POST', `/services/${id}/volumes`, {
      query: env(environmentId),
      body: { mountPath } satisfies Schemas['CreateVolumeRequest'],
    }),
  deleteVolume: (id: UUID, environmentId: UUID, volumeId: UUID) =>
    request<void>('DELETE', `/services/${id}/volumes/${volumeId}`, { query: env(environmentId) }),
  backups: (id: UUID, environmentId: UUID) =>
    request<Backup[]>('GET', `/services/${id}/backups`, { query: env(environmentId) }),
  /** Starts a logical backup in the background (202); the backup list shows progress. */
  createBackup: (id: UUID, environmentId: UUID) =>
    request<BackupAccepted>('POST', `/services/${id}/backups`, { query: env(environmentId) }),
  /** Starts a Postgres base backup (physical, for point-in-time recovery) in the background. */
  createBaseBackup: (id: UUID, environmentId: UUID) =>
    request<BackupAccepted>('POST', `/services/${id}/base-backups`, { query: env(environmentId) }),
  recovery: (id: UUID, environmentId: UUID) =>
    request<RecoveryInfo>('GET', `/services/${id}/recovery`, { query: env(environmentId) }),
  /** Restores a Postgres service to a point in time into a NEW service; the source is untouched. */
  pointInTimeRestore: (id: UUID, environmentId: UUID, targetTime: string) =>
    request<Service>('POST', `/services/${id}/pitr`, {
      query: env(environmentId),
      body: { targetTime } satisfies Schemas['PitrRequest'],
    }),
  restoreBackup: (backupId: UUID) => request<void>('POST', `/backups/${backupId}/restore`),
  /** Copies a whole Postgres/MongoDB database from a connection URL (a safety backup is taken first). */
  importData: (id: UUID, environmentId: UUID, sourceUrl: string) =>
    request<Schemas['ImportDBResult']>('POST', `/services/${id}/import-data`, {
      query: env(environmentId),
      body: { sourceUrl } satisfies Schemas['ImportDataRequest'],
    }),

  // instance settings (owners only)
  backupTarget: () => request<BackupTargetState>('GET', '/settings/backup-target'),
  putBackupTarget: (target: BackupTarget) =>
    request<BackupTargetState>('PUT', '/settings/backup-target', { body: target }),
  deleteBackupTarget: () => request<void>('DELETE', '/settings/backup-target'),
  recoveryKey: () => request<RecoveryKey>('GET', '/settings/recovery-key'),
  controlPlaneBackups: () => request<ControlPlaneBackup[]>('GET', '/settings/control-plane-backups'),
  createControlPlaneBackup: () => request<ControlPlaneBackup>('POST', '/settings/control-plane-backups'),

  // GitHub App
  github: () => request<GitHubStatus>('GET', '/github'),
  githubManifest: (organization?: string, returnTo?: 'welcome' | 'settings') =>
    request<GitHubManifest>('POST', '/github/manifest', { body: { organization: organization ?? '', returnTo } }),
  githubDisconnect: () => request<void>('DELETE', '/github'),
  // The GitHub accounts a workspace was given (ADR 0042): its repositories, and a repository's branches.
  githubRepos: (workspace: UUID) => request<GitHubRepo[]>('GET', '/git/repos', { query: { workspace } }),
  githubBranches: (repo: string, workspace: UUID) =>
    request<{ defaultBranch: string; private: boolean; branches: string[] }>('GET', '/git/branches', { query: { repo, workspace } }),
  // GitLab, Gitea and Forgejo connections (ADR 0044)
  gitConnections: () => request<GitConnection[]>('GET', '/git/connections'),
  createGitConnection: (input: { kind: 'gitlab' | 'gitea'; baseUrl: string; token: string; workspaces: UUID[] }) =>
    request<GitConnection>('POST', '/git/connections', { body: input }),
  deleteGitConnection: (id: UUID) => request<void>('DELETE', `/git/connections/${id}`),
  setWorkspaceGitHub: (id: UUID, accounts: string[]) => request<void>('PUT', `/workspaces/${id}/github`, { body: { accounts } }),
  stacks: () => request<Stack[]>('GET', '/stacks'),
  createStack: (projectId: UUID, key: string) => request<Service[]>('POST', `/projects/${projectId}/stacks/${key}`),
  composePreview: (input: ComposeRequest) => request<ComposePreview>('POST', '/compose/preview', { body: input }),
  importCompose: (projectId: UUID, input: ComposeRequest) => request<Service[]>('POST', `/projects/${projectId}/compose`, { body: input }),

  // The database browser (ADR 0026).
  dbTables: (id: UUID, environmentId: UUID) =>
    request<DBTable[]>('GET', `/services/${id}/database/tables`, { query: env(environmentId) }),
  dbRows: (
    id: UUID,
    environmentId: UUID,
    q: Omit<operations['dbRows']['parameters']['query'], 'environment' | 'filters'> & { filters?: DBFilter[] },
  ) =>
    request<DBRowsPage>('GET', `/services/${id}/database/rows`, {
      query: {
        environment: environmentId,
        table: q.table,
        offset: q.offset,
        limit: q.limit,
        sort: q.sort,
        desc: q.desc ? true : undefined,
        filters: q.filters?.length ? JSON.stringify(q.filters) : undefined,
        full: q.full ? true : undefined,
      },
    }),
  dbApplyRows: (id: UUID, environmentId: UUID, table: string, changes: DBRowChange[]) =>
    request<Schemas['DbApplyRowsResponse']>('POST', `/services/${id}/database/rows`, {
      query: env(environmentId),
      body: { table, changes } satisfies Schemas['DbApplyRowsRequest'],
    }),
  dbQuery: (id: UUID, environmentId: UUID, body: Schemas['DbQueryRequest']) =>
    request<Schemas['DbQueryResponse']>('POST', `/services/${id}/database/query`, { query: env(environmentId), body }),
  /** MongoDB: the databases a query can run on. */
  dbDatabases: (id: UUID, environmentId: UUID) => request<string[]>('GET', `/services/${id}/database/databases`, { query: env(environmentId) }),
  dbDocuments: (id: UUID, environmentId: UUID, q: Omit<operations['dbDocuments']['parameters']['query'], 'environment'>) =>
    request<MongoPage>('GET', `/services/${id}/database/documents`, { query: { environment: environmentId, ...q } }),
  /** One document in full, by its _id as Extended JSON. */
  dbDocument: (id: UUID, environmentId: UUID, table: string, docId: string) =>
    request<MongoDocument>('GET', `/services/${id}/database/document`, { query: { environment: environmentId, table, id: docId } }),
  dbWriteDocument: (id: UUID, environmentId: UUID, w: Schemas['DbWriteDocumentRequest']) =>
    request<Schemas['DbWriteDocumentResponse']>('POST', `/services/${id}/database/documents`, { query: env(environmentId), body: w }),
  dbHealth: (id: UUID, environmentId: UUID) =>
    request<Schemas['DbHealthResponse']>('GET', `/services/${id}/database/health`, { query: env(environmentId) }),
  dbAction: (id: UUID, environmentId: UUID, action: string, table?: string) =>
    request<DBActionResult>('POST', `/services/${id}/database/actions`, {
      query: env(environmentId),
      body: { action, table } satisfies Schemas['DbActionRequest'],
    }),
  dbExtensions: (id: UUID, environmentId: UUID) =>
    request<DBExtension[]>('GET', `/services/${id}/database/extensions`, { query: env(environmentId) }),
  dbSetExtension: (id: UUID, environmentId: UUID, name: string, install: boolean) =>
    request<DBActionResult>('POST', `/services/${id}/database/extensions`, {
      query: env(environmentId),
      body: { name, install } satisfies Schemas['DbSetExtensionRequest'],
    }),
  dbVersion: (id: UUID, environmentId: UUID) => request<PGVersionInfo>('GET', `/services/${id}/database/version`, { query: env(environmentId) }),
  redisVersion: (id: UUID, environmentId: UUID) =>
    request<RedisVersionInfo>('GET', `/services/${id}/database/version`, { query: env(environmentId) }),
  dbRebuild: (id: UUID, environmentId: UUID, body: Schemas['DbRebuildRequest']) =>
    request<DBRebuild>('POST', `/services/${id}/database/rebuild`, { query: env(environmentId), body }),
  dbRebuildRollback: (id: UUID, environmentId: UUID) =>
    request<DBRebuild>('POST', `/services/${id}/database/rebuild/rollback`, { query: env(environmentId) }),
  dbRebuildFinish: (id: UUID, environmentId: UUID) =>
    request<DBRebuild>('POST', `/services/${id}/database/rebuild/finish`, { query: env(environmentId) }),
  dbUpdateImage: (id: UUID, environmentId: UUID) =>
    request<Schemas['DbUpdateImageResponse']>('POST', `/services/${id}/database/update-image`, { query: env(environmentId) }),
  imageUpdates: (projectId: UUID, environmentId: UUID) =>
    request<ImageUpdate[]>('GET', `/projects/${projectId}/image-updates`, { query: env(environmentId) }),
  applyImageUpdate: (id: UUID, environmentId: UUID) =>
    request<Deployment>('POST', `/services/${id}/image-update`, { query: env(environmentId) }),
  mysqlVersion: (id: UUID, environmentId: UUID) =>
    request<MySQLVersionInfo>('GET', `/services/${id}/database/version`, { query: env(environmentId) }),
  mysqlUpgrade: (id: UUID, environmentId: UUID, version: string) =>
    request<Schemas['DbUpdateImageResponse']>('POST', `/services/${id}/database/update-image`, {
      query: env(environmentId),
      body: { version } satisfies Schemas['DbUpdateImageRequest'],
    }),
  dbKeys: (id: UUID, environmentId: UUID, q: Omit<operations['dbKeys']['parameters']['query'], 'environment'>) =>
    request<RedisKeys>('GET', `/services/${id}/database/keys`, { query: { environment: environmentId, ...q } }),
  dbKey: (id: UUID, environmentId: UUID, keyHex: string) =>
    request<RedisKeyDetail>('GET', `/services/${id}/database/key`, { query: { environment: environmentId, key: keyHex } }),
  dbWriteKey: (id: UUID, environmentId: UUID, w: Schemas['DbWriteKeyRequest']) =>
    request<void>('POST', `/services/${id}/database/key`, { query: env(environmentId), body: w }),

  // The move from Railway kept with an imported project (ADR 0025).
  migration: (projectId: UUID) => request<Migration>('GET', `/projects/${projectId}/migration`),
  cutoverPlan: (projectId: UUID, environmentId: UUID) =>
    request<CutoverPlan>('GET', `/projects/${projectId}/migration/cutover`, { query: env(environmentId) }),
  startCutover: (projectId: UUID, environmentId: UUID, input: { pause: boolean; hashes: Record<string, string>; token?: string }) =>
    request<Migration>('POST', `/projects/${projectId}/migration/cutover`, { query: env(environmentId), body: input }),
  moveBack: (projectId: UUID, environmentId: UUID, token?: string) =>
    request<Migration>('POST', `/projects/${projectId}/migration/move-back`, { query: env(environmentId), body: token ? { token } : {} }),
  copyFromRailway: (projectId: UUID, environmentId: UUID, input: { serviceId?: UUID; token?: string } = {}) =>
    request<Migration>('POST', `/projects/${projectId}/migration/copy`, { query: env(environmentId), body: input }),
  finishMigration: (projectId: UUID) => request<Migration>('POST', `/projects/${projectId}/migration/finish`),
  forgetRailwayToken: (projectId: UUID) => request<void>('DELETE', `/projects/${projectId}/migration/token`),

  // Railway import. The token is sent with each call; the import keeps it, sealed, with the move.
  railwayProjects: (token: string) => request<RailwayProject[]>('POST', '/import/railway/projects', { body: { token } }),
  railwayPlan: (input: ImportRequest) => request<ImportPlan>('POST', '/import/railway/plan', { body: input }),
  railwayImport: (input: ImportRequest) => request<ImportResult>('POST', '/import/railway', { body: input }),

  /** Moves a service (and its volume) to another node; returns after a volume copy completes. */
  moveService: (id: UUID, environmentId: UUID, nodeId: UUID) =>
    request<MoveResult>('POST', `/services/${id}/move`, {
      query: env(environmentId),
      body: { nodeId } satisfies Schemas['MoveServiceRequest'],
    }),

  // deployments
  deployment: (id: UUID) => request<DeploymentDetail>('GET', `/deployments/${id}`),
  redeploy: (id: UUID, rollback = false) =>
    request<Deployment>('POST', `/deployments/${id}/redeploy`, { query: rollback ? { rollback: true } : undefined }),
  cancelDeployment: (id: UUID) => request<void>('POST', `/deployments/${id}/cancel`),
}

/** URLs for server-sent event streams (consumed with EventSource, see sse.ts). */
export const streamUrls = {
  /** What changes in the projects the signed-in person can see (internal/server/livechanges.go). */
  changes: () => buildUrl('/changes'),
  deploymentLogs: (deploymentId: UUID) => buildUrl(`/deployments/${deploymentId}/logs`),
  runtimeLogs: (serviceId: UUID, environmentId: UUID, tail = 200) =>
    buildUrl(`/services/${serviceId}/logs`, { environment: environmentId, tail }),
}
