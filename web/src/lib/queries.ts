// Query keys and TanStack Query hooks for every API resource.
import { queryOptions, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from './api'
import { withStarted } from './pending'
import { withViewTransition } from './motion'
import type { APIToken, Canvas, ComposeRequest, DBActionResult, DBFilter, Deployment, EnvSyncRequest, ObsMetric, PoolingConfig, Service, ServiceConfig, UUID, VariablesPatch } from './types'

// An `all…` or `project…` key is a prefix: invalidating it reaches every key that starts with it.
export const keys = {
  setup: ['setup'] as const,
  me: ['me'] as const,
  accountSecurity: ['account', 'security'] as const,
  devices: ['account', 'devices'] as const,
  passkeys: ['account', 'passkeys'] as const,
  cliLogin: (code: string) => ['cli-login', code] as const,
  /** What waits for a person's yes (ADR 0108). A question's own key starts with it. */
  approvals: ['approvals'] as const,
  approval: (id: UUID) => ['approvals', id] as const,
  invitation: (token: string) => ['invitation', token] as const,
  /** Who opened the invitation. Not `me`: a 401 here means nobody is signed in, and the app drops `me` on a 401. */
  invitationAccount: (token: string) => ['invitation', token, 'me'] as const,
  signInOptions: ['sign-in', 'options'] as const,
  /** Who opens the sign-in page. Not `me`, for the same reason as `invitationAccount`. */
  signedIn: ['sign-in', 'me'] as const,
  signInSettings: ['sign-in', 'settings'] as const,
  administrators: ['administrators'] as const,
  version: ['system', 'version'] as const,
  upgrade: ['system', 'upgrade'] as const,
  cloudflare: ['settings', 'cloudflare'] as const,
  publish: ['settings', 'publish'] as const,
  domainsSettings: ['settings', 'domains'] as const,
  domainsCheck: (panel: string, base: string) => ['settings', 'domains', 'check', panel, base] as const,
  github: ['settings', 'github'] as const,
  gitConnections: ['settings', 'git', 'connections'] as const,
  githubRepos: (workspaceId: UUID) => ['github', 'repos', workspaceId] as const,
  functionRuntimes: ['functions', 'runtimes'] as const,
  functionActivity: (serviceId: string, environmentId: string) => ['functions', 'activity', serviceId, environmentId] as const,
  functionCode: (serviceId: string, environmentId: string) => ['functions', 'code', serviceId, environmentId] as const,
  /** What a function printed for the request that was sent at this moment. */
  functionCall: (serviceId: string, environmentId: string, at: number) => ['functions', 'call', serviceId, environmentId, at] as const,
  functionTest: (serviceId: string, environmentId: string, sentAt: number) => ['functions', 'test', serviceId, environmentId, sentAt] as const,
  deleted: ['deleted'] as const,
  needs: ['needs'] as const,
  /** Every extension, and as a prefix all that is read about them. */
  extensions: ['extensions'] as const,
  extensionCatalog: ['extensions', 'catalog'] as const,
  extension: (id: string) => ['extensions', id] as const,
  extensionPage: (id: string, page: string) => ['extensions', id, 'pages', page] as const,
  /** What somebody is asked to agree to: apart, so that no news changes it under their eyes. */
  extensionPreview: (of: { source: string } | { extension: string }) => ['extension-preview', of] as const,
  templates: ['templates'] as const,
  stacks: ['stacks'] as const,
  stackMarks: ['stacks', 'marks'] as const,
  composePreview: (projectId: UUID | undefined, request: ComposeRequest) => ['compose-preview', projectId, request] as const,
  nodes: ['nodes'] as const,
  nodeMetrics: (id: UUID, since: string) => ['node', id, 'metrics', since] as const,
  nodeContents: (id: UUID) => ['node', id, 'contents'] as const,
  nodeNames: (id: UUID) => ['node', id, 'names'] as const,
  home: ['system', 'home'] as const,
  homeCheck: (id: UUID) => ['system', 'home', 'check', id] as const,
  /** Everything kept per workspace: its members, its log, its settings. */
  everyWorkspace: ['workspace'] as const,
  workspaceMembers: (id: UUID) => ['workspace', id, 'members'] as const,
  /** The workspace's credentials for private registries (ADR 0050). */
  registries: (id: UUID) => ['workspace', id, 'registries'] as const,
  projectTemplates: (id: UUID) => ['workspace', id, 'templates'] as const,
  templateDraft: (projectId: UUID, environmentId: UUID) => ['template-draft', projectId, environmentId] as const,
  githubBranches: (repo: string, workspaceId: UUID) => ['github', 'branches', repo, workspaceId] as const,
  gitTree: (repo: string, branch: string, workspaceId: UUID) => ['github', 'tree', repo, branch, workspaceId] as const,
  /** A cron service's runs (ADR 0055). */
  cronRuns: (id: UUID, envId: UUID) => ['service', id, envId, 'cron-runs'] as const,
  olderCronRuns: (id: UUID, envId: UUID) => ['service', id, envId, 'cron-runs', 'older'] as const,
  /** A workspace's audit log, by its filters (ADR 0054). */
  auditLog: (id: UUID, category: string, actor: string, installation: boolean) => ['workspace', id, 'audit-log', category, actor, installation] as const,
  tokens: ['tokens'] as const,
  projects: ['projects'] as const,
  project: (id: UUID) => ['project', id] as const,
  previews: (projectId: UUID) => ['project', projectId, 'previews'] as const,
  allCanvases: ['canvas'] as const,
  projectCanvases: (projectId: UUID) => ['canvas', projectId] as const,
  canvas: (projectId: UUID, envId: UUID) => ['canvas', projectId, envId] as const,
  // Under the canvas's key: whatever refreshes the canvas refreshes these too.
  environmentChanges: (projectId: UUID, envId: UUID) => ['canvas', projectId, envId, 'changes'] as const,
  activity: (projectId: UUID, envId: UUID) => ['canvas', projectId, envId, 'activity'] as const,
  environmentComparison: (projectId: UUID, from: UUID, to: UUID) => ['canvas', projectId, to, 'compare', from] as const,
  migration: (projectId: UUID) => ['project', projectId, 'migration'] as const,
  cutoverPlan: (projectId: UUID, envId: UUID) => ['project', projectId, 'migration', 'cutover', envId] as const,
  webhooks: (projectId: UUID) => ['project', projectId, 'webhooks'] as const,
  webhookDeliveries: (id: UUID | undefined) => ['webhook-deliveries', id] as const,
  /** The services whose image has a newer build. */
  imageUpdates: (projectId: UUID, envId: UUID) => ['image-updates', projectId, envId] as const,
  sharedVariables: (projectId: UUID, envId: UUID) => ['shared-variables', projectId, envId] as const,
  allReferences: ['references'] as const,
  references: (projectId: UUID, envId: UUID) => ['references', projectId, envId] as const,
  projectReferences: (projectId: UUID) => ['references', projectId] as const,
  allServices: ['service'] as const,
  service: (id: UUID) => ['service', id] as const,
  serviceScoped: (id: UUID, envId: UUID) => ['service', id, envId] as const,
  config: (id: UUID, envId: UUID) => ['service', id, envId, 'config'] as const,
  variables: (id: UUID, envId: UUID) => ['service', id, envId, 'variables'] as const,
  changes: (id: UUID, envId: UUID) => ['service', id, envId, 'changes'] as const,
  deployments: (id: UUID, envId: UUID) => ['service', id, envId, 'deployments'] as const,
  /** As many as the server gives, for whoever looks further back. */
  olderDeployments: (id: UUID, envId: UUID) => ['service', id, envId, 'deployments', 'older'] as const,
  /** All of them, page by page. */
  pastDeployments: (id: UUID, envId: UUID) => ['service', id, envId, 'deployments', 'past'] as const,
  domains: (id: UUID, envId: UUID) => ['service', id, envId, 'domains'] as const,
  tcpProxies: (id: UUID, envId: UUID) => ['service', id, envId, 'tcp-proxies'] as const,
  volumeUsage: (projectId: UUID, envId: UUID, serviceId: UUID, since: string) => ['volume-usage', projectId, envId, serviceId, since] as const,
  standby: (id: UUID, envId: UUID) => ['service', id, envId, 'standby'] as const,
  /** Everything read from inside a database, so a write to it refreshes all of it. */
  database: (id: UUID, envId: UUID) => ['service', id, envId, 'db'] as const,
  dbVersion: (id: UUID, envId: UUID) => ['service', id, envId, 'db', 'version'] as const,
  dbHealth: (id: UUID, envId: UUID) => ['service', id, envId, 'db', 'health'] as const,
  dbExtensions: (id: UUID, envId: UUID) => ['service', id, envId, 'db', 'extensions'] as const,
  dbDatabases: (id: UUID, envId: UUID) => ['service', id, envId, 'db', 'databases'] as const,
  /** What its tables are made of: columns, the values an enum takes, what refers to what. */
  dbCatalog: (id: UUID, envId: UUID) => ['service', id, envId, 'db', 'catalog'] as const,
  /** Its tables, or MongoDB's collections. */
  dbTables: (id: UUID, envId: UUID) => ['service', id, envId, 'db', 'tables'] as const,
  dbRows: (id: UUID, envId: UUID, table: string, offset: number, sort: { column: string; desc: boolean } | undefined, filters: DBFilter[]) =>
    ['service', id, envId, 'db', 'rows', table, offset, sort, filters] as const,
  /** One row, its values in full, by its primary key. */
  dbRow: (id: UUID, envId: UUID, table: string, primaryKey: Record<string, string | null> | null) =>
    ['service', id, envId, 'db', 'row', table, primaryKey] as const,
  dbDocuments: (id: UUID, envId: UUID, table: string, filter: string, sort: string) =>
    ['service', id, envId, 'db', 'documents', table, filter, sort] as const,
  redisKeys: (id: UUID, envId: UUID, pattern: string) => ['service', id, envId, 'db', 'keys', pattern] as const,
  redisKey: (id: UUID, envId: UUID, hex: string | undefined) => ['service', id, envId, 'db', 'key', hex] as const,
  backups: (id: UUID, envId: UUID) => ['service', id, envId, 'backups'] as const,
  recovery: (id: UUID, envId: UUID) => ['service', id, envId, 'recovery'] as const,
  losses: (projectId: UUID, envId: UUID) => ['losses', projectId, envId] as const,
  backPlan: (projectId: UUID, id: UUID) => ['back-plan', projectId, id] as const,
  drills: (id: UUID, envId: UUID) => ['service', id, envId, 'drills'] as const,
  passwordRotation: (id: UUID, envId: UUID) => ['service', id, envId, 'password-rotation'] as const,
  bucket: (id: UUID, envId: UUID) => ['service', id, envId, 'bucket'] as const,
  monitors: (id: UUID, envId: UUID) => ['service', id, envId, 'monitors'] as const,
  serviceMetrics: (id: UUID, envId: UUID, since: string) => ['service', id, envId, 'metrics', since] as const,
  httpMetrics: (id: UUID, envId: UUID, since: string) => ['service', id, envId, 'http-metrics', since] as const,
  httpLogs: (id: UUID, envId: UUID, limit: number) => ['service', id, envId, 'http-logs', limit] as const,
  backupTarget: ['settings', 'backup-target'] as const,
  backupOverview: ['settings', 'backup-overview'] as const,
  backupCoverage: ['settings', 'backup-coverage'] as const,
  controlPlaneBackups: ['settings', 'control-plane-backups'] as const,
  notifications: ['settings', 'notifications'] as const,
  /** Who a Telegram bot is and the chats it can write to: by a pasted token, or a saved channel's. */
  telegramLookup: (botToken: string, channelId?: UUID) => ['settings', 'notifications', 'telegram', botToken, channelId ?? ''] as const,
  deployment: (id: UUID) => ['deployment', id] as const,
  logHistogram: (projectId: UUID, envId: UUID, serviceId: UUID | undefined, q: string, from: string, until: string | undefined, steps: number) =>
    ['log-histogram', projectId, envId, serviceId, q, from, until, steps] as const,
  logContext: (projectId: UUID, envId: UUID, id: number) => ['log-context', projectId, envId, id] as const,
  /** What a service wrote around a request. */
  logsAround: (serviceId: UUID, envId: UUID, ts: string) => ['service', serviceId, envId, 'logs-around', ts] as const,
  logAttributes: (projectId: UUID, envId: UUID | undefined) => ['log-attributes', projectId, envId] as const,
  dashboard: (projectId: UUID, envId: UUID | undefined) => ['dashboard', projectId, envId] as const,
  /** The errors its services wrote, for the top of Health. */
  failures: (projectId: UUID, envId: UUID, range: string) => ['failures', projectId, envId, range] as const,
  // The blocks of an environment's dashboard, each by what it shows.
  observability: (projectId: UUID, envId: UUID, metric: ObsMetric, range: string, services?: UUID[]) =>
    ['observability', projectId, envId, metric, range, services?.join(',') ?? ''] as const,
  observabilityUsage: (projectId: UUID, envId: UUID, range: string) => ['observability-usage', projectId, envId, range] as const,
  observabilityLogs: (projectId: UUID, envId: UUID, services: UUID[] | undefined, q: string, range: string) =>
    ['observability-logs', projectId, envId, services?.join(','), q, range] as const,
  observabilityHTTPLogs: (projectId: UUID, envId: UUID, services: UUID[] | undefined, status: string | undefined, range: string) =>
    ['observability-http-logs', projectId, envId, services?.join(','), status, range] as const,
}

export const setupQuery = queryOptions({ queryKey: keys.setup, queryFn: api.getSetup, staleTime: 60_000 })
/** The running version and the newest release; the server looks every 6 hours. */
export const versionQuery = queryOptions({ queryKey: keys.version, queryFn: api.version, staleTime: 60 * 60_000 })

export const administratorsQuery = queryOptions({ queryKey: keys.administrators, queryFn: api.administrators })

export const meQuery = queryOptions({ queryKey: keys.me, queryFn: api.me, staleTime: 5 * 60_000, retry: false })

/** GitHub's App as the installation has it, and GitLab, Gitea and Forgejo by their access tokens (ADR 0044). */
export const githubQuery = queryOptions({ queryKey: keys.github, queryFn: api.github })
export const gitConnectionsQuery = queryOptions({ queryKey: keys.gitConnections, queryFn: api.gitConnections })
export const cloudflareQuery = queryOptions({ queryKey: keys.cloudflare, queryFn: api.cloudflare })
export const publishQuery = queryOptions({ queryKey: keys.publish, queryFn: api.publishState })
export const registriesQuery = (workspaceId: UUID) =>
  queryOptions({ queryKey: keys.registries(workspaceId), queryFn: () => api.registries(workspaceId) })

/** The projects of a workspace that were saved as templates (ADR 0124). */
export const projectTemplatesQuery = (workspaceId: UUID) =>
  queryOptions({ queryKey: keys.projectTemplates(workspaceId), queryFn: () => api.projectTemplates(workspaceId) })

export const useTemplates = () => useQuery({ queryKey: keys.templates, queryFn: api.templates, staleTime: Infinity })
/** The stacks a project can start from, each with its mark (ADR 0040). */
export const stacksQuery = queryOptions({ queryKey: keys.stacks, queryFn: api.stacks, staleTime: Infinity })
/** Every template's mark, the retired ones' too: services made from them keep it. */
export const stackMarksQuery = queryOptions({ queryKey: keys.stackMarks, queryFn: api.stacksWithRetired, staleTime: Infinity })
/** The runtimes a function can be written for (ADR 0067). */
export const functionRuntimesQuery = queryOptions({ queryKey: keys.functionRuntimes, queryFn: api.functionRuntimes, staleTime: Infinity })
export const useNodes = (refetchInterval: number | false = 5000) =>
  useQuery({ queryKey: keys.nodes, queryFn: api.nodes, refetchInterval })

/** Whether the user administers the installation (ADR 0042); owning a workspace is not enough. */
export function useIsAdmin(): boolean {
  const me = useQuery(meQuery)
  return me.data?.user.admin ?? false
}
/** The one state and the one list (ADR 0101): pushed when it changes, read again now and then. */
export const useNeeds = () => useQuery({ queryKey: keys.needs, queryFn: api.needs, refetchInterval: 60_000 })

/** The installation's extensions; `enabled` for administrators alone. */
export const useExtensions = (enabled = true) => useQuery({ queryKey: keys.extensions, queryFn: api.extensions, enabled })

export const useProjects = () => useQuery({ queryKey: keys.projects, queryFn: api.projects })

/** The signed-in user's API tokens: those made in Settings or for a project, and the CLIs and agents signed in. */
export const useTokens = () => useQuery({ queryKey: keys.tokens, queryFn: api.tokens })

/** `silent`: the caller shows a failure itself, in its form. */
export function useCreateToken({ silent = false } = {}) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: api.createToken,
    meta: { silent },
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.tokens }),
  })
}

export function useRevokeToken() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: api.deleteToken,
    onSuccess: (_r, id) => {
      // The row leaves in place before the list is fetched again.
      withViewTransition(() => qc.setQueryData<APIToken[]>(keys.tokens, (list) => list?.filter((t) => t.id !== id)))
      void qc.invalidateQueries({ queryKey: keys.tokens })
    },
  })
}
export const projectQuery = (id: UUID) => queryOptions({ queryKey: keys.project(id), queryFn: () => api.project(id) })
/** Without an id there is no project to ask for: a page that can stand outside of one passes ''. */
export const useProject = (id: UUID) => useQuery({ ...projectQuery(id), enabled: !!id })

/** The environment a project opens with: production, or else its first. */
export const openingEnvironment = <E extends { slug: string }>(environments: E[]): E | undefined =>
  environments.find((e) => e.slug === 'production') ?? environments[0]

/** The environment an address names, or the opening one when it names none. One that is gone is not replaced by another. */
export const environmentAt = <E extends { id: string; slug: string }>(environments: E[], id: string | undefined): E | undefined =>
  id ? environments.find((e) => e.id === id) : openingEnvironment(environments)

export const canvasQuery = (projectId: UUID, envId: UUID) =>
  queryOptions({ queryKey: keys.canvas(projectId, envId), queryFn: () => api.canvas(projectId, envId) })
export const useCanvas = (projectId: UUID, envId: UUID | undefined) =>
  useQuery({ ...canvasQuery(projectId, envId ?? ''), enabled: !!envId, refetchInterval: 3000 })

/** The project's move from Railway, or null: only a project that was imported has one. Polled, more often while a copy or the switch runs, or a command is waited for. */
export const useMigration = (projectId: UUID) =>
  useQuery({
    queryKey: keys.migration(projectId),
    queryFn: () => api.migration(projectId),
    refetchInterval: (q) => {
      const m = q.state.data
      if (m === null || m?.finishedAt) return false
      const busy = m?.environments.some(
        (e) => e.copies.some((c) => c.state === 'running') || (!!e.command && Date.now() < Date.parse(e.command.expiresAt)) || e.cutover?.state === 'running' || e.cutover?.state === 'moving-back',
      )
      return busy ? 2000 : 15000
    },
  })

export const useServiceConfig = (id: UUID, envId: UUID) =>
  useQuery({ queryKey: keys.config(id, envId), queryFn: () => api.config(id, envId) })

export const useVariables = (id: UUID, envId: UUID, enabled = true) =>
  useQuery({ queryKey: keys.variables(id, envId), queryFn: () => api.variables(id, envId), enabled })

export const useSharedVariables = (projectId: UUID, envId: UUID) =>
  useQuery({ queryKey: keys.sharedVariables(projectId, envId), queryFn: () => api.sharedVariables(projectId, envId) })

export const useDeployments = (id: UUID, envId: UUID) =>
  useQuery({ queryKey: keys.deployments(id, envId), queryFn: () => api.deployments(id, envId), refetchInterval: 3000 })

/** A service's domains, read again while one is looked up or waits for its certificate, as a new one behind Cloudflare may. */
export const useDomains = (id: UUID, envId: UUID) =>
  useQuery({
    queryKey: keys.domains(id, envId),
    queryFn: () => api.domains(id, envId),
    refetchInterval: (q) => (q.state.data?.some((d) => d.dns.state === 'unchecked' || d.dns.state === 'ready' || (d.dns.state === 'proxied' && Date.now() - Date.parse(d.createdAt) < 3_600_000)) ? 4000 : false),
  })
export const useTCPProxies = (id: UUID, envId: UUID) =>
  useQuery({ queryKey: keys.tcpProxies(id, envId), queryFn: () => api.tcpProxies(id, envId) })

/**
 * Backups of a database or a volume, newest first. Read again while one runs, while a copy is on its
 * way elsewhere, and while one that was asked for is not listed yet (`expecting`).
 */
export const useBackups = (id: UUID, envId: UUID, expecting = false) =>
  useQuery({
    queryKey: keys.backups(id, envId),
    queryFn: () => api.backups(id, envId),
    refetchInterval: (q) => {
      const list = q.state.data ?? []
      if (expecting || list.some((b) => b.status === 'running' || b.status === 'pending')) return 2000
      return list.some((b) => b.offsiteStatus === 'pending') ? 5000 : false
    },
  })

/** How far back it can go, and the restore that runs now: that one is watched closely. */
export const useRecovery = (id: UUID, envId: UUID, enabled = true) =>
  useQuery({
    queryKey: keys.recovery(id, envId),
    queryFn: () => api.recovery(id, envId),
    enabled,
    refetchInterval: (q) => (q.state.data?.restore && !q.state.data.restore.finishedAt ? 2000 : 15_000),
  })

/** Tables that disappeared, of the whole environment: a database and the copy of it show the same one. */
export const lossesQuery = (projectId: UUID, envId: UUID) => queryOptions({ queryKey: keys.losses(projectId, envId), queryFn: () => api.losses(projectId, envId) })
export const useLosses = (projectId: UUID, envId: UUID, enabled: boolean) =>
  useQuery({
    ...lossesQuery(projectId, envId),
    enabled,
    refetchInterval: (q) => (q.state.data?.some((l) => l.copy?.state === 'preparing' || l.bringBack?.state === 'running') ? 2000 : false),
  })

export const useBackupTarget = () =>
  useQuery({ queryKey: keys.backupTarget, queryFn: api.backupTarget, retry: false })

// ---- mutations ----

/** Invalidates everything scoped to one service in one environment, plus the canvas. */
function useInvalidateService() {
  const qc = useQueryClient()
  return (serviceId: UUID, envId: UUID, projectId?: UUID) => {
    void qc.invalidateQueries({ queryKey: keys.serviceScoped(serviceId, envId) })
    if (projectId) void qc.invalidateQueries({ queryKey: keys.canvas(projectId, envId) })
    else void qc.invalidateQueries({ queryKey: keys.allCanvases })
  }
}

/**
 * Shows deployments that just started on the canvas at once, not after its next reading: the service is
 * at work, and stops showing its changes, the moment Deploy is answered. A reading that is on its way
 * may be from before, and would take that back.
 */
function useShowStarted() {
  const qc = useQueryClient()
  return async (projectId: UUID, envId: UUID, started: Deployment[]) => {
    const queryKey = keys.canvas(projectId, envId)
    await qc.cancelQueries({ queryKey, exact: true })
    const by = new Map(started.map((d) => [d.serviceId, d]))
    qc.setQueryData<Canvas>(queryKey, (c) =>
      c && {
        ...c,
        services: c.services.map((s) => {
          const d = by.get(s.service.id)
          return d ? withStarted(s, d) : s
        }),
      },
    )
  }
}

export function useDeploy(projectId: UUID, envId: UUID) {
  const invalidate = useInvalidateService()
  const showStarted = useShowStarted()
  return useMutation({
    mutationFn: (serviceId: UUID) => api.deploy(serviceId, envId),
    onSuccess: async (d, serviceId) => {
      await showStarted(projectId, envId, [d])
      invalidate(serviceId, envId, projectId)
    },
  })
}

export function useRedeploy(projectId: UUID, envId: UUID) {
  const invalidate = useInvalidateService()
  const showStarted = useShowStarted()
  return useMutation({
    mutationFn: ({ id, serviceId: _, ...how }: { id: UUID; serviceId: UUID; rollback?: true; unchecked?: true }) => api.redeploy(id, how),
    onSuccess: async (d, v) => {
      await showStarted(projectId, envId, [d])
      invalidate(v.serviceId, envId, projectId)
    },
  })
}

export function useCancelDeployment(projectId: UUID, envId: UUID) {
  const invalidate = useInvalidateService()
  return useMutation({
    mutationFn: ({ id }: { id: UUID; serviceId: UUID }) => api.cancelDeployment(id),
    onSuccess: (_d, v) => invalidate(v.serviceId, envId, projectId),
  })
}

export function usePatchVariables(serviceId: UUID, envId: UUID, { silent = false } = {}) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (patch: VariablesPatch) => api.patchVariables(serviceId, envId, patch),
    meta: { silent },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.variables(serviceId, envId) })
      void qc.invalidateQueries({ queryKey: keys.allReferences })
      void qc.invalidateQueries({ queryKey: keys.changes(serviceId, envId) })
      // The card shows when variables differ from the deployment's.
      void qc.invalidateQueries({ queryKey: keys.allCanvases })
    },
  })
}

/** Says of variables that they are meant to be public, or takes it back: in every environment (ADR 0105). */
export function useSetPublicVariables(serviceId: UUID) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ names, isPublic }: { names: string[]; isPublic: boolean }) => Promise.all(names.map((name) => api.setPublicVariable(serviceId, name, isPublic))),
    onSettled: () => qc.invalidateQueries({ queryKey: keys.service(serviceId) }),
  })
}

/** What a service changed since its deployment; fetched only while there is something. */
export function useServiceChanges(serviceId: UUID, envId: UUID, enabled: boolean) {
  return useQuery({
    queryKey: keys.changes(serviceId, envId),
    queryFn: () => api.serviceChanges(serviceId, envId),
    enabled,
  })
}

export function useEnvironmentChanges(projectId: UUID, envId: UUID, enabled = true) {
  return useQuery({
    queryKey: keys.environmentChanges(projectId, envId),
    queryFn: () => api.environmentChanges(projectId, envId),
    enabled,
  })
}

export function useEnvironmentComparison(projectId: UUID, from: UUID | undefined, to: UUID) {
  return useQuery({
    queryKey: keys.environmentComparison(projectId, from ?? '', to),
    queryFn: () => api.compareEnvironments(projectId, from as UUID, to),
    enabled: !!from,
    // Asked anew each time: what is copied from it has to be there still.
    gcTime: 0,
  })
}

/** Copies settings and variables into an environment; they wait there for its deploy. */
export function useSyncEnvironments(projectId: UUID, to: UUID, { silent = false } = {}) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: Omit<EnvSyncRequest, 'to'>) => api.syncEnvironments(projectId, { ...body, to }),
    meta: { silent },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.canvas(projectId, to) })
      void qc.invalidateQueries({ queryKey: keys.allServices })
      void qc.invalidateQueries({ queryKey: keys.sharedVariables(projectId, to) })
    },
  })
}

/**
 * Deploys reviewed changes together; with no services listed, every service with changes.
 * `silent`: the caller shows a failure itself.
 */
export function useDeployChanges(projectId: UUID, envId: UUID, { silent = false } = {}) {
  const qc = useQueryClient()
  const showStarted = useShowStarted()
  return useMutation({
    mutationFn: (body: { services?: UUID[]; message?: string }) => api.deployChanges(projectId, envId, body),
    meta: { silent },
    onSuccess: async (res) => {
      await showStarted(projectId, envId, res.deployments)
      for (const d of res.deployments) void qc.invalidateQueries({ queryKey: keys.serviceScoped(d.serviceId, envId) })
      void qc.invalidateQueries({ queryKey: keys.canvas(projectId, envId) })
    },
  })
}

/** Puts some of a service's changes back: variables by key, settings by path. */
export function useDiscardSome(projectId: UUID, envId: UUID, { silent = false } = {}) {
  const invalidate = useInvalidateService()
  return useMutation({
    mutationFn: (v: { serviceId: UUID; keys?: string[]; paths?: string[] }) =>
      api.discardChanges(v.serviceId, envId, { keys: v.keys, paths: v.paths }),
    meta: { silent },
    onSuccess: (_d, v) => invalidate(v.serviceId, envId, projectId),
  })
}

export function usePatchSharedVariables(projectId: UUID, envId: UUID, { silent = false } = {}) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (patch: VariablesPatch) => api.patchSharedVariables(projectId, envId, patch),
    meta: { silent },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.sharedVariables(projectId, envId) })
      void qc.invalidateQueries({ queryKey: keys.references(projectId, envId) })
      // Resolved values of every service may change, and so may what waits for a deploy.
      void qc.invalidateQueries({ queryKey: keys.allServices })
      void qc.invalidateQueries({ queryKey: keys.canvas(projectId, envId) })
    },
  })
}

export function useChangeConfig(projectId: UUID, serviceId: UUID, envId: UUID) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (change: (now: ServiceConfig) => ServiceConfig) => api.changeConfig(serviceId, envId, change),
    onSuccess: (cfg) => {
      qc.setQueryData(keys.config(serviceId, envId), cfg)
      void qc.invalidateQueries({ queryKey: keys.canvas(projectId, envId) })
      void qc.invalidateQueries({ queryKey: keys.changes(serviceId, envId) })
    },
  })
}

/** Takes a backup, or a restore point of a database. It runs on: `useBackups` shows how it ends. */
export function useCreateBackup(serviceId: UUID, envId: UUID, volumeId?: UUID) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (kind: 'logical' | 'base') => (kind === 'base' ? api.createBaseBackup(serviceId, envId) : api.createBackup(serviceId, envId, volumeId)),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.backups(serviceId, envId) }),
  })
}

/** What the database's Health offers to do. `onDone` is said here and not in `mutate`: it is told even when its screen has been left. */
export function useDatabaseAction(serviceId: UUID, envId: UUID, onDone: (r: DBActionResult) => void) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ action, table }: { action: string; table?: string }) => api.dbAction(serviceId, envId, action, table),
    onSuccess: (r) => {
      onDone(r)
      void qc.invalidateQueries({ queryKey: keys.dbHealth(serviceId, envId) })
    },
  })
}

/** Turns a database's connection pooler on or off, or resizes it (ADR 0062). Nothing to deploy. */
export function usePutPooling(serviceId: UUID, envId: UUID) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (p: PoolingConfig) => api.putPooling(serviceId, envId, p),
    onSuccess: (p) => {
      qc.setQueryData<ServiceConfig>(keys.config(serviceId, envId), (c) => (c ? { ...c, database: { ...c.database, pooling: p } } : c))
      void qc.invalidateQueries({ queryKey: keys.variables(serviceId, envId) })
    },
  })
}

/** `silent`: the caller shows a failure itself, at the field. */
export function useUpdateService(projectId: UUID, { silent = false } = {}) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, ...input }: { id: UUID; name?: string; icon?: string; canvasX?: number; canvasY?: number }) =>
      api.updateService(id, input),
    meta: { silent },
    onSuccess: (svc: Service, input) => {
      // Patch every cached canvas of this project so the new name/position shows at once.
      qc.setQueriesData<Canvas>({ queryKey: keys.projectCanvases(projectId) }, (old) =>
        old
          ? { ...old, services: old.services.map((n) => (n.service.id === svc.id ? { ...n, service: svc } : n)) }
          : old,
      )
      if (input.name === undefined) return
      // What leads to it was written anew with its new name, in the variables of every service.
      void qc.invalidateQueries({ queryKey: keys.projectReferences(projectId) })
      void qc.invalidateQueries({ predicate: (q) => q.queryKey[0] === 'service' && q.queryKey[3] === 'variables' })
    },
  })
}
