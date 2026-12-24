import { expect, it } from 'vitest'
import type { ClusterNode, NodeContents, NodeService, NodeVolume } from '@/lib/types'
import { buildsLost, largestFew, lostWith, takers } from './contents'

const MB = 2 ** 20
const node = { name: 'a', online: true, capacity: { diskBytes: 1000 * MB, diskFree: 400 * MB, memoryBytes: 1000 * MB, memoryUsed: 500 * MB, cpus: 2, cpuPercent: 75 } } as ClusterNode
const service = (name: string, memory: number, cpuPercent: number, over: Partial<NodeService> = {}) =>
  ({ serviceId: name, serviceName: name, projectId: 'p', projectName: 'shop', environmentId: 'e', environmentName: 'production', state: 'healthy', containers: 1, healthy: 1, restarts: 0, memoryBytes: memory * MB, diskBytes: 0, cpuPercent, ...over }) as NodeService
const volume = (id: string, serviceName: string, used: number, over: Partial<NodeVolume> = {}) =>
  ({ id, name: id, mountPath: `/${id}`, usedBytes: used * MB, serviceId: serviceName || null, serviceName, projectId: 'p', projectName: 'shop', environmentId: 'e', environmentName: 'production', ...over }) as NodeVolume
const contents: NodeContents = {
  services: [service('small', 10, 80), service('large', 300, 1, { environmentName: 'staging' })],
  others: [],
  containers: [{ name: 'build', state: 'running', cpuPercent: 50, memoryBytes: 100 * MB, diskBytes: 0 }],
  building: [],
  buildsFor: [],
  volumes: [volume('one', 'large', 20), volume('two', 'large', 100), volume('left', '', 5)],
  deleted: [],
  onlyBackups: 0,
  reported: true,
}

it('puts what takes the most of the measure first, and at the end what runs in no container', () => {
  expect(takers(node, contents, 'memory').map((t) => [t.name, t.figure, t.share])).toEqual([
    ['large', '300 MB', 30],
    ['build', '100 MB', 10],
    ['small', '10 MB', 1],
    ['Outside containers', '90 MB', 9],
  ])
  expect(takers(node, contents, 'cpu').map((t) => [t.name, t.figure])).toEqual([
    ['small', '0.8 vCPU'],
    ['build', '0.5 vCPU'],
    ['large', '0.01 vCPU'],
    ['Outside containers', '0.19 vCPU'],
  ])
  // An older agent tells only of builds and jobs: the rest is no longer only the system.
  expect(takers(node, { ...contents, others: contents.containers!, containers: undefined }, 'memory').map((t) => t.name)).toEqual(['large', 'build', 'small'])
})

it('names an environment only where it is not production', () => {
  expect(takers(node, contents, 'memory').map((t) => t.of)).toEqual(['shop · staging', undefined, 'shop', undefined])
})

it('shows what takes the disk, and at the end what has no name', () => {
  const list = takers(node, contents, 'disk')
  expect(list.map((t) => [t.name, t.of, t.figure])).toEqual([
    ['large', 'shop · /two', '100 MB'],
    ['large', 'shop · /one', '20 MB'],
    ['left', 'shop', '5 MB'],
    ['Everything else', undefined, '475 MB'],
  ])
  expect(list.map((t) => !!t.to)).toEqual([true, true, false, false])
  expect(list.map((t) => t.trouble?.text)).toEqual([undefined, undefined, 'No service uses it', undefined])
})

it('says what images, the build cache and containers take of the disk', () => {
  const list = takers(node, { ...contents, services: [service('web', 1, 1, { diskBytes: 50 * MB }), service('idle', 1, 1, { diskBytes: 1000 })], volumes: [volume('data', 'db', 20)], disk: { images: 200 * MB, buildCache: 90 * MB, system: 0, otherVolumes: 0 } }, 'disk')
  expect(list.map((t) => [t.name, t.of, t.figure, t.share])).toEqual([
    ['Images', undefined, '200 MB', 20],
    ['Build cache', undefined, '90 MB', 9],
    ['web', 'shop · outside volumes', '50 MB', 5],
    ['db', 'shop', '20 MB', 2],
    ['Everything else', undefined, '240 MB', 24],
  ])
})

it('keeps the images among the few that are shown, however many are larger', () => {
  const full = { ...contents, volumes: Array.from({ length: 12 }, (_, i) => volume(`v${i}`, `db${i}`, 50)), disk: { images: 4 * MB, buildCache: 1 * MB, system: 0, otherVolumes: 0 } }
  const named = takers(node, full, 'disk').filter((t) => t.other !== 'rest')
  expect(named).toHaveLength(14)
  const few = largestFew(named, 'images')
  expect(few).toHaveLength(11)
  expect(few.at(-1)?.key).toBe('images')
  expect(largestFew(named)).toHaveLength(10)
  // One more is shown rather than hidden behind a button.
  expect(largestFew(named.slice(0, 11))).toHaveLength(11)
})

it('knows whose a volume is while its service does not run there', () => {
  const [db] = takers(node, { ...contents, services: [], volumes: [volume('data', 'db', 5, { serviceTemplate: 'postgres' })] }, 'disk')
  expect(db.service?.serviceTemplate).toBe('postgres')
})

it('says how a service is only when it is not simply online', () => {
  const said = (over: Partial<NodeService>) => takers(node, { ...contents, containers: [], services: [service('a', 1, 1, over)] }, 'memory')[0].trouble?.text
  expect(said({})).toBeUndefined()
  expect(said({ state: 'failed', restarts: 3 })).toBe('Down, restarted 3 times')
  expect(said({ containers: 3, healthy: 3 })).toBe('3 containers')
  expect(said({ containers: 3, healthy: 2 })).toBe('2 of 3 online')
  expect(said({ state: 'starting', healthy: 0, restarts: 1 })).toBe('Starting, restarted once')
})

it('gives no figures of now for a server that does not answer', () => {
  const away = takers({ ...node, online: false }, { ...contents, services: [service('a', 9, 1, { state: 'failed' })] }, 'memory')
  expect(away).toHaveLength(1)
  expect(away[0]).toMatchObject({ figure: '', trouble: undefined })
})

it('names what is lost with a server that is removed', () => {
  expect(lostWith({ deleted: [], onlyBackups: 0 })).toBe('')
  expect(lostWith({ deleted: [], onlyBackups: 1 })).toBe('1 backup without a copy elsewhere goes with it.')
  expect(lostWith({ deleted: ['orders-db', 'photos'], onlyBackups: 0 })).toBe('orders-db and photos can no longer be put back.')
  expect(lostWith({ deleted: ['a', 'b', 'c', 'd'], onlyBackups: 12 })).toBe('12 backups without a copy elsewhere go with it, and 4 deleted things can no longer be put back.')
})

it('says what cannot be deployed without the last build server, and nothing while there is another', () => {
  const one = { id: 'a', buildServer: true } as ClusterNode
  const other = { id: 'b', buildServer: false } as ClusterNode
  const lost = (buildsFor: string[], servers = [one, other]) => buildsLost(one, servers, { buildsFor })
  expect(lost(['api'])).toBe('api is built on it. It cannot be deployed until there is another build server.')
  expect(lost(['api', 'web', 'worker', 'site', 'docs'])).toBe('api, web, worker and 2 others are built on it. They cannot be deployed until there is another build server.')
  expect([lost([]), lost(['api'], [one, { ...other, buildServer: true }]), buildsLost(other, [one, other], { buildsFor: ['api'] })]).toEqual(['', '', ''])
  expect(buildsLost(one, [one], undefined)).toBe('What is built on it cannot be deployed until there is another build server.')
})
