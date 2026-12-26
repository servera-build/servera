import { brief, settingLabel, settingValue, unsetValue } from '@/lib/changes'
import { capital, cores, dayTime, duration, listed, megabytes, relativeTime, shortSha } from '@/lib/format'
import type { ServiceTab, SettingsPane } from '@/lib/places'
import { startText } from '@/lib/startCommand'
import { deploymentStatusInfo, heldFor, isInProgress } from '@/lib/status'
import { triggerName } from '@/lib/triggers'
import type { CanvasService, Deployment, DeploymentLogLine, Environment, ServiceConfig } from '@/lib/types'
import { serviceWords, type Word } from '@/lib/words'

/*
 * What a deployment says about itself (experience.md, "Ship" and "Fix"): what was deployed and by whom,
 * how far it is, why it failed and where that is mended. The list and the page say it with these words.
 */

// ---- what and who -------------------------------------------------------------------------------

/** An image as people name it: "postgres:16", "acme/api:2.14.0", without the registry and the digest. */
export function imageName(ref: string): string {
  const [name, digest] = ref.split('@')
  const parts = name.split('/')
  if (parts.length > 1 && /[.:]|^localhost$/.test(parts[0])) parts.shift()
  const short = parts.join('/')
  return digest && !/:[^/]*$/.test(short) ? `${short}@${digest.replace(/^sha256:/, '').slice(0, 12)}` : short
}

/** Where an image comes from: "ghcr.io", or Docker Hub when it names no registry. */
const registryOf = (ref: string) => /^([^/]*[.:][^/]*|localhost)\//.exec(ref)?.[1].replace(/^(?:index\.)?docker\.io$/, 'Docker Hub') ?? 'Docker Hub'

/** The image a deployment runs, in full, or '' when it was built. */
export function imageOf(d: Deployment): string {
  return d.source.commit || d.config.source.type !== 'image' ? '' : d.source.image || d.config.source.image || d.image
}

/** Every version of a function was called this once. */
const UNNAMED = 'Function code'

/** What the server calls a version that was sent to it, when nobody wrote what it is (plans.go, uploadChange). */
const NAMED_BY_SERVERA = /^Uploaded\b|^\d+ files changed$|^(\S+|.+\.\w+) (changed|added|deleted)$/

/** A value longer than this is not read in a title. */
const SHORT = 32

/** What a deployment of the same code changed: "Port 9999", "GREETING added, Replicas 3", "Port 9999 and 3 more". */
function changesOf(changes: NonNullable<Deployment['changes']>): string {
  const all = [
    ...changes.settings.map(({ path, to }) => {
      const [name, value] = [settingLabel(path), settingValue(path, to)]
      // "Replicas 1", where what it falls back to is a figure.
      if (value === null) return /^\d/.test(unsetValue(path)) ? `${name} ${unsetValue(path)}` : `${name} removed`
      if (value.length > SHORT) return `${name} changed`
      return typeof to === 'number' ? `${name} ${value}` : `${name}: ${value}`
    }),
    ...(changes.variables ?? []).map((v) => `${v.key} ${v.change === 'removed' ? 'deleted' : v.change}`),
  ]
  return all.length > 2 ? `${all[0]} and ${all.length - 1} more` : all.join(', ')
}

/**
 * What tells a deployment from the one before it: the note of the changes it brought, else its commit or
 * its image where that is another one, else what else it changed. One that changed nothing, or of which
 * nobody knows, is told by how it came about. One that puts an older one back is called after that one,
 * which is looked for among `known`, or after its time when it was sent without words of its own.
 */
export function titleOf(d: Deployment, person: string | undefined, known: Deployment[] = []): string {
  if (d.source.putBack) {
    const of = putBackBy(d, known)
    // "Put back: server.js changed" would say the opposite of what it did.
    if (of?.source.upload && NAMED_BY_SERVERA.test(of.source.message ?? '')) return `Put back: ${dayTime(of.createdAt)}`
    return `Put back: ${of ? titleOf(of, undefined) : titleOf({ ...d, source: { ...d.source, putBack: undefined } }, undefined)}`
  }
  if (d.changeMessage) return d.changeMessage
  const { changes } = d
  if (changes && !changes.code && d.trigger !== 'push' && !changes.settings.some((s) => s.path === 'source.image')) return changesOf(changes) || actOf(d, person)
  const subject = d.source.message?.split('\n')[0].trim()
  const image = imageOf(d)
  return (subject !== UNNAMED && subject) || (d.source.commit ? `Commit ${shortSha(d.source.commit)}` : image ? imageName(image) : d.config.source.type === 'code' && changes?.code ? 'Code changed' : actOf(d, person))
}

/** The deployment this one puts back, however often it was put back already, as far as it is known. */
function putBackBy(d: Deployment, known: Deployment[]): Deployment | undefined {
  let of: Deployment | undefined
  for (let id = d.source.putBack; id; id = of?.source.putBack) {
    const found = known.find((x) => x.id === id)
    if (!found || found === of) break
    of = found
  }
  return of
}

/** What tells a deployment that brought nothing new: "Redeploy by Ada Lovelace". It is the same from the start to the end. */
const acts: Record<string, string> = { redeploy: 'Redeploy', manual: 'Deployment', cli: 'Deployment' }
function actOf(d: Deployment, person: string | undefined): string {
  const act = acts[d.trigger]
  return !act ? whoOf(d, person) : person && person !== 'you' ? `${act} by ${person}` : act
}

const did: Record<string, string> = {
  manual: 'Deployed',
  cli: 'Deployed',
  push: 'Pushed',
  create: 'Created',
  import: 'Imported',
  redeploy: 'Redeployed',
  rollback: 'Put back',
  undelete: 'Put back',
  config: 'Changed',
  move: 'Moved',
  'move-rollback': 'Moved back',
  'image-update': 'Updated',
}

/** These say more without a person than their verb alone does. */
const ofItself = new Set(['config', 'move', 'move-rollback', 'image-update'])

/** Who it was, where that says more than its title and its time: somebody else, or Servera itself. */
export const byWhom = (d: Deployment, person: string | undefined): string => {
  const who = whoOf(d, person)
  return who.includes(' by ') || ofItself.has(d.trigger) ? who : ''
}

/** "Pushed by Ada Lovelace", or what started it when nobody did. `person` is who asked for it, if known; nobody needs to be told what they did themselves. */
export function whoOf(d: Deployment, person: string | undefined): string {
  const name = d.trigger === 'push' ? d.source.authorName : person === 'you' ? undefined : person
  const verb = did[d.trigger]
  if (name && verb) return `${verb} by ${name}`
  return verb && !ofItself.has(d.trigger) ? verb : capital(triggerName(d.trigger))
}

// ---- why it failed ------------------------------------------------------------------------------

/** Where a failure is mended. */
export type Fix =
  | { label: string; tab: ServiceTab; section?: string; /** The row to light. */ target?: string }
  | { label: string; pane: SettingsPane }
  | { label: string; servers: true }
  | { label: string; latest: true }
  /** The port it listens on: a press sets it and deploys. */
  | { label: string; port: number }
  | { label: string; checks: true }
  /** Not on a build server: a press turns that off and deploys. */
  | { label: string; ownServer: true }

export interface Problem {
  /** What happened, as a heading: "It ran out of memory". */
  title: string
  /** What else is known, a sentence. */
  detail?: string
  /** The app's own words that say why. */
  line?: string
  fix?: Fix
  /** Nothing broke for anybody: the new version was not switched to (ADR 0105). */
  held?: boolean
}

const settings = (label: string, section: string, target?: string): Fix => ({ label, tab: 'settings', section, target })
const BUILD = settings('Build Settings', 'build')
const SOURCE = settings('Source Settings', 'source')
const START = settings('Change Start Command', 'deploy', 'deploy.startCommand')
const COMMAND = settings('Set Start Command', 'deploy', 'deploy.startCommand')
const RESTART = settings('Change Restart Policy', 'deploy', 'deploy.restartPolicy')
const PREPARE = settings('Change Pre-Deploy Command', 'deploy', 'deploy.preDeployCommand')
const PORT = settings('Change Port', 'networking')
/** The one press that sends requests where the service listens. */
export const portFix = (port: number) => ({ label: `Use Port ${port}`, port })
const OWN_SERVER: Fix = { label: 'Build on Its Own Server', ownServer: true }
const CHECK = settings('Change Health Check', 'deploy', 'deploy.healthcheckPath')
const MEMORY = settings('Raise Memory', 'scale')
const VARIABLES: Fix = { label: 'Edit Variables', tab: 'variables' }
const ACCESS: Fix = { label: 'Give Access', pane: 'sources' }

/** What the app printed last often names what it misses: a variable, or the program it was told to start. */
function fixOfLine(line: string | undefined): Fix | undefined {
  if (!line) return undefined
  if (/environment variable|\benv(ironment)? var|\bKeyError\b/i.test(line)) return VARIABLES
  if (/\b[A-Z][A-Z0-9]*_[A-Z0-9_]+\b/.test(line) && /missing|required|not set|undefined|must be|empty|invalid/i.test(line)) return VARIABLES
  if (/ECONNREFUSED|ENOTFOUND|connection refused|no such host|authentication failed|access denied for user/i.test(line)) return VARIABLES
  if (/cannot find module|no such file|command not found|executable file not found|no module named|modulenotfound/i.test(line)) return START
  return undefined
}

const exit = (code: string) => `Exit code ${code}.`
/** The server's own words as a sentence. */
const sentence = (s: string) => {
  const t = capital(s.trim())
  return !t || /[.!?…]$/.test(t) ? t : `${t}.`
}

type Rule = [RegExp, (m: RegExpExecArray) => Problem]

/** The sentences a deployment ends with (internal/server/deployer.go, internal/agent), and what each means to a person. */
const rules: Rule[] = [
  [/^the server's disk is full/, () => ({ title: "The server's disk is full", detail: 'Make room on it, then deploy again.', fix: { label: 'Servers', servers: true } })],
  [/^the disk of (\S+) is full/, ([, server]) => ({ title: `The disk of ${server} is full`, detail: 'Make room on it, then deploy again.', fix: { label: 'Servers', servers: true } })],
  [/^the disk of the build server (\S+) is full/, ([, server]) => ({ title: `The disk of ${server} is full`, detail: 'Choose a larger kind on the page of its extension, then deploy again.' })],
  [/^(.+?) adds no build server: ([\s\S]*)$/, ([, extension, why]) => ({ title: `${extension} adds no build server`, detail: sentence(why), fix: OWN_SERVER })],
  [/^(.+) did not add a build server within/, ([, extension]) => ({ title: `${extension} did not add a build server`, fix: OWN_SERVER })],
  [/^the build server of (.+) did not connect within/, ([, extension]) => ({ title: `The build server of ${extension} did not connect`, fix: OWN_SERVER })],
  [/^there is no build server/, () => ({ title: 'There is no build server', fix: OWN_SERVER })],
  [/^no build server is online/, () => ({ title: 'No build server is online', detail: 'Deploy again when one is back.', fix: settings('Build Settings', 'source', 'build.buildServer') })],
  [/^no build server has the processor of (\S+) \((\w+)\)/, ([, server, arch]) => ({ title: `No build server fits ${server}`, detail: `${server} is ${arch}.`, fix: OWN_SERVER })],
  [/^\S+ needs an update before it can build/, () => ({ title: 'The build server needs an update first', fix: { label: 'Updates', pane: 'updates' } })],
  [/^(\S+) does not reach (\S+): ([\s\S]*)$/, ([, from, to, why]) => ({ title: `${from} does not reach ${to}`, detail: sentence(why) })],
  [/^copy the image from (\S+): ([\s\S]*)$/, ([, server, why]) => ({ title: `The image could not be copied from ${server}`, detail: sentence(why) })],
  [/^(\S+): (?:the server is offline|the agent restarted|agent disconnected)/, ([, server]) => ({ title: `${server} does not answer` })],
  [/^build failed: .*process "(?:\/bin\/(?:ba)?sh (?:-o pipefail )?-c )?([\s\S]+?)" did not complete successfully: exit code: (\d+)/, ([, run, code]) => ({ title: 'The build failed', detail: code === '137' ? `“${run}” was killed, usually for lack of memory.` : `“${run}” ended with exit code ${code}.`, fix: BUILD })],
  [/^build failed: (?:failed to solve: )?([\s\S]*)$/, ([, why]) => ({ title: 'The build failed', detail: sentence(why), fix: BUILD })],
  [/^railpack could not determine/, () => ({ title: 'Servera cannot tell how to build this app', detail: 'Add a Dockerfile to it, or set its build and start commands.', fix: BUILD })],
  [/^railpack: ([\s\S]*)$/, ([, why]) => ({ title: 'The build could not be planned', detail: sentence(why), fix: BUILD })],
  [/^root directory "(.+)" does not exist/, ([, dir]) => ({ title: `There is no folder ${dir} in the repository`, fix: SOURCE })],
  [/^dockerfile "(.+)" not found/, ([, file]) => ({ title: `There is no ${file} in the repository`, fix: BUILD })],
  [/^the directory to serve, "(.+)", does not exist/, ([, dir]) => ({ title: `There is no folder ${dir} to serve`, fix: BUILD })],
  [/^cannot access (\S+?): /, ([, repo]) => ({ title: 'The repository cannot be read', detail: `${repo.replace(/^https?:\/\/(github\.com\/)?/, '').replace(/\.git$/, '')} is private or does not exist.`, fix: ACCESS })],
  [/^branch, tag or commit "(.+)" not found/, ([, ref]) => ({ title: `There is no branch, tag or commit ${ref}`, fix: SOURCE })],
  [/^(.+) is now at (\S+), not the commit (\S+?) this deployment builds/, ([, branch, head]) => ({ title: `${branch} has moved on`, detail: `Its newest commit is ${head}.`, fix: { label: 'Deploy Latest Commit', latest: true } })],
  [/^cannot build \S+: ([\s\S]*)$/, ([, why]) => ({ title: 'The repository cannot be built', detail: sentence(why), fix: ACCESS })],
  [/^pull image: (\S+) is private or does not exist/, ([, ref]) => ({ title: 'The image cannot be pulled', detail: `${ref} is private or does not exist.`, fix: SOURCE })],
  [/^pull image: the registry refused the saved credentials(?: for (\S+?))?[:.,]?(?:\s|$)/, ([, ref]) => ({ title: `${ref ? registryOf(ref) : 'The registry'} refused the saved password`, fix: { label: 'Sources', pane: 'sources' } })],
  [/^pull image: (\S+) has no build for this server's processor/, ([, ref]) => ({ title: "The image does not run on this server's processor", detail: `${ref} has no build for it.`, fix: SOURCE })],
  [/^pull image: (?:there is no image|pull) (\S+?):? [\s\S]*(?:: not found|manifest unknown)/, ([, ref]) => ({ title: `There is no ${imageName(ref)}`, fix: SOURCE })],
  [/^pull image: pull (\S+): [\s\S]*(?:toomanyrequests|too many requests|rate limit)/i, ([, ref]) => ({ title: `${registryOf(ref)} lets no more be pulled for now`, detail: 'Wait a while, or give it an account.', fix: { label: 'Sources', pane: 'sources' } })],
  [/^pull image: (.+?) limits how often images can be pulled/, ([, host]) => ({ title: `${host} lets no more be pulled for now`, detail: 'Wait a while, or give it an account.', fix: { label: 'Sources', pane: 'sources' } })],
  [/^pull image: (?:pull \S+: )?(?:Error response from daemon: )?([\s\S]*)$/, ([, why]) => ({ title: 'The image cannot be pulled', detail: sentence(why) })],
  [/^pre-deploy command [\s\S]*exec:? "?(?:\/bin\/)?sh"?(?: failed)?: .*(?:no such file|not found)/i, () => ({ title: 'This image has no shell, so it cannot run a pre-deploy command', fix: PREPARE })],
  [/^pre-deploy command exited with code (\d+)(?:; it last printed: ([\s\S]+))?/, ([, code, line]) => ({ title: 'The pre-deploy command failed', detail: line ? undefined : exit(code), line, fix: fixOfLine(line) ?? PREPARE })],
  [/^resolve variables: ([\s\S]*)$/, ([, why]) => ({ title: 'A variable cannot be resolved', detail: sentence(why), fix: VARIABLES })],
  [/^the start command uses /, ({ input }) => ({ title: 'The start command cannot run', detail: sentence(input), fix: VARIABLES })],
  [/^the (?:request|header \S+) /, ({ input }) => ({ title: 'The request cannot be sent', detail: sentence(input), fix: VARIABLES })],
  [/^the service has no source/, () => ({ title: 'There is nothing to deploy yet', detail: 'Connect a repository or an image.', fix: SOURCE })],
  [/^the function has no files yet/, () => ({ title: 'The function has no code yet', fix: { label: 'Write It', tab: 'code' } })],
  [/^preparing the function failed \(exit code (\d+)\)(?:; it last printed: ([\s\S]+))?/, ([, code, line]) => ({ title: 'The function could not be prepared', detail: line ? undefined : exit(code), line, fix: { label: 'Edit Code', tab: 'code' } })],
  [/^this server's agent is older than ([^:]+)/, () => ({ title: 'Its server needs an update first', fix: { label: 'Updates', pane: 'updates' } })],
  [/^the previous deployment did not stop within 2 minutes/, () => ({ title: 'The previous deployment did not stop', detail: 'Its volume can only be used by one at a time.' })],
  [/^server offline: the (?:server|node) holding this service's volume is offline/, () => ({ title: 'The server its volume is on does not answer', fix: { label: 'Servers', servers: true } })],
  [/^server offline: ([\s\S]*)$/, ([, why]) => ({ title: 'No server could take it', detail: sentence(why), fix: { label: 'Servers', servers: true } })],
  [/^(?:deployment failed: )?(?:container was killed: )?out of memory/, () => ({ title: 'It ran out of memory', fix: MEMORY })],
  [/^deployment failed: [\s\S]*exec:? "?(?:\/bin\/)?sh"?(?: failed)?: .*(?:no such file|not found)/i, () => ({ title: 'This image has no shell, so it cannot run a start command', fix: START })],
  [/^deployment failed: container exited with code 0\b/, () => ({ title: 'It finished at once', detail: 'Nothing in it keeps running.', fix: COMMAND })],
  [/^deployment failed: container exited with code (\d+)(?:; it last printed: ([\s\S]+))?/, ([, code, line]) => ({ title: 'It stopped while starting', detail: line ? undefined : exit(code), line, fix: fixOfLine(line) ?? (code === '127' ? START : undefined) })],
  [/^(?:deployment failed: )?the container could not start: ([\s\S]*)$/, ([, why]) => ({ title: 'The container could not start', detail: sentence(why) })],
  [/^deployment failed: the container crashed (\d+) times while starting(?:; (?:it last printed: ([\s\S]+)|check the deploy logs))?/, ([, n, line]) => ({ title: 'It keeps stopping while it starts', detail: line ? undefined : `${n} times in a row.`, line, fix: fixOfLine(line) })],
  [/^deployment failed: not healthy before timeout: health check (\S+) returned (\d+)(?:; it last printed: ([\s\S]+))?/, ([, path, code, line]) => ({ title: 'It never passed its health check', detail: `${path} answered ${code}.`, line, fix: CHECK })],
  [/^deployment failed: not healthy before timeout: health check \S+ Get [^;]*?:(\d+): connect: connection refused(?:; it last printed: ([\s\S]+))?/, ([, port, line]) => ({ title: `Nothing answers on port ${port}`, line, fix: PORT })],
  [/^deployment failed: not healthy before timeout: health check (\S+?):? ([\s\S]*?)(?:; it last printed: ([\s\S]+))?$/, ([, path, why, line]) => ({ title: `Nothing answered at ${path}`, detail: /refused/.test(why) ? 'Nothing listens on its port.' : /timeout|deadline/i.test(why) ? 'It took too long.' : sentence(why), line, fix: /refused/.test(why) ? PORT : CHECK })],
  [/^deployment failed: not healthy before timeout: port (\d+) is not accepting[^;]*(?:; it listens on ([\d, ]+))?(?:; it last printed: ([\s\S]+))?/, ([, port, there, line]) => ({ title: `Nothing answers on port ${port}`, detail: there && `It listens on ${there}.`, line, fix: there ? portFix(Number.parseInt(there)) : PORT })],
  [/^deployment failed: not healthy before timeout: health command exited with code (\d+)(?:: ([\s\S]+))?/, ([, code, line]) => ({ title: 'It never passed its health check', detail: line ? undefined : exit(code), line, fix: CHECK })],
  [/^deployment failed: not healthy before timeout: ([\s\S]*?)(?:; it last printed: ([\s\S]+))?$/, ([, why, line]) => ({ title: 'It was not ready in time', detail: sentence(why), line, fix: CHECK })],
  [/^deployment did not become healthy in time/, () => ({ title: 'It was not ready in time', fix: CHECK })],
  [/^exited with code 0\b/, () => ({ title: 'It stopped by itself', detail: 'It ended without an error, so it was not started again.', fix: RESTART })],
  [/^exited with code (\d+)/, ([, code]) => ({ title: 'It stopped by itself', detail: exit(code) })],
  [/^not responding to its health check/, () => ({ title: 'It stopped answering its health check' })],
  [/^CI failed(?:: ([\s\S]+))?$/, ([, checks]) => ({ title: 'Its checks failed', detail: checks && `${capital(listed(checks.replace(/ \([\w ]+\)/g, '').split(', ')))} did not pass.`, fix: { label: 'View Checks', checks: true } })],
  [/^CI did not finish within (.+)$/, ([, time]) => ({ title: 'Its checks did not finish', detail: `They had ${time}.`, fix: { label: 'View Checks', checks: true } })],
  [/^Servera cannot read this commit's checks:? ?([\s\S]*)$/, ([, why]) => ({ title: 'Its checks cannot be read', detail: sentence(why), fix: ACCESS })],
]

/** The line that names an error, among what the app printed while a page was opened. */
export const telling = (lines: string[] = []): string | undefined =>
  (lines.find((l) => /^(?:Uncaught )?[\w$.:]*(?:Error|Exception): ./.test(l)) ?? lines.find((l) => /error|exception|panic|fatal/i.test(l)))?.trim()

/** Why a deployment did not make it, or stopped: null when nothing is wrong with it. */
export function problemOf(d: Deployment): Problem | null {
  const detail = d.statusDetail
  const held = heldFor(detail)
  if (held) return { title: 'Held back', detail: sentence(held), line: telling(d.check?.pages.find((p) => p.broken)?.lines), held: true }
  const checks = d.status === 'skipped' && /^(CI |Servera cannot read)/.test(detail)
  if (d.status !== 'failed' && d.status !== 'crashed' && !checks) return null
  for (const [re, say] of rules) {
    const m = re.exec(detail)
    if (m) return inItsPlace(say(m), d.config)
  }
  const file = /^(\S+\.(?:json|toml|ya?ml)): ([\s\S]+)$/.exec(detail)
  if (file) return { title: `${file[1]} has a mistake`, detail: sentence(file[2]) }
  const why = detail.replace(/^deployment failed: /, '')
  return { title: d.status === 'crashed' ? 'It stopped by itself' : 'The deployment failed', detail: why ? sentence(why) : undefined }
}

/** A function is mended in its code, and an image has no build. One that ends at once has an image that does, or a command. */
function inItsPlace(p: Problem, config: ServiceConfig): Problem {
  if (p.fix === COMMAND) {
    if (config.source.type === 'code') return { ...p, fix: { label: 'Edit Code', tab: 'code' } }
    if (startText(config.deploy)) return { ...p, fix: START }
    return config.source.type === 'image' ? { ...p, detail: 'Nothing in this image keeps running.' } : p
  }
  // A serverless function has no restart policy: it runs while requests come.
  if (p.fix === RESTART && config.source.type === 'code' && config.deploy.scale) return { ...p, fix: undefined }
  // Its image is Servera's own: there is none to change.
  if (config.source.type === 'http' && p.fix === SOURCE) return { ...p, fix: undefined }
  if (!p.fix || !('section' in p.fix) || config.source.type === 'repo') return p
  // Files deployed from a computer have this one of the build's settings too.
  if (p.fix.target === 'build.buildServer' ? config.source.type === '' : p.fix.section !== 'build') return p
  return { ...p, fix: config.source.type === 'code' ? { label: 'Edit Code', tab: 'code' } : undefined }
}

/**
 * The same in one line, for a row: what the app said itself, else what is known. One that kept running and
 * was never ready did not say why: its last line may be "Listening on :80".
 */
export function reasonOf(d: Deployment): string | null {
  const p = problemOf(d)
  // Of one that was held back the page says more than the app: that it is not live comes first.
  if (p?.line && !p.held && !/not healthy before timeout: (?!health command)/.test(d.statusDetail)) return p.line
  return p && (p.detail ? `${p.title}. ${p.detail}` : p.title)
}

/**
 * Whether it was held back and can still go live as it is: nothing newer is live or on its way
 * (NewerDeployment in internal/server/store.go).
 */
export const canGoAnyway = (d: Deployment, all: Deployment[]): boolean =>
  !!heldFor(d.statusDetail) && !all.some((x) => Date.parse(x.createdAt) > Date.parse(d.createdAt) && (x.status === 'active' || x.status === 'crashed' || (x.status !== 'waiting' && isInProgress(x.status))))

/**
 * The secrets a person can say are meant to be public, when they are all it was held back for. Three of
 * them at once are a mistake, not a choice, and the source code (.git) is no variable.
 */
export function meantPublic({ check }: Deployment): string[] {
  const names = [...new Set((check?.leaks ?? []).filter((l) => !l.before).map((l) => l.name))]
  return names.length > 2 || names.includes('.git') || check?.pages.some((p) => p.broken) ? [] : names
}

/** The secrets everybody can read of the version that serves, but for those meant to be public. */
export const shownSecrets = ({ status, check }: Deployment, isPublic: string[] = []) => (status === 'active' ? (check?.leaks ?? []) : []).filter((l) => !isPublic.includes(l.name))

/**
 * The failure that is still one: the newest, as long as nothing has been live since. An older one is past,
 * however it ended. `rows` are newest first.
 */
export function brokenNow(rows: Deployment[]): Deployment | undefined {
  const last = rows.find((d) => d.status === 'active' || d.status === 'removed' || problemOf(d))
  return last && problemOf(last) ? last : undefined
}

const BY_HAND = 'stopped by user'

/** Stopped by a person, and nothing took its place since: it is still the service's own, `current`. */
export const isStopped = (d: Deployment, current: Pick<Deployment, 'id'> | null | undefined) => d.status === 'removed' && d.statusDetail === BY_HAND && d.id === current?.id

/** Its image is fetched, not built: it names one, or is a request, which Servera has one for (ADR 0118). */
const isFetched = (d: Deployment) => (d.config.source.type === 'image' || d.config.source.type === 'http') && !d.source.upload

/** Its word: "Live", "Building", "Failed"; "Stopped" while the service is stopped with it. An image is not built. */
export const wordOf = (d: Deployment, current?: Pick<Deployment, 'id'> | null): Word =>
  isStopped(d, current) ? serviceWords.stopped : deploymentStatusInfo(d.status !== 'building' ? d.status : d.statusDetail.startsWith('Waiting for ') ? 'queued' : isFetched(d) && !d.source.commit ? 'deploying' : 'building')

/** What else its word leaves open: "Cancelled for a newer one", "Removed, live for 20 hr", or when it crashed. */
export function asideOf(d: Deployment, now = Date.now()): string {
  const why = d.statusDetail
  if (d.status === 'crashed') return relativeTime(d.updatedAt, now)
  if (d.status === 'cancelled') return /superseded/i.test(why) ? 'for a newer one' : ''
  if (d.status === 'skipped') return /newer commit/i.test(why) ? 'for a newer commit' : ''
  if (d.status !== 'removed') return ''
  if (why.startsWith('moving to ')) return `to move to ${why.slice(10)}`
  if (why && why !== BY_HAND && !why.startsWith('replaced by a newer')) return why
  return d.liveAt ? `live for ${duration(Date.parse(d.updatedAt) - Date.parse(d.liveAt))}` : ''
}

/** The port a starting deployment was asked at and does not listen on: the app may use another one. */
export const silentPort = (d: Deployment): string | undefined => /^(?:port (\d+) is not accepting|health check .*:(\d+): connect: connection refused)/.exec(d.statusDetail)?.slice(1).find(Boolean)

/**
 * What it waits for or has found so far: the names of its checks alone, since its word says that it waits;
 * "Waiting for Postgres"; "Port 9999 does not answer"; "Copying the data to hel1-b: 72 MB of 118 MB".
 */
export function waitsFor(d: Deployment): string {
  const { status, statusDetail: said } = d
  if (status === 'waiting') return capital(said.replace(/^Waiting for (.*)$/, (_, names: string) => (/^(CI|Checks)$/.test(names) ? '' : listed(names.split(', ')))))
  const port = silentPort(d)
  if (port) return `Port ${port} does not answer`
  const check = /^health check (\S+?):? (returned \d+|.*)/.exec(said)
  if (check) return check[2].startsWith('returned ') ? `${check[1]} answers ${check[2].slice(9)}` : `${check[1]} does not answer`
  // Its steps say so already, and when it is checked that is over.
  return said === 'starting containers' ? '' : capital(said)
}

// ---- how far it is ------------------------------------------------------------------------------

/** What its clock counts from: the build's start, as on the map, or the wait before it. */
export const runningSince = (d: Deployment) => Date.parse(d.buildStartedAt ?? d.createdAt)

export interface Step {
  id: 'move' | 'build' | 'prepare' | 'start' | 'check' | 'live'
  label: string
  state: 'done' | 'now' | 'later' | 'failed' | 'held' | 'stopped'
  /** How long it took, in ms, once it is over. */
  took?: number
  /** Its first line in the log. */
  seq?: number
}

const time = (iso: string | null | undefined) => (iso ? Date.parse(iso) : undefined)

/**
 * The steps of a deployment and how long each took. The server records when it was built, started and
 * live; what lies between (the command before it starts, the check) is where the log says it began. While
 * it is under way the steps to come are there too; once it is over, only those it took.
 */
export function stepsOf(d: Deployment, lines: DeploymentLogLine[]): Step[] {
  const busy = isInProgress(d.status)
  const began = time(d.buildStartedAt)
  const started = time(d.startedAt)
  const live = time(d.liveAt)
  const over = busy ? undefined : (live ?? time(d.finishedAt) ?? time(d.updatedAt))
  const at = (l: DeploymentLogLine | undefined) => (l ? Date.parse(l.ts) : undefined)
  const first = (from: number | undefined, test: (l: DeploymentLogLine) => boolean) => (from === undefined ? undefined : lines.find((l) => Date.parse(l.ts) >= from && test(l)))

  // The build ends at the deploy's first words; the lines a deployment ends with are not among them.
  const next = first(began, (l) => l.stream === 'deploy' && !/^(✖|Cancelled|Superseded)/.test(l.line))
  const prepare = first(began, (l) => /^(Running pre-deploy command|Pre-deploy command from the Procfile): /.test(l.line))
  const check = first(started, (l) => l.line.startsWith('Checking '))
  const start = prepare ? first(at(prepare), (l) => l.stream === 'deploy' && l.line.startsWith('Starting ')) : next
  const built = at(next) ?? (started !== undefined || live !== undefined ? time(d.buildFinishedAt) : undefined)

  const job = !!d.config.deploy.cronSchedule
  const steps: Array<Omit<Step, 'state' | 'took'> & { from?: number; to?: number }> = [
    ...(d.trigger === 'move' && d.status === 'moving' ? [{ id: 'move' as const, label: 'Move', from: time(d.createdAt) }] : []),
    { id: 'build', label: isFetched(d) ? 'Pull' : 'Build', from: began, to: built, seq: lines[0]?.seq },
    ...((d.config.deploy.preDeployCommand || d.source.release || prepare) && !(over !== undefined && !prepare) ? [{ id: 'prepare' as const, label: 'Pre-Deploy', from: at(prepare), to: at(start) ?? started, seq: prepare?.seq }] : []),
    ...(job
      ? []
      : [
          { id: 'start' as const, label: 'Start', from: prepare ? (at(start) ?? started) : built, to: at(check) ?? live, seq: start?.seq },
          { id: 'check' as const, label: 'Check', from: at(check), to: live, seq: check?.seq },
        ]),
  ]
  // The step it is in, or where it ended: the last one that began.
  const reached = steps.filter((s) => s.from !== undefined)
  const last = reached[reached.length - 1]
  if (!busy) {
    const end = heldFor(d.statusDetail) ? 'held' : d.status === 'failed' ? 'failed' : d.status === 'cancelled' ? 'stopped' : 'done'
    return reached.map(({ from, to, ...s }) => ({ ...s, state: s.id === last.id && live === undefined ? end : 'done', took: Math.max(0, (to ?? over ?? from!) - from!) }))
  }
  return [
    ...steps.map(({ from, to, ...s }): Step => {
      if (from === undefined) return { ...s, state: 'later' }
      if (s.id === last?.id) return { ...s, state: 'now' }
      return { ...s, state: 'done', took: Math.max(0, (to ?? from) - from) }
    }),
    { id: 'live', label: 'Live', state: 'later' },
  ]
}

/** How far around the ring is: for one that ended before it was live, where it stopped. */
export function reachOf(steps: Step[]): number {
  const last = steps[steps.length - 1]?.id
  return last === 'check' ? 0.8 : last === 'start' ? 0.6 : last === 'prepare' ? 0.5 : last === 'build' ? 0.35 : 0.12
}

// ---- its settings -------------------------------------------------------------------------------

/** The settings a service runs with; before its first deployment, those it will. A schedule that is only saved starts nothing yet. */
export const runsWith = ({ config, deployment: d }: Pick<CanvasService, 'config' | 'deployment'>): ServiceConfig => (d && d.status !== 'removed' ? d.config : config)

type Runs = Pick<CanvasService, 'config' | 'deployment'>

/** Whether its runs send a request (ADR 0118): a directory deployed over it runs instead. */
export const sendsRequest = (node: Runs): boolean => runsWith(node).source.type === 'http' && !node.deployment?.source.upload

/** Whether its schedule starts nothing: a preview would send the request its production sends (onlyByHandSQL in internal/server/store.go). */
export const onlyByHand = (node: Runs, { preview }: Pick<Environment, 'preview'>): boolean => !!preview && sendsRequest(node)

/** Said where its schedule would be. */
export const ONLY_BY_HAND = 'Only with Run Now in a preview'

/** Whether it served once: only such a one can be put back. */
export const wasLive = (d: Deployment) => !!d.liveAt || (d.status === 'removed' && !!d.startedAt)

const builders: Record<string, string> = { railpack: 'Railpack', dockerfile: 'Dockerfile', static: 'Static files' }
const restarts: Record<string, string> = { always: 'Always', never: 'Never' }
const lower = (s: string) => s.charAt(0).toLowerCase() + s.slice(1)

export interface Setting {
  name: string
  value: string
  /** What it is today, when that is something else. */
  now?: string
}

/** The settings a deployment ran with that were not left to Servera, or are not today. */
export function settingsOf(then: ServiceConfig, now: ServiceConfig): Setting[] {
  const today = named(now)
  return Object.entries(named(then)).flatMap(([path, value]) => {
    const [name, other] = [settingLabel(path), today[path]]
    if (value === other) return value ? [{ name, value: brief(path, value) }] : []
    return [{ name, value: brief(path, value, other) || unsetValue(path), now: brief(path, other, value) || lower(unsetValue(path)) }]
  })
}

/** By the names Settings has for them. */
function named({ source, build, deploy, networking }: ServiceConfig): Record<string, string> {
  const all: Record<string, string | number | undefined | null> = {
    'source.image': source.type === 'image' ? source.image : '',
    'source.branch': source.type === 'repo' ? source.branch : '',
    'source.rootDir': source.rootDir,
    'source.watchPaths': source.watchPaths?.join(', '),
    'source.runtime': [source.runtime, source.runtimeVersion].filter(Boolean).join(' '),
    'source.request.url': source.request?.url,
    'source.request.method': source.request?.method,
    'source.request.headers': source.request?.headers?.join(', '),
    'source.request.body': source.request?.body,
    'source.request.retries': source.request?.retries,
    'source.request.timeoutSeconds': source.request?.timeoutSeconds && `${source.request.timeoutSeconds} s`,
    'build.builder': builders[build.builder ?? ''],
    'build.dockerfilePath': build.dockerfilePath,
    'build.staticDir': build.staticDir,
    'build.buildCommand': build.buildCommand,
    'build.buildServer': build.buildServer ? 'On' : '',
    'deploy.preDeployCommand': deploy.preDeployCommand,
    'deploy.startCommand': startText(deploy),
    'networking.port': networking.port,
    'deploy.healthcheckPath': deploy.healthcheckPath,
    'deploy.healthcheckCommand': deploy.healthcheckCommand,
    'deploy.healthcheckTimeout': deploy.healthcheckTimeout && `${deploy.healthcheckTimeout} s`,
    'deploy.cronSchedule': deploy.cronSchedule,
    'deploy.replicas': deploy.replicas && deploy.replicas > 1 ? deploy.replicas : '',
    'deploy.resources.cpus': deploy.resources.cpus && cores(deploy.resources.cpus),
    'deploy.resources.memoryMB': deploy.resources.memoryMB && megabytes(deploy.resources.memoryMB),
    'deploy.restartPolicy': restarts[deploy.restartPolicy ?? ''],
    'deploy.maxRestarts': deploy.maxRestarts,
    'deploy.user': deploy.user,
    'deploy.workingDir': deploy.workingDir,
  }
  return Object.fromEntries(Object.entries(all).map(([path, value]) => [path, value ? String(value) : '']))
}
