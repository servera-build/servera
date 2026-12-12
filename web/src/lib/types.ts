// JSON shapes returned by the Servera control plane (/api/v1). Kept in sync with
// internal/server/store.go, internal/model/config.go and internal/protocol/protocol.go.

export type UUID = string
export type ISODate = string

export interface User {
  id: UUID
  email: string
  name: string
  createdAt: ISODate
  /** Signing in asks for a code from an authenticator app. */
  twoStep: boolean
  /** Administers the installation: servers, its settings, upgrades (ADR 0042). */
  admin: boolean
}

export interface Workspace {
  id: UUID
  name: string
  slug: string
  role?: string
  /** Its logo's address, when it has one (ADR 0042). */
  logo?: string
}

export type Role = 'owner' | 'admin' | 'member' | 'viewer'

/** A member of a workspace (ADR 0043). */
export interface Member {
  userId: UUID
  name: string
  email: string
  role: Role
  joinedAt: ISODate
}

/** A pending invitation to a workspace. */
export interface Invite {
  id: UUID
  workspaceId: UUID
  email: string
  role: Role
  invitedBy?: string
  createdAt: ISODate
  expiresAt: ISODate
}

/** What the invitation page shows before anyone signs in. */
export interface Invitation {
  workspace: string
  email: string
  role: Role
  invitedBy: string
  state: 'pending' | 'accepted' | 'revoked' | 'expired'
  expiresAt: ISODate
  /** An account with the invited address exists. */
  account: boolean
}

export interface Me {
  user: User
  workspaces: Workspace[]
  baseDomain: string
}

export interface Project {
  id: UUID
  workspaceId: UUID
  name: string
  slug: string
  description: string
  createdAt: ISODate
  updatedAt: ISODate
}

export interface ProjectListItem extends Project {
  services: number
  /** Services whose latest deployment is running, in progress, failed or crashed. */
  running: number
  deploying: number
  failing: number
  /** Its services with their latest deployment, for the overview card. */
  preview: Array<{
    id: UUID
    name: string
    kind: string
    template: string
    icon: string
    sourceType: string
    status: string
    trigger?: string
    at?: string
  }> | null
  /** Each environment with its own counts, oldest first. */
  environments: EnvironmentSummary[] | null
  /** Starred by the signed-in user. */
  favorite: boolean
}

export interface EnvironmentSummary {
  id: UUID
  name: string
  services: number
  running: number
  deploying: number
  failing: number
}

export interface Environment {
  id: UUID
  projectId: UUID
  name: string
  slug: string
  createdAt: ISODate
  /** The pull request a preview environment runs (ADR 0041). */
  preview?: { repo: string; number: number; title: string; url: string; headRef: string }
}

/** A project's pull request previews: its settings and the open pull requests it sees. */
export interface PreviewSettings {
  enabled: boolean
  baseEnvironmentId?: UUID
  limit?: number
}

export interface PullRequestPreview {
  id: UUID
  repo: string
  number: number
  title: string
  url: string
  author: string
  headRef: string
  headSha: string
  baseRef: string
  /** active: it has an environment; waiting: over the limit; fork: never built; dismissed: deleted by hand. */
  state: 'active' | 'waiting' | 'fork' | 'dismissed'
  environmentId?: UUID
  updatedAt: ISODate
}

export interface ProjectPreviews {
  settings: PreviewSettings
  base?: Environment
  previews: PullRequestPreview[]
  repos: string[]
  /** The base environment's app services and where they come from. */
  apps: Array<{ id: UUID; name: string; source: 'repo' | 'image' | ''; repo?: string }>
  github: { app: boolean; webhooks: boolean; token: boolean }
  /** Repositories on a Git server no connection given to the workspace reads (ADR 0045). */
  unread: string[]
}

export interface ProjectDetail {
  project: Project
  environments: Environment[]
}

export type ServiceKind = 'app' | 'database'

export interface Service {
  id: UUID
  projectId: UUID
  name: string
  slug: string
  kind: ServiceKind | string
  template: string
  icon: string
  canvasX: number
  canvasY: number
  createdAt: ISODate
  /** The database this service is the standby of (ADR 0032). */
  standbyOf?: UUID
}

// ---- service config (model.ServiceConfig) ----

export type SourceType = 'repo' | 'image'
export type Builder = 'railpack' | 'dockerfile'
export type RestartPolicy = 'always' | 'on-failure' | 'never'

export interface SourceConfig {
  type: SourceType | ''
  repo?: string
  branch?: string
  rootDir?: string
  watchPaths?: string[]
  autoDeploy: boolean
  /** A push deploys once the commit's GitHub checks pass, and is skipped when one fails. */
  waitForCI?: boolean
  image?: string
}

export interface BuildConfig {
  builder?: Builder | ''
  dockerfilePath?: string
  buildCommand?: string
}

export interface Resources {
  cpus?: number
  memoryMB?: number
}

export interface DeployConfig {
  startCommand?: string
  preDeployCommand?: string
  healthcheckPath?: string
  healthcheckTimeout?: number
  restartPolicy?: RestartPolicy | ''
  maxRestarts?: number
  replicas?: number
  cronSchedule?: string
  resources: Resources
  drainSeconds?: number
}

export interface NetworkingConfig {
  port?: number
  /** Extra private hostnames the service answers to, besides its slug (such as its Railway name). */
  aliases?: string[]
}

export interface BackupConfig {
  schedule?: string
  retentionDays?: number
  drillIntervalDays?: number
  /** An app's volume: pause the app while it is copied (ADR 0035). */
  pause?: boolean
}

export interface DatabaseConfig {
  extensions?: string[]
}

export interface ServiceConfig {
  source: SourceConfig
  build: BuildConfig
  deploy: DeployConfig
  networking: NetworkingConfig
  backup: BackupConfig
  database?: DatabaseConfig
}

// ---- deployments ----

export type DeploymentStatus =
  | 'waiting'
  | 'queued'
  | 'building'
  | 'deploying'
  | 'active'
  | 'failed'
  | 'crashed'
  | 'removed'
  | 'cancelled'
  | 'skipped'

export interface DeploymentSource {
  repo?: string
  branch?: string
  commit?: string
  message?: string
  /** The commit's author, and their GitHub login when known (for the avatar). */
  authorName?: string
  authorLogin?: string
  image?: string
  /** The registry digest the image ran by (ADR 0029). */
  digest?: string
}

export interface Deployment {
  id: UUID
  serviceId: UUID
  environmentId: UUID
  nodeId: UUID | null
  /** The node of each replica when they are spread across servers (ADR 0031); absent: all on nodeId. */
  replicaNodes?: UUID[]
  status: DeploymentStatus
  statusDetail: string
  trigger: string
  triggeredBy: UUID | null
  config: ServiceConfig
  source: DeploymentSource
  image: string
  createdAt: ISODate
  updatedAt: ISODate
  buildStartedAt: ISODate | null
  buildFinishedAt: ISODate | null
  /** When its deploy step began. */
  startedAt: ISODate | null
  finishedAt: ISODate | null
  /** When it passed its healthcheck and took traffic (not recorded before migration 18). */
  liveAt: ISODate | null
}

export type WorkloadState = 'starting' | 'healthy' | 'exited' | 'failed'

export interface WorkloadStatus {
  name: string
  deploymentId: string
  state: WorkloadState | string
  detail?: string
  exitCode?: number
  restarts: number
  oomKilled?: boolean
  startedAt: ISODate
  cpuPercent: number
  memoryBytes: number
}

export interface DeploymentDetail {
  deployment: Deployment
  replicas: WorkloadStatus[] | null
}

// ---- variables, volumes, domains, backups ----

export interface Variable {
  id: UUID
  environmentId: UUID
  serviceId: UUID | null
  key: string
  value: string
  updatedAt: ISODate
}

export interface ServiceVariables {
  variables: Variable[]
  resolved: Record<string, string>
  warnings: string[]
  /** Names of the variables Servera provides (values in resolved). */
  provided?: string[]
}

export interface SharedVariables {
  variables: Variable[]
}

/** One difference between a deployment's variables and the current ones; never a value. */
export interface VariableChange {
  key: string
  change: 'added' | 'edited' | 'removed'
}

/** What a service changed since its deployment (internal/server/changes.go). */
export interface ServiceChanges {
  deploymentId: UUID | null
  variables: VariableChange[]
  shared: VariableChange[]
  settings: Array<'source' | 'build' | 'deploy' | 'networking' | 'database'>
  /** The deployment kept a copy of its variables, so variable changes can be discarded. */
  variablesRestorable: boolean
}

export interface VariablesPatch {
  set?: Record<string, string>
  remove?: string[]
}

export interface Volume {
  id: UUID
  projectId: UUID
  environmentId: UUID
  serviceId: UUID | null
  name: string
  mountPath: string
  nodeId: UUID | null
  usedBytes: number
  createdAt: ISODate
}

export interface HTTPMetricPoint {
  ts: ISODate
  requests: number
  status2xx: number
  status3xx: number
  status4xx: number
  status5xx: number
  errorRate: number
  avgMs: number
  p50Ms: number
  p95Ms: number
  p99Ms: number
}

export interface HTTPMetrics {
  since: ISODate
  step: string
  summary: HTTPMetricPoint
  points: HTTPMetricPoint[]
  warnings: string[] | null
}

export interface HTTPLogEntry {
  ts: ISODate
  node?: string
  host: string
  method: string
  path: string
  proto: string
  status: number
  durationMs: number
  bytes: number
  clientIp: string
  userAgent?: string
  requestId?: string
}

export interface Webhook {
  id: UUID
  projectId: UUID
  name: string
  url: string
  /** Custom headers sent with each delivery; values are write-only. */
  headerNames: string[]
  /** Environments it reports on; empty: all. */
  environmentIds: UUID[]
  format: 'servera' | 'slack' | 'discord' | string
  events: string[]
  enabled: boolean
  lastStatus: string
  lastError: string
  lastDeliveryAt: ISODate | null
  createdAt: ISODate
}

/** An event a webhook can send (internal/server/alerts.go, eventCatalog). */
export interface WebhookEventInfo {
  type: string
  group: string
  label: string
  severity: 'critical' | 'warning' | 'info'
  description: string
}

export interface WebhookInput {
  name?: string
  url?: string
  events?: string[]
  enabled?: boolean
  /** A value adds or replaces a header, null removes it, a name left out stays. */
  headers?: Record<string, string | null>
  environmentIds?: UUID[]
}

export interface WebhookDelivery {
  id: UUID
  event: string
  statusCode: number
  error: string
  attempts: number
  durationMs: number
  createdAt: ISODate
}

export interface Monitor {
  id: UUID
  name: string
  metric: string
  comparison: 'above' | 'below' | string
  threshold: number
  durationMinutes: number
  enabled: boolean
  state: 'ok' | 'alerting' | string
  lastValue: number | null
  lastCheckedAt: ISODate | null
  stateChangedAt: ISODate | null
}

export interface PasswordRotation {
  id: UUID
  status: 'running' | 'succeeded' | 'failed' | string
  steps: string[]
  error?: string
  redeployed: string[]
  updatedVariables: string[]
  startedAt: ISODate
  finishedAt?: ISODate
}

export interface APIToken {
  id: UUID
  name: string
  prefix: string
  role: string | null
  projects: UUID[] | null
  createdAt: ISODate
  lastUsedAt: ISODate | null
  expiresAt: ISODate | null
}

export interface RestoreDrill {
  id: UUID
  backupId: UUID | null
  trigger: string
  status: 'running' | 'succeeded' | 'failed' | string
  detail: string
  source: string
  tables: number
  rows: number
  durationMs: number
  startedAt: ISODate
  finishedAt: ISODate | null
}

export interface NotificationChannel {
  id: UUID
  name: string
  kind: string
  target: string
  events: string[]
  projects: UUID[] | null
  enabled: boolean
  lastStatus: string
  lastError: string
  lastDeliveryAt: ISODate | null
  createdAt: ISODate
}

export interface NotificationSettings {
  channels: NotificationChannel[]
  events: string[]
  platformEvents: string[]
  smtp: { configured: boolean; host?: string; port?: number; from?: string; tls?: string; username?: string }
  activeAlerts: { key: string; message: string; since: ISODate }[]
}

export interface TCPProxy {
  id: UUID
  serviceId: UUID
  environmentId: UUID
  applicationPort: number
  publicPort: number
  domain: string
  createdAt: ISODate
  /** Clients that do not negotiate TLS are refused (ADR 0037). */
  requireTls: boolean
  /** The database protocol the proxy speaks TLS for; empty for raw TCP. */
  protocol: '' | 'postgres' | 'mysql' | 'redis' | 'mongo'
}

export interface Domain {
  id: UUID
  serviceId: UUID
  environmentId: UUID
  hostname: string
  kind: 'generated' | 'custom' | string
  targetPort: number | null
  status: string
  statusDetail: string
  createdAt: ISODate
  /** Where its DNS was last found to point and whether a certificate answered. */
  dns: DomainDNS
  /** Records to create at the DNS provider (custom domains with a public certificate). */
  records?: DNSRecord[]
  /** Set once the domain was set up through Cloudflare's API (ADR 0023). */
  cloudflare?: DomainCloudflare
  /** The Cloudflare zone holding the domain, when the connected token can edit it. */
  cloudflareZone?: string
}

export type DomainDNSState = 'unchecked' | 'local' | 'missing' | 'elsewhere' | 'proxied' | 'ready' | 'live' | 'error'

export interface DomainDNS {
  state: DomainDNSState
  detail: string
  found: string[]
  provider?: string
  /** A known DNS provider serving the domain's zone ("Cloudflare"), found from its nameservers. */
  dnsHost?: string
  checkedAt: ISODate | null
  certExpiresAt: ISODate | null
}

export interface DNSRecord {
  type: string
  name: string
  value: string
}

export type BackupKind = 'logical' | 'base' | 'volume'
export type OffsiteStatus = 'none' | 'pending' | 'uploaded' | 'failed'

export interface Backup {
  id: UUID
  serviceId: UUID
  environmentId: UUID
  kind: BackupKind | string
  trigger: string
  status: 'pending' | 'running' | 'succeeded' | 'failed' | string
  statusDetail: string
  location: string
  sizeBytes: number
  sha256: string
  createdAt: ISODate
  finishedAt: ISODate | null
  offsiteKey?: string
  offsiteStatus?: OffsiteStatus | string
  offsiteDetail?: string
  offsiteAt?: ISODate | null
}

/** Response of POST /services/{id}/backups and /base-backups without ?wait=true. */
export interface BackupAccepted {
  status: 'pending'
}

export interface WALShipping {
  lastShipped: string
  lastShippedAt: ISODate | null
  lastError: string
  updatedAt: ISODate
}

export interface RecoveryInfo {
  pitr: boolean
  earliest?: ISODate | null
  walShipping?: WALShipping | null
  offsite: boolean
  /** MySQL and MariaDB (ADR 0036): the last event of the binary log copied out. */
  latest?: ISODate | null
  binlog?: { enabled: boolean; error?: string; shippedAt?: ISODate | null } | null
}

// ---- off-site backup target (internal/offsite/offsite.go) ----

/** Placeholder the API returns for stored secrets; sending it back keeps the stored value. */
export const REDACTED = '********'

export interface SFTPConfig {
  host: string
  port: number
  user: string
  password?: string
  privateKey?: string
  hostKey?: string
  insecureIgnoreHostKey?: boolean
}

export interface S3Config {
  endpoint: string
  region?: string
  bucket: string
  accessKey: string
  secretKey: string
  insecure?: boolean
  pathStyle?: boolean
}

export interface BackupTarget {
  type: 'sftp' | 's3'
  sftp?: SFTPConfig
  s3?: S3Config
  prefix?: string
  recipient?: string
}

export type BackupTargetState = { configured: false } | { configured: true; target: BackupTarget }

export interface RecoveryKey {
  identity: string
  recipient: string
}

// ---- canvas ----

export interface CanvasService {
  service: Service
  config: ServiceConfig
  deployment: Deployment | null
  domains: Domain[]
  volumes: Volume[]
  cpuPercent: number
  memoryMB: number
  replicas: WorkloadStatus[] | null
  /** The variables differ from those the deployment was built with. */
  variablesChanged: boolean
  /** How many changes wait for the next deploy (variables, shared variables, settings sections). */
  changes: number
  /** The settings differ from the deployed ones (the server's verdict, start libraries included). */
  settingsChanged?: boolean
  /** What works but needs a person: amber (experience.md, "Attention"). */
  attention: Attention[]
}

/** Something about a service that needs a person, and where in the inspector it is fixed. */
export interface Attention {
  kind: 'domain' | 'variables' | 'source' | string
  title: string
  detail?: string
  tab: 'settings' | 'variables' | string
  /** The part of Settings (networking, source). */
  section?: string
  /** The item there, such as a hostname. */
  target?: string
}

/** A service using another through its variables (internal/server/connections.go). */
export interface Connection {
  from: string
  to: string
  /** Variables of `from` that lead to `to`. */
  keys: string[]
}

export interface Canvas {
  services: CanvasService[]
  connections: Connection[]
}

// ---- nodes & templates ----

export interface NodeCapacity {
  cpus?: number
  memoryBytes?: number
  diskBytes?: number
  diskFree?: number
  arch?: string
  os?: string
  docker?: string
  memoryUsed?: number
  cpuPercent?: number
  load1?: number
  /** RAID arrays and SMART results; absent where the host has neither. */
  storage?: StorageHealth
}

export interface StorageHealth {
  arrays?: Array<{ name: string; level: string; devices: number; active: number; sync?: string }>
  disks?: Array<{ device: string; model?: string; passed: boolean; problem?: string; wearPercent?: number }>
  smartCheckedAt?: ISODate
}

export interface MetricPoint {
  ts: ISODate
  cpuPercent: number
  memoryBytes: number
  memoryTotal: number
  diskFree?: number
  diskTotal?: number
  load1?: number
  replicas?: number
}

export interface MetricSeries {
  since: ISODate
  step: string
  points: MetricPoint[]
}

export interface ClusterNode {
  id: UUID
  name: string
  status: string
  address: string
  version: string
  capacity: NodeCapacity | null
  lastSeenAt: ISODate | null
  createdAt: ISODate
  /** Position in the WireGuard mesh: the node's mesh address is 10.127.0.<meshIndex>. */
  meshIndex: number | null
  meshEndpoint: string
  /** False when cordoned: no new services are placed on the node. */
  schedulable: boolean
  online: boolean
  workloads: number
}

/** Response of creating a node or issuing a new join token. The token is shown once. */
export interface NodeJoin {
  node: ClusterNode
  token: string
  joinCommand: string
}

export interface DrainResult {
  moved: string[]
  needsVolumeMove: string[]
}

export interface MoveResult {
  status: string
  node: string
}

export interface Template {
  key: string
  name: string
  description: string
  icon: string
  image: string
  license: string
  port: number
  mountPath: string
  /** Versions a new database can run, newest (the default) first. */
  versions?: string[]
}

// ---- log streams ----

export interface DeploymentLogLine {
  seq: number
  ts: ISODate
  stream: 'build' | 'stdout' | 'stderr' | 'system' | string
  line: string
}

/** A service's runtime line, from the log store (ADR 0020). */
export interface RuntimeLogLine {
  ts: ISODate
  stream: 'stdout' | 'stderr' | 'system' | string
  level?: 'debug' | 'info' | 'warn' | 'error'
  line: string
  source?: string
  deploymentId?: UUID
}

// ---- request bodies ----

export interface CreateServiceInput {
  name?: string
  template?: string
  /** A database template's version (PostgreSQL 16, 17, 18); the newest when empty. */
  version?: string
  source?: SourceConfig
  variables?: Record<string, string>
  canvasX?: number
  canvasY?: number
  deploy?: boolean
}

// ---- Railway import (internal/server/importer.go) ----

export interface RailwayProject {
  id: string
  name: string
  services: number
  environments: Array<{ id: string; name: string }>
}

export interface ImportServicePlan {
  railwayId: string
  name: string
  kind: 'app' | 'database' | string
  template?: string
  config: ServiceConfig
  /** Variable names only; values never leave the server. */
  variables: string[]
  customDomains: string[]
  generateDomain: boolean
  domainPort?: number
  volumeMount?: string
  warnings: string[]
}

/** One Railway environment: its own services, each configured for it (branch, variables…). */
export interface ImportEnvPlan {
  railwayId: string
  name: string
  services: ImportServicePlan[]
  sharedVariables: string[]
  checklist: string[]
}

export interface ImportPlan {
  projectName: string
  /** The main environment (production, else the first) comes first. */
  environments: ImportEnvPlan[]
  checklist: string[]
  /** Custom domains and where their DNS points now (the preview only). */
  domains?: ImportDomain[]
}

/** A custom domain in the import preview. The import never changes DNS. */
export interface ImportDomain {
  hostname: string
  service: string
  environment: string
  state: DomainDNSState
  provider?: string
  dnsHost?: string
  /** The connected Cloudflare token can edit its zone: the cutover can switch it. */
  cloudflare: boolean
}

/** GET /projects/{id}/migration: a move from Railway, kept until it is finished (ADR 0025). */
export interface Migration {
  id: UUID
  projectId: UUID
  source: 'railway'
  railwayProjectId: string
  railwayProjectName: string
  /** The Railway token is still kept (dropped when the move is finished). */
  hasToken: boolean
  environments: MigrationEnv[]
  createdAt: ISODate
  finishedAt?: ISODate
}

export interface MigrationEnv {
  railwayId: string
  name: string
  environmentId: UUID
  services: Array<{ railwayId: string; serviceId: UUID; name: string; kind: 'app' | 'database'; engine?: 'postgres' | 'mongo' | 'redis' }>
  copies: MigrationCopy[]
  cutover?: Cutover
}

export interface MigrationCopy {
  serviceId: UUID
  state: 'running' | 'done' | 'failed'
  startedAt: ISODate
  finishedAt?: ISODate
  error?: string
  /** Rows per table (documents per collection, keys) on Railway and here; -1 = not counted. */
  counts: Array<{ name: string; source: number; target: number }>
}

export type CutoverState = 'running' | 'switched' | 'failed' | 'moving-back' | 'moved-back'

export interface Cutover {
  state: CutoverState
  pause: boolean
  startedAt: ISODate
  finishedAt?: ISODate
  steps: Array<{ id: string; title: string; state: 'pending' | 'running' | 'done' | 'failed' | 'skipped'; detail?: string }>
  domains: Array<{ domainId: UUID; hostname: string; mode: 'cloudflare' | 'manual'; proxy: boolean; switched: boolean }>
  stopped: string[]
  error?: string
}

/** GET /projects/{id}/migration/cutover: what the cutover would do. */
export interface CutoverPlan {
  environment: string
  hasToken: boolean
  apps: string[]
  databases: string[]
  domains: Array<{
    domainId: UUID
    hostname: string
    service: string
    state: DomainDNSState
    provider?: string
    mode: 'cloudflare' | 'manual' | 'here'
    plan?: CloudflarePlan
    records?: DNSRecord[]
    proxy: boolean
    note?: string
  }>
  blocker?: string
}

export interface ImportRequest {
  token: string
  projectId: string
  /** Railway environments to import; empty or missing means all of them. */
  environmentIds?: string[]
  /** Deploy every imported service right away (default true). */
  deploy?: boolean
  /** The workspace the project is created in; the user's first when missing. */
  workspaceId?: UUID
  /** Copy Postgres/MongoDB data through a temporary Railway TCP proxy. */
  copyData?: boolean
}

export interface ImportResult {
  project: Project
  environment: Environment
  environments: Environment[]
  plan: ImportPlan
  deployed: string[] | null
  copyingData: string[] | null
}

/** A backup of the control plane's own database (projects, settings, encrypted variables). */
export interface ControlPlaneBackup {
  location: string
  offsiteKey?: string
  offsite: 'none' | 'uploaded' | 'failed' | string
  sizeBytes: number
  sha256: string
  createdAt: ISODate
  error?: string
}

// ---- GitHub App ----------------------------------------------------------------------------

export interface GitHubInstallation {
  id: number
  account: string
  accountType: string
  repositorySelection: 'all' | 'selected' | string
  htmlUrl: string
}

export interface GitHubStatus {
  configured: boolean
  /** Whether GitHub can reach this installation for webhooks (public HTTPS URL). */
  webhooks: boolean
  publicUrl: string
  staticToken?: boolean
  app?: { slug: string; name: string; owner: string; htmlUrl: string }
  installUrl?: string
  installations?: GitHubInstallation[]
  /** Every workspace and the GitHub accounts it may use: logins, "@token", or "*" for all (administrator only). */
  workspaces?: Array<{ id: UUID; name: string; accounts: string[] }>
  error?: string
}

export interface GitHubManifest {
  url: string
  manifest: Record<string, unknown>
  webhooks: boolean
}

/** A ready-made project: a self-hosted app and the database it needs (internal/server/stacks.go). */
export interface Stack {
  key: string
  name: string
  description: string
  /** The icon id its apps keep; the mark is GET /stacks/{key}/icon.svg, drawn as `mark` says. */
  icon: string
  mark: { color?: string; full?: boolean }
  category: string
  website: string
  license: string
  services: Array<{ ref: string; name: string; image?: string; database?: string; version?: string; port?: number; domain?: boolean }>
}

/** A repository in the pickers: GitHub's, or a GitLab, Gitea or Forgejo connection's (ADR 0044). */
export interface GitHubRepo {
  fullName: string
  private: boolean
  defaultBranch: string
  htmlUrl: string
  pushedAt: string
  cloneUrl?: string
  provider?: 'github' | 'gitlab' | 'gitea' | 'forgejo'
  /** The connection's name (or GitHub account) it is listed through. */
  connection?: string
}

/** A GitLab, Gitea or Forgejo the installation reaches with an access token (ADR 0044). */
export interface GitConnection {
  id: UUID
  kind: 'gitlab' | 'gitea'
  flavor?: 'forgejo'
  name: string
  baseUrl: string
  account: string
  createdAt: ISODate
  /** Plain HTTP to a Git server on a private network. */
  insecure: boolean
  /** Why the last webhook could not be made; its repositories are polled instead. */
  hookError?: string
}

/** An environment's S3 bucket of a bucket service (credentials only for members). */
export interface BucketInfo {
  bucket: string
  endpoint: string
  region: string
  urlStyle: string
  createdAt: string
  accessKeyId?: string
  secretAccessKey?: string
  objects?: number
  sizeBytes?: number
  /** The off-site copy (backup target) and the last restore from it. */
  backup?: {
    mirroredAt: string | null
    mirrorError: string
    mirroredObjects: number
    restoreState: '' | 'running' | 'succeeded' | 'failed'
    restoreDetail: string
  }
}

// ---- observability ---------------------------------------------------------------------------

export type ObsMetric = 'cpu' | 'memory' | 'egress' | 'ingress' | 'disk' | 'requests' | 'errors' | 'latency'

/** One metric for every service on one time grid (internal/server/observability.go). */
export interface SeriesResult {
  metric: ObsMetric
  since: ISODate
  step: string
  times: ISODate[]
  series: Array<{ id: UUID; name: string; values: Array<number | null> }>
  warnings: string[]
}

export interface EnvironmentUsage {
  cpu: number
  memoryBytes: number
  diskBytes: number
  egressBytes: number
  requests: number
  errors: number
  running: number
  services: number
}

export interface ObsHTTPLogEntry {
  ts: ISODate
  serviceId: UUID
  service: string
  host: string
  method: string
  path: string
  status: number
  durationMs: number
  bytes: number
  clientIp: string
}

export type BlockKind = ObsMetric | 'usage' | 'logs' | 'http_logs'

/** A tile of an environment's dashboard. */
export interface DashboardBlock {
  id: string
  kind: BlockKind
  title: string
  description?: string
  /** Service ids; empty or missing: every service. */
  services?: UUID[]
  wide?: boolean
  query?: string
  errorsOnly?: boolean
  status?: string
}

// ---- logs (ADR 0020) -------------------------------------------------------------------------

export type LogLevel = 'debug' | 'info' | 'warn' | 'error'

/** One stored line of a service's output. */
export interface LogRecord {
  id: number
  ts: ISODate
  serviceId: UUID
  service: string
  deploymentId: UUID | null
  replica: string
  stream: string
  level: LogLevel
  message: string
  attributes?: Record<string, unknown>
}

export interface LogPage {
  entries: LogRecord[]
  hasMore: boolean
  oldest?: string
  newest?: string
}

export interface LogHistogram {
  step: string
  buckets: Array<{ ts: ISODate; error: number; warn: number; info: number; debug: number }>
}

/** A published Servera release (ADR 0021). */
export interface Release {
  version: string
  url: string
  publishedAt: string
  /** Markdown, from CHANGELOG.md. */
  notes: string
}

/** GET /system/version: the running version and, for instance admins, the newest release. */
/** The upgrader's progress (ADR 0022), read from the server it runs on. */
export interface UpgradeStatus {
  state: 'running' | 'succeeded' | 'rolled-back' | 'failed'
  step: string
  detail: string
  version: string
  from: string
  startedAt: string
  updatedAt: string
  running: boolean
  log: string
}

export interface UpgradeInfo {
  /** The button can upgrade to the newest release; else reason says why not. */
  available: boolean
  reason?: string
  status?: UpgradeStatus
  /** A running upgrade that stopped saying anything. */
  stale: boolean
  runningDeploys: number
  nodes: { name: string; version: string; online: boolean; controlPlane: boolean; canUpgrade: boolean }[]
  nodesRunning: boolean
  nodesCurrent?: string
  nodesDone: { node: string; ok: boolean; detail?: string }[]
}

export interface VersionInfo {
  current: string
  latest?: Release
  updateAvailable: boolean
  checkEnabled: boolean
  checkedAt?: string
  checkError?: string
  command?: string
}

/** A Cloudflare DNS record as Servera reads and writes it. */
export interface CloudflareRecord {
  id?: string
  type: string
  name: string
  content: string
  proxied: boolean
  ttl: number
}

export interface DomainCloudflare {
  zone: string
  zoneId: string
  appliedAt: ISODate
  created: CloudflareRecord[]
  previous: CloudflareRecord[]
}

/** What Set Up with Cloudflare would change, for the owner to confirm. */
export interface CloudflarePlan {
  zone: string
  changes: Array<{ action: 'create' | 'update' | 'delete' | 'keep'; before?: CloudflareRecord; after?: CloudflareRecord }>
  hash: string
  done: boolean
}

export interface CloudflareStatus {
  connected: boolean
  zones: string[]
  error?: string
}

/** GET /setup/checklist: what an owner should set up, each read from the real state. */
export interface SetupChecklist {
  items: Array<{ id: SetupItemId; done: boolean }>
  dismissed: boolean
  /** Databases run and nothing is copied off the server; until set up or dismissed. */
  offsiteNotice: boolean
}
export type SetupItemId = 'two-step' | 'backups' | 'recovery-key' | 'notifications' | 'cloudflare' | 'github' | 'project'

/** The signed-in account's security (ADR 0034). */
export interface AccountSecurity {
  twoStep: boolean
  enabledAt: string | null
  recoveryCodesLeft: number
  sessions: Array<{ id: string; userAgent: string; ip: string; createdAt: string; lastSeenAt: string; current: boolean }>
}

/** A two-step sign-in being set up: the secret, its otpauth URI and the URI as a QR code (SVG). */
export interface TwoStepSetup {
  secret: string
  uri: string
  qr: string
  account: string
}

// ---- database browser (ADR 0026) ----------------------------------------------------------------

export interface DBTable {
  schema: string
  name: string
  kind: 'table' | 'partitioned' | 'view' | 'materialized' | 'foreign'
  /** The planner's row estimate; -1 when the table was never analyzed. */
  estimate: number
  bytes: number
  hasPk: boolean
}

export interface DBColumn {
  name: string
  type: string
  nullable: boolean
  default: string | null
  pk: boolean
  generated: boolean
}

/** A result: column names and rows of text values; null is NULL. */
export interface DBResultSet {
  columns: string[]
  rows: Array<Array<string | null>>
  /** Cells shortened for the page, as [row, column]. */
  cut: Array<[number, number]>
  truncated: boolean
  /** The command tag of a statement without rows ("UPDATE 3"). */
  status?: string
}

export interface DBRowsPage extends Omit<DBResultSet, 'columns'> {
  columns: DBColumn[]
  total: number
  exact: boolean
}

export interface DBFilter {
  c: string
  op: 'eq' | 'neq' | 'contains' | 'gt' | 'lt' | 'null' | 'notnull'
  v?: string
}

export interface DBRowChange {
  op: 'update' | 'delete' | 'insert'
  key?: Record<string, string>
  values?: Record<string, string | null>
}

export interface DBFinding {
  level: 'good' | 'info' | 'warning' | 'critical'
  title: string
  detail?: string
  /** vacuum | enable-statements | cancel:<pid> */
  action?: string
}

export interface PGHealth {
  version: string
  startedAt: string
  database: string
  databaseBytes: number
  maxConnections: number
  connections: { total: number; active: number; idle: number; idleInTransaction: number; waiting: number }
  cache: { hit: number; read: number; commits: number; rollbacks: number; deadlocks: number; tempBytes: number }
  xidAge: number
  preload: string
  statementsInstalled: boolean
  tables: Array<{
    schema: string
    name: string
    rows: number
    dead: number
    bytes: number
    dataBytes: number
    indexBytes: number
    seqScans: number
    idxScans: number
    lastVacuum: string | null
    lastAnalyze: string | null
  }>
  unusedIndexes: Array<{ schema: string; name: string; table: string; bytes: number }>
  longQueries: Array<{ pid: number; seconds: number; state: string; query: string }>
  statements: Array<{ query: string; calls: number; totalMs: number; meanMs: number; rows: number }> | null
  findings: DBFinding[]
}

/** MySQL, MariaDB and MongoDB health: findings, then the numbers they come from. */
export interface EngineHealth {
  engine: 'mysql' | 'mongo'
  version: string
  uptimeSeconds: number
  sizeBytes: number
  connections: { current: number; max: number }
  numbers: Array<{ label: string; value: string; hint?: string }>
  /** The largest tables or collections. */
  objects: Array<{ schema: string; name: string; rows: number; bytes: number; indexBytes: number; hasPk: boolean }>
  long: Array<{ id: string; seconds: number; state: string; query: string }>
  findings: DBFinding[]
}

/** A MongoDB document as relaxed Extended JSON ({"$oid": …}, {"$date": …}). */
export type MongoDocument = Record<string, unknown>

export interface MongoPage {
  /** A document too large for a page is {_id, $serveraTooLarge: its size}; its detail reads it whole. */
  documents: MongoDocument[]
  total: number
  exact: boolean
}

/** A mongosh expression's value; a cursor is read up to 200 documents. */
export interface MongoResult {
  result: unknown
  more: boolean
}

export interface RedisHealth {
  info: Record<string, Record<string, string>>
  slowLog: number
  findings: DBFinding[]
}

export interface DBExtension {
  name: string
  version: string
  installed: string | null
  comment: string | null
  category: string
  /** Loaded when PostgreSQL starts: turning it on takes a deploy. */
  preload: boolean
  /** The service asks for it; Servera creates it after each deploy if missing. */
  declared: boolean
}

/** A Redis value as the browser shows it: text, or what kind of bytes it holds. */
export interface RedisValue {
  text?: string
  kind: 'text' | 'binary' | 'image'
  mime?: string
  base64?: string
  bytes: number
}

export interface RedisKey {
  key: RedisValue
  hex: string
  type: 'string' | 'hash' | 'list' | 'set' | 'zset' | 'stream' | string
  /** Milliseconds; -1 never expires. */
  ttl: number
  size: number
  preview: RedisValue
}

export interface RedisKeys {
  cursor: string
  total: number
  keys: RedisKey[]
}

export interface RedisKeyDetail {
  type: string
  ttl: number
  size: number
  memory: number
  value?: RedisValue
  items?: RedisValue[]
  fields?: Array<[RedisValue, RedisValue]>
  entries?: Array<{ id: string; fields: Array<[RedisValue, RedisValue]> }>
  partial: boolean
}

/** A rebuild of a Postgres database onto another image, major or collation (ADR 0027). */
export interface DBRebuild {
  id: UUID
  status: 'running' | 'failed' | 'switched' | 'rolled-back' | 'finished'
  step: '' | 'checking' | 'read-only' | 'copying' | 'verifying' | 'switching' | 'rolling-back'
  detail: string
  doc: {
    fromImage: string
    toImage: string
    fromMajor: string
    toMajor: string
    fromVersion: string
    fromCollation: string
    toCollation: string
    sizeBytes: number
    tables: number
    rows: number
  }
  createdAt: string
  updatedAt: string
  switchedAt: string | null
  finishedAt: string | null
}

/** What a running Postgres is, and what it can be rebuilt to. */
export interface PGVersionInfo {
  major: string
  version: string
  image: string
  serveraImage: boolean
  collation: string
  codePoint: boolean
  keepLocale: string
  sizeBytes: number
  freeBytes: number
  needBytes: number
  targets: string[]
  updateImage: string
  rebuild: DBRebuild | null
  support?: Support
}

export interface RedisVersionInfo {
  server: 'valkey' | 'redis'
  version: string
  image: string
  /** Loaded modules, as MODULE LIST names them (json, search, bf, ldap). */
  modules: string[]
  /** Valkey's bundle to move to, else "". */
  updateImage: string
  support?: Support
}

export interface MySQLVersionInfo {
  flavor: 'mysql' | 'mariadb'
  version: string
  image: string
  /** LTS releases it can be upgraded to in place, newest first. */
  upgrades: string[]
  support?: Support
}

/** How long a running release is supported, from the version catalog (ADR 0029). */
export interface Support {
  cycle: string
  /** Last day of support, YYYY-MM-DD; absent when none is announced. */
  eol?: string
  state: 'supported' | 'ending' | 'ended' | 'unknown'
  latest?: string
}

/** A newer image for the tag a service runs (ADR 0029). */
export interface ImageUpdate {
  serviceId: UUID
  environmentId: UUID
  image: string
  currentDigest: string
  latestDigest: string
  currentVersion: string
  latestVersion: string
  foundAt: string
}

export interface DBActionResult {
  pendingDeploy: boolean
  message: string
}

// ---- high availability (ADR 0032) ----------------------------------------------------------------

/** GET /services/{id}/standby: a Postgres database's standby and how it follows. */
export interface StandbyStatus {
  standby?: Service
  node?: string
  state: 'none' | 'copying' | 'streaming' | 'catching-up' | 'disconnected' | 'needs-copy' | string
  sync?: 'sync' | 'async'
  lagBytes: number
  lagSeconds: number
  primaryNode?: string
  canAdd: boolean
  reason?: string
  primaryLost: boolean
  /** Data volumes failovers left on lost servers, kept until removed by hand. */
  previous: Array<{ name: string; node: string; docker: string }>
  /** Automatic takeover (ADR 0033). */
  takeover?: TakeoverView | null
}

export interface TakeoverVoter {
  nodeId: UUID
  name: string
  online: boolean
  /** Its agent serves its voter. */
  voting: boolean
  reason?: string
}

export interface TakeoverView {
  automatic: boolean
  /** It can be turned on now; reason says why not. */
  available: boolean
  reason?: string
  /** What the register said when last read: sync (the standby may take over) or alone. */
  mode?: 'sync' | 'alone' | string
  epoch?: number
  primary?: string
  readAt?: string
  /** Read in the last 15 seconds; otherwise mode is the last known, not the current one. */
  fresh: boolean
  voters: TakeoverVoter[]
  /** Servers that stopped this database because they were cut off or replaced. */
  fenced?: string[]
}

// ---- Docker Compose import (ADR 0038) ----

export type ComposePublic = '' | 'domain' | 'tcp'

export interface ComposeService {
  name: string
  slug: string
  image: string
  build?: { context: string; dockerfile?: string }
  /** The database template a managed database would use, and its version. */
  database?: string
  version?: string
  managed: boolean
  port?: number
  published?: number[]
  public: ComposePublic
  volumes?: Array<{ path: string; source?: string; bind?: boolean }>
  variables: Record<string, string>
  rewrites?: Array<{ variable: string; from: string; to: string; why: string }>
  entrypoint?: string[]
  command?: string[]
  startCommand?: string
  healthcheckPath?: string
  replicas?: number
  cpus?: number
  memoryMB?: number
  restart?: string
  drainSeconds?: number
  uses?: string[]
  notCarried?: Array<{ what: string; why: string }>
}

export interface ComposeVariable {
  name: string
  default?: string
  required: boolean
  secret?: boolean
  usedBy: string[]
}

export interface ComposePlan {
  services: ComposeService[]
  variables: ComposeVariable[]
  skipped?: Array<{ name: string; reason: string }>
  notes?: string[]
}

export interface ComposeChoice {
  managed?: boolean
  public?: ComposePublic
}

export interface ComposeRequest {
  content?: string
  url?: string
  values?: Record<string, string>
  choices?: Record<string, ComposeChoice>
  projectId?: UUID
}

export interface ComposePreview {
  content: string
  plan: ComposePlan
  /** Where each service's card goes, by Compose name. */
  positions: Record<string, [number, number]>
}
