import { describe, expect, it } from 'vitest'
import type { Backup, RecoveryInfo, RestoreDrill, Service } from '@/lib/types'
import { consequence, counted, firstStep, headline, imported, inSentence, reach, sinceThen, startOf, troubles, troubleTime, whyNot, type Protection } from './words'

// Local times, so that the words are the same wherever this runs.
const now = new Date(2026, 11, 22, 14, 20).getTime()
const ago = (hours: number) => new Date(now - hours * 3_600_000).toISOString()

let n = 0
const backup = (hours: number, over: Partial<Backup> = {}): Backup =>
  ({ id: `b${n++}`, kind: 'logical', status: 'succeeded', statusDetail: '', trigger: 'schedule', sizeBytes: 1, createdAt: ago(hours), finishedAt: ago(hours - 0.01), offsiteStatus: 'uploaded', offsiteAt: null, offsiteDetail: '', ...over }) as Backup
const drill = (hours: number, status: RestoreDrill['status'], detail = ''): RestoreDrill =>
  ({ id: `d${n++}`, status, detail, startedAt: ago(hours), finishedAt: status === 'running' ? null : ago(hours) }) as RestoreDrill
const recovery = (over: Partial<RecoveryInfo> = {}): RecoveryInfo => ({ pitr: false, offsite: true, ...over })

// Without what keeps a day and its time on one line.
const plain = (text: string) => text.replaceAll('\u00a0', ' ')
const day = (hours: number) => plain(inSentence(ago(hours), now))
const since = (hours: number) => plain(sinceThen(ago(hours), now))

// A schedule whose last run was 5 hours ago.
const daily = (() => {
  const d = new Date(now - 5 * 3_600_000)
  return `${d.getUTCMinutes()} ${d.getUTCHours()} * * *`
})()
const says = (over: Partial<Protection> = {}) => {
  const h = headline({ list: [], recovery: recovery(), drills: [], config: { schedule: daily }, running: true, ...over }, now)
  return { ...h, title: plain(h.title), aside: h.aside && plain(h.aside), facts: h.facts.map((f) => plain(f.text)) }
}

describe('from when the data can be brought back', () => {
  const pitr = recovery({ pitr: true, earliest: new Date(2026, 11, 12, 14, 2, 11).toISOString() })
  it('gives the first moment, rounded to a minute that can really be reached', () => {
    const h = says({ list: [backup(5)], recovery: pitr, drills: [drill(48, 'succeeded')] })
    expect(h).toMatchObject({ tone: 'success', title: 'Can go back to any second since 12 December, 14:03', facts: ['Test restore passed 2 days ago'] })
    expect(startOf('2026-12-12T14:02:00.000Z')).toBe('2026-12-12T14:02:00.000Z')
  })
  it('ends where the copied log does when the database is stopped', () => {
    const list = [backup(5)]
    const binlog = { enabled: true, earliest: pitr.earliest!, latest: ago(3), shippedAt: ago(2) }
    const h = says({ list, recovery: { ...pitr, latest: ago(3), binlog }, running: false })
    expect(h).toMatchObject({ tone: 'neutral', title: `Can go back to any second from 12 December, 14:03 to ${day(3)}` })
    // Postgres keeps its log with the data: without a copy elsewhere, only its backups are left.
    expect(reach({ list, recovery: { ...pitr, offsite: false }, running: false }).from).toBeUndefined()
    expect(reach({ list, recovery: { ...pitr, walShipping: { archiveBytes: null, lastError: '', lastShipped: 'x', lastShippedAt: ago(1), updatedAt: ago(1) } }, running: false }).to).toBe(ago(1))
  })
  it('falls back to the newest good backup', () => {
    expect(says({ list: [backup(5)] })).toMatchObject({ tone: 'success', title: 'Backed up 5 hr ago', facts: ['No test restore yet'] })
    expect(says({ list: [backup(5)], recovery: recovery({ offsite: false }) }).facts).toEqual(['No test restore yet'])
  })
  it('is not green when the schedule fell behind, is off, or the database is stopped', () => {
    expect(says({ list: [backup(80)] })).toMatchObject({ tone: 'warning', title: 'Backed up 3 days ago' })
    expect(says({ list: [backup(80)] }).facts[0]).toMatch(/^The next one is made (at|tomorrow at) \d\d:\d\d$/)
    // Without a schedule nothing is tested by itself either: one of the two says it.
    expect(says({ list: [backup(80)], config: {} })).toMatchObject({ tone: 'neutral', facts: ['No backups are scheduled'] })
    expect(says({ list: [backup(80)], running: false })).toMatchObject({ tone: 'neutral', facts: ['The next one is made when it runs again', 'No test restore yet'] })
  })
  it('says when there is nothing yet', () => {
    expect(says()).toMatchObject({ tone: 'neutral', title: 'No backup yet' })
    expect(says().facts).toHaveLength(1)
    expect(says({ config: {} })).toMatchObject({ title: 'Not backed up', facts: [] })
    expect(says({ list: [backup(0, { status: 'running' })] })).toMatchObject({ busy: true, title: 'Making the first backup…' })
    expect(says({ asked: true })).toMatchObject({ busy: true, title: 'Making the first backup…' })
    // A base backup is not one to restore.
    expect(says({ list: [backup(1, { kind: 'base' })] }).title).toBe('No backup yet')
  })
  it('says that point-in-time recovery has nothing to start from yet', () => {
    const waiting = recovery({ pitr: true, archiving: true, earliest: null })
    const starting = 'Point-in-time recovery is starting'
    expect(says({ list: [backup(5)], recovery: waiting }).facts).toContain(starting)
    expect(says({ list: [backup(5)], recovery: { ...waiting, archiving: false } }).facts).not.toContain(starting)
    // The first is made at once then, not in the first night.
    expect(says({ recovery: waiting }).facts).toEqual([starting])
    const binlog = { enabled: false, earliest: null, latest: null, shippedAt: null }
    expect(says({ recovery: recovery({ binlog }) }).facts).toEqual([])
    expect(says({ recovery: recovery({ binlog: { ...binlog, shippedAt: ago(0) } }) }).facts[0]).toMatch(/^The first one is made /)
  })
  it('says why it reaches back less far than it is set to', () => {
    const gap = { ...pitr, archiving: true, wholeSince: '2026-12-12T13:00:00.000Z' }
    expect(says({ list: [backup(5)], recovery: gap, drills: [drill(48, 'succeeded')] })).toMatchObject({ tone: 'success', facts: ['Before that, a part of the log is missing', 'Test restore passed 2 days ago'] })
    expect(says({ list: [backup(5)], recovery: { ...gap, earliest: null } }).facts[0]).toBe('Point-in-time recovery is starting again')
  })
})

describe('where the backups are', () => {
  it('is said while a copy elsewhere is still missing', () => {
    const none = [backup(5, { offsiteStatus: 'none' })]
    expect(says({ list: none, recovery: recovery({ offsite: false }) }).facts.join()).not.toMatch(/elsewhere|only/)
    expect(says({ list: none }).facts).toContain('Not copied elsewhere yet')
    expect(says({ list: [...none, backup(29)] }).facts.join()).not.toMatch(/elsewhere|only/)
  })
})

describe('a moment of today', () => {
  it('is told by its time alone', () => {
    expect(says({ list: [backup(1)], recovery: recovery({ pitr: true, earliest: ago(2.5) }) }).title).toBe('Can go back to any second since 11:50')
    expect(since(28)).toBe(`yesterday, ${plain(day(28)).split(', ')[1]}`)
  })
})

describe('trouble', () => {
  it('leads, with its reason and what still holds', () => {
    const failed = backup(5, { status: 'failed', statusDetail: 'no space left on device' })
    const h = says({ list: [failed, backup(29)] })
    expect(h).toMatchObject({ tone: 'danger', title: 'The last backup failed', aside: '5 hr ago', facts: [`The newest good backup is from ${day(29)}.`] })
    expect(h.trouble?.reason).toMatch(/^The server’s disk is full/)
    expect(says({ list: [failed] }).facts).toEqual(['There is no good backup yet.'])
    expect(says({ list: [backup(5, { kind: 'base', status: 'failed' })], recovery: recovery({ pitr: true, earliest: null }) })).toMatchObject({ title: 'The last full copy failed', facts: ['There is no good backup yet.'] })
    const pitr = recovery({ pitr: true, earliest: new Date(2026, 11, 12, 14, 2, 11).toISOString() })
    expect(says({ list: [failed], recovery: pitr }).facts).toEqual(['You can still go back to any second since 12 December, 14:03.'])
  })
  it('is over once the next one succeeded, and not begun while one runs', () => {
    const failed = backup(29, { status: 'failed' })
    expect(troubles({ list: [backup(5), failed] }, now)).toEqual([])
    expect(troubles({ list: [backup(0, { status: 'running' }), failed] }, now)).toHaveLength(1)
  })
  it('puts what keeps data from coming back before what keeps it on one server', () => {
    const p = {
      list: [backup(5, { offsiteStatus: 'failed', offsiteDetail: 'refused' }), backup(29, { offsiteStatus: 'uploaded', offsiteAt: ago(28) }), backup(6, { kind: 'base', status: 'failed' })],
      recovery: recovery({ pitr: true, earliest: ago(100), walShipping: { archiveBytes: null, lastError: 'refused', lastShipped: '', lastShippedAt: null, updatedAt: ago(1) } }),
      drills: [drill(3, 'failed', 'wrong version')],
    }
    expect(troubles(p, now).map((t) => t.id)).toEqual(['base', 'test', 'copy'])
    expect(says(p)).toMatchObject({ title: 'The last full copy failed', more: [{ id: 'test' }, { id: 'copy', since: ago(28) }] })
  })
  it('says since when the log of changes is not copied elsewhere, though every backup is there', () => {
    const wal = { archiveBytes: null, lastError: 'connect box:22: i/o timeout', lastShipped: 'x', lastShippedAt: ago(4), updatedAt: ago(0) }
    const h = says({ list: [backup(5, { offsiteStatus: 'uploaded', offsiteAt: ago(5) })], recovery: recovery({ walShipping: wal }) })
    expect(h).toMatchObject({ title: 'Copies elsewhere are failing', aside: undefined, trouble: { id: 'log' }, facts: [`No changes have reached it since ${since(4)}.`] })
  })
  it('names a failed test and the one that passed', () => {
    expect(says({ list: [backup(5)], drills: [drill(3, 'failed'), drill(192, 'succeeded')] }).facts).toEqual(['One passed 8 days ago.'])
    expect(says({ list: [backup(5)], drills: [drill(3, 'failed')] }).facts).toEqual(['None has passed yet.'])
    expect(says({ list: [backup(5)], drills: [drill(0, 'running'), drill(3, 'failed')] }).facts).toEqual(['Testing again…'])
  })
  it('says since when what goes on failing has failed', () => {
    const p = { list: [backup(5, { offsiteStatus: 'failed', offsiteDetail: 'refused' }), backup(29, { offsiteStatus: 'uploaded', offsiteAt: ago(28) })], drills: [drill(3, 'failed')], recovery: recovery({}) }
    expect(troubles(p, now).map((t) => plain(troubleTime(t, now) ?? ''))).toEqual(['3 hr ago', `since ${since(28)}`])
    expect(says({ ...p, drills: [] })).toMatchObject({ aside: undefined, facts: [`No backup has reached it since ${since(28)}.`] })
    expect(says({ ...p, drills: [], list: p.list.slice(0, 1) }).facts).toEqual(['No backup has reached it yet.'])
  })
  it('says what a failed restore left as it was', () => {
    const after = (kind: 'backup' | 'moment' | 'import', error: string) => says({ list: [backup(5)], recovery: recovery({ restore: { kind, startedAt: ago(0.5), finishedAt: ago(0.5), error } }) })
    expect(after('moment', 'node is offline')).toMatchObject({ title: 'The last restore failed', trouble: { reason: 'Its server is offline.' }, facts: ['The database itself was not changed.'] })
    expect(after('import', 'pg_dump: error: connection to server at "h", port 1 failed: Connection refused')).toMatchObject({ title: 'The last import failed', facts: ['Nothing was changed.'] })
    expect(after('import', 'ERROR:  syntax error').facts).toEqual([`The newest good backup is from ${day(5)}.`])
  })
  it('says where a restore ended that could not go up to its moment', () => {
    const restore = { kind: 'moment' as const, to: ago(2), startedAt: ago(1), finishedAt: ago(1), short: true, reached: new Date(2026, 11, 22, 6, 54, 50).toISOString() }
    const pitr = { pitr: true, earliest: ago(60), restore }
    const h = says({ list: [backup(5), backup(29, { kind: 'base' })], recovery: recovery(pitr) })
    expect(h).toMatchObject({ tone: 'danger', title: 'The last restore ended early', trouble: { id: 'gap' }, facts: ['From the next full copy on, any second can be reached again.'] })
    expect(plain(h.trouble!.reason)).toBe('The new database goes only up to today, 06:54:50: a part of the log is missing.')
    expect(says({ list: [backup(0.5, { kind: 'base', finishedAt: ago(0.5) }), backup(5)], recovery: recovery(pitr) }).facts).toEqual([`Any second since ${since(0.5)} can be reached.`])
    expect(troubles({ list: [], recovery: recovery({ restore: { ...restore, reached: undefined } }) }, now)[0].reason).toBe('The new database ends before the moment you chose: a part of the log is missing.')
  })
  it('keeps a failed restore for a day, and for an hour one that left all as it was', () => {
    const wrong = (h: number) => recovery({ restore: { kind: 'import', startedAt: ago(h), finishedAt: ago(h), error: 'FATAL:  password authentication failed for user "a"' } })
    expect(says({ list: [backup(5)], recovery: wrong(0.5) }).title).toBe('The last import failed')
    expect(says({ list: [backup(5)], recovery: wrong(2) }).title).toBe('Backed up 5 hr ago')
    const failed = (h: number) => recovery({ restore: { kind: 'backup', to: ago(30), startedAt: ago(h), finishedAt: ago(h), error: 'out of disk' } })
    expect(says({ list: [backup(5)], recovery: failed(1) })).toMatchObject({ title: 'The last restore failed', aside: '1 hr ago' })
    expect(says({ list: [backup(5)], recovery: failed(25) }).title).toBe('Backed up 5 hr ago')
  })
})

describe('the first step', () => {
  const may = { scheduled: true, storage: true, restore: true }
  const good = { good: backup(5) }
  it('mends what the page says is wrong', () => {
    expect(firstStep('base', {}, may)).toBe('base')
    expect(firstStep('base', good, may)).toBe('base')
    expect(firstStep('backup', good, may)).toBe('backup')
    expect(firstStep('test', good, may)).toBe('test')
    expect(firstStep('copy', good, may)).toBe('copy')
  })
  it('is a backup while there is none, and a restore once there is', () => {
    expect(firstStep(undefined, {}, may)).toBe('backup')
    expect(firstStep('test', {}, may)).toBe('backup')
    expect(firstStep('backup', {}, { ...may, scheduled: false })).toBe('daily')
    expect(firstStep(undefined, good, may)).toBe('restore')
    expect(firstStep('restore', { from: ago(50) }, may)).toBe('restore')
  })
  it('offers nothing one may not do', () => {
    expect(firstStep('log', good, { ...may, storage: false })).toBe('restore')
    expect(firstStep(undefined, good, { ...may, restore: false })).toBeNull()
  })
})

describe('a restore', () => {
  it('leads while it runs', () => {
    const restore = { kind: 'moment' as const, to: new Date(2026, 11, 22, 14, 2, 11).toISOString(), startedAt: ago(0.05) }
    expect(says({ list: [backup(5)], recovery: recovery({ restore }) })).toMatchObject({
      tone: 'warning',
      busy: true,
      title: 'Restoring…',
      facts: ['A new database, as it was today, 14:02:11', 'Started 3 min ago'],
    })
    expect(says({ list: [], recovery: recovery({ restore: { kind: 'import', startedAt: ago(0) } }) })).toMatchObject({ title: 'Importing…', facts: ['Started just now'] })
  })
})

it('says what a test restore counted, as the engine calls it', () => {
  expect(counted({ tables: 28, rows: 1330 })).toBe('28 tables, 1,330 rows')
  expect(counted({ tables: 1, rows: 0 })).toBe('1 table')
  expect(counted({ tables: 2, rows: 301 }, 'mongo')).toBe('2 collections, 301 documents')
  expect(counted({ tables: 0, rows: 5 }, 'redis')).toBe('5 keys')
  expect(counted({ tables: 0, rows: 0 }, 'redis')).toBeUndefined()
})

it('names every service that stops while a volume is restored', () => {
  const volume = { service: { name: 'web' } as Service, isVolume: true }
  expect(consequence(volume)).toBe('Its files become what they were then, and web stops meanwhile. What it holds now is backed up first.')
  expect(consequence({ ...volume, users: ['web', 'worker'] })).toBe('Its files become what they were then, and web and worker stop meanwhile. What it holds now is backed up first.')
})

describe('an import', () => {
  it('says what was counted, and what differs or was left out', () => {
    expect(imported({ counts: [{ name: 'users', source: 20, target: 20 }, { name: 'orders', source: 1310, target: 1310 }] })).toEqual({ held: '2 tables, 1,330 rows', doubt: undefined })
    expect(imported({ counts: [{ name: 'users', source: 20, target: 19 }, { name: 'orders', source: 2, target: 3 }, { name: 'huge', source: -1, target: -1 }] }).doubt).toBe('users has 19 rows here and 20 there, and 1 other table differs.')
    expect(imported({ counts: null, warnings: ['Accounts other than root are not copied: app@%.'] }, 'mysql')).toEqual({ held: undefined, doubt: 'Accounts other than root are not copied: app@%.' })
    expect(imported({ counts: [{ name: '0', source: 5, target: 5 }] }, 'redis').held).toBe('1 database, 5 keys')
  })
})

describe('a server that does not answer', () => {
  const away = (since: string | null) => ({ server: 'node2', since })
  const on = { list: [backup(3)], recovery: recovery({ pitr: true, earliest: ago(100) }) }
  it('is never green, and reaches up to when it was last heard', () => {
    expect(says({ ...on, running: false, away: away(ago(1)) })).toMatchObject({ tone: 'neutral', title: `Can go back to any second from ${since(100)} to ${day(1)}`, facts: ['node2 does not answer', 'No test restore yet'] })
    // Who may not know when that was still sees the newest backup.
    expect(says({ ...on, running: false, away: away(null) })).toMatchObject({ tone: 'neutral', title: 'Backed up 3 hr ago', facts: ['node2 does not answer', 'No test restore yet'] })
  })
  it('says so under what else is wrong', () => {
    expect(says({ ...on, list: [backup(3, { status: 'failed', statusDetail: 'x' })], running: false, away: away(ago(1)) })).toMatchObject({ tone: 'danger', facts: ['node2 does not answer: nothing can be restored until it does.'] })
  })
  it('is why nothing can be done', () => {
    expect(whyNot({ name: 'postgres', running: false, away: away(null) })).toBe('node2 does not answer')
    expect(whyNot({ name: 'postgres', running: false })).toBe('postgres does not run')
    expect(whyNot({ name: 'postgres', running: true })).toBeUndefined()
  })
})

it('gives a reason once', () => {
  const gone = { status: 'failed' as const, statusDetail: 'the database was not running on its server' }
  const h = headline({ list: [backup(1, gone), backup(2, { ...gone, kind: 'base' })], recovery: recovery({ pitr: true }), drills: [drill(3, 'failed', 'the checksum is wrong')], config: { schedule: daily }, running: true }, now)
  expect(h.trouble?.reason).toBe('The database was not running on its server')
  expect(h.more.map((t) => [t.id, t.reason])).toEqual([['base', ''], ['test', 'The checksum is wrong']])
})
