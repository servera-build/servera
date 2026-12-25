// The one state and the one list of what needs a person (ADR 0101): what the bar says, and what its
// list shows.
import { atTime } from './format'
import type { SettingsPane } from './places'
import type { Need, NeedFact, NeedsList } from './types'
import { needsWord, type Word } from './words'

/** What the state control says. A list that could not be read says so, whatever it said before. */
export function stateWord(list: NeedsList | undefined, failed: boolean): Word {
  if (failed || !list) return needsWord('unknown', 0, false)
  return needsWord(list.state, list.count, list.rows.some((r) => r.rank === 'broken'))
}

/** What needs someone: what is broken before what waits, and in a project its own before the others. */
export function troubles(list: NeedsList, projectId?: string): Need[] {
  return (['broken', 'waiting'] as const).flatMap((rank) => {
    const rows = list.rows.filter((r) => r.rank === rank)
    const own = rows.filter((r) => projectId && r.projectId === projectId)
    return [...own, ...rows.filter((r) => !own.includes(r))]
  })
}

/** The one thing worth doing, only while nothing needs anyone. */
export const suggestion = (list: NeedsList): Need | undefined => (list.state === 'fine' ? list.rows.find((r) => r.rank === 'idea') : undefined)

/** The panes of Settings where an update can be taken. Put aside in the list (Not Now), it is not marked either. */
export function updatesIn(list: NeedsList | undefined): SettingsPane[] {
  const has = (...kinds: string[]) => list?.rows.some((r) => kinds.some((k) => r.id.startsWith(`${k}:`)))
  return [has('update', 'upgrade-failed') && 'updates', has('extension-update') && 'extensions'].filter((p) => !!p) as SettingsPane[]
}

/** What makes "All fine" true. How much traffic there is does not, unless that cannot be told. */
export const proof = (list: NeedsList): NeedFact[] => list.facts.filter((f) => f.id !== 'requests' || !f.fresh)

/** The sentence, and for one event its time: "14 tables disappeared from postgres at 14:02". */
export const needTitle = (row: Need, now?: number): string => (row.at ? `${row.title} ${atTime(row.at, now, row.atAbout)}` : row.title)

/** What it is in; the open project need not be named. */
export const needWhere = (row: Need, projectId?: string): string | undefined =>
  (projectId && row.projectId === projectId ? row.where?.split(' · ').slice(1).join(' · ') : row.where) || undefined

/** Why, and what it is in, on one quiet line. Where that takes two, none ends with a dot. */
export const quietLine = (row: Need, projectId?: string): string =>
  [row.detail?.replace(/\.$/, ''), needWhere(row, projectId)].filter(Boolean).join(' · ').replaceAll(' · ', ' ·\u00a0')

/** A row's place in this dashboard: the path of the address the server gives it. */
export function needPath(row: Need): string {
  try {
    const u = new URL(row.action.url, window.location.origin)
    return u.pathname + u.search
  } catch {
    return '/'
  }
}
