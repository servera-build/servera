// JSON shapes for the Servera control plane (/api/v1). The OpenAPI document supplies the
// generated types for JSON routes. Streams have their own wire types.
import type { components } from './openapi.gen'

type Schemas = components['schemas']

export type UUID = string
export type ISODate = string

export type User = Schemas['User']
export type Device = Schemas['Device']
export type Deleted = Schemas['Deleted']
export type Workspace = Schemas['Workspace']

export type Role = Member['role']

/** A member of a workspace (ADR 0043). */
export type Member = Schemas['Member']

/** A pending invitation to a workspace. */
export type Invite = Schemas['Invite']

/** A workspace's credentials for a private registry; never the token (ADR 0050). */
export type RegistryCredential = Schemas['RegistryCredential']

/** One recorded change, with the names of what it touched (ADR 0054). */
export type AuditEntry = Schemas['AuditEntry']
export type AuditActor = Schemas['AuditActor']

/** One run of a cron service (ADR 0055). */
export type CronRun = Schemas['CronRun']

/** What the invitation page shows before anyone signs in. */
export type Invitation = Schemas['Invitation']

export type Me = Schemas['MeResponse']
export type MyInvitation = Schemas['MyInvitation']
export type FunctionRuntime = Schemas['FunctionRuntime']
export type FunctionCode = Schemas['FunctionCode']
export type CodeFile = Schemas['File']
export type FunctionAnswer = Schemas['FunctionAnswer']
export type FunctionCall = Schemas['Invocation']

export type Project = Schemas['Project']

export type ProjectListItem = Schemas['ProjectListItem']

export type EnvironmentSummary = Schemas['EnvironmentSummary']

export type Environment = Schemas['Environment']

/** A project's pull request previews: its settings and the open pull requests it sees. */
export type PreviewSettings = Schemas['PreviewSettings']

export type PullRequestPreview = Schemas['Preview']

export type ProjectPreviews = Schemas['PreviewsOut']
export type PreviewDatabase = Schemas['PreviewDatabase']
export type SeedState = Schemas['SeedState']

export type ProjectDetail = Schemas['ProjectDetail']

export type Service = Schemas['Service']
export type DatabaseEngine = Schemas['DatabaseSupport']['engine']

// ---- service config (model.ServiceConfig) ----

export type SourceConfig = Schemas['SourceConfig']
/** When an image update is applied by itself (ADR 0053). */
export type UpdateWindow = Schemas['UpdateWindow']
export type BuildConfig = Schemas['BuildConfig']
export type Resources = Schemas['Resources']
export type DeployConfig = Schemas['DeployConfig']
export type Builder = Exclude<NonNullable<BuildConfig['builder']>, ''>
export type RestartPolicy = Exclude<NonNullable<DeployConfig['restartPolicy']>, ''>
export type NetworkingConfig = Schemas['NetworkingConfig']
export type BackupConfig = Schemas['BackupConfig']
export type ServiceConfig = Schemas['ServiceConfig']
export type PoolingConfig = Schemas['PoolingConfig']
export type SignInProvider = Schemas['SignInProvider']
export type SaveSignInProviderRequest = Schemas['SaveSignInProviderRequest']
export type GroupMapping = Schemas['GroupMapping']

// ---- deployments ----

export type DeploymentStatus = Schemas['DeploymentStatus']
export type Deployment = Schemas['Deployment']

export type WorkloadStatus = Schemas['WorkloadStatus']
export type DeploymentDetail = Schemas['DeploymentDetail']

// ---- variables, volumes, domains, backups ----

export type References = Schemas['ReferencesResponse']
export type ReferenceScope = Schemas['ReferenceScope']

export type Variable = Schemas['Variable']

export type ServiceVariables = Schemas['ServiceVariables']

export type SharedVariables = Schemas['SharedVariables']

/** One difference between a deployment's variables and the current ones; never a value. */
export type VariableChange = Schemas['VariableChange']

/** What a service changed since its deployment (internal/server/changes.go). */
export type ServiceChanges = Schemas['ServiceChanges']

/** Every service of an environment with changes waiting for a deploy. */
export type EnvironmentChanges = Schemas['EnvironmentChanges']

/** Changes deployed together, with their note (ADR 0056). */
export type ChangeSet = Schemas['ChangeSet']

/** Something that happened in an environment: a change set, or a deployment that belongs to none. */
export type ActivityEntry = Schemas['ActivityEntry']

/** What differs between two environments, service by service (ADR 0057). */
export type EnvComparison = Schemas['EnvComparison']

export type EnvSyncRequest = Schemas['EnvSyncRequest']

export type VariablesPatch = Schemas['PatchVariablesRequest']

export type Volume = Schemas['Volume']

export type HTTPMetrics = Schemas['HTTPMetrics']

export type HTTPLogEntry = Schemas['HTTPLogEntry']

export type Webhook = Schemas['Webhook']

/** An event a webhook can send (internal/server/alerts.go, eventCatalog). */
export type WebhookEventInfo = Schemas['EventInfo']

export type WebhookInput = Schemas['UpdateWebhookRequest']

export type WebhookDelivery = Schemas['WebhookDelivery']

export type Monitor = Schemas['Monitor']

export type MonitorList = Schemas['ListMonitorsResponse']

export type PasswordRotation = Schemas['PasswordRotation']

export type APIToken = Schemas['APIToken']

export type RestoreDrill = Schemas['RestoreDrill']
/** What a copy from another database counted on both sides. */
export type ImportDBResult = Schemas['ImportDBResult']

export type NotificationChannel = Schemas['NotificationChannel']

export type ChannelProblem = Schemas['ChannelProblem']

export type TelegramChat = Schemas['TelegramChat']
/** Who a bot is and which chats it can write to. */
export type TelegramLookup = Schemas['TelegramLookup']

export type NotificationSettings = Schemas['NotificationSettings']

export type TCPProxy = Schemas['TCPProxy']

export type Domain = Schemas['Domain']

export type DomainDNSState = DomainDNS['state']

export type DomainDNS = Schemas['DomainDNS']

export type Backup = Schemas['Backup']

/** Response of POST /services/{id}/backups and /base-backups without ?wait=true. */
export type BackupAccepted = Schemas['PendingResponse']

export type RecoveryInfo = Schemas['RecoveryInfo']

/** Tables whose rows disappeared from a database, the copy they are open in, and their way back (ADR 0107). */
export type DataLoss = Schemas['DataLoss']
export type BackPlan = Schemas['BackPlan']

// ---- off-site backup target (internal/offsite/offsite.go) ----

/** Placeholder the API returns for stored secrets; sending it back keeps the stored value. */
export const REDACTED = '********'

export type BackupTarget = Schemas['BackupTarget']

export type BackupTargetState = Schemas['BackupTargetState']

/** Whether copies reach the storage elsewhere, and when the recovery kit was saved. */
export type BackupOverview = Schemas['BackupOverview']

/** One thing that holds data, and what is kept of it (GET /settings/backups/coverage). */
export type BackedUp = Schemas['BackedUp']

/** An SFTP server's host key, read by the server for pinning. */
export type SFTPHostKey = Schemas['SftpHostKey']

export type RecoveryKey = Schemas['RecoveryKey']

// ---- canvas ----

export type CanvasService = Schemas['CanvasService']
/** How a service is, as the server says it (ADR 0101). */
export type ServiceState = Schemas['ServiceState']
/** The one list of what needs a person, and the facts behind "All fine". */
export type NeedsList = Schemas['NeedsList']
export type Need = Schemas['Need']
export type NeedFact = Schemas['NeedFact']

/** Something about a service that needs a person, and where in the inspector it is fixed. */
export type Attention = Schemas['Attention']

/** A service using another through its variables (internal/server/connections.go). */
export type Connection = Schemas['Connection']

export type Canvas = Schemas['Canvas']

// ---- nodes & templates ----

export type StorageHealth = Schemas['StorageHealth']

export type MetricPoint = Schemas['MetricPoint']

export type MetricSeries = Schemas['MetricSeries']

export type ClusterNode = Schemas['ClusterNode']

export type NodeSummary = Schemas['NodeSummary']

/** GET /nodes/{id}/services: what runs on one server and the volumes kept on it. */
export type NodeContents = Schemas['NodeContents']

export type NodeEmptying = Schemas['NodeEmptying']

/** GET /nodes/{id}/names: the DNS records that lead to a server Servera does not run on. */
export type NodeNames = Schemas['NodeNames']
export type NodeName = Schemas['NodeName']

/** GET /system/home: where Servera itself runs, and how its move goes. */
export type HomeInfo = Schemas['HomeInfo']

export type HomeMove = Schemas['HomeMove']

export type NodeService = Schemas['NodeService']

export type NodeVolume = Schemas['NodeVolume']

/** Response of creating a node or issuing a new join token. The token is shown once. */
export type NodeJoin = Schemas['NodeJoin']

export type DrainResult = Schemas['DrainNodeResponse']

export type MoveResult = Schemas['MoveServiceResponse']

export type Template = Schemas['Template']

// ---- log streams ----

export interface DeploymentLogLine {
  seq: number
  ts: ISODate
  stream: 'build' | 'deploy' | string
  /** What the line says about itself. */
  level?: 'debug' | 'info' | 'warn' | 'error'
  line: string
}

// ---- request bodies ----

export type CreateServiceInput = Schemas['CreateServiceRequest']

// ---- Import from Railway and Dokploy (internal/server/importer.go, dokploy.go) ----

export type RailwayProject = Schemas['RailwayProject']

export type ImportServicePlan = Schemas['ImportServicePlan']

export type ImportPlan = Schemas['ImportPlan']

/** A custom domain in the import preview. The import never changes DNS. */
export type ImportDomain = Schemas['ImportDomain']

/** GET /projects/{id}/migration: a move from Railway or Dokploy, kept until it is finished (ADR 0025, 0121). */
export type Migration = Schemas['Migration']

export type MigrationEnv = Schemas['MigrationEnv']

export type MigrationCopy = Schemas['MigrationCopy']

export type Cutover = Schemas['Cutover']

/** GET /projects/{id}/migration/cutover: what the cutover would do. */
export type CutoverPlan = Schemas['CutoverPlan']

export type ImportRequest = Schemas['ImportRequest']

export type ImportResult = Schemas['ImportResult']

/** A backup of the control plane's own database (projects, settings, encrypted variables). */
export type ControlPlaneBackup = Schemas['ControlPlaneBackup']

// ---- GitHub App ----------------------------------------------------------------------------

export type GitHubStatus = Schemas['GithubStatusResponse']

export type GitHubManifest = Schemas['GithubManifestResponse']

/** A ready-made project: a self-hosted app and the database it needs (internal/server/stacks.go). */
export type Stack = Schemas['Stack'] & {
  /** A project of this workspace saved as a template (ADR 0124), listed among the others. */
  saved?: ProjectTemplate
}

export type ProjectTemplate = Schemas['ProjectTemplate']
export type TemplateDraft = Schemas['TemplateDraft']
export type TemplateDraftValue = Schemas['TemplateDraftValue']

/** A repository in the pickers: GitHub's, or a GitLab, Gitea or Forgejo connection's (ADR 0044). */
export type GitHubRepo = Schemas['GitRepo']

/** A GitLab, Gitea or Forgejo the installation reaches with an access token (ADR 0044). */
export type GitConnection = Schemas['GitConnection']

/** An environment's S3 bucket of a bucket service (credentials only for members). */
export type BucketInfo = Schemas['BucketInfo']

// ---- observability ---------------------------------------------------------------------------

export type ObsMetric = Schemas['ObservabilityMetric']

/** One metric for every service on one time grid (internal/server/observability.go). */
export type SeriesResult = Schemas['SeriesResult']

export type EnvironmentUsage = Schemas['Usage']

export type BlockKind = Schemas['BlockKind']

/** A tile of an environment's dashboard. */
export type DashboardBlock = Schemas['Block']

// ---- logs (ADR 0020) -------------------------------------------------------------------------

/** One stored line of a service's output. */
export type LogRecord = Schemas['LogRecord']

export type LogPage = Schemas['LogPage']

export type LogHistogram = Schemas['LogHistogramResponse']

/** A published Servera release (ADR 0021). */
export type Release = Schemas['Release']

export type UpgradeInfo = Schemas['UpgradeInfo']

/** An upgrade from the click until every server runs the new version (ADR 0070). */
export type UpgradePlan = Schemas['UpgradePlan']

/** A server and the version its agent runs. */
export type UpgradeNode = Schemas['UpgradeNode']

/** GET /system/version: the running version and, for instance admins, the newest release. */
export type VersionInfo = Schemas['VersionInfo']

/** A Cloudflare DNS record as Servera reads and writes it. */
export type CloudflareRecord = Schemas['CfRecord']

/** What Set Up with Cloudflare would change, for the owner to confirm. */
export type CloudflarePlan = Schemas['CloudflarePlan']

export type CloudflareStatus = Schemas['CloudflareStatus']

export type CloudflareZoneDomain = Schemas['CfZoneDomain']

/** The signed-in account's security (ADR 0034). */
export type AccountSecurity = Schemas['AccountSecurity']
export type AccountPasskeys = Schemas['AccountPasskeys']
export type Passkey = Schemas['Passkey']

/** A two-step sign-in being set up: the secret, its otpauth URI and the URI as a QR code (SVG). */
export type TwoStepSetup = Schemas['TwoStepSetup']

// ---- database browser (ADR 0026) ----------------------------------------------------------------

export type DBTable = Schemas['PgTable']

export type DBColumn = Schemas['PgColumn']

/** A result: column names and rows of text values; null is NULL. */
export type DBResultSet = Schemas['ResultSet']

export type DBRowsPage = Schemas['RowsPage']

/** One filter in the JSON string sent in the database rows query. */
export interface DBFilter {
  c: string
  op: 'eq' | 'neq' | 'contains' | 'gt' | 'lt' | 'null' | 'notnull'
  v?: string
}

export type DBRowChange = Schemas['RowChange']

/** What a row holds that somebody changed since it was read. */
export type DBChangedRow = Schemas['ChangedRow']

export type DBFinding = Schemas['Finding']

export type PGHealth = Schemas['PGHealth']

/** MySQL, MariaDB and MongoDB health: findings, then the numbers they come from. */
export type EngineHealth = Schemas['EngineHealth']

/** A MongoDB document as relaxed Extended JSON ({"$oid": …}, {"$date": …}). */
export type MongoDocument = Schemas['MongoDocumentResponse']

export type MongoPage = Schemas['MongoPage']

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

export type MongoVersionInfo = Schemas['MongoVersionInfo']

/** What a running database is and can move to, by its engine. */
export type DBVersionInfo = Schemas['DbVersionResponse']

/** How long a running release is supported, from the version catalog (ADR 0029). */
export type Support = Schemas['Support']

/** A newer image for the tag a service runs (ADR 0029). */
export type ImageUpdate = Schemas['ImageUpdate']

export type DBActionResult = Schemas['DbActionResponse']

// ---- high availability (ADR 0032) ----------------------------------------------------------------

/** GET /services/{id}/standby: a Postgres database's standby and how it follows. */
export type StandbyStatus = Schemas['StandbyStatus']

export type TakeoverView = Schemas['TakeoverView']

// ---- Docker Compose import (ADR 0038) ----

export type ComposePublic = NonNullable<ComposeChoice['public']>

export type ComposeService = Schemas['ComposeService']

export type ComposeVariable = Schemas['ComposeVariable']

export type ComposeRequest = Schemas['ComposeRequest']
export type ComposePlan = Schemas['ComposePlan']

export type ComposeChoice = Schemas['ComposeChoice']

export type ComposePreview = Schemas['ComposePreview']

// The installation's domains (ADR 0095).
export type DomainsState = Schemas['DomainsState']
export type PublishState = Schemas['PublishState']
export type DomainCheck = Schemas['DomainCheckResponse']
export type DomainTodo = Schemas['DomainTodo']
