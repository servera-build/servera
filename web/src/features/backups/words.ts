// What a page of backups says first: from when the data can be brought back, or what stands in the way.
import type { Tone } from '@/components/Pane'
import { ahead, nextRun } from '@/lib/cron'
import { clockTime, count, dayInWords, dayLabel, listed, pluralize, relativeTime } from '@/lib/format'
import type { Backup, BackupConfig, DatabaseEngine, ImportDBResult, RecoveryInfo, RestoreDrill, Service } from '@/lib/types'
import { storageProblem, storageReason } from '../settings/backups/problems'
import { reasonOf, restoreFailure } from './reasons'

const MINUTE = 60_000
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

/** A backup people restore. A base backup is what point-in-time recovery starts from, not one to choose. */
export const isOwn = (b: Backup) => b.kind !== 'base'
export const isRunning = (b: Backup) => b.status === 'running' || b.status === 'pending'

/** "Today, 03:17" */
export function moment(iso: string, now = Date.now()): string {
  return `${dayLabel(iso, now)}, ${clockTime(iso, { seconds: false })}`
}

/** The same inside a sentence: "today, 03:17", "12 December, 03:17". A line never breaks within it. */
export function inSentence(iso: string, now = Date.now(), { seconds = false } = {}): string {
  return `${dayInWords(iso, now)}, ${clockTime(iso, { seconds })}`.replaceAll(' ', '\u00a0')
}

/** When something began, after "since" or "from": today it is the time alone. */
export const sinceThen = (iso: string, now = Date.now()): string => (dayInWords(iso, now) === 'today' ? clockTime(iso, { seconds: false }) : inSentence(iso, now))

/** A start, to the minute, never earlier than it is: 14:02:11 is "14:03". */
export function startOf(iso: string): string {
  return new Date(Math.ceil(new Date(iso).getTime() / MINUTE) * MINUTE).toISOString()
}

/** "5 hr ago", "yesterday", "on 4 Mar 2026" */
export function when(iso: string, now = Date.now()): string {
  const r = relativeTime(iso, now)
  return /^\d+ [A-Z]/.test(r) ? `on ${r}` : r
}

const TRIGGERS: Record<string, string> = {
  manual: 'Manual',
  'pre-restore': 'Before a restore',
  'pre-import': 'Before an import',
  'pre-delete': 'Before a delete',
  'pre-move': 'Before a move',
  'pre-upgrade': 'Before an upgrade',
}

/** Why nothing can be done with it now: its server does not answer, or it does not run. */
export const whyNot = ({ away, running, name }: { away?: Away; running: boolean; name: string }): string | undefined => (away ? `${away.server} does not answer` : running ? undefined : `${name} does not run`)

/** What putting a backup back does to what is there now. */
export function consequence({ service, isVolume, users = [service.name] }: { service: Service; isVolume: boolean; users?: string[] }): string {
  if (isVolume) return `Its files become what they were then, and ${listed(users)} ${users.length > 1 ? 'stop' : 'stops'} meanwhile. What it holds now is backed up first.`
  return `Its ${thingsOf(service)} become what they were then. ${outlives(service)}`
}

const thingsOf = (s: Service) => (s.database?.engine === 'mongo' ? 'collections' : 'tables')

/** What of a database is still there after a backup was put back over it. */
export const outlives = (s: Service): string => `${s.database?.engine === 'mongo' ? 'Collections' : 'Tables'} made after that are kept. What it holds now is backed up first.`

/** Why a backup was made, when not by the schedule. */
export const triggerWord = (b: Backup): string | undefined => TRIGGERS[b.trigger]

export interface Trouble {
  id: 'restore' | 'gap' | 'backup' | 'changes' | 'base' | 'test' | 'copy' | 'log'
  words: string
  /** When it happened, or since when it has. */
  since?: string
  reason: string
  /** What still holds, where that is known better than from the backups. */
  still?: string
}

export interface Away {
  server: string
  /** When it was last heard; only the installation's admins are told. */
  since: string | null
}

export interface Protection {
  /** Newest first, as the server lists them. */
  list: readonly Backup[]
  recovery?: RecoveryInfo
  /** Newest first; undefined where restores are not tested (a volume), or not known yet. */
  drills?: readonly RestoreDrill[]
  config: BackupConfig
  /** Whether what is backed up runs: only then are backups made. */
  running: boolean
  /** The server it is on does not answer: whether it runs, nobody can say. */
  away?: Away
  /** One was asked for that the server does not list yet. */
  asked?: boolean
}

/**
 * What is wrong now, the worst first: what keeps the data from being brought back at all, then from
 * being brought back when the server is lost.
 */
export function troubles({ list, recovery, drills }: Pick<Protection, 'list' | 'recovery' | 'drills'>, now = Date.now()): Trouble[] {
  const out: Trouble[] = []
  // A restore somebody asked for: news for a day, not a state that lasts; for an hour where all is as it was.
  const restore = recovery?.restore
  const past = restore?.finishedAt ? now - Date.parse(restore.finishedAt) : Infinity
  if (restore?.finishedAt && past < DAY) {
    if (restore.error) {
      const { reason, unchanged } = restoreFailure(restore.kind, restore.error)
      const still = restore.kind === 'moment' ? 'The database itself was not changed.' : unchanged ? 'Nothing was changed.' : undefined
      if (!still || past < HOUR) out.push({ id: 'restore', words: restore.kind === 'import' ? 'The last import failed' : 'The last restore failed', since: restore.finishedAt, reason, still })
    } else if (restore.short) {
      const goes = restore.reached ? `The new database goes only up to ${inSentence(restore.reached, now, { seconds: true })}` : 'The new database ends before the moment you chose'
      out.push({ id: 'gap', words: 'The last restore ended early', since: restore.finishedAt, reason: `${goes}: a part of the log is missing.` })
    }
  }
  const own = list.filter(isOwn)
  const newest = own.find((b) => !isRunning(b))
  if (newest?.status === 'failed') out.push({ id: 'backup', words: 'The last backup failed', since: newest.createdAt, reason: reasonOf(newest.statusDetail) })
  const log = recovery?.binlog
  if (log?.enabled && log.error) out.push({ id: 'changes', words: 'Changes are not being copied', since: log.shippedAt ?? undefined, reason: reasonOf(log.error) })
  const base = list.find((b) => b.kind === 'base' && !isRunning(b))
  if (recovery?.pitr && base?.status === 'failed') out.push({ id: 'base', words: 'The last full copy failed', since: base.createdAt, reason: reasonOf(base.statusDetail) })
  const test = drills?.find((d) => d.status !== 'running')
  if (test?.status === 'failed') out.push({ id: 'test', words: 'The last test restore failed', since: test.finishedAt ?? test.startedAt, reason: reasonOf(test.detail) })
  if (recovery?.offsite) {
    const wal = recovery.walShipping
    const good = own.find((b) => b.status === 'succeeded')
    if (good?.offsiteStatus === 'failed') {
      const copied = own.find((b) => b.offsiteStatus === 'uploaded')
      out.push({ id: 'copy', words: 'Copies elsewhere are failing', since: copied?.offsiteAt ?? copied?.createdAt, reason: elsewhere(good.offsiteDetail) })
    } else if (wal?.lastError) {
      out.push({ id: 'log', words: 'Copies elsewhere are failing', since: wal.lastShippedAt ?? undefined, reason: elsewhere(wal.lastError) })
    }
  }
  return out
}

/** What keeps a copy from the storage elsewhere: most often the storage, else what is read here to copy it. */
const elsewhere = (error: string) => (storageProblem(error) ? storageReason(error) : reasonOf(error))

export interface Reach {
  /** The first moment of point-in-time recovery, when there is one to choose. */
  from?: string
  /** The last one, when it does not reach to now: the log is not copied, or the database is stopped. */
  to?: string
  /** The newest backup that can be put back. */
  good?: Backup
}

/** From when the data can be brought back. */
export function reach({ list, recovery, running, away }: Pick<Protection, 'list' | 'recovery' | 'running' | 'away'>): Reach {
  const good = list.find((b) => isOwn(b) && b.status === 'succeeded')
  if (!recovery?.pitr || !recovery.earliest) return { good }
  const log = recovery.binlog
  // A stopped database's log is only what was copied of it; without a copy it cannot be read at all.
  // One on a server that does not answer has its whole log there, up to when it was last heard.
  const to = away ? (away.since ?? null) : running ? (log?.error ? log.shippedAt : undefined) : log ? log.latest : recovery.offsite ? recovery.walShipping?.lastShippedAt : null
  if (to === null || (to && Date.parse(to) <= Date.parse(recovery.earliest))) return { good }
  return { from: recovery.earliest, to, good }
}

/** "any second since 12 December, 14:03", "any second from … to today, 09:12", after "go back to". */
export function anySecond({ from, to }: Reach, now = Date.now()): string | undefined {
  if (!from) return undefined
  const start = sinceThen(startOf(from), now)
  return to ? `any second from ${start} to ${inSentence(to, now)}` : `any second since ${start}`
}

export interface Fact {
  id: 'why' | 'still' | 'gap' | 'test' | 'start' | 'next' | 'where'
  text: string
  busy?: boolean
}

export interface Headline {
  tone: Tone
  busy?: boolean
  title: string
  /** When it happened, beside the title. */
  aside?: string
  trouble?: Trouble
  facts: Fact[]
  /** Everything else that is wrong. */
  more: Trouble[]
}

/** What goes on failing, rather than having failed once. */
const LASTING: ReadonlySet<Trouble['id']> = new Set(['changes', 'copy', 'log'])

/** "3 hr ago", or of what goes on failing "since today, 04:17": the last time it worked. */
export const troubleTime = (t: Trouble, now = Date.now()): string | undefined => t.since && (LASTING.has(t.id) ? `since ${sinceThen(t.since, now)}` : when(t.since, now))

/** The first thing a page of backups says. Never better than it is: only what was made, tested or copied counts. */
export function headline(p: Protection, now = Date.now()): Headline {
  const { list, recovery, drills, config, running } = p
  const all = troubles(p, now)
  const can = reach(p)
  const span = anySecond(can, now)
  const facts = [awayFact(p), startFact(p), gapFact(p, can), nextFact(p, can, now), testFact(drills, config, now), whereFact(p, all)].filter((f) => f !== undefined)

  const doing = recovery?.restore
  if (doing && !doing.finishedAt) {
    const what =
      doing.kind === 'import' || !doing.to
        ? undefined
        : doing.kind === 'moment'
          ? `A new database, as it was ${inSentence(doing.to, now, { seconds: true })}`
          : `The backup from ${inSentence(doing.to, now)}`
    return {
      tone: 'warning',
      busy: true,
      title: doing.kind === 'import' ? 'Importing…' : 'Restoring…',
      facts: [...(what ? [{ id: 'why' as const, text: what }] : []), { id: 'next', text: `Started ${relativeTime(doing.startedAt, now)}` }],
      more: all,
    }
  }

  const [trouble, ...others] = all
  // A reason that was just given is not given again.
  const more = others.map((t, i) => (t.reason === all[i].reason ? { ...t, reason: '' } : t))
  if (trouble) {
    return {
      tone: 'danger',
      title: trouble.words,
      // What goes on failing says below since when.
      aside: LASTING.has(trouble.id) ? undefined : troubleTime(trouble, now),
      trouble,
      facts: [stillFact(trouble, p, can, now)],
      more,
    }
  }

  if (span) return { tone: can.to ? 'neutral' : 'success', title: `Can go back to ${span}`, facts, more }
  if (can.good) return { tone: goodTone(can.good, p, now), title: `Backed up ${when(can.good.createdAt, now)}`, facts, more }
  if (p.asked || list.some((b) => isOwn(b) && isRunning(b))) return { tone: 'warning', busy: true, title: 'Making the first backup…', facts: facts.filter((f) => f.id === 'where'), more }
  return { tone: 'neutral', title: config.schedule || running === false ? 'No backup yet' : 'Not backed up', facts: facts.filter((f) => f.id !== 'test'), more }
}

/** The one thing to do first: what mends the page, and where all is well, bringing something back. */
export function firstStep(trouble: Trouble['id'] | undefined, can: Reach, may: { scheduled: boolean; storage: boolean; restore: boolean }) {
  if (trouble === 'base') return 'base'
  if (!can.from && !can.good) return may.scheduled ? 'backup' : 'daily'
  if (trouble === 'backup' || trouble === 'test') return trouble
  if ((trouble === 'copy' || trouble === 'log') && may.storage) return 'copy'
  return may.restore ? 'restore' : null
}

/** Green while the schedule keeps up; a backup older than that waits for the next one. */
function goodTone(good: Backup, { config, running }: Protection, now: number): Tone {
  if (!config.schedule || !running) return 'neutral'
  const due = nextRun(config.schedule, new Date(good.createdAt))
  return !due || now < due.getTime() + 2 * HOUR ? 'success' : 'warning'
}

/** What the last test restore showed; a failed one is a trouble. */
function testFact(drills: Protection['drills'], config: BackupConfig, now: number): Fact | undefined {
  const last = drills?.[0]
  if (!drills || last?.status === 'failed') return undefined
  if (last?.status === 'running') return { id: 'test', text: 'Testing a restore…', busy: true }
  if (last) return { id: 'test', text: `Test restore passed ${when(last.finishedAt ?? last.startedAt, now)}` }
  if (!config.schedule) return undefined
  return { id: 'test', text: (config.drillIntervalDays ?? 0) < 0 ? 'Restores are not tested' : 'No test restore yet' }
}

/** Point-in-time recovery that is on but has nothing to start from yet: that is made at once. */
function startFact({ recovery, running, config }: Protection): Fact | undefined {
  if (!running || !recovery?.pitr || recovery.earliest || recovery.archiving === false) return undefined
  if (recovery.binlog && !config.schedule) return undefined // MySQL starts from a backup, and none is made
  return { id: 'start', text: recovery.wholeSince ? 'Point-in-time recovery is starting again' : 'Point-in-time recovery is starting' }
}

/** Why nothing can be done here now. */
const awayFact = ({ away }: Protection): Fact | undefined => away && { id: 'why', text: `${away.server} does not answer` }

/** Why it reaches back less far than it is set to. */
function gapFact({ recovery }: Protection, { from }: Reach): Fact | undefined {
  return from && recovery?.wholeSince ? { id: 'gap', text: 'Before that, a part of the log is missing' } : undefined
}

/** When the next backup is made, where the last one does not say enough. */
function nextFact(p: Protection, { good, from }: Reach, now: number): Fact | undefined {
  if (from || (good && goodTone(good, p, now) === 'success')) return undefined
  if (!p.config.schedule) return good && { id: 'next', text: 'No backups are scheduled' }
  if (p.away) return undefined
  if (!p.running) return { id: 'next', text: good ? 'The next one is made when it runs again' : 'The first one is made when it runs' }
  // A new database has its first within minutes, where point-in-time recovery needs one to start from.
  // Whether MySQL keeps the log for it is known once it was asked.
  if (!good && (startFact(p) || (p.recovery?.binlog && !p.recovery.binlog.shippedAt && !p.recovery.binlog.error))) return undefined
  const at = nextRun(p.config.schedule, new Date(now))
  return at && { id: 'next', text: `The ${good ? 'next' : 'first'} one is made ${ahead(at, now)}` }
}

function whereFact({ list, recovery }: Protection, all: readonly Trouble[]): Fact | undefined {
  // That nothing is copied elsewhere at all is said by the row that leads to where it is set up.
  if (!recovery?.offsite || all.length > 0 || !list.some((b) => b.status === 'succeeded')) return undefined
  return list.some((b) => b.offsiteStatus === 'uploaded') ? undefined : { id: 'where', text: 'Not copied elsewhere yet' }
}

/** What still holds while something is wrong. */
function stillFact(t: Trouble, { list, drills, recovery, away }: Protection, can: Reach, now: number): Fact {
  if (away) return { id: 'still', text: `${away.server} does not answer: nothing can be restored until it does.` }
  if (t.id === 'test') {
    if (drills?.[0]?.status === 'running') return { id: 'still', text: 'Testing again…' }
    const passed = drills?.find((d) => d.status === 'succeeded')
    return { id: 'still', text: passed ? `One passed ${when(passed.finishedAt ?? passed.startedAt, now)}.` : 'None has passed yet.' }
  }
  if (t.still) return { id: 'still', text: t.still }
  if (t.id === 'copy' || t.id === 'log') {
    return { id: 'still', text: `No ${t.id === 'copy' ? 'backup has' : 'changes have'} reached it ${t.since ? `since ${sinceThen(t.since, now)}` : 'yet'}.` }
  }
  if (t.id === 'gap') {
    // The restore had a new full copy made: replay does not pass the gap from an older one.
    const again = list.find((b) => b.kind === 'base' && b.status === 'succeeded' && b.finishedAt && Date.parse(b.createdAt) >= Date.parse(recovery!.restore!.startedAt))
    return { id: 'still', text: again ? `Any second since ${sinceThen(startOf(again.finishedAt!), now)} can be reached.` : 'From the next full copy on, any second can be reached again.' }
  }
  const span = anySecond(can, now)
  if (span) return { id: 'still', text: `You can still go back to ${span}.` }
  if (can.good) return { id: 'still', text: `The newest good backup is from ${inSentence(can.good.createdAt, now)}.` }
  return { id: 'still', text: 'There is no good backup yet.' }
}

/** What each engine keeps, and what that is made of. */
const HOLDS: Record<DatabaseEngine, [string, string]> = { postgres: ['table', 'row'], mysql: ['table', 'row'], mongo: ['collection', 'document'], redis: ['database', 'key'] }

/** What a test restore counted: "28 tables, 1,330 rows", "5 keys"; undefined where nothing was. */
export function counted({ tables, rows }: Pick<RestoreDrill, 'tables' | 'rows'>, engine: DatabaseEngine = 'postgres'): string | undefined {
  const [thing, item] = HOLDS[engine]
  return [engine !== 'redis' && tables ? pluralize(tables, thing) : '', rows ? pluralize(rows, item) : ''].filter(Boolean).join(', ') || undefined
}

/** What an import brought, as it was counted on both sides, and what did not arrive as it was. */
export function imported(r: ImportDBResult, engine: DatabaseEngine = 'postgres'): { held?: string; doubt?: string } {
  const [thing, item] = HOLDS[engine]
  const counted = (r.counts ?? []).filter((c) => c.target >= 0)
  const total = counted.reduce((n, c) => n + c.target, 0)
  const less = counted.filter((c) => c.source >= 0 && c.source !== c.target)
  const more = less.length > 2 ? `, and ${less.length - 1} other ${thing}s differ` : less.length > 1 ? `, and 1 other ${thing} differs` : ''
  const doubts = less.slice(0, 1).map((c) => `${c.name} has ${pluralize(c.target, item)} here and ${count(c.source)} there${more}.`)
  return {
    held: counted.length > 0 ? `${pluralize(counted.length, thing)}, ${pluralize(total, item)}` : undefined,
    doubt: [...doubts, ...(r.warnings ?? [])].join(' ') || undefined,
  }
}

/** How many backups the list opens with. */
export const FIRST = 5

/** How many rows that is, one more than it shows when there are others. */
export const rowsAtFirst = (list: readonly Backup[]): number => {
  const n = list.filter(isOwn).length
  return n > FIRST ? FIRST + 1 : n
}
