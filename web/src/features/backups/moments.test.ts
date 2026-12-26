import { describe, expect, it } from 'vitest'
import type { Backup, Deployment } from '@/lib/types'
import { backupAt, clockOf, daysIn, firstMoment, happenings, justBefore, momentFor, momentOf, momentOfLine, parseClock, restoredName, stepAt, timeline, wholeSeconds, type Line } from './moments'

const t = (day: number, h: number, m = 0, s = 0) => new Date(2026, 11, day, h, m, s).getTime()
const iso = (ms: number) => new Date(ms).toISOString()

describe('a typed time', () => {
  it('is read as people write it', () => {
    for (const [text, clock] of [
      ['14:02', '14:02:00'],
      [' 14:02:11 ', '14:02:11'],
      ['1402', '14:02:00'],
      ['140211', '14:02:11'],
      ['902', '09:02:00'],
      ['9.05', '09:05:00'],
      ['2:02 pm', '14:02:00'],
      ['12 am', '00:00:00'],
      ['12:30PM', '12:30:00'],
    ]) {
      const c = parseClock(text)!
      expect(clockOf(new Date(2026, 11, 22, c.h, c.m, c.s).getTime())).toBe(clock)
    }
  })
  it('is refused when it is none', () => {
    for (const text of ['', '14', '25:00', '14:60', '14:02:61', '13 pm', 'noon', '1:2:3:4']) expect(parseClock(text)).toBeNull()
  })
  it('becomes a moment of its day', () => {
    expect(momentOf('2026-12-21', '14:02:11')).toBe(t(21, 14, 2, 11))
    expect(momentOf('2026-12-21', '14:0')).toBeNull()
  })
  it('is stepped where the caret stands', () => {
    expect([0, 2, 3, 5, 6, 8].map(stepAt)).toEqual([3_600_000, 3_600_000, 60_000, 60_000, 1000, 1000])
  })
})

describe('a span', () => {
  it('has its days, newest first', () => {
    expect(daysIn({ from: t(20, 23, 59), to: t(22, 0, 1) })).toEqual(['2026-12-22', '2026-12-21', '2026-12-20'])
    expect(daysIn({ from: t(22, 1), to: t(22, 2) })).toEqual(['2026-12-22'])
  })
  it('starts and ends at whole seconds inside it', () => {
    expect(wholeSeconds(iso(t(20, 1) + 400), t(22, 1) + 900)).toEqual({ from: t(20, 1, 0, 1), to: t(22, 1) })
  })
  it('knows the last second before something', () => {
    expect(justBefore(iso(t(22, 14, 2, 11) + 300))).toBe(t(22, 14, 2, 10))
    expect(justBefore(iso(t(22, 14, 2, 11)))).toBe(t(22, 14, 2, 10))
  })
})

const deployment = (id: string, over: Partial<Deployment>) => ({ id, config: {}, source: {}, status: 'active', statusDetail: '', buildStartedAt: null, startedAt: null, ...over }) as Deployment
const backup = (id: string, at: number, over: Partial<Backup> = {}) =>
  ({ id, kind: 'logical', status: 'succeeded', trigger: 'schedule', createdAt: iso(at), finishedAt: iso(at + 60_000), ...over }) as Backup

describe('the backup of a moment', () => {
  it('is the one made in that second, and nothing else', () => {
    const list = [backup('b', t(22, 3) + 400), backup('base', t(22, 5), { kind: 'base' }), backup('bad', t(22, 4), { status: 'failed' })]
    expect(backupAt(list, t(22, 3, 0, 1))?.id).toBe('b')
    for (const m of [t(22, 3), t(22, 4), t(22, 5)]) expect(backupAt(list, m)).toBeUndefined()
  })
})

describe('what happened', () => {
  const span = { from: t(20, 0), to: t(22, 15) }
  const deployments = [
    deployment('new', { startedAt: iso(t(22, 14, 40)), source: { message: 'Add discount codes\n\nLonger' } as Deployment['source'] }),
    // Its command may have changed the data before its containers started, and even when they never did.
    deployment('migrates', { startedAt: iso(t(21, 10)), buildStartedAt: iso(t(21, 9, 58)), config: { deploy: { preDeployCommand: 'migrate' } } as Deployment['config'], changeMessage: 'Two tables', status: 'removed' }),
    deployment('failed', { buildStartedAt: iso(t(21, 8)), status: 'failed', statusDetail: 'pre-deploy command exited with code 1' }),
    deployment('never-ran', { buildStartedAt: iso(t(21, 7)), status: 'failed', statusDetail: 'build failed' }),
    deployment('before', { startedAt: iso(t(19, 7)) }),
  ]
  const backups = [backup('b', t(22, 3)), backup('r', t(21, 20), { trigger: 'pre-restore' }), backup('base', t(22, 3), { kind: 'base' }), backup('bad', t(22, 4), { status: 'failed' })]
  const list = happenings([{ name: 'api', deployments }], backups, span)

  it('is told newest first, each from when it can have touched the data', () => {
    expect(list.map((h) => [h.id, h.kind, h.at])).toEqual([
      ['new', 'deploy', iso(t(22, 14, 40))],
      ['b', 'backup', iso(t(22, 3))],
      ['r', 'restore', iso(t(21, 20, 1))],
      ['migrates', 'deploy', iso(t(21, 9, 58))],
      ['failed', 'deploy', iso(t(21, 8))],
    ])
    expect(list[0]).toMatchObject({ service: 'api', detail: 'Add discount codes', failed: false })
    expect(list[3].detail).toBe('Two tables')
    expect(list[4].failed).toBe(true)
  })

  it('counts the release line of a Procfile from the end of the build', () => {
    const d = deployment('releases', { startedAt: iso(t(21, 9)), buildStartedAt: iso(t(21, 8, 58)), source: { release: 'migrate' } as Deployment['source'] })
    expect(happenings([{ name: 'api', deployments: [d] }], [], span).map((h) => h.at)).toEqual([iso(t(21, 8, 58))])
  })

  it('lets one backup stand for those of a day with nothing between them', () => {
    const hourly = [13, 12, 11, 2, 1].map((h) => backup(`h${h}`, t(22, h)))
    const deploys = [{ name: 'api', deployments: [deployment('d', { startedAt: iso(t(22, 11, 30)) })] }]
    expect(happenings(deploys, [...hourly, backup('y', t(21, 23))], span).map((h) => h.id)).toEqual(['h13', 'd', 'h11', 'y'])
  })

  it('stands for a moment: before a deploy, with a backup', () => {
    expect(momentFor({ id: '', kind: 'deploy', at: iso(t(22, 14, 2, 11) + 300) })).toBe(t(22, 14, 2, 10))
    expect(momentFor({ id: '', kind: 'backup', at: iso(t(22, 14, 2, 11) + 300) })).toBe(t(22, 14, 2, 12))
  })

  const read = (lines: Line[]) => lines.map((l) => ('happening' in l ? l.happening.id : 'gap' in l ? 'gap' : 'start' in l ? 'start' : 'end' in l ? (l.now ? 'now' : 'end') : l.label))
  it('stands under its days down to where recovery starts, and is counted as lost when it is newer than the moment', () => {
    const now = t(22, 15)
    const at = (moment: number) => timeline(list, span, 0, moment, now)
    expect(read(at(now).lines)).toEqual(['Today', 'now', 'new', 'b', 'Yesterday', 'r', 'migrates', 'failed', '20 Dec', 'start'])
    expect(at(t(21, 12)).after).toBe(6)
    expect(at(now).after).toBe(2) // under "Now", above everything that happened
    expect(at(span.from).after).toBe(9) // above the start alone
    expect(at(justBefore(list[0].at)).after).toBe(3)
  })

  it('says from where on deployments are listed', () => {
    const now = t(22, 15)
    expect(read(timeline(list, span, t(21, 12), now, now).lines)).toEqual(['Today', 'now', 'new', 'b', 'Yesterday', 'r', 'gap', 'migrates', 'failed', '20 Dec', 'start'])
    expect(read(timeline([], span, t(21, 12), now, now).lines)).toEqual(['Today', 'now', 'gap', '20 Dec', 'start'])
  })

  it('ends at the last moment there is, where it does not reach to now', () => {
    expect(read(timeline([], span, 0, span.from, t(23, 9), true).lines)).toEqual(['Yesterday', 'end', '20 Dec', 'start'])
  })

  it('leads to a moment by each of its lines but the names of days', () => {
    expect(timeline(list.slice(0, 1), span, 0, 0, t(22, 15)).lines.map(momentOfLine)).toEqual([null, span.to, justBefore(list[0].at), null, span.from])
  })

  it('opens just before the newest change of the last day, else an hour ago', () => {
    expect(firstMoment(list, span)).toBe(justBefore(list[0].at))
    expect(firstMoment(list.slice(1, 2), span)).toBe(t(22, 14))
    expect(firstMoment([], { from: t(22, 14, 30), to: t(22, 15) })).toBe(t(22, 14, 30))
  })
})

describe('the name of a restored database', () => {
  it('begins with what tells it from the other', () => {
    const now = t(22, 14, 20)
    expect(restoredName('PostgreSQL', iso(t(22, 11, 56, 40)), now)).toBe('11:56 PostgreSQL')
    expect(restoredName('PostgreSQL', iso(t(21, 23, 5)), now)).toBe('21 Dec 23:05 PostgreSQL')
    // Restored again, it is still of the same one.
    expect(restoredName('21 Dec 23:05 PostgreSQL', iso(t(22, 9)), now)).toBe('09:00 PostgreSQL')
    expect(restoredName('20 Dec 05:20 UTC PostgreSQL', iso(t(22, 12)), now)).toBe('12:00 PostgreSQL')
    expect(restoredName('11:56 PostgreSQL', iso(t(22, 12)), now)).toBe('12:00 PostgreSQL')
  })
})
