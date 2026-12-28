import { describe, expect, it } from 'vitest'
import type { ComposeService } from '@/lib/types'
import { becomes, cardLine, nameOf, sharedBy, volumeNote } from './composeText'

const service = (more: Partial<ComposeService>): ComposeService => ({ name: 'web', slug: 'web', image: 'nginx:1.27', managed: false, public: '', variables: {}, ...more })
const without = (...what: Array<[string, string?]>) => service({ notCarried: what.map(([w, why]) => ({ what: w, why: why ?? '' })) })

describe('nameOf', () => {
  it.each([
    [{ name: 'db', slug: 'db' }, 'db'],
    [{ name: 'my_app', slug: 'my-app' }, 'my_app'],
    [{ name: 'db', slug: 'db-2' }, 'db-2'],
    [{ name: 'web2', slug: 'web2-2' }, 'web2-2'],
    [{ name: 'worker_2', slug: 'worker-2' }, 'worker_2'],
    [{ name: 'web', slug: 'web', title: 'Shop' }, 'Shop'],
    [{ name: 'minio', slug: 'minio', managed: true, database: 'bucket' }, 'Bucket'],
  ])('%o is called %s', (s, name) => expect(nameOf(service(s))).toBe(name))
})

describe('becomes', () => {
  it('names what runs', () => {
    expect(becomes(service({}))).toBe('nginx:1.27')
    expect(becomes(service({ database: 'postgres', version: '17', managed: true }))).toBe('PostgreSQL 17')
    expect(becomes(service({ database: 'bucket', managed: true }))).toBe('Bucket')
    // Switched off, a database is the file's own image again.
    expect(becomes(service({ image: 'postgres:17', database: 'postgres', version: '17' }))).toBe('postgres:17')
  })
})

describe('sharedBy', () => {
  const uploads = { path: '/uploads', source: 'uploads' }
  const web = service({ volumes: [uploads, { path: '/cache', source: 'cache' }] })
  const worker = service({ name: 'worker', volumes: [{ path: '/in', source: 'uploads', sharedWith: 'web' }] })
  const mailer = service({ name: 'mailer', title: 'Mailer', volumes: [{ path: '/in', source: 'uploads', sharedWith: 'web' }] })
  // It could not share, and gets an empty one of the same name.
  const db = service({ name: 'db', volumes: [{ path: '/uploads', source: 'uploads' }] })
  const all = [db, mailer, web, worker]

  it('names the others, the owner first', () => {
    expect(sharedBy(all, web, web.volumes![0])).toEqual(['Mailer', 'worker'])
    expect(sharedBy(all, worker, worker.volumes![0])).toEqual(['web', 'Mailer'])
  })
  it('names nobody where a volume is one service’s', () => {
    expect(sharedBy(all, web, web.volumes![1])).toEqual([])
    expect(sharedBy(all, db, db.volumes![0])).toEqual([])
  })
  it('is no loss on the card', () => {
    expect(cardLine(worker)).toEqual({ text: 'nginx:1.27' })
  })
  it('is said with the volume, and so is that it is read-only no longer', () => {
    const reader = service({ name: 'reader', volumes: worker.volumes, notCarried: [{ what: 'read-only volume uploads', why: '' }] })
    expect(volumeNote(all, worker, worker.volumes![0])).toBe('uploads, shared with web and Mailer')
    expect(volumeNote([web, reader], reader, reader.volumes![0])).toBe('uploads, shared with web. The file has it read-only; here the service can write to it too')
    expect(volumeNote(all, web, web.volumes![1])).toBeUndefined()
    expect(volumeNote(all, web, { path: '/etc/app', source: './conf', bind: true })).toBe('Starts empty: ./conf stays behind')
  })
})

describe('cardLine', () => {
  it.each<[string, ComposeService, string, boolean]>([
    ['nothing to see to', service({}), 'nginx:1.27', false],
    ['only what Servera does itself', without(['container_name'], ['routing labels'], ['healthcheck']), 'nginx:1.27', false],
    ['a build', service({ build: { context: './web' }, image: '', notCarried: [{ what: 'build: ./web', why: '' }] }), 'Needs its repository', true],
    ['an image nobody has', without(['image nginx:nope', 'its registry does not have it'], ['port 8443']), 'Image not found', true],
    ['a second port', without(['container_name'], ['port 8443']), 'Port 8443 stays behind', true],
    ['a file', without(['file ./config/nginx.conf']), 'nginx.conf stays behind', true],
    ['an env file', without(['env_file']), 'env_file stays behind', true],
    ['devices', without(['devices']), 'Devices stay behind', true],
    ['a service of another file', without(['extends: common.yml']), 'What it takes from common.yml stays behind', true],
    ['the Docker socket', without(['the Docker socket']), 'The Docker socket stays behind', true],
    ['what only another Servera knows', without(['container_name'], ['x-servera.protected']), 'x-servera.protected stays behind', true],
    ['several', without(['env_file'], ['port 53/udp'], ['the Docker socket']), '3 things stay behind', true],
    ['a directory of settings', without(['host directory ./conf.d', "a host's directories are not given to services; /etc/nginx/conf.d gets a volume instead"]), 'conf.d stays behind', true],
    ['a directory of the system', without(['host directory /sys', "a host's directories are not given to services"]), 'sys stays behind', true],
    ['a volume two services had', without(['volume uploads shared with web', 'a volume belongs to one service']), 'uploads is not shared', true],
    ["a database's first scripts", without(['directory ./initdb.d', 'a managed database starts from its own empty data']), 'initdb.d stays behind', true],
    ["a database's own command", without(['command: mysqld --skip-ssl']), 'Its command stays behind', true],
    ['a name the bucket cannot take', without(['S3_HOST=minio', 'it names minio without a URL']), 'S3_HOST needs a new value', true],
    ["the host's clock", without(['/etc/localtime', 'a service has its own clock']), 'nginx:1.27', false],
    ['a directory of data', without(['host directory ./data', "a host's directories are not given to services; /var/lib/data gets a volume instead"]), 'nginx:1.27', false],
  ])('%s', (_name, s, text, warn) => {
    expect(cardLine(s)).toEqual(warn ? { text, warn } : { text })
  })
})
