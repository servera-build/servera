// JSON shapes returned by the Servera control plane (/api/v1). Those of the routes the OpenAPI
// document describes are generated from it (openapi.gen.ts); the others are kept in sync by hand
// with internal/server/store.go, internal/model/config.go and internal/protocol/protocol.go.
import type { components } from './openapi.gen'

type Schemas = components['schemas']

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
    /** A repository source's address, for its provider's mark. */
    repo?: string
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

export type Service = Schemas['Service']

// ---- service config (model.ServiceConfig) ----

export type SourceConfig = Schemas['SourceConfig']
export type BuildConfig = Schemas['BuildConfig']
export type Resources = Schemas['Resources']
export type DeployConfig = Schemas['DeployConfig']
export type SourceType = Exclude<SourceConfig['type'], ''>
export type Builder = Exclude<NonNullable<BuildConfig['builder']>, ''>
export type RestartPolicy = Exclude<NonNullable<DeployConfig['restartPolicy']>, ''>
export type NetworkingConfig = Schemas['NetworkingConfig']
export type BackupConfig = Schemas['BackupConfig']
export type DatabaseConfig = Schemas['DatabaseConfig']
export type ServiceConfig = Schemas['ServiceConfig']

// ---- deployments ----

export type DeploymentStatus = Schemas['DeploymentStatus']
export type DeploymentSource = Schemas['DeploymentSource']
export type Deployment = Schemas['Deployment']

export type WorkloadStatus = Schemas['WorkloadStatus']
export type DeploymentDetail = Schemas['DeploymentDetail']

// ---- variables, volumes, domains, backups ----

export type Variable = Schemas['Variable']

export type ServiceVariables = Schemas['ServiceVariables']

export interface SharedVariables {
  variables: Variable[]
}

/** One difference between a deployment's variables and the current ones; never a value. */
export type VariableChange = Schemas['VariableChange']

/** What a service changed since its deployment (internal/server/changes.go). */
export type ServiceChanges = Schemas['ServiceChanges']

export type VariablesPatch = Schemas['PatchVariablesRequest']

export type Volume = Schemas['Volume']

export type HTTPMetricPoint = Schemas['HTTPMetricPoint']

export type HTTPMetrics = Schemas['HTTPMetrics']

export type HTTPLogEntry = Schemas['HTTPLogEntry']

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

export type Monitor = Schemas['Monitor']

export type PasswordRotation = Schemas['PasswordRotation']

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

export type RestoreDrill = Schemas['RestoreDrill']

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

export type TCPProxy = Schemas['TCPProxy']

export type Domain = Schemas['Domain']

export type DomainDNSState = DomainDNS['state']

export type DomainDNS = Schemas['DomainDNS']

export type DNSRecord = Schemas['DNSRecord']

export type BackupKind = Backup['kind']
export type OffsiteStatus = Backup['offsiteStatus']

export type Backup = Schemas['Backup']

/** Response of POST /services/{id}/backups and /base-backups without ?wait=true. */
export type BackupAccepted = Schemas['PendingResponse']

export type WALShipping = Schemas['WALStatus']

export type RecoveryInfo = Schemas['RecoveryInfo']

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

export type MetricPoint = Schemas['MetricPoint']

export type MetricSeries = Schemas['MetricSeries']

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

export type MoveResult = Schemas['MoveServiceResponse']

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
export type BucketInfo = Schemas['BucketInfo']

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
export type CloudflareRecord = Schemas['CfRecord']

export type DomainCloudflare = Schemas['DomainCloudflare']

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

export type DBTable = Schemas['PgTable']

export type DBColumn = Schemas['PgColumn']

/** A result: column names and rows of text values; null is NULL. */
export type DBResultSet = Schemas['ResultSet']

export type DBRowsPage = Schemas['RowsPage']

export interface DBFilter {
  c: string
  op: 'eq' | 'neq' | 'contains' | 'gt' | 'lt' | 'null' | 'notnull'
  v?: string
}

export type DBRowChange = Schemas['RowChange']

export type DBFinding = Schemas['Finding']

export type PGHealth = Schemas['PGHealth']

/** MySQL, MariaDB and MongoDB health: findings, then the numbers they come from. */
export type EngineHealth = Schemas['EngineHealth']

/** A MongoDB document as relaxed Extended JSON ({"$oid": …}, {"$date": …}). */
export type MongoDocument = Schemas['MongoDocumentResponse']

export type MongoPage = Schemas['MongoPage']

/** A mongosh expression's value; a cursor is read up to 200 documents. */
export type MongoResult = Schemas['MongoResult']

export type RedisHealth = Schemas['RedisHealth']

export type DBExtension = Schemas['PgExtension']

/** A Redis value as the browser shows it: text, or what kind of bytes it holds. */
export type RedisValue = Schemas['RedisValue']

export type RedisKey = Schemas['RedisKey']

export type RedisKeys = Schemas['RedisKeys']

export type RedisKeyDetail = Schemas['RedisKeyDetail']

/** A rebuild of a Postgres database onto another image, major or collation (ADR 0027). */
export type DBRebuild = Schemas['Rebuild']

/** What a running Postgres is, and what it can be rebuilt to. */
export type PGVersionInfo = Schemas['PGVersionInfo']

export type RedisVersionInfo = Schemas['RedisVersionInfo']

export type MySQLVersionInfo = Schemas['MySQLVersionInfo']

/** How long a running release is supported, from the version catalog (ADR 0029). */
export type Support = Schemas['Support']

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

export type DBActionResult = Schemas['DbActionResponse']

// ---- high availability (ADR 0032) ----------------------------------------------------------------

/** GET /services/{id}/standby: a Postgres database's standby and how it follows. */
export type StandbyStatus = Schemas['StandbyStatus']

export type TakeoverVoter = Schemas['TakeoverVoter']

export type TakeoverView = Schemas['TakeoverView']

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
