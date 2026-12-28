import { describe, expect, it } from 'vitest'
import type { ClusterNode, Need, NodeContents, UpgradeInfo } from '@/lib/types'
import { diskFacts, inOrder, meanwhile, nextName, publicAddress, standing, takesWork, toneOf, troubles, updatingNow, usage, whereabouts } from './node'

const GB = 2 ** 30
const now = Date.parse('2026-12-22T12:00:00Z')
const before = (minutes: number) => new Date(now - minutes * 60_000).toISOString()

const server = (name: string, over: Partial<ClusterNode> = {}, capacity: Partial<NonNullable<ClusterNode['capacity']>> = {}): ClusterNode => ({
  id: name,
  name,
  status: 'online',
  online: true,
  schedulable: true,
  buildServer: false,
  canBuild: true,
  public: true,
  controlPlane: false,
  address: '203.0.113.7',
  meshEndpoint: '',
  meshIndex: 2,
  version: 'v1.0.0',
  lastSeenAt: before(0),
  createdAt: before(9000),
  services: 1,
  volumes: 0,
  workloads: 1,
  ...over,
  capacity: { cpus: 4, cpuPercent: 5, memoryBytes: 8 * GB, memoryUsed: 2 * GB, diskBytes: 80 * GB, diskFree: 60 * GB, ...capacity },
})

describe('how a server is', () => {
  it('says nothing about one that is simply online', () => {
    expect(standing(server('a'), undefined, now)).toEqual({ tone: 'success', answers: true })
  })
  it('gives a restart two minutes before it is offline', () => {
    expect(standing(server('a', { online: false, lastSeenAt: before(1) }), undefined, now)).toMatchObject({ tone: 'warning', word: 'Reconnecting', busy: true })
    expect(standing(server('a', { online: false, lastSeenAt: before(3) }), undefined, now)).toEqual({ tone: 'danger', word: 'Offline for 3 min', answers: false })
    expect(standing(server('a', { online: false, lastSeenAt: before(60 * 30) }), undefined, now).word).toBe('Offline since yesterday')
    expect(standing(server('a', { online: false, lastSeenAt: null }), undefined, now).word).toBe('Offline')
  })
  it('does not take an update for an outage', () => {
    const u = { nodesRunning: true, nodesCurrent: 'a' } as UpgradeInfo
    expect(standing(server('a', { online: false, lastSeenAt: before(9) }), { updating: updatingNow(u) }, now)).toMatchObject({ tone: 'warning', word: 'Updating' })
    expect(updatingNow({ nodesRunning: false, nodesCurrent: 'a' } as UpgradeInfo)).toBeUndefined()
  })
  it('names what the meters do not show, and leaves the rest to them', () => {
    const low = { diskFree: 4 * GB }
    expect(standing(server('a', {}, low), undefined, now)).toEqual({ tone: 'warning', word: undefined, answers: true })
    expect(standing(server('a', { meshUnreachable: ['b'] }, low), undefined, now)).toMatchObject({ tone: 'danger', word: 'Cannot reach b' })
    expect(standing(server('a', { schedulable: false }), undefined, now)).toMatchObject({ tone: 'success', word: 'Takes no new services' })
    expect(standing(server('a', { schedulable: false, buildServer: true }), undefined, now)).toMatchObject({ tone: 'success', word: 'Build server' })
    const alone = server('a', { schedulable: false, buildServer: true, canBuild: false }, { arch: 'arm64' })
    expect(standing(alone, undefined, now)).toMatchObject({ tone: 'warning', word: 'No other server runs what it builds' })
    expect(troubles(alone).map((t) => t.detail)).toEqual(['It is arm64.'])
    // That it could not build for another one is no trouble of a server that is not asked to.
    expect(troubles(server('a', { canBuild: false }))).toEqual([])
  })
})

describe('what is wrong', () => {
  it('warns at the limits the alerts have', () => {
    const disk = (free: number, of = 80) => troubles(server('a', {}, { diskFree: free * GB, diskBytes: of * GB })).map((t) => [t.id, t.tone])
    expect(disk(9)).toEqual([])
    expect(disk(7.9)).toEqual([['disk', 'warning']])
    expect(disk(4.5, 40)).toEqual([['disk', 'warning']])
    expect(disk(0.5)).toEqual([['disk', 'danger']])
    expect(troubles(server('a', {}, { memoryUsed: 7.7 * GB })).map((t) => t.id)).toEqual(['memory'])
  })
  it('colours a meter only for its own trouble, and as that is said', () => {
    const tones = (capacity: Partial<NonNullable<ClusterNode['capacity']>>, rows: Need[] = []) => {
      const found = troubles(server('a', {}, capacity), { rows })
      return (['cpu', 'memory', 'disk'] as const).map((m) => toneOf(m, found))
    }
    // Busy and well used, and nothing wrong with it.
    expect(tones({ cpuPercent: 99, memoryUsed: 7.4 * GB })).toEqual([undefined, undefined, undefined])
    expect(tones({ memoryUsed: 7.7 * GB, diskFree: 4 * GB })).toEqual([undefined, 'warning', 'warning'])
    expect(tones({ diskFree: 0.5 * GB })).toEqual([undefined, undefined, 'danger'])
    expect(tones({}, [{ id: 'server-disk-soon:a', title: 'The disk of a is full in about 9 days' } as Need])).toEqual([undefined, undefined, 'warning'])
  })
  it('puts the worst first', () => {
    const n = server('a', { meshUnreachable: ['b'] }, { diskFree: 3 * GB, storage: { arrays: [{ name: 'md2', level: 'raid1', active: 1, devices: 2 }], disks: [{ device: 'sda', passed: false }] } })
    expect(troubles(n).map((t) => t.id)).toEqual(['mesh', 'disk', 'failing-disk', 'raid'])
  })
  it('takes over what only the one list knows, without the name the page has already', () => {
    const rows = [
      { id: 'server-disk-soon:a', title: 'The disk of a is full in about 9 days', detail: 'If it keeps filling.' },
      { id: 'server-version:b', title: 'b runs an older Servera' },
    ] as Need[]
    expect(['a', 'b', 'c'].map((name) => standing(server(name), { rows }, now).word)).toEqual(['The disk is full in about 9 days', 'Runs an older Servera', undefined])
    expect(inOrder(['c', 'b', 'a'].map((name) => server(name)), { rows }).map((n) => n.name)).toEqual(['a', 'b', 'c'])
  })
})

it('puts trouble first, then what is joining, then the names in order', () => {
  const list = [
    server('fsn1-10'),
    server('fsn1-2'),
    server('fsn1-3', { schedulable: false, buildServer: true }),
    server('quiet', { schedulable: false }),
    server('new', { status: 'pending', online: false, lastSeenAt: null }),
    server('too-full', {}, { diskFree: 2 * GB }),
    server('away', { online: false, lastSeenAt: null }),
  ]
  expect(inOrder(list).map((n) => n.name)).toEqual(['away', 'too-full', 'new', 'quiet', 'fsn1-2', 'fsn1-3', 'fsn1-10'])
})

it('measures shares only where both figures are known', () => {
  expect(usage(server('a'))).toEqual({ cpu: 5, memory: 25, disk: 25 })
  expect(usage(server('a', {}, { memoryBytes: undefined, diskFree: undefined }))).toEqual({ cpu: 5, memory: undefined, disk: undefined })
})

it('says where a server is that has no public address', () => {
  expect(publicAddress(server('a'))).toBe('203.0.113.7')
  expect(publicAddress(server('a', { address: '', meshEndpoint: '198.51.100.2:51820' }))).toBe('198.51.100.2')
  const home = server('a', { public: false, address: '10.0.0.3' })
  expect([publicAddress(home), whereabouts(home)]).toEqual(['', 'Behind a router'])
  expect(whereabouts(server('a', { tunnel: true }))).toBe('Cloudflare Tunnel')
})

it('suggests a name nobody has', () => {
  expect(nextName([])).toBe('server-1')
  expect(nextName(['fsn1-a', 'server-3'])).toBe('server-4')
})

it('counts on a server only when it would be picked', () => {
  expect(takesWork(server('a'))).toBe(true)
  expect(takesWork(server('a', { online: false }))).toBe(false)
  expect(takesWork(server('a', { schedulable: false }))).toBe(false)
  expect(takesWork(server('a', { public: false }))).toBe(false)
})

describe('what becomes of the services of a server that is away', () => {
  const away = server('a', { online: false })
  const on = (services: string[], kept: string[] = []) =>
    ({ reported: true, services: services.map((serviceId) => ({ serviceId, environmentId: 'e' })), volumes: kept.map((serviceId) => ({ serviceId, environmentId: 'e' })), others: [] }) as unknown as NodeContents
  it('says where they go, and which wait', () => {
    expect(meanwhile(away, on(['web']), true)).toBe('Its services start on your other servers.')
    expect(meanwhile(away, on(['web', 'db'], ['db']), true)).toBe('Its services with a volume wait for it. The others start on your other servers.')
    expect(meanwhile(away, on(['db'], ['db']), true)).toBe('Its services wait for it: their data is there.')
    // One that only uses the volume of another service waits too.
    const shared = { ...on(['web', 'worker']), volumes: [{ serviceId: 'web', environmentId: 'e', users: [{ serviceId: 'web' }, { serviceId: 'worker' }] }] } as unknown as NodeContents
    expect(meanwhile(away, shared, true)).toBe('Its services wait for it: their data is there.')
  })
  it('lets nothing move off one behind a router, or where nothing can take it', () => {
    expect(meanwhile(server('a', { online: false, public: false }), on(['web']), true)).toBe('Its services start again when it is back.')
    expect(meanwhile(away, on(['web']), false)).toBe('Its services start again when it is back.')
  })
  it('says what the last build server being away means for deployments', () => {
    const builder = server('a', { online: false, schedulable: false, buildServer: true })
    const asked = (services: string[], over = {}) => ({ ...on(services), buildsFor: ['api'], ...over })
    const stuck = 'What is built on it cannot be deployed until it is back.'
    expect(meanwhile(builder, asked([]), true, [builder])).toBe(stuck)
    expect(meanwhile(builder, asked([], { reported: false }), true, [builder])).toBe(stuck)
    expect(meanwhile(builder, asked(['web']), true, [builder])).toBe(`Its services start on your other servers. ${stuck}`)
    expect(meanwhile(builder, asked([]), true, [builder, server('b', { buildServer: true })])).toBe('Nothing waits for it.')
    expect(meanwhile(builder, asked([], { buildsFor: [] }), true, [builder])).toBe('Nothing waits for it.')
  })
  it('says when nothing waits, and nothing when that is not known', () => {
    expect(meanwhile(away, on([]), true)).toBe('Nothing waits for it.')
    expect(meanwhile(away, on([], ['old']), true)).toBeUndefined()
    expect(meanwhile(away, { ...on([]), reported: false }, true)).toBeUndefined()
    expect(meanwhile(away, undefined, true)).toBeUndefined()
  })
})

describe('the disks of a server', () => {
  const array = (name: string, over = {}) => ({ name, level: 'raid1', active: 2, devices: 2, ...over })
  const disk = (device: string, over = {}) => ({ device, model: 'Samsung', passed: true, wearPercent: 3, ...over })
  it('takes one line for what is well', () => {
    const facts = diskFacts({ arrays: [array('md0'), array('md1'), array('md2')], disks: [disk('nvme0'), disk('nvme1')], smartCheckedAt: before(30) }, now)
    expect(facts.map((f) => [f.name, f.says])).toEqual([
      ['RAID 1', 'Healthy'],
      ['Disks', '2 healthy · 3%\u00a0worn'],
    ])
    expect(facts[1].title).toBe('nvme0 · Samsung\nnvme1 · Samsung')
  })
  it('gives what is not well a line of its own', () => {
    const facts = diskFacts(
      { arrays: [array('md0'), array('md2', { active: 1, sync: 'recovery 37%' })], disks: [disk('nvme0', { wearPercent: 8 }), disk('nvme1', { problem: '12 pending sectors' }), disk('nvme2')], smartCheckedAt: before(30) },
      now,
    )
    expect(facts.map((f) => [f.name, f.says, !!f.wrong])).toEqual([
      ['md2', '1 of 2 disks · RAID 1 · recovery 37%', true],
      ['RAID 1', 'Healthy', false],
      ['nvme1', '12 pending sectors · 3%\u00a0worn', true],
      ['Other disks', '2 healthy · up to 8%\u00a0worn', false],
    ])
  })
  it('says when they were checked only once that stopped', () => {
    expect(diskFacts({ arrays: [], disks: [disk('sda', { wearPercent: undefined })], smartCheckedAt: before(60 * 30) }, now).map((f) => [f.name, f.says])).toEqual([
      ['Disks', '1 healthy'],
      ['Disks last checked', 'yesterday'],
    ])
    expect(diskFacts(undefined, now)).toEqual([])
  })
})
