import { describe, expect, it } from 'vitest'
import type { CanvasService, Volume } from './types'
import { findVolume, runsWith, userNames, usersOf, volumesToShare, volumeWaits, whyItStays } from './volumes'

const DEPLOYED = '2026-12-27T10:00:00.5Z'
const BEFORE = '2026-12-27T09:00:00Z'
const AFTER = '2026-12-27T11:00:00Z'

const volume = (owner: string, more: Partial<Volume> = {}) => ({ id: `v-${owner}`, name: `${owner}-volume`, serviceId: owner, mountPath: '/data', nodeId: 'n1', ...more }) as Volume

const service = (name: string, volumes: Volume[] = [], { kind = 'app', source = 'repo', cron, ...more }: { kind?: string; source?: string; cron?: string } & Partial<Pick<CanvasService, 'deployment' | 'next'>> = {}) =>
  ({ service: { id: name, name, kind }, config: { source: { type: source }, deploy: { cronSchedule: cron } }, deployment: { status: 'active', createdAt: DEPLOYED }, volumes, ...more }) as unknown as CanvasService

/** web's volume as web and worker each list it. */
const shared = (since = BEFORE) => {
  const users = [
    { serviceId: 'web', mountPath: '/data', since: BEFORE },
    { serviceId: 'worker', mountPath: '/in', since },
  ]
  return { web: volume('web', { users }), worker: volume('web', { users, mountPath: '/in' }) }
}

describe('findVolume', () => {
  const v = shared()
  const services = [service('worker', [v.worker]), service('web', [v.web])]
  it('finds the owner, whichever service stands first', () => {
    const found = findVolume(services, 'v-web')
    expect([found?.node.service.name, found?.volume.mountPath]).toEqual(['web', '/data'])
    expect(findVolume(services, 'gone')).toBeUndefined()
    expect(findVolume(services, undefined)).toBeUndefined()
  })
  it('names who uses it, the owner first, with each path', () => {
    expect(usersOf(services, v.worker).map((u) => [u.node.service.name, u.mountPath])).toEqual([['web', '/data'], ['worker', '/in']])
    expect(userNames([service('api', [volume('api')])], volume('api'))).toEqual(['api'])
  })
})

describe('volumeWaits', () => {
  it('waits for the first deployment after the service was given it', () => {
    const [given, had] = [shared(AFTER), shared(BEFORE)]
    expect(volumeWaits(service('worker', [given.worker]), given.worker)).toBe(true)
    expect(volumeWaits(service('worker', [had.worker]), had.worker)).toBe(false)
    // Its owner runs with it all along.
    expect(volumeWaits(service('web', [given.web]), given.web)).toBe(false)
  })
  it('counts the deployment that is on its way', () => {
    const { worker } = shared(AFTER)
    expect(volumeWaits(service('worker', [worker], { next: { status: 'building', createdAt: '2026-12-27T12:00:00Z' } as never }), worker)).toBe(false)
  })
  it('waits for nothing where nothing runs', () => {
    const { worker } = shared(AFTER)
    expect(volumeWaits(service('worker', [worker], { deployment: null }), worker)).toBe(false)
    expect(volumeWaits(service('worker', [worker], { deployment: { status: 'removed', createdAt: DEPLOYED } as never }), worker)).toBe(false)
  })
  it('knows a new volume by having no server yet', () => {
    expect(volumeWaits(service('web'), volume('web', { nodeId: null }))).toBe(true)
    expect(volumeWaits(service('web'), volume('web'))).toBe(false)
  })
})

it('has a service stopped first only where it runs with the volume', () => {
  const [given, had] = [shared(AFTER).worker, shared(BEFORE).worker]
  expect(runsWith(service('worker', [had]), had)).toBe(true)
  expect(runsWith(service('worker', [given]), given)).toBe(false)
  expect(runsWith(service('worker', [had], { deployment: { status: 'removed', createdAt: DEPLOYED } as never }), had)).toBe(false)
})

describe('volumesToShare', () => {
  const offered = (services: CanvasService[], to: CanvasService) => volumesToShare([...services, to], to).map((o) => `${o.owner} ${o.volume.id}`)

  it('offers what other apps own', () => {
    expect(offered([service('web', [volume('web')]), service('api')], service('worker'))).toEqual(['web v-web'])
  })
  it('offers no database’s, function’s or cron job’s, and nothing to them', () => {
    const others = [service('db', [volume('db')], { kind: 'database' }), service('fn', [volume('fn')], { source: 'code' }), service('job', [volume('job')], { cron: '0 * * * *' })]
    expect(offered(others, service('worker'))).toEqual([])
    expect(offered([service('web', [volume('web')])], service('job', [], { cron: '0 * * * *' }))).toEqual([])
  })
  it('offers a shared one once, and not to who has it', () => {
    const v = shared()
    const [web, worker] = [service('web', [v.web]), service('worker', [v.worker])]
    expect(offered([web, worker], service('api'))).toEqual(['web v-web'])
    expect(offered([web], worker)).toEqual([])
  })
  it('offers none on another server than the one its own is on', () => {
    const web = service('web', [volume('web')])
    expect(offered([web], service('api', [volume('api', { nodeId: 'n2' })]))).toEqual([])
    expect(offered([web], service('api', [volume('api', { nodeId: null })]))).toEqual(['web v-web'])
    expect(offered([web], service('api', [volume('api')]))).toEqual(['web v-web'])
  })
})

it('says why a service with a shared volume stays, and how it can move', () => {
  const v = shared()
  const services = [service('web', [v.web]), service('worker', [v.worker]), service('api', [volume('api')])]
  const says = 'web-volume is used by web and worker; a shared volume cannot move to another server yet. Remove it from worker, move web, and add it again.'
  expect(services.map((s) => whyItStays(services, s))).toEqual([says, says, undefined])
})
