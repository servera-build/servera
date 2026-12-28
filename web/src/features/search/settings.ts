// Every place and setting by its name, and by what else people call it. A name is written as it stands
// where it leads; the test holds the panes against the ones there are (lib/places.ts).
import { settingLabel } from '@/lib/changes'
import type { ProjectGroup, ProjectPane, ServiceTab, SettingsPane } from '@/lib/places'
import type { Role } from '@/lib/types'

/** Something found by its name or by one of the other words for it. */
export interface Entry {
  name: string
  words: string
  /** What it is as good as called. */
  is?: string
  /** Who has it: an admin of the workspace, its owner, whoever has a second step, whoever has passkeys or can add one. Everyone, without it. */
  needs?: 'admin' | 'owner' | 'two-step' | 'passkeys'
}

// ---- the installation -----------------------------------------------------------------------------

/** What a person may open: the installation's panes are its administrator's (ADR 0042). */
export interface Rights {
  admin: boolean
  /** In the workspace that is open. */
  role?: Role
  /** The person signs in with a second step. */
  twoStep?: boolean
  /** Passkeys work at this address. */
  passkeys?: boolean
}

/** Whether what an entry leads to is there for this person. */
export function mayDo({ needs }: Entry, { role, twoStep, passkeys }: Pick<Rights, 'role' | 'twoStep' | 'passkeys'>): boolean {
  if (needs === 'owner') return role === 'owner'
  if (needs === 'admin') return role === 'owner' || role === 'admin'
  if (needs === 'passkeys') return !!passkeys
  return needs !== 'two-step' || !!twoStep
}

export function mayOpen(pane: SettingsPane, { admin, role }: Rights): boolean {
  switch (pane) {
    case 'you':
    case 'agents':
      return true
    case 'people':
      return !!role
    case 'sources':
      return admin || (!!role && role !== 'viewer')
    case 'activity':
      return role === 'owner' || role === 'admin'
    default:
      return admin
  }
}

const e = (name: string, words: string, more: Omit<Entry, 'name' | 'words'> = {}): Entry => ({ name, words, ...more })

/** A pane of Settings: the pane itself, then what is set in it. */
export const INSTALLATION: Partial<Record<SettingsPane, [Entry, ...Entry[]]>> = {
  you: [
    e('You', 'account profile me'),
    e('Name and picture', 'display name rename avatar photo image'),
    e('Email', 'mail address'),
    e('Password', 'change password reset password'),
    e('Two-step sign-in', '2fa two factor mfa totp authenticator otp security'),
    e('Passkeys', 'passkey webauthn fido fingerprint face touch id hello security key passwordless', { needs: 'passkeys' }),
    e('Recovery codes', 'two step backup codes', { needs: 'two-step' }),
    e('Where you are signed in', 'sessions browsers devices sign out everywhere'),
    e('Connect iPhone or Mac', 'apps ios ipad mobile phone pair qr'),
  ],
  agents: [e('Agents and Tokens', 'ai mcp claude cursor codex copilot gemini windsurf api key access token personal token cli ci script')],
  notifications: [
    e('Notifications', 'alerts channel slack discord telegram email webhook notify'),
    e('Email server', 'smtp mail sender'),
  ],
  backups: [
    e('Backups', 'restore disaster recovery'),
    e('Copies elsewhere', 'off site offsite copy destination s3 sftp r2 b2 minio object storage encrypted'),
    e('Recovery kit', 'recovery key encryption disaster'),
    e('Servera’s own backup', 'control plane database'),
  ],
  domains: [
    e('Domains', 'domain dns address hostname https certificate tls ssl'),
    e('Dashboard', 'dashboard address panel domain url own domain'),
    e('New services', 'addresses of new services base domain wildcard generated domain apps'),
    e('Cloudflare', 'dns tunnel proxy'),
  ],
  sources: [
    e('Sources', 'git repositories images'),
    e('GitHub', 'github app organization repositories'),
    e('Git servers', 'gitlab gitea forgejo bitbucket'),
    e('Container registries', 'docker hub ghcr registry private images credentials'),
  ],
  extensions: [e('Extensions', 'add-ons addons plugins integrations marketplace'), e('Install from an Address…', 'add install extension plugin github')],
  people: [
    e('People', 'users workspace', { is: 'team' }),
    e('Members', 'team users roles owner admin viewer remove leave'),
    e('Invite People', 'invitations add member', { needs: 'admin' }),
    e('Workspace', 'name and picture rename logo icon', { needs: 'admin' }),
    e('Delete Workspace…', 'remove workspace', { needs: 'owner' }),
  ],
  administrators: [e('Administrators', 'admins superuser root installation servers'), e('Add Administrator…', 'make admin promote')],
  'sign-in': [
    e('Sign-In', 'login authentication security'),
    e('Add Provider', 'identity providers sso single sign on oidc saml openid google okta entra azure microsoft keycloak'),
    e('Passwords', 'disable passwords sso only'),
    e('SCIM', 'provisioning directory sync groups'),
  ],
  activity: [e('Activity Log', 'audit log history')],
  updates: [e('Updates', 'upgrade version release notes changelog about'), e('Update automatically', 'auto update automatic upgrades window')],
}

// ---- a project ------------------------------------------------------------------------------------

export const PROJECT_PLACES = {
  map: e('Services', 'map canvas'),
  logs: e('Logs', 'output errors stdout'),
  health: e('Health', 'metrics observability monitoring usage cpu memory requests traffic latency errors'),
  settings: e('Settings', 'project preferences configuration'),
}

/** What is set in a project's panes, and in which group of its pane. */
export const PROJECT: Record<ProjectPane, Array<Entry & { at?: ProjectGroup }>> = {
  general: [
    e('Project name', 'rename project', { is: 'name', needs: 'admin' }),
    e('Project icon', 'logo picture image', { needs: 'admin' }),
    e('Move to workspace', 'transfer project', { needs: 'admin' }),
    { ...e('Environments', 'staging production rename delete environment'), at: 'environments' },
    { ...e('Pull request previews', 'pr preview environments branches'), at: 'environments' },
    { ...e('Build logs on GitHub', 'checks pull request public details'), at: 'environments' },
    { ...e('Tokens', 'project access api ci'), at: 'tokens' },
    { ...e('Webhooks', 'events callback http slack discord notify'), at: 'webhooks' },
    e('Delete Project…', 'remove project danger', { is: 'delete', needs: 'admin' }),
  ],
  variables: [e('Shared Variables', 'env environment variables secrets config')],
}

// ---- a service ------------------------------------------------------------------------------------

/** What a service is, as far as its places and settings go. */
export interface Kind {
  kind: string
  template: string
  /** repo, image, code, or nothing yet. */
  source: string
  standby?: boolean
  /** It runs on a schedule. */
  cron?: boolean
  /** A function that keeps running, asked or not. */
  worker?: boolean
  /** A function that only runs while it is asked. */
  serverless?: boolean
  /** It has a volume, so its versions follow one another instead of overlapping. */
  volume?: boolean
  /** There is a build server, or it is set to use one. */
  buildServer?: boolean
}

const app = (s: Kind) => s.kind !== 'database' && s.kind !== 'bucket'
const running = (s: Kind) => s.kind !== 'bucket'
const from = (source: string) => (s: Kind) => app(s) && s.source === source
const engine = (...of: string[]) => (s: Kind) => s.kind === 'database' && !s.standby && of.includes(s.template)
const database = (s: Kind) => s.kind === 'database' && !s.standby
const bucket = (s: Kind) => s.kind === 'bucket'
/** A function starts its code itself, and a request has none. */
const started = (s: Kind) => app(s) && s.source !== 'code' && s.source !== 'http'
const lasting = (s: Kind) => !s.cron && !s.serverless

export interface ServiceSetting extends Entry {
  /** The part of its settings it is in (?section=), and its own row there (?target=). */
  section: string
  target?: string
  fits: (s: Kind) => boolean
}

const s = (section: string, name: string, words: string, fits: ServiceSetting['fits'], target?: string): ServiceSetting => ({ section, name, words, fits, target })
/** One that a change names too: its row has its path, and its name is the one it has everywhere. */
const set = (path: string, words: string, fits: ServiceSetting['fits'], section = path.split('.')[0]) => s(section, settingLabel(path), words, fits, path)
/** How it is built stands in one row, whichever part of it is meant. */
const build = (path: string, words: string) => s('source', settingLabel(path), words, from('repo'), 'build.builder')

export const SERVICE: ServiceSetting[] = [
  s('general', 'Name', 'rename service', () => true, 'name'),
  s('general', 'Icon', 'logo picture image', app, 'icon'),
  s('general', 'Browser access (CORS)', 'cross origin upload signed links', bucket),
  s('general', 'Keys', 'access key secret credentials reset rotate s3', bucket),
  set('source.repo', 'source git github gitlab repo code connect disconnect', from('repo')),
  set('source.image', 'source docker container tag digest registry private', from('image')),
  set('source.image', 'docker container tag digest', database, 'database'),
  s('source', 'Source', 'repository image connect', from(''), 'source'),
  set('source.branch', 'git', from('repo')),
  set('source.autoDeploy', 'auto deploy automatic deploys git', from('repo')),
  set('source.waitForCI', 'wait for ci checks github actions tests', from('repo')),
  set('source.rootDir', 'monorepo folder path subdirectory', from('repo')),
  set('source.watchPaths', 'monorepo ignore glob patterns trigger', from('repo')),
  build('build.builder', 'dockerfile railpack nixpacks buildpack static site'),
  build('build.dockerfilePath', 'docker build file'),
  build('build.buildCommand', 'npm run build compile'),
  set('build.buildServer', 'builder build node remote builds elsewhere', (k) => from('repo')(k) && !!k.buildServer, 'source'),
  build('build.staticDir', 'static site public dist spa single page app index directory to serve'),
  s('source', 'Runtime', 'bun node python deno go php version', from('code'), 'source.runtimeVersion'),
  s('source', 'Runs', 'on request schedule worker mode', from('code'), 'source.mode'),
  set('source.request.url', 'http request address call ping webhook endpoint', from('http')),
  set('source.request.method', 'http request get post put patch delete', from('http')),
  set('source.request.headers', 'http request authorization token', from('http')),
  set('source.request.body', 'http request payload data json', from('http')),
  set('source.request.retries', 'http request try again attempts', from('http')),
  set('source.request.timeoutSeconds', 'http request seconds', from('http')),
  s('source', 'Update automatically', 'auto update newest image maintenance window patch', from('image'), 'source.autoUpdate'),
  s('database', 'Update automatically', 'auto update newest image maintenance window patch', database, 'source.autoUpdate'),
  s('networking', 'Domains', 'public network custom domain address url hostname https tls ssl certificate dns protect team only rate limit cloudflare proxy expose publish', app),
  set('networking.port', 'listen http target port expose', app),
  s('networking', 'TCP Proxy', 'public port external connect from outside expose', app),
  s('networking', 'Public access', 'tcp proxy public port external connect from outside internet tls expose publish', database, 'public'),
  s('networking', 'Private address', 'private network internal hostname private dns', running, 'private'),
  set('deploy.startCommand', 'run cmd entrypoint', (k) => started(k) || database(k)),
  set('deploy.preDeployCommand', 'migrate migrations release before deploy', started),
  s('deploy', 'Health check', 'healthcheck ready liveness probe zero downtime timeout path', (k) => app(k) && !k.cron, 'deploy.healthcheckPath'),
  set('deploy.pageCheck', 'first visitor smoke test held back broken page leaked secret key', (k) => started(k) && !k.cron && !k.volume),
  set('deploy.cronSchedule', 'cron job periodic timer every hour', app),
  set('deploy.restartPolicy', 'crash always on failure retries', (k) => (app(k) || database(k)) && lasting(k)),
  set('deploy.workingDir', 'workdir cwd', started),
  set('deploy.user', 'uid gid run as group', started),
  set('deploy.shmSizeMB', 'shm chrome chromium playwright puppeteer', (k) => app(k) && k.source !== 'http'),
  set('deploy.overlapSeconds', 'zero downtime teardown', (k) => app(k) && !k.cron),
  set('deploy.drainSeconds', 'graceful shutdown sigterm teardown', (k) => app(k) && !k.cron),
  s('scale', 'Server', 'move to another server node host machine', running, 'server'),
  s('scale', 'Scale to zero', 'serverless sleep idle cold start concurrency instances', (k) => k.source === 'code' && !k.cron && !k.worker, 'deploy.scale'),
  set('deploy.replicas', 'scale instances horizontal scaling', (k) => app(k) && lasting(k), 'scale'),
  set('deploy.resources.memoryMB', 'ram resource limits scale oom gb mb', running, 'scale'),
  set('deploy.resources.cpus', 'vcpu cores processor resource limits scale', running, 'scale'),
  s('scale', 'Volume', 'disk persistent storage data mount attach share shared', running, 'volume'),
  s('database', 'Password', 'reset password rotate credentials', database, 'password'),
  s('database', 'Version', 'upgrade major version', engine('postgres', 'redis', 'valkey', 'mysql', 'mariadb'), 'version'),
  s('database', 'Standby', 'high availability ha replica failover takeover', (k) => k.kind === 'database' && k.template === 'postgres', 'standby'),
  s('database', 'Connection pooling', 'pgbouncer pooler pool max connections', engine('postgres'), 'pooling'),
  s('database', 'Extensions', 'pgvector vector postgis timescaledb pg_cron', engine('postgres'), 'extensions'),
  // The section has a place of its own, Backups, which its address leads to.
  s('backups', 'Back up', 'backup schedule automatic backups daily hourly', database),
  s('backups', 'Keep for', 'keep backups for retention days', database),
  s('backups', 'Point-in-time recovery', 'pitr wal archive restore', engine('postgres')),
  s('backups', 'Test a restore', 'drill verify check backups', database),
  s('alerts', 'Alerts', 'monitor threshold notify', running),
]

/** What else the places of a service or volume are called; their names come from lib/places.ts. */
export const PLACE_WORDS: Record<ServiceTab, string> = {
  overview: 'metrics status usage cpu memory requests address',
  code: 'files editor function source',
  data: 'tables rows query sql browse keys collections',
  deployments: 'history builds releases rollback roll back previous version',
  backups: 'restore point in time recovery pitr snapshot dump',
  logs: 'output errors stdout stderr tail',
  variables: 'env environment variables secrets config',
  settings: 'service configuration options',
}

/** The first place of these shows other things than that of an app. */
export const FIRST_WORDS: Record<string, string> = {
  database: 'metrics status usage cpu memory address connect connection string url credentials username user login host',
  bucket: 'endpoint region access key secret credentials connect connection s3 url objects files size',
  volume: 'overview size space full disk',
}
/** What a place is as good as called. */
export const PLACE_IS: Partial<Record<ServiceTab, string>> = { variables: 'env', backups: 'restore' }

/** A volume's settings, all in its last place. */
export const VOLUME: Entry[] = [e('Mounted at', 'mount path folder directory attach'), e('Server', 'move to another server node machine')]
/** And in its Backups, which a volume of a database does not have. */
export const VOLUME_BACKUPS: Entry[] = [
  e('Back up', 'backup schedule automatic backups daily hourly'),
  e('Keep for', 'keep backups for retention days'),
  e('While copying', 'pause while copying stop service during backup consistent'),
]
