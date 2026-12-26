// Moments a database can go back to: reading a typed time, stepping it, and what happened around it.
import { clockTime, dayLabel, shortDate } from '@/lib/format'
import type { Backup, Deployment } from '@/lib/types'

const SECOND = 1000
const MINUTE = 60 * SECOND
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

export interface Span {
  /** The first and the last moment, in ms. */
  from: number
  to: number
}

const two = (n: number) => String(n).padStart(2, '0')

/** What a database restored to a moment is called: first what tells it from the one it is of, which a phone cuts last. */
export function restoredName(name: string, iso: string, now = Date.now()): string {
  const clock = clockTime(iso, { seconds: false })
  // One restored from a restored one is of the same database.
  const of = name.replace(/^(\d{1,2} [A-Z][a-z]{2,3} )?\d{2}:\d{2} (UTC )?/, '')
  return `${dayOf(Date.parse(iso)) === dayOf(now) ? '' : `${shortDate(iso)} `}${clock} ${of}`
}

/** The local day of a moment, "2026-12-22", as the day field holds it. */
export function dayOf(t: number): string {
  const d = new Date(t)
  return `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}`
}

/** "14:02:11" */
export function clockOf(t: number): string {
  const d = new Date(t)
  return `${two(d.getHours())}:${two(d.getMinutes())}:${two(d.getSeconds())}`
}

/** A time as people type it: "14:02", "14:02:11", "1402", "9.05", "2:02 pm". Null when it is none. */
export function parseClock(text: string): { h: number; m: number; s: number } | null {
  const t = text.trim().toLowerCase()
  const half = /\s*([ap])\.?m\.?$/.exec(t)
  const rest = half ? t.slice(0, half.index) : t
  const parts = /^\d{3,6}$/.test(rest)
    ? // Digits alone: the last two are minutes, or seconds when there are more than four.
      rest.length > 4
      ? [rest.slice(0, -4), rest.slice(-4, -2), rest.slice(-2)]
      : [rest.slice(0, -2), rest.slice(-2)]
    : /^\d{1,2}([:. ]\d{2}){0,2}$/.test(rest)
      ? rest.split(/[:. ]/)
      : null
  if (!parts || (parts.length === 1 && !half)) return null
  let h = Number(parts[0])
  const m = Number(parts[1] ?? 0)
  const s = Number(parts[2] ?? 0)
  if (half) {
    if (h < 1 || h > 12) return null
    h = (h % 12) + (half[1] === 'p' ? 12 : 0)
  }
  return h < 24 && m < 60 && s < 60 ? { h, m, s } : null
}

/** A day and a typed time as a moment; null when the time cannot be read. */
export function momentOf(day: string, clock: string): number | null {
  const c = parseClock(clock)
  const [y, m, d] = day.split('-').map(Number)
  return c && y ? new Date(y, m - 1, d, c.h, c.m, c.s).getTime() : null
}

/** What an arrow key changes: the hour, the minute or the second, by where the caret stands. */
export function stepAt(caret: number): number {
  return caret <= 2 ? HOUR : caret <= 5 ? MINUTE : SECOND
}

/** The local days a span touches, newest first. */
export function daysIn({ from, to }: Span): string[] {
  const out: string[] = []
  const d = new Date(to)
  d.setHours(12, 0, 0, 0) // noon: a day with 23 or 25 hours does not skip its neighbour
  for (; dayOf(d.getTime()) >= dayOf(from); d.setDate(d.getDate() - 1)) out.push(dayOf(d.getTime()))
  return out
}

/** The second before the one something happened in: whatever its fraction, it reads as before it. */
export function justBefore(iso: string): number {
  return Math.floor(new Date(iso).getTime() / SECOND) * SECOND - SECOND
}

/** The first whole second of a span, and its last: a database goes back to seconds. */
export function wholeSeconds(from: string, to: number): Span {
  return { from: Math.ceil(new Date(from).getTime() / SECOND) * SECOND, to: Math.floor(to / SECOND) * SECOND }
}

export interface Happening {
  id: string
  /** Data written up to here is untouched by it. */
  at: string
  kind: 'deploy' | 'restore' | 'import' | 'backup'
  /** The service that was deployed. */
  service?: string
  /** What was deployed: a commit's first line, or the note it was deployed with. */
  detail?: string
  failed?: boolean
}

/**
 * When a deployment's own code first ran, the earliest it can have changed any data: its pre-deploy
 * command runs at the end of the build, its containers after it. Null when none of it ran.
 */
export function ranAt(d: Deployment): string | null {
  if (d.config.deploy?.preDeployCommand || d.source?.release || /pre-deploy command/i.test(d.statusDetail)) return d.buildStartedAt
  return d.startedAt
}

/** What happened to a database in a span, newest first: what else its data may have been changed by. */
export function happenings(services: ReadonlyArray<{ name: string; deployments: readonly Deployment[] }>, backups: readonly Backup[], { from, to }: Span): Happening[] {
  const out: Happening[] = []
  for (const { name, deployments } of services) {
    for (const d of deployments) {
      const at = ranAt(d)
      if (!at) continue
      out.push({ id: d.id, at, kind: 'deploy', service: name, detail: d.changeMessage || d.source.message?.split('\n', 1)[0] || undefined, failed: d.status === 'failed' || d.status === 'crashed' })
    }
  }
  for (const b of backups) {
    if (b.status !== 'succeeded' || b.kind === 'base') continue
    // A backup taken before a restore or an import ends where that begins.
    const kind = b.trigger === 'pre-restore' ? 'restore' : b.trigger === 'pre-import' ? 'import' : 'backup'
    out.push({ id: b.id, at: (kind === 'backup' ? b.createdAt : b.finishedAt) ?? b.createdAt, kind })
  }
  return (
    out
      .filter((h) => justBefore(h.at) >= from && new Date(h.at).getTime() <= to)
      .sort((a, b) => new Date(b.at).getTime() - new Date(a.at).getTime())
      // Backups with nothing between them say the same: the newest of a day stands for them.
      .filter((h, i, all) => !(h.kind === 'backup' && all[i - 1]?.kind === 'backup' && dayOf(Date.parse(h.at)) === dayOf(Date.parse(all[i - 1].at))))
  )
}

/** The second a backup is of. */
export const backupMoment = (b: Pick<Backup, 'createdAt'>): number => Math.ceil(new Date(b.createdAt).getTime() / SECOND) * SECOND

/** The backup of a moment, which can be put back in place. */
export const backupAt = (list: readonly Backup[], moment: number): Backup | undefined => list.find((b) => b.status === 'succeeded' && b.kind !== 'base' && backupMoment(b) === moment)

/** The moment a line of the timeline stands for: just before what changed the data, or with a backup in it. */
export function momentFor(h: Happening): number {
  return h.kind === 'backup' ? backupMoment({ createdAt: h.at }) : justBefore(h.at)
}

export type Line =
  /** The last moment there is, and whether that is now. */
  | { end: number; now: boolean }
  /** A day's name, above what happened on it. */
  | { day: string; label: string }
  | { happening: Happening }
  /** Deployments before this are more than the server lists. */
  | { gap: number }
  /** The first moment there is to go back to. */
  | { start: number }

/** The moment a line leads to when it is chosen; null where there is none. */
export function momentOfLine(l: Line): number | null {
  return 'happening' in l ? momentFor(l.happening) : 'start' in l ? l.start : 'end' in l ? l.end : null
}

/**
 * The lines of the list, newest first, from the last moment of the span down to its first, and how many
 * of them come after `moment`: what a database brought back to then does not hold. The span reaches to
 * now, unless it `ends`.
 */
export function timeline(list: readonly Happening[], { from, to }: Span, since: number, moment: number, now: number, ends = false): { lines: Line[]; after: number } {
  const lines: Line[] = []
  let after = 0
  let day = ''
  const add = (line: Line, at: number) => {
    lines.push(line)
    if (at > moment) after = lines.length
  }
  // A day's name stands at its end, midnight: a moment later that day is still under it.
  const dayOfLine = (t: number) => {
    if (dayOf(t) === day) return
    day = dayOf(t)
    add({ day, label: dayLabel(new Date(t).toISOString(), now) }, new Date(t).setHours(24, 0, 0, 0))
  }
  dayOfLine(to)
  // The end stays above the moment, though it is the moment itself: nothing comes after it.
  add({ end: to, now: !ends }, Infinity)
  let gap = since > from
  for (const h of list) {
    const t = new Date(h.at).getTime()
    if (gap && t < since) {
      add({ gap: since }, since)
      gap = false
    }
    dayOfLine(t)
    add({ happening: h }, t)
  }
  if (gap) add({ gap: since }, since)
  dayOfLine(from)
  add({ start: from }, from)
  return { lines, after }
}

/** Where the picker opens: just before the newest thing of the last day that changed something, else an hour ago. */
export function firstMoment(list: readonly Happening[], { from, to }: Span): number {
  const changed = list.find((h) => h.kind !== 'backup' && to - new Date(h.at).getTime() < DAY)
  return Math.min(to, Math.max(from, changed ? momentFor(changed) : to - HOUR))
}
