import type { Tone } from '@/components/Pane'
import { bytes, percent, relativeTime } from '@/lib/format'
import type { ClusterNode, Need, NodeContents, StorageHealth, UpgradeInfo } from '@/lib/types'
import { mounts } from '@/lib/volumes'

const GB = 2 ** 30

/** What a server is asked about: each a meter, and each its last day. */
export type Measure = 'cpu' | 'memory' | 'disk'
export const MEASURES: Array<{ id: Measure; label: string }> = [
  { id: 'cpu', label: 'CPU' },
  { id: 'memory', label: 'Memory' },
  { id: 'disk', label: 'Disk' },
]

/** How full each is, in percent; undefined where the server has not said. */
export function usage(n: ClusterNode): Record<Measure, number | undefined> {
  const c = n.capacity ?? {}
  const share = (used: number | undefined, of: number | undefined) => (used != null && of ? (used / of) * 100 : undefined)
  return {
    cpu: c.cpuPercent,
    memory: share(c.memoryUsed, c.memoryBytes),
    disk: share(diskUsed(n), c.diskBytes),
  }
}

export const share = (value: number | undefined) => (value == null ? '—' : percent(value))

export function diskUsed(n: ClusterNode): number | undefined {
  const c = n.capacity ?? {}
  return c.diskBytes != null && c.diskFree != null ? c.diskBytes - c.diskFree : undefined
}

// ---- what is wrong ----------------------------------------------------------------------------

export interface Trouble {
  id: 'mesh' | 'disk' | 'disk-soon' | 'memory' | 'failing-disk' | 'raid' | 'builds' | 'version'
  tone: 'danger' | 'warning'
  title: string
  detail?: string
  /** A meter shows it already. */
  metered?: boolean
}

/** What Servera tells about its servers beside their own figures. */
export interface Told {
  /** The rows of the one list: only it knows how fast a disk fills up, or that an update left a server behind. */
  rows?: Need[]
  /** The server that is being updated now: it restarts, which is not trouble. */
  updating?: string
}

/**
 * What is wrong with a server that answers, worst first. The limits and the words are those of the
 * one list (internal/server/needsources.go), so that the bar, the list and the page agree.
 */
export function troubles(n: ClusterNode, told: Told = {}): Trouble[] {
  const c = n.capacity ?? {}
  const out: Trouble[] = []
  // No handshake with these servers for minutes (ADR 0085).
  if (n.meshUnreachable?.length)
    out.push({
      id: 'mesh',
      tone: 'danger',
      title: `Cannot reach ${n.meshUnreachable.join(', ')}`,
      detail: 'Services here do not reach those there. Check that UDP can leave this server.',
    })
  if (c.diskFree != null && c.diskBytes && (c.diskFree < c.diskBytes * 0.1 || c.diskFree < 5 * GB))
    out.push({
      id: 'disk',
      tone: c.diskFree < GB ? 'danger' : 'warning',
      title: 'The disk is almost full',
      detail: `${bytes(c.diskFree)} left. Backups, builds and databases fail when it is full.`,
      metered: true,
    })
  for (const d of c.storage?.disks ?? [])
    if (failing(d)) out.push({ id: 'failing-disk', tone: 'warning', title: 'A disk shows signs of failing', detail: `${d.device}: ${d.problem || 'its own check failed'}.` })
  for (const a of c.storage?.arrays ?? [])
    if (degraded(a))
      out.push({
        id: 'raid',
        tone: 'warning',
        title: 'A mirrored disk is missing',
        detail: `${a.name} runs on ${a.active} of ${a.devices} disks${a.sync ? `, ${a.sync}.` : ': the next one that fails takes the data with it.'}`,
      })
  if (c.memoryUsed != null && c.memoryBytes && c.memoryUsed > c.memoryBytes * 0.95)
    out.push({ id: 'memory', tone: 'warning', title: 'Short of memory', detail: 'Apps are stopped when it runs out.', metered: true })
  const row = (id: 'disk-soon' | 'version') => told.rows?.find((r) => r.id === `server-${id}:${n.id}`)
  const soon = row('disk-soon')
  const old = row('version')
  if (n.buildServer && !n.canBuild) out.push({ id: 'builds', tone: 'warning', title: 'No other server runs what it builds', detail: c.arch && `It is ${c.arch}.` })
  if (soon) out.push({ id: 'disk-soon', tone: 'warning', title: soon.title.replace(`The disk of ${n.name}`, 'The disk'), detail: soon.detail })
  if (old) out.push({ id: 'version', tone: 'warning', title: 'Runs an older Servera', detail: old.detail?.replaceAll('-', '\u2011') })
  return out.sort((a, b) => Number(b.tone === 'danger') - Number(a.tone === 'danger'))
}

export const inTone = { danger: 'text-danger', warning: 'text-warning' }

/** The colour of a meter and its figure: that of the trouble it is about, and none while there is none. */
export const toneOf = (measure: Measure, found: Trouble[]): Trouble['tone'] | undefined =>
  found.find((t) => t.id === measure || (measure === 'disk' && t.id === 'disk-soon'))?.tone

type DiskHealth = NonNullable<StorageHealth['disks']>[number]
type RaidArray = NonNullable<StorageHealth['arrays']>[number]
const failing = (d: DiskHealth) => !d.passed || !!d.problem
const degraded = (a: RaidArray) => a.active < a.devices

export interface DiskFact {
  name: string
  says: string
  /** The disks it is about, for whoever points at it. */
  title?: string
  wrong?: boolean
}

const line = (...parts: Array<string | false | undefined>) => parts.filter(Boolean).join(' · ')
const worn = (percent: number) => `${percent}%\u00a0worn`

/** A server's disks in as few lines as they need: what is well together, the rest one by one. */
export function diskFacts(s: StorageHealth | undefined, now = Date.now()): DiskFact[] {
  const arrays = s?.arrays ?? []
  const disks = s?.disks ?? []
  const level = (a: RaidArray) => a.level.toUpperCase().replace('RAID', 'RAID ')
  const model = (d: DiskHealth) => line(d.device, d.model)
  const out: DiskFact[] = []
  for (const a of arrays)
    if (degraded(a) || a.sync) out.push({ name: a.name, says: line(degraded(a) ? `${a.active} of ${a.devices} disks` : 'Healthy', level(a), a.sync), wrong: degraded(a) })
  const whole = arrays.filter((a) => !degraded(a) && !a.sync)
  if (whole.length) out.push({ name: [...new Set(whole.map(level))].join(', '), says: 'Healthy', title: whole.map((a) => a.name).join(', ') })
  for (const d of disks) if (failing(d)) out.push({ name: d.device, says: line(d.problem || 'Failing', d.wearPercent != null && worn(d.wearPercent)), title: d.model, wrong: true })
  const well = disks.filter((d) => !failing(d))
  const wear = well.flatMap((d) => (d.wearPercent == null ? [] : [d.wearPercent]))
  const most = Math.max(...wear)
  if (well.length)
    out.push({
      name: well.length < disks.length ? 'Other disks' : 'Disks',
      says: line(`${well.length} healthy`, wear.length > 0 && `${wear.some((w) => w < most) ? 'up to ' : ''}${worn(most)}`),
      title: well.map(model).join('\n'),
    })
  // They are checked every hour (docs/guides/disks.md): said only once that stopped.
  if (disks.length && s?.smartCheckedAt && now - new Date(s.smartCheckedAt).getTime() > 24 * 3_600_000) out.push({ name: 'Disks last checked', says: relativeTime(s.smartCheckedAt, now) })
  return out
}

// ---- how it is --------------------------------------------------------------------------------

export interface Standing {
  tone: Tone
  /** Said beside the name; nothing when it is simply online. */
  word?: string
  /** Something is under way: its dot moves. */
  busy?: boolean
  /** It answers, so its figures are of now. */
  answers: boolean
}

/** A server that lost its connection is taken for restarting this long, as the alerts do. */
const RESTART_MS = 120_000

/** How a server is, in one word. No other place works this out for itself. */
export function standing(n: ClusterNode, told: Told = {}, now = Date.now()): Standing {
  if (n.status === 'pending') return { tone: 'warning', word: 'Waiting to join', busy: true, answers: false }
  if (told.updating === n.name) return { tone: 'warning', word: 'Updating', busy: true, answers: n.online }
  if (!n.online) {
    if (n.lastSeenAt && now - new Date(n.lastSeenAt).getTime() < RESTART_MS) return { tone: 'warning', word: 'Reconnecting', busy: true, answers: false }
    return { tone: 'danger', word: offlineSince(n.lastSeenAt, now), answers: false }
  }
  const wrong = troubles(n, told)
  if (wrong.length) return { tone: wrong[0].tone, word: wrong.find((t) => !t.metered)?.title, answers: true }
  if (n.buildServer) return { tone: 'success', word: 'Build server', answers: true }
  if (!n.schedulable) return { tone: 'success', word: 'Takes no new services', answers: true }
  return { tone: 'success', answers: true }
}

function offlineSince(at: string | null, now: number): string {
  const ago = relativeTime(at, now)
  if (!at) return 'Offline'
  return ago.endsWith(' ago') ? `Offline for ${ago.slice(0, -4)}` : `Offline since ${ago}`
}

/** Whether services can be put on it now: what the server asks before it picks one (nodes.go, takesWork). */
export const takesWork = (n: ClusterNode) => n.online && n.schedulable && !behindRouter(n)

/**
 * What becomes of what runs on a server that is away (docs/guides/servers.md, "When a server is
 * lost"): what keeps no data starts on the others, except off a server behind a router.
 */
export function meanwhile(n: ClusterNode, contents: NodeContents | undefined, canMove: boolean, servers: ClusterNode[] = []): string | undefined {
  // Known also when Servera restarted since: no other build server is there to build instead.
  const builds = n.buildServer && !!contents?.buildsFor.length && !servers.some((s) => s.id !== n.id && s.buildServer && s.online) && 'What is built on it cannot be deployed until it is back.'
  return [runsMeanwhile(n, contents, canMove, !!builds), builds].filter(Boolean).join(' ') || undefined
}

function runsMeanwhile(n: ClusterNode, contents: NodeContents | undefined, canMove: boolean, builds: boolean): string | undefined {
  if (!contents?.reported) return undefined
  if (!contents.services.length) return contents.volumes.length || builds ? undefined : 'Nothing waits for it.'
  if (behindRouter(n) || !canMove) return 'Its services start again when it is back.'
  const keep = contents.services.filter((s) => contents.volumes.some((v) => mounts(s.serviceId, v) && v.environmentId === s.environmentId)).length
  if (keep === 0) return 'Its services start on your other servers.'
  if (keep === contents.services.length) return 'Its services wait for it: their data is there.'
  return 'Its services with a volume wait for it. The others start on your other servers.'
}

export const updatingNow = (u: UpgradeInfo | undefined) => (u?.nodesRunning ? u.nodesCurrent : undefined)

const order: Record<Tone, number> = { danger: 0, warning: 1, change: 1, neutral: 2, success: 3 }

/** Trouble first, then what is on its way, then what is held back, then by name. */
export function inOrder(nodes: ClusterNode[], told?: Told): ClusterNode[] {
  const rank = (n: ClusterNode) => {
    const s = standing(n, told)
    const calm = s.tone === 'success' && (!s.word || n.buildServer)
    return order[s.tone] * 2 + (s.busy || calm ? 1 : 0)
  }
  return [...nodes].sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name, undefined, { numeric: true }))
}

// ---- where it is ------------------------------------------------------------------------------

/** A server behind a router (ADR 0085): nothing on the internet reaches it. */
export const behindRouter = (n: Pick<ClusterNode, 'public'>) => n.public === false

/** The address a server is reached at from outside: its own, else its private network's outer one. */
export function publicAddress(n: ClusterNode): string {
  if (behindRouter(n) || n.tunnel) return ''
  return n.address || n.meshEndpoint?.replace(/:\d+$/, '') || ''
}

export const meshAddress = (n: ClusterNode) => (n.meshIndex != null ? `10.127.0.${n.meshIndex}` : '')

/** Where a server without a public address is, in words. */
export const whereabouts = (n: ClusterNode) => (n.tunnel ? 'Cloudflare Tunnel' : behindRouter(n) ? 'Behind a router' : '')

/** A free name for one more server. */
export function nextName(taken: string[]): string {
  let n = taken.length + 1
  while (taken.includes(`server-${n}`)) n++
  return `server-${n}`
}
