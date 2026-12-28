// The activity log's entries as sentences (ADR 0054): "created the service api", "restarted worker".
import { absoluteTime, bytes, capital, dayTime, pluralize, shortSha } from './format'
import type { AuditEntry } from './types'

type Data = Record<string, unknown>
type Says = string | ((d: Data, e: AuditEntry) => string)

const text = (v: unknown) => (typeof v === 'string' ? v : '')
const texts = (v: unknown) => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [])
const number = (v: unknown) => (typeof v === 'number' ? v : 0)

/**
 * What was done, as it reads after who did it. "{t}" is the name of what it was done to; "{service}"
 * is that after the word, or "a service" when the log has no name for it.
 */
const SAYS: Record<string, Says> = {
  'deployment.create': 'deployed {t}',
  'deployment.push': 'deployed {t} after a push',
  'deployment.upload': 'deployed {t} from a directory',
  'deployment.redeploy': 'redeployed {t}',
  'deployment.rollback': 'put back an older deployment of {t}',
  'deployment.restart': 'restarted {t}',
  'deployment.cancel': 'cancelled a deployment of {t}',
  'changes.deploy': (d) => `deployed the changes of ${pluralize(number(d.services), 'service')} in {t}`,
  'cron.run': 'started a run of {t}',
  'cron.stop': 'stopped a run of {t}',

  'service.create': 'created {service}',
  'service.update': (d) => `renamed a service to ${text(d.name) || '{t}'}`,
  'service.delete': (d) => (text(d.with) ? `deleted {service} with ${text(d.with)}` : 'deleted {service}'),
  'service.restore': 'put back {service}',
  'service.purge': 'deleted {service} for good',
  'service.config.update': 'changed the settings of {t}',
  'service.public_variable': (d) => `said that ${text(d.name) || 'a variable'} of {t} ${d.public ? 'is meant to be public' : 'is a secret again'}`,
  'service.changes.discard': 'discarded the changes to {t}',
  'service.image_update': (d) => `updated {t} to ${text(d.image) || 'a newer image'}`,
  'service.exec': (d) => {
    const cmd = texts(d.cmd).join(' ')
    if (d.mode === 'db') return 'opened the database shell of {t}'
    return cmd ? `ran ${cmd.length > 48 ? `${cmd.slice(0, 47)}…` : cmd} in {t}` : 'opened a shell in {t}'
  },
  'service.invoke': (d) => `sent ${text(d.method)} ${text(d.path)} to {t}`,
  'service.move': (d) => `moved {t} to ${text(d.node) || 'another server'}`,
  'compose.import': (d) => `added ${pluralize(number(d.services), 'service')} from a Compose file`,
  'stack.create': (d) => `added the template ${text(d.stack)}`,

  'variables.update': (d) => variables(d),
  'shared_variables.update': (d) => variables(d, 'shared '),

  'domain.create': 'added {domain}',
  'domain.delete': 'removed {domain}',
  'domain.protect': (d) => (d.protected ? 'put {t} behind a sign-in' : 'opened {t} to everyone'),
  'domain.keep': 'kept {t} open to everyone',
  'domain.rate_limit': (d) => (d.rateLimit ? 'limited the requests to {t}' : 'lifted the request limit of {t}'),
  'domain.cloudflare.apply': 'set up {t} at Cloudflare',
  'domain.cloudflare.proxy': (d) => `turned ${d.proxied ? 'on' : 'off'} Cloudflare’s proxy for {t}`,
  'domain.cloudflare.revert': 'put back the Cloudflare records of {t}',
  'tcp_proxy.create': (d) => `opened port ${number(d.publicPort)} to the internet`,
  'tcp_proxy.update': (d) => (d.requireTls ? 'made a public port require TLS' : 'let a public port go without TLS'),
  'tcp_proxy.delete': (d) => `closed port ${number(d.publicPort)}`,

  'volume.create': (d) => (text(d.mountPath) ? `added a volume at ${text(d.mountPath)}` : 'added a volume'),
  'volume.attach': (d) => `gave ${text(d.serviceName) || 'a service'} ${volume(d)}${text(d.mountPath) ? ` at ${text(d.mountPath)}` : ''}`,
  'volume.detach': (d) => `removed ${volume(d)} from ${text(d.serviceName) || 'a service'}`,
  'volume.delete': 'deleted {volume}',
  'volume.restore': 'put back {volume}',
  'volume.purge': 'deleted {volume} for good',
  'backup.create': 'backed up {t}',
  'backup.base.create': 'made a base backup of {t}',
  'backup.restore': 'restored a backup',
  'backup.download': 'downloaded a backup of {t}',
  'backup.delete': 'deleted a backup of {t}',
  'backup.drill': 'tested a restore of {t}',
  'bucket.cors': 'changed the CORS rules of {t}',
  'bucket.credentials.reset': 'made new keys for {t}',
  'bucket.mirror': 'copied {t} elsewhere',
  'bucket.restore': 'restored {t}',
  'database.action': (d) => (d.action === 'vacuum' ? `vacuumed ${text(d.table) ? `${text(d.table)} in {t}` : '{t}'}` : DATABASE_ACTIONS[text(d.action).split(':')[0]]) ?? 'changed {t}',
  'database.extension': (d) => (d.install ? `installed ${text(d.name)} in {t}` : `removed ${text(d.name)} from {t}`),
  'database.import': 'imported data into {t}',
  'database.password_rotate': 'gave {t} a new password',
  'database.tables_gone': (d) => (text(d.title) ? `noticed that ${text(d.title).replace(/^The /, 'the ')}` : 'noticed that tables disappeared from {t}'),
  'database.reopen': 'opened the lost tables of {t} again',
  'database.bring_back': 'brought the lost tables back into {t}',
  'database.loss_dismissed': 'said that the lost tables of {t} were meant to go',
  'database.pitr': (d) => `restored {t} to how it was on ${text(d.targetTime) ? dayTime(text(d.targetTime)) : 'another day'}`,
  'database.pooling': (d) => `turned ${d.enabled ? 'on' : 'off'} connection pooling for {t}`,
  'database.query.write': 'ran a query that changes {t}',
  'database.rows.change': (d) => `changed ${pluralize(number(d.changes), 'row')} of ${text(d.table)} in {t}`,
  'database.document.insert': (d) => `added a document to ${text(d.collection)} in {t}`,
  'database.document.replace': (d) => `changed a document of ${text(d.collection)} in {t}`,
  'database.document.delete': (d) => `deleted a document of ${text(d.collection)} in {t}`,
  'database.key.create': 'added a key to {t}',
  'database.key.set': 'changed a key in {t}',
  'database.key.delete': 'deleted a key from {t}',
  'database.key.expire': 'changed when a key of {t} expires',
  'database.rebuild': (d) => `started rebuilding {t} on ${text(d.to)}`,
  'database.rebuild.finish': 'finished the rebuild of {t}',
  'database.rebuild.rollback': 'put {t} back to before its rebuild',
  'database.standby.add': 'added a standby to {t}',
  'database.standby.remove': 'removed the standby of {t}',
  'database.standby.promote': 'made the standby of {t} take over',
  'database.takeover.on': 'turned on automatic takeover for {t}',
  'database.takeover.off': 'turned off automatic takeover for {t}',
  'database.update_image': (d) => `updated {t} to ${text(d.image)}`,

  'extension.variables': (d) => (d.removed ? `took ${text(d.key)} of ${text(d.extension)} out of {t}` : `gave {t} ${text(d.key)} for ${text(d.extension)}`),

  'project.create': 'created {project}',
  'project.update': (d) => (d.name == null ? 'changed the description of {t}' : d.description == null ? `renamed a project to ${text(d.name)}` : 'changed {project}'),
  'project.delete': 'deleted {project}',
  'project.restore': 'put back {project}',
  'project.purge': 'deleted {project} for good',
  'project.arrange': 'arranged the map of {t}',
  'project.logo': 'changed the picture of {t}',
  'project.logo.delete': 'removed the picture of {t}',
  'project.move': 'moved {t} to another workspace',
  'project.import.railway': 'imported {t} from Railway',
  'project.import.dokploy': 'imported {t} from Dokploy',
  'project.github_build_logs': (d) => (d.on ? 'let GitHub show the build logs of {t}' : 'took the build logs of {t} off GitHub'),
  'environment.create': 'created {environment}',
  'environment.rename': 'renamed an environment to {t}',
  'environment.delete': 'deleted {environment}',
  'environment.restore': 'put back {environment}',
  'environment.purge': 'deleted {environment} for good',
  'environment.sync': 'copied another environment into {t}',
  'dashboard.update': 'changed the charts of {t}',
  'preview.create': (d) => `made a preview of ${pull(d)}`,
  'preview.approve': (d) => `ran the fork's ${pull(d)}`,
  'preview.delete': (d) => `removed the preview of ${pull(d)}`,
  'preview.seed': (d) => (d.state === 'failed' ? 'could not fill a preview with data' : 'filled a preview with data'),
  'previews.update': 'changed the previews of {t}',
  'previews.seed': 'changed the data that previews of {t} start with',
  'migration.copy': 'copied data into {t}',
  'migration.cutover.start': 'started switching {t} over',
  'migration.cutover.done': 'switched {t} over',
  'migration.cutover.fail': 'could not switch {t} over',
  'migration.cutover.cancel': 'cancelled switching {t} over',
  'migration.move-back': 'moved {t} back',
  'migration.finish': 'finished moving {t} here',
  'migration.token.forget': 'removed the Railway token of {t}',

  'monitor.create': 'added {alert}',
  'monitor.update': 'changed {alert}',
  'monitor.delete': 'removed {alert}',
  'webhook.create': (d) => (text(d.url) ? `added a webhook to ${text(d.url)}` : 'added a webhook'),
  'webhook.update': 'changed a webhook',
  'webhook.delete': 'removed a webhook',

  'workspace.create': 'created {workspace}',
  'workspace.rename': (d) => `renamed the workspace to ${text(d.name)}`,
  'workspace.delete': 'deleted {workspace}',
  'workspace.logo': 'changed the workspace’s picture',
  'workspace.logo.delete': 'removed the workspace’s picture',
  'workspace.github': 'changed the GitHub accounts of the workspace',
  'workspace.invite': (d) => `invited ${text(d.email)} as ${role(d)}`,
  'workspace.invite.accept': 'joined the workspace',
  'workspace.invite.decline': 'declined an invitation',
  'workspace.invite.revoke': (_, e) => (e.person ? `withdrew the invitation of ${e.person}` : 'withdrew an invitation'),
  'workspace.member.role': (d, e) => `made ${e.person || 'a former member'} ${role(d)}`,
  'workspace.member.remove': (d, e) => (d.user === e.actor.id ? 'left the workspace' : `removed ${e.person || 'a member'}`),
  'template.save': (d) => `saved the project as the template ${text(d.name)}`,
  'template.use': (d) => `added the template ${text(d.name)}`,
  'template.delete': (d) => `deleted the template ${text(d.name)}`,
  'registry.create': (d) => `added the registry ${text(d.registry)}`,
  'registry.update': (d) => `changed the registry ${text(d.registry)}`,
  'registry.delete': (d) => `removed the registry ${text(d.registry)}`,

  'auth.login': (d) => (text(d.provider) ? `signed in with ${text(d.provider)}` : d.passkey ? 'signed in with a passkey' : 'signed in'),
  'auth.passkey.add': (d) => `added the passkey ${text(d.passkey)}`,
  'auth.passkey.rename': (d) => `renamed the passkey ${text(d.was)} to ${text(d.passkey)}`,
  'auth.passkey.remove': (d) => `removed the passkey ${text(d.passkey)}`,
  // Its counter went backwards.
  'auth.passkey.refused': (d) => `was not let in with the passkey ${text(d.passkey)}, which may have been copied`,
  'auth.two_step.enable': 'turned on two-step sign-in',
  'auth.two_step.disable': 'turned off two-step sign-in',
  'auth.two_step.reset': (_, e) => `turned off two-step sign-in for ${e.person || 'someone'}`,
  'auth.recovery_codes.renew': 'made new recovery codes',
  'auth.email.change': (d) => `changed their email address from ${text(d.from)} to ${text(d.to)}`,
  'auth.password.change': 'changed their password',
  'auth.password.reset': (_, e) => `gave ${e.person || 'someone'} a new password`,
  'auth.session.end': 'signed out a browser',
  'auth.device.confirm': (d) => (d.passkey ? 'confirmed with a passkey in the app' : 'confirmed their password in the app'),
  'auth.sso.connect': (d) => `connected ${text(d.provider)} to their account`,
  'auth.sso.refused': (d) => `turned away ${text(d.email) || 'someone'}, who came with ${text(d.provider)}`,
  'setup.complete': 'set up this installation',
  'user.avatar': 'changed their picture',
  'user.avatar.delete': 'removed their picture',
  'scim.user.provision': (d) => `added ${text(d.email)}, who came with ${text(d.provider)}`,
  'scim.user.activate': (d, e) => `let ${e.person || 'someone'} in again, as ${text(d.provider)} said`,
  'scim.user.deactivate': (d, e) => `shut ${e.person || 'someone'} out, as ${text(d.provider)} said`,
  'device.pairing': 'made a code to connect an app',
  'device.pair': (d) => `connected the app on ${text(d.name)}`,
  'device.revoke': (d) => (text(d.name) ? `signed out the app on ${text(d.name)}` : 'signed out an app'),
  'device.notifications': 'changed their notifications in the app',
  'token.create': (d) => (text(d.via).startsWith('cli-login') ? `signed in ${text(d.name)}` : 'created {token}'),
  'token.revoke': 'revoked {token}',
  'token.update': (d) => (d.asks ? 'made {token} ask first' : 'let {token} go ahead without asking'),

  'extension.development': 'connected the extension {t} in development',
  'extension.press': (d) => `pressed ${text(d.button)}${text(d.row) ? ` on ${text(d.row)}` : ''} in {t}`,
  'extension.install': (d) => `installed the extension {t}${text(d.version) ? ` ${text(d.version)}` : ''}`,
  'extension.change': 'changed the extension {t}',
  'extension.update': (d) => `updated the extension {t}${text(d.version) ? ` to ${text(d.version)}` : ''}`,
  'extension.back': (d) => `went back to ${text(d.version) || 'the version before'} of the extension {t}`,
  'extension.leave': 'asked the extension {t} to clean up and leave',
  'extension.server.add': (d) => `added the build server ${text(d.server)} for {t}`,
  'extension.server.remove': (d) => `removed the build server ${text(d.server)} of {t}`,
  'extension.remove': 'removed the extension {t}',
  'extension.restore': 'put back the extension {t}',
  'extension.purge': 'deleted the extension {t} for good',

  'approval.ask': (d) => `asked to ${text(d.what)}`,
  'approval.allow': (d) => `allowed ${text(d.asker)} to ${text(d.what)}`,
  'approval.refuse': (d) => `did not allow ${text(d.asker)} to ${text(d.what)}`,
  'approval.revoke': (d) => `took back the yes for ${text(d.asker)} to ${text(d.what)}`,
  'approval.expire': (d) => `did not allow ${text(d.asker)} to ${text(d.what)}, because nobody answered`,

  'node.create': 'added {server}',
  'node.update': (d) => (d.schedulable === false ? 'closed {t} to new services' : d.schedulable || d.buildServer == null ? 'opened {t} to new services' : d.buildServer ? 'made {t} a build server' : 'made {t} an ordinary server'),
  'node.delete': 'removed {server}',
  'node.drain': 'moved the services of {t} to other servers',
  'node.token.rotate': 'made a new join command for {t}',
  'notification_channel.create': (d) => `turned on notifications by ${CHANNELS[text(d.kind)] ?? text(d.kind)}`,
  'notification_channel.update': 'changed where notifications go',
  'notification_channel.delete': 'removed a notification channel',
  'settings.smtp': 'changed the email server',
  'settings.smtp.delete': 'removed the email server',
  'settings.backup_target.update': 'changed where backups are copied',
  'settings.backup_target.delete': 'stopped copying backups elsewhere',
  'settings.offsite_notice': 'dismissed the reminder to copy backups elsewhere',
  'settings.recovery_key.reveal': 'looked at the recovery key',
  'settings.recovery_kit.saved': 'saved the recovery kit',
  'settings.cloudflare.save': 'connected Cloudflare',
  'settings.cloudflare.delete': 'disconnected Cloudflare',
  'control_plane.backup': 'backed up Servera itself',
  'system.upgrade': (d) => `updated Servera to ${text(d.to)}`,
  'system.upgrade_nodes': (d) => `updated the servers to ${text(d.to)}`,
  'system.auto_upgrade': (d) => (d.on ? 'let Servera update itself' : 'stopped Servera from updating itself'),
  'system.secrets': (d) => (d.signedOut ? "replaced this installation's own secrets and signed everyone out" : "replaced this installation's own secrets"),
  'system.image_gc': 'cleaned up unused images',
  'system.volume_gc': 'cleaned up unused volumes',
  'installation.domains.stage': (d) => `prepared a move to ${text(d.panel)}`,
  'installation.domains.cancel': 'gave up moving this installation',
  'installation.domains.move': (d) => `moved this installation to ${text(d.panel)}`,
  'installation.domains.move_back': 'moved this installation back',
  'installation.publish': (d) => `published this installation at ${text(d.panel)}`,
  'installation.unpublish': 'stopped publishing this installation',
  'installation.domains.retire': (d) => `let go of ${text(d.panel)}`,
  'git.connection.create': (d) => `connected ${GIT[text(d.kind)] ?? 'a Git server'}`,
  'git.connection.token': (d) => `replaced the token of ${GIT[text(d.kind)] ?? 'a Git server'}`,
  'git.connection.delete': (d) => `disconnected ${GIT[text(d.kind)] ?? 'a Git server'}`,
  'github.app.manifest': 'started setting up the GitHub App',
  'github.app.create': 'connected the GitHub App',
  'github.app.disconnect': 'disconnected the GitHub App',
  'github.account.approve': (d) => `let ${text(d.account)} use the GitHub App`,
  'signin.administrator.add': (_, e) => `made ${e.person || 'someone'} an administrator of the installation`,
  'signin.administrator.remove': (_, e) =>
    e.targetId && e.targetId === e.actor.id ? 'stopped being an administrator of the installation' : `removed ${e.person || 'someone'} as an administrator of the installation`,
  'signin.policy': (d) => (d.providersOnly ? 'left passwords to administrators' : 'let everyone use a password'),
  'signin.provider.save': (d) => (d.new ? `added ${text(d.name)} for signing in` : `changed how people sign in with ${text(d.name)}`),
  'signin.provider.delete': (d) => (text(d.name) ? `removed ${text(d.name)} from signing in` : 'removed a way to sign in'),
  'signin.scim.token': (d) => `made a SCIM token for ${text(d.provider)}`,
  'signin.scim.token.delete': (d) => (text(d.provider) ? `turned off SCIM for ${text(d.provider)}` : 'turned off SCIM'),
}

const DATABASE_ACTIONS: Record<string, string> = {
  'enable-statements': 'turned on query statistics for {t}',
  'reset-statements': 'reset the query statistics of {t}',
  'enable-binlog': 'turned on the binary log of {t}',
  cancel: 'stopped a query in {t}',
}
const CHANNELS: Record<string, string> = { slack: 'Slack', discord: 'Discord', telegram: 'Telegram', email: 'email', webhook: 'webhook' }
const GIT: Record<string, string> = { gitlab: 'GitLab', gitea: 'Gitea' }

/** A shared volume, by the name it had then. */
const volume = (d: Data) => (text(d.name) ? `the volume ${text(d.name)}` : '{volume}')

/** One variable by its name, several by how many. */
function variables(d: Data, kind = '') {
  const [set, removed] = [texts(d.set), texts(d.remove)]
  const all = [...set, ...removed, ...texts(d.seal).filter((x) => !set.includes(x))]
  if (!all.length) return `changed the ${kind}variables of {t}`
  if (all.length > 1) return `changed ${pluralize(all.length, `${kind}variable`)} of {t}`
  return `${set.length ? 'set' : removed.length ? 'removed' : 'sealed'} the ${kind}variable ${all[0]} of {t}`
}

const role = (d: Data) => (d.role === 'owner' || d.role === 'admin' ? `an ${d.role}` : `a ${text(d.role)}`)
const pull = (d: Data) => `pull request #${number(d.number)}`

/** What stands in for a name the log does not know (any more), by what the entry was about. */
const NAMELESS: Record<string, string> = { deployment: 'a deleted service', service: 'a deleted service', project: 'a deleted project', environment: 'a deleted environment', node: 'a removed server' }

/** "created the service api": what an entry says after who did it. */
export function auditSentence(e: AuditEntry): string {
  const says = SAYS[e.action] ?? byRule(e.action)
  const named = e.targetName
  return (typeof says === 'string' ? says : says((e.data ?? {}) as Data, e)).replace(/\{(\w+)\}/g, (_, word: string) => {
    if (word === 't') return named || NAMELESS[e.targetKind] || 'something'
    return named ? `the ${word} ${named}` : `${/^[aeiou]/.test(word) ? 'an' : 'a'} ${word}`
  })
}

/** The same where one person did everything, and who it was is not said: "Changed the password". */
export const auditAlone = (e: AuditEntry): string => capital(auditSentence(e).replace(' their ', ' the '))

const VERBS: Record<string, string> = { create: 'created', add: 'added', update: 'changed', delete: 'deleted', remove: 'removed', restore: 'put back' }

/** An action this dashboard has no words for yet: "widget.create" is "created the widget". */
function byRule(action: string): string {
  const parts = action.split('.')
  const last = parts.pop() ?? ''
  const thing = parts.join(' ').replace(/_/g, ' ')
  return VERBS[last] ? `${VERBS[last]} the ${thing} {t}` : `did ${thing} ${last.replace(/_/g, ' ')} on {t}`
}

/** Who did it: a person, an agent or a script by the name of its token, or Servera itself. */
export function auditActor({ actor }: AuditEntry): string {
  if (actor.kind === 'system') return 'Servera'
  const who = actor.name || actor.email || 'Someone'
  return actor.kind === 'token' ? actor.token || `${who}’s token` : who
}

const LABELS: Record<string, string> = {
  ip: 'IP address',
  twoStep: 'Second step',
  cmd: 'Command',
  set: 'Set',
  remove: 'Removed',
  seal: 'Sealed',
  url: 'Address',
  baseUrl: 'Address',
  sha: 'Commit',
  expiresInDays: 'Expires',
  expiresAt: 'Expires',
  targetTime: 'Restored to',
  bytes: 'Size',
  with: 'Together with',
  requireTls: 'Requires TLS',
  asks: 'Asks first',
}
/** What a token may do, by its role, in the words it was made with. */
const TOKEN_ACCESS: Record<string, string> = { viewer: 'Read only', member: 'Deploy', admin: 'Full' }
const VALUES: Record<string, string> = {
  'twoStep app': 'A code from their app',
  'twoStep recovery-code': 'A recovery code',
  'via cli-login': 'The dashboard',
  'via cli-login-phone': 'A connected phone',
  'via webhook': 'A webhook',
  'via server': 'The server’s own command',
}
/** Yes or no of these is what the sentence says. */
const SAID = new Set(['approval.ask asker', 'approval.ask token', 'token.update asks', 'automatic', 'buildServer', 'dismissed', 'install', 'new', 'on', 'protected', 'providersOnly', 'proxied', 'schedulable', 'signedOut'])
const ID = /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i

/** What else an entry recorded: a line for each fact its sentence does not say, and what is no line (a service's settings) as it is stored. */
export function auditDetails(e: AuditEntry): { facts: Array<[label: string, value: string]>; more?: string } {
  const sentence = auditSentence(e)
  const facts: Array<[string, string]> = []
  const more: Data = {}
  for (const [key, v] of Object.entries((e.data ?? {}) as Data)) {
    if (v == null || v === '' || SAID.has(key) || SAID.has(`${e.action} ${key}`)) continue
    if (typeof v === 'object' && !(Array.isArray(v) && v.every((x) => typeof x !== 'object'))) {
      more[key] = v
      continue
    }
    if (key === 'role' && e.targetKind === 'api_token') {
      facts.push(['Access', TOKEN_ACCESS[text(v)] ?? text(v)])
      continue
    }
    const value = fact(key, v)
    if (value && !sentence.includes(value)) facts.push([LABELS[key] ?? label(key), value])
  }
  return { facts, more: Object.keys(more).length ? JSON.stringify(more, null, 2) : undefined }
}

function fact(key: string, v: unknown): string {
  if (Array.isArray(v)) return v.filter((x) => !ID.test(String(x))).join(key === 'cmd' ? ' ' : key === 'facts' ? ' · ' : ', ')
  if (typeof v === 'boolean') return v ? 'Yes' : 'No'
  if (key === 'bytes') return bytes(number(v))
  if (key === 'expiresInDays') return v ? `After ${pluralize(number(v), 'day')}` : 'Never'
  if (key === 'commit' || key === 'sha') return shortSha(text(v))
  if (key === 'targetTime' || key.endsWith('At')) return absoluteTime(text(v))
  return ID.test(String(v)) ? '' : (VALUES[`${key} ${String(v)}`] ?? String(v))
}

/** "poolSize": "Pool size". */
const label = (key: string) => key[0].toUpperCase() + key.slice(1).replace(/[A-Z]/g, (c) => ` ${c.toLowerCase()}`)

/** What the log can be narrowed to: the first parts of the actions behind a word. */
export interface AuditKind {
  id: string
  label: string
  actions: string[]
  /** Only the installation's own entries, which its administrator sees. */
  installation?: boolean
}

export const AUDIT_KINDS: AuditKind[] = [
  { id: 'deployments', label: 'Deployments', actions: ['deployment', 'changes', 'cron'] },
  { id: 'services', label: 'Services', actions: ['service', 'compose', 'stack'] },
  { id: 'variables', label: 'Variables', actions: ['variables', 'shared_variables'] },
  { id: 'domains', label: 'Domains and ports', actions: ['domain', 'tcp_proxy'] },
  { id: 'data', label: 'Databases and backups', actions: ['database', 'backup', 'bucket', 'volume'] },
  { id: 'projects', label: 'Projects', actions: ['project', 'environment', 'dashboard', 'preview', 'previews', 'migration'] },
  { id: 'alerts', label: 'Alerts and webhooks', actions: ['monitor', 'webhook'] },
  { id: 'people', label: 'People', actions: ['workspace'] },
  { id: 'signins', label: 'Sign-ins and accounts', actions: ['auth', 'user', 'device', 'scim', 'setup'], installation: true },
  { id: 'tokens', label: 'Agents and tokens', actions: ['token', 'approval'] },
  { id: 'servers', label: 'Servers', actions: ['node'], installation: true },
  { id: 'settings', label: 'Settings and updates', actions: ['settings', 'system', 'installation', 'control_plane', 'notification_channel', 'signin', 'git', 'github', 'registry', 'extension'] },
]
