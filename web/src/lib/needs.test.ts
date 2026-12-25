import { expect, test, vi } from 'vitest'
import { needPath, needTitle, needWhere, proof, quietLine, stateWord, suggestion, troubles, updatesIn } from './needs'
import type { Need, NeedFact, NeedsList } from './types'

const row = (id: string, rank: Need['rank'], projectId?: string) => ({ id, rank, projectId, title: id }) as Need
const list = (state: NeedsList['state'], rows: Need[] = [], facts: NeedFact[] = []) =>
  ({ state, rows, count: rows.filter((r) => r.rank !== 'idea').length, facts, checkedAt: null }) as NeedsList

test('says how things are, and never more than was read', () => {
  expect(stateWord(list('fine'), false)).toMatchObject({ label: 'All fine', tone: 'success' })
  expect(stateWord(list('fine', [row('a', 'idea')]), false).label).toBe('All fine')
  expect(stateWord(list('needs', [row('a', 'broken')]), false)).toMatchObject({ label: '1 needs you', tone: 'danger' })
  expect(stateWord(list('needs', [row('a', 'waiting'), row('b', 'waiting')]), false)).toMatchObject({ label: '2 need you', tone: 'warning' })
  expect(stateWord(list('unknown'), false).label).toBe('Cannot check')
  expect(stateWord(list('fine'), true)).toMatchObject({ label: 'Cannot check', tone: 'neutral' })
  expect(stateWord(undefined, false).label).toBe('Cannot check')
})

test('puts what is broken first, and a project’s own rows before the others', () => {
  const all = list('needs', [row('idea', 'idea'), row('wait', 'waiting'), row('far', 'broken', 'p2'), row('near', 'broken', 'p1')])
  expect(troubles(all, 'p1').map((r) => r.id)).toEqual(['near', 'far', 'wait'])
  expect(troubles(all).map((r) => r.id)).toEqual(['far', 'near', 'wait'])
})

test('suggests one thing, and only while nothing needs anyone', () => {
  const ideas = [row('first', 'idea'), row('second', 'idea')]
  expect(suggestion(list('fine', ideas))?.id).toBe('first')
  expect(suggestion(list('needs', [row('down', 'broken'), ...ideas]))).toBeUndefined()
  expect(suggestion(list('unknown', ideas))).toBeUndefined()
})

test('marks where an update waits', () => {
  expect(updatesIn(undefined)).toEqual([])
  expect(updatesIn(list('fine', [row('extension:1:line', 'idea'), row('no-channel', 'idea')]))).toEqual([])
  expect(updatesIn(list('fine', [row('update:v1.0.0', 'idea')]))).toEqual(['updates'])
  // Also while something else needs someone, when the list does not name it.
  expect(updatesIn(list('needs', [row('down', 'broken'), row('extension-update:1@0.1.1', 'idea'), row('upgrade-failed:v1.0.0', 'waiting')]))).toEqual(['updates', 'extensions'])
})

test('speaks of traffic only when it cannot be told', () => {
  const fact = (id: NeedFact['id'], fresh: boolean): NeedFact => ({ id, fresh, text: id, at: '' })
  expect(proof(list('fine', [], [fact('services', true), fact('requests', true), fact('disks', true)])).map((f) => f.id)).toEqual(['services', 'disks'])
  expect(proof(list('unknown', [], [fact('requests', false)])).map((f) => f.id)).toEqual(['requests'])
})

test('says when one thing happened, in the reader’s own time', () => {
  const at = new Date(2026, 11, 22, 14, 2, 11).toISOString()
  const now = new Date(at).getTime() + 240_000
  const gone = { ...row('14 tables disappeared from postgres', 'broken'), at }
  expect(needTitle(gone, now)).toBe('14 tables disappeared from postgres at\u00a014:02')
  expect(needTitle({ ...gone, atAbout: true }, now)).toBe('14 tables disappeared from postgres around\u00a014:02')
  expect(needTitle(row('api is down', 'broken'), now)).toBe('api is down')
})

test('says why and where on one line', () => {
  const down = { ...row('a', 'broken', 'p1'), detail: 'It ran out of memory.', where: 'Storefront · staging' }
  expect(quietLine(down)).toBe('It ran out of memory ·\u00a0Storefront ·\u00a0staging')
  expect(quietLine(down, 'p1')).toBe('It ran out of memory ·\u00a0staging')
  expect(quietLine({ ...down, where: 'Storefront' }, 'p1')).toBe('It ran out of memory')
  expect(quietLine({ ...down, detail: undefined }, 'p2')).toBe('Storefront ·\u00a0staging')
  expect(needWhere(down, 'p2')).toBe('Storefront · staging')
  expect(needWhere({ ...down, where: 'Storefront' }, 'p1')).toBeUndefined()
})

test('opens the page of an extension that wrote a row, wherever Servera is reached at', () => {
  const at = (url: string) => needPath({ ...row('Errors: 1 new error', 'waiting'), action: { place: 'extension', label: 'Open', url } } as unknown as Need)
  vi.stubGlobal('window', { location: { origin: 'https://servera.example.com' } })
  expect(at('https://servera.example.com/settings/extensions/x1/error.e1')).toBe('/settings/extensions/x1/error.e1')
  vi.unstubAllGlobals()
})
