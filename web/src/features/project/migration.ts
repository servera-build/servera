import { names } from '@/features/railway/whatComes'
import { count, pluralize } from '@/lib/format'
import { serves, serviceWord } from '@/lib/status'
import { SOURCES } from '@/features/railway/sources'
import type { CanvasService, Cutover, CutoverPlan, Migration, MigrationCopy, MigrationEnv } from '@/lib/types'

/*
 * A move from Railway as a person follows it (experience.md, "Moving from Railway"): each step is read
 * from how things are, none is ticked by hand.
 */

type StepId = 'import' | 'data' | 'services' | 'switch' | 'finish'

export interface Step {
  id: StepId
  title: string
  state: 'done' | 'now' | 'later'
  /** What a done step is worth saying afterwards, or when it was; `detail` for whoever wants the numbers. */
  result?: { text?: string; at?: string; tone?: 'warning'; detail?: string[] }
}

export interface Moving {
  steps: Step[]
  now: Step
  done: number
  /** Work is under way, or something went wrong. */
  tone?: 'warning' | 'danger'
  /** What the data step is made of. */
  data: Copying[]
  /** A command for Dokploy's server is out, and more is to come of it. */
  waiting: boolean
}

/** Where the panel remembers, per project, whether it is open. */
const foldKey = (projectId: string) => `servera.migration.${projectId}.folded`
export const stepsOpen = (projectId: string) => localStorage.getItem(foldKey(projectId)) === '0'
export const rememberStepsOpen = (projectId: string, open: boolean) => localStorage.setItem(foldKey(projectId), open ? '0' : '1')

/** The databases whose data the move copies. */
export const copiedDatabases = (env: MigrationEnv) => env.services.filter((s) => s.engine !== undefined)

const copyOf = (env: MigrationEnv, serviceId: string, path = ''): MigrationCopy | undefined => env.copies.find((c) => c.serviceId === serviceId && (c.path ?? '') === path)

export interface Copying {
  id: string
  serviceId: string
  name: string
  state: 'none' | MigrationCopy['state']
  since?: string
  error?: string
}

/** Each database, and each volume that can be copied, with how its copy stands. */
export function copies(env: MigrationEnv): Copying[] {
  const all = env.services.flatMap((s) => [...(s.engine ? [{ ...s, path: '' }] : []), ...(s.volumes ?? []).map((path) => ({ ...s, path }))])
  return all.map((d) => {
    const c = copyOf(env, d.serviceId, d.path)
    return { id: d.serviceId + d.path, serviceId: d.serviceId, name: `${d.name} ${d.path}`.trim(), state: c?.state ?? 'none', since: c?.startedAt, error: c?.error }
  })
}

/** A command that was made for Dokploy's server (ADR 0123) has not sent all it is to send. */
export const commandOut = (env: MigrationEnv, now = Date.now()) => !!env.command && now < Date.parse(env.command.expiresAt)

const cleanPath = (path: string) => path.replace(/(.)\/+$/, '$1')

/** The same from Dokploy: without what was deleted here since, and what failed before is waited for again once a new command is out. */
function sent(env: MigrationEnv, services: CanvasService[], now: number): Copying[] {
  const here = new Set(services.flatMap((s) => [s.service.id, ...s.volumes.map((v) => s.service.id + cleanPath(v.mountPath))]))
  // A new command ends the copy it takes the place of, a moment after it was made.
  const since = commandOut(env, now) ? Date.parse(env.command!.madeAt) + 10_000 : 0
  return copies(env)
    .filter((d) => here.has(d.id))
    .map((d) => {
      const at = env.copies.find((c) => c.serviceId + (c.path ?? '') === d.id)?.finishedAt
      return d.state === 'failed' && at && Date.parse(at) < since ? { ...d, state: 'none', error: undefined } : d
    })
}

/** What a new command is for: each service that something is missing of, or all when nothing is. */
export function missing(data: Copying[]): Copying[] {
  const of = new Set(data.filter((d) => d.state !== 'done').map((d) => d.serviceId))
  return of.size > 0 ? data.filter((d) => of.has(d.serviceId)) : data
}

/** Imported from Dokploy before its data could be copied (v0.1.0-rc.51): nothing says what it was there. */
export const startedEmpty = (env: MigrationEnv, services: CanvasService[]) =>
  moved(env, services).filter((s) => {
    const was = env.services.find((x) => x.serviceId === s.service.id)!
    return !was.container && (was.kind === 'database' || s.volumes.length > 0)
  })

/** What the import brought into this environment, as it is on the map now. */
const moved = (env: MigrationEnv, services: CanvasService[]) => services.filter((s) => env.services.some((x) => x.serviceId === s.service.id))

/** It answers, or somebody stopped it. */
const isWell = (s: CanvasService) => serves(s.state) || s.state?.is === 'stopped'

/** The services that came over: how many of those that should run are online, and which a person has to look at. */
export function health(env: MigrationEnv, services: CanvasService[]): { all: number; well: number; busy: boolean; problems: Array<{ id: string; name: string }>; broken: boolean } {
  const ours = moved(env, services)
  const rest = ours.filter((s) => !isWell(s))
  const problems = rest.filter((s) => !serviceWord(s.state).busy)
  const running = ours.filter((s) => s.state?.is !== 'stopped').length
  return {
    all: running,
    well: running - rest.length,
    busy: rest.length > problems.length,
    problems: problems.map((s) => ({ id: s.service.id, name: s.service.name })),
    broken: problems.some((s) => serviceWord(s.state).tone === 'danger' || !!s.state?.lastFailed),
  }
}

/** Visitors of the domain come here. */
const isHere = (state: string | undefined) => state === 'live' || state === 'ready' || state === 'local'

type MovedDomain = Pick<CanvasService['domains'][number], 'id' | 'hostname' | 'dns' | 'cloudflare'> & { serviceId: string; here: boolean }

/** The domains of its own that a service brought over: what switching leads here. */
export function customDomains(env: MigrationEnv, services: CanvasService[]): MovedDomain[] {
  return moved(env, services).flatMap((s) =>
    s.domains.filter((d) => d.kind === 'custom').map((d) => ({ id: d.id, hostname: d.hostname, dns: d.dns, cloudflare: d.cloudflare, serviceId: s.service.id, here: isHere(d.dns?.state) })),
  )
}

/** After a switch, the domains whose record only the person can change and has not yet. */
export function leftByHand(env: MigrationEnv, services: CanvasService[]): MovedDomain[] {
  if (env.cutover?.state !== 'switched') return []
  const byHand = new Set(env.cutover.domains.filter((d) => d.mode === 'manual').map((d) => d.domainId))
  return customDomains(env, services).filter((d) => byHand.has(d.id) && !d.here)
}

/** After a switch, the domains Cloudflare's proxy was on for and could not be turned back on. */
export function withoutProxy(env: MigrationEnv, services: CanvasService[]): MovedDomain[] {
  const co = env.cutover
  if (co?.state !== 'switched' || !co.steps.some((s) => s.id === 'proxy' && s.state === 'failed')) return []
  const had = new Set(co.domains.filter((d) => d.proxy && d.switched).map((d) => d.domainId))
  return customDomains(env, services).filter((d) => had.has(d.id) && !!d.cloudflare?.created?.some((r) => !r.proxied))
}

/** Something a switch did still stands: domains it pointed here, apps it paused. */
export const canMoveBack = (co: Cutover | undefined) =>
  !!co && (co.state === 'switched' || co.state === 'failed') && (co.domains.some((d) => d.switched) || co.stopped.length > 0)

const MINUTE = 60_000

/** The steps of the move for one environment; undefined while its services are not known yet. */
export function readMove(env: MigrationEnv, services: CanvasService[], now = Date.now(), source: Migration['source'] = 'railway'): Moving | undefined {
  if (moved(env, services).length === 0) return undefined
  const co = env.cutover
  const domains = customDomains(env, services)
  const dbs = source === 'dokploy' ? sent(env, services, now) : copies(env)
  const waiting = source === 'dokploy' && commandOut(env, now)
  const well = health(env, services)
  const switched = co?.state === 'switched'
  const acting = co?.state === 'running' || co?.state === 'moving-back'
  // While a switch acts, failed or is done, what comes before it is behind the person.
  const past = switched || acting || co?.state === 'failed'
  // The map is read a little after the move: right after a Move Back it still has the domains here.
  const justBack = co?.state === 'moved-back' && !!co.finishedAt && now - Date.parse(co.finishedAt) < MINUTE

  const list: Array<Omit<Step, 'state'> & { done: boolean }> = [{ id: 'import', title: 'Import the project', done: true }]
  if (dbs.length > 0) {
    list.push({ id: 'data', title: 'Copy the data', done: past || (!waiting && dbs.every((d) => d.state === 'done')), result: compared(env, source, dbs) })
  }
  list.push({ id: 'services', title: 'Check the services', done: past || (well.problems.length === 0 && !well.busy) })
  // Only Railway's apps can be paused and its domains switched so far (ADR 0121).
  if (source === 'railway' && (co || domains.length > 0 || dbs.length > 0)) {
    list.push({
      id: 'switch',
      title: co?.state === 'moving-back' ? 'Move back to Railway' : domains.length > 0 ? 'Switch to Servera' : 'Copy the data a last time',
      done: switched ? leftByHand(env, services).length === 0 : !past && !justBack && domains.length > 0 && domains.every((d) => d.here),
      result: switched ? { at: co.finishedAt } : undefined,
    })
  }
  list.push({ id: 'finish', title: 'Finish the move', done: false })

  const at = list.findIndex((s) => !s.done)
  const steps = list.map(({ id, title, result }, i): Step => ({ id, title, state: i < at ? 'done' : i === at ? 'now' : 'later', ...(i < at && result && { result }) }))
  const current = steps[at]
  const tone = {
    import: undefined,
    data: dbs.some((d) => d.state === 'failed') ? 'danger' : waiting || dbs.some((d) => d.state === 'running') ? 'warning' : undefined,
    services: well.broken ? 'danger' : well.busy ? 'warning' : undefined,
    switch: co?.state === 'failed' ? 'danger' : acting ? 'warning' : undefined,
    finish: undefined,
  } as const
  return { steps, now: current, done: at, tone: tone[current.id], data: dbs, waiting }
}

const ITEMS = { postgres: ['row', 'table'], mysql: ['row', 'table'], mongo: ['document', 'collection'], redis: ['key'] }

/**
 * What counting on both sides found after the last copy. Railway's apps write on meanwhile, so a
 * difference is worth a look only once they were switched: until then it says when the copy was. Nothing
 * switches those on Dokploy, so there it is always told, with what was left out.
 */
function compared(env: MigrationEnv, source: Migration['source'], data: Copying[]): Step['result'] {
  const from = SOURCES[source].name
  const is = new Set(data.map((d) => d.id))
  const done = env.copies.filter((c) => c.state === 'done' && is.has(c.serviceId + (c.path ?? '')))
  const warnings = done.flatMap((c) => (c.warnings ?? []).map((w) => `${env.services.find((s) => s.serviceId === c.serviceId)!.name}: ${w}`))
  const all = copiedDatabases(env).filter((d) => is.has(d.serviceId)).flatMap((d) => {
    const c = copyOf(env, d.serviceId)
    return c?.state === 'done' ? [{ name: d.name, items: ITEMS[d.engine!], at: c.finishedAt, counts: (c.counts ?? []).map((n) => ({ ...n, name: n.name.replace(/^public\./, '') })) }] : []
  })
  const differ = all.flatMap((d) => d.counts).filter((c) => c.source >= 0 && c.target >= 0 && c.source !== c.target)
  if (differ.length > 0 && (source === 'dokploy' || env.cutover?.state === 'switched')) {
    return { text: `${names(differ.map((c) => c.name), 2)} ${differ.length > 1 ? 'differ' : 'differs'}`, tone: 'warning', detail: differ.map((c) => `${c.name}: ${count(c.source)} on ${from}, ${count(c.target)} here`).concat(warnings) }
  }
  if (warnings.length > 0) return { text: pluralize(warnings.length, 'warning'), tone: 'warning', detail: warnings }
  const detail = all.flatMap(({ name, items: [item, unit], counts }) => {
    const total = pluralize(counts.reduce((n, c) => n + Math.max(c.target, 0), 0), item)
    return counts.length > 0 ? [`${name}: ${unit ? `${total} in ${pluralize(counts.length, unit)}` : total}`] : []
  })
  const counted = all.length > 0 && all.every((d) => d.counts.length > 0 && d.counts.every((c) => c.source >= 0 && c.target >= 0))
  if (counted && differ.length === 0) return { text: `Same as on ${from}`, detail }
  return { at: done.map((c) => c.finishedAt ?? '').sort().at(-1), detail }
}

// ---- the switch, before it happens --------------------------------------------------------------

type PlannedDomain = CutoverPlan['domains'][number]

export interface SwitchStep {
  id: 'pause' | 'copy' | 'dns' | 'certificate' | 'proxy' | 'hand'
  title: string
  note?: string
  /** The domains the step changes, each with its records. */
  domains?: PlannedDomain[]
}

/** "about a minute", "about 12 minutes", "about 3 hours": as far as anyone can know. */
export function about(ms: number): string {
  const minutes = Math.round(ms / MINUTE)
  if (minutes <= 1) return 'about a minute'
  if (minutes < 90) return `about ${minutes} minutes`
  return `about ${Math.round(minutes / 60)} hours`
}

/** How long the databases took last time: they are copied side by side, so as long as the slowest. */
export function lastCopyTook(env: MigrationEnv | undefined): number | undefined {
  const took = (env?.copies ?? []).filter((c) => c.state === 'done' && c.finishedAt).map((c) => Date.parse(c.finishedAt!) - Date.parse(c.startedAt))
  return took.length > 0 ? Math.max(...took) : undefined
}

/** Pausing keeps what is written during the copy; without a copy, or while a person changes records, it only costs. */
export const pausesAtFirst = (plan: CutoverPlan) => plan.databases.length > 0 && !plan.domains.some((d) => d.mode === 'manual')

/** What a switch does, in order, under the same names as while it runs. */
export function switchSteps(plan: CutoverPlan, pause: boolean, copyTook: number | undefined): SwitchStep[] {
  const byServera = plan.domains.filter((d) => d.mode === 'cloudflare')
  const byHand = plan.domains.filter((d) => d.mode === 'manual')
  const proxied = byServera.filter((d) => d.proxy)
  const data = plan.databases.length > 0
  const steps: SwitchStep[] = []
  if (plan.apps.length > 0) {
    // As long as the copy takes, and a minute for the records and their certificates.
    const minutes = (data ? (copyTook ?? MINUTE) : 0) + (byServera.length > 0 ? MINUTE : 0)
    const down = byHand.length > 0 ? 'Down until you have changed the records below' : `Down for ${about(minutes)}`
    const note = pause
      ? byHand.length > 0 || !data
        ? down
        : `${down}, so that nothing written there is lost`
      : data
        ? 'No downtime, but what is written there meanwhile is left behind'
        : 'No downtime'
    steps.push({ id: 'pause', title: 'Pause the apps on Railway', note })
  }
  if (data) steps.push({ id: 'copy', title: 'Copy the data a last time', note: `${names(plan.databases, 4)}, with a backup of what is here first` })
  if (byServera.length > 0) {
    steps.push({ id: 'dns', title: 'Point the domains here', domains: byServera })
    steps.push({ id: 'certificate', title: 'Wait for the certificates' })
  }
  if (proxied.length > 0) {
    steps.push({ id: 'proxy', title: 'Turn Cloudflare’s proxy back on', note: proxied.length < byServera.length ? names(proxied.map((d) => d.hostname)) : undefined })
  }
  if (byHand.length > 0) steps.push({ id: 'hand', title: steps.length > 0 ? 'Then change these records yourself' : 'Change these records yourself', domains: byHand })
  return steps
}

/** The records a person reviewed, by domain: the server refuses when Cloudflare has others by now. */
export function reviewed(plan: CutoverPlan): Record<string, string> {
  return Object.fromEntries(plan.domains.flatMap((d) => (d.mode === 'cloudflare' && d.plan ? [[d.domainId, d.plan.hash]] : [])))
}

/** Only the environment in view has its steps here. */
export const envOf = (m: Migration | null | undefined, environmentId: string) => m?.environments.find((e) => e.environmentId === environmentId)
