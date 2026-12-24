import { expect, test } from 'vitest'
import type { CanvasService, DBRebuild, DBVersionInfo, RedisVersionInfo } from '@/lib/types'
import { buildChange, imageWaits, isRebuilding, modulesOf, nameOfImage, rebuildState, redisOffer, supportOf, unfinished, versionName } from './versions'

const NOW = Date.parse('2026-12-22T12:00:00Z')
const ago = (h: number) => new Date(NOW - h * 3_600_000).toISOString()
const rebuild = (p: Partial<DBRebuild>, doc: Partial<DBRebuild['doc']> = {}) =>
  ({ status: 'running', step: 'copying', detail: '', finishedAt: null, switchedAt: null, ...p, doc: { fromMajor: '17', toMajor: '18', tables: 12, rows: 3401, sizeBytes: 812_000_000, ...doc } }) as DBRebuild

test('says how long a release gets fixes, and when that is a reason to act', () => {
  expect(supportOf({ cycle: '18', eol: '2030-11-14', state: 'supported' })).toEqual({ text: 'Security fixes until 14 Nov 2030', ends: false })
  expect(supportOf({ cycle: '14', eol: '2026-11-12', state: 'ending' })?.text).toBe('Security fixes end on 12 Nov 2026')
  expect(supportOf({ cycle: '13', eol: '2025-11-13', state: 'ended' })).toEqual({ text: 'No security fixes since 13 Nov 2025', ends: true })
  expect(supportOf({ cycle: '99', state: 'unknown' })).toBeUndefined()
  expect(supportOf(undefined)).toBeUndefined()
})

test('knows that another image waits for a deploy', () => {
  const node = (image: string, runs?: string, next?: string) =>
    ({ config: { source: { image } }, deployment: runs ? { config: { source: { image: runs } } } : null, next: next ? { config: { source: { image: next } } } : null }) as CanvasService
  expect(imageWaits(node('mysql:9.7', 'mysql:8.4'))).toBe(true)
  expect(imageWaits(node('mysql:9.7', 'mysql:9.7'))).toBe(false)
  // On its way already.
  expect(imageWaits(node('mysql:9.7', 'mysql:8.4', 'mysql:9.7'))).toBe(false)
  expect(imageWaits(node('mysql:9.7'))).toBe(false)
})

test('names an image as people do', () => {
  expect(nameOfImage('valkey/valkey-bundle:9-alpine')).toBe('Valkey 9')
  expect(nameOfImage('redis:8.2-alpine')).toBe('Redis 8.2')
  expect(nameOfImage('registry.example.com:5000/team/postgres:18.1')).toBe('PostgreSQL 18.1')
  expect(nameOfImage('mongo')).toBe('MongoDB')
  expect(nameOfImage('ghcr.io/acme/store:3')).toBe('ghcr.io/acme/store')
})

test('names what runs, and what a newer build of it changes', () => {
  expect(versionName({ version: '17.12', targets: [] } as unknown as DBVersionInfo)).toBe('PostgreSQL 17.12')
  expect(versionName({ version: '11.8.3', flavor: 'mariadb', upgrades: [] } as unknown as DBVersionInfo)).toBe('MariaDB 11.8.3')
  expect(versionName({ version: '9.0.1', server: 'valkey', modules: [] } as unknown as DBVersionInfo)).toBe('Valkey 9.0.1')
  expect(versionName({ version: '8.2.1', image: 'mongo:8', compatibility: '8.2', upgrades: [] })).toBe('MongoDB 8.2.1')
  expect(buildChange('ghcr.io/servera-build/servera-postgres:17-0.9.1', 'ghcr.io/servera-build/servera-postgres:17-0.9.2')).toBe('0.9.1 → 0.9.2')
  expect(buildChange('postgres:17', 'ghcr.io/servera-build/servera-postgres:17-0.9.2')).toBe('0.9.2')
})

test('knows an upgrade that is not finished', () => {
  expect(unfinished({ version: '9.0.9', compatibility: '8.0' })).toBe('9.0')
  expect(unfinished({ version: '9.0.9', compatibility: '9.0' })).toBeUndefined()
})

test('says what a Redis can move to, and what it gains', () => {
  const info = (p: Partial<RedisVersionInfo>) => ({ server: 'valkey', version: '8.1.4', image: 'valkey/valkey:8-alpine', modules: [], updateImage: '', ...p }) as RedisVersionInfo
  expect(redisOffer(info({}))).toBeUndefined()
  expect(redisOffer(info({ updateImage: 'valkey/valkey-bundle:9-alpine' }))).toEqual({ name: 'Valkey 9', brings: 'JSON, search and Bloom filters' })
  expect(redisOffer(info({ updateImage: 'valkey/valkey-bundle:9-alpine', modules: ['json', 'ldap'] }))).toEqual({ name: 'Valkey 9', brings: undefined })
  expect(redisOffer(info({ server: 'redis', updateImage: 'redis:8.2-alpine' }))).toEqual({ name: 'Redis 8.2', brings: undefined })
  expect(modulesOf(['ldap', 'acme', 'bf', 'json'])).toBe('JSON, Bloom filters, LDAP, acme')
  expect(modulesOf(['vectorset', 'search', 'ReJSON'])).toBe('JSON, Search, Vector sets')
})

test('tells where a rebuild is', () => {
  expect(rebuildState(null, NOW)).toBeUndefined()
  expect(rebuildState(rebuild({}), NOW)).toEqual({ is: 'running', title: 'Upgrading to 18', step: 'Copying every database. Reads work, writes wait.', done: 1 })
  expect(rebuildState(rebuild({ step: 'switching' }, { toMajor: '17' }), NOW)).toEqual({ is: 'running', title: 'Rebuilding', step: 'Restarting on the copy', done: 3 })
  expect(rebuildState(rebuild({ status: 'switched', step: 'rolling-back' }), NOW)).toMatchObject({ is: 'running', title: 'Going back' })
  expect([rebuild({}), rebuild({ status: 'switched', step: 'rolling-back' }), rebuild({ status: 'switched', step: '' }), rebuild({ status: 'failed', step: 'copying' }), null].map(isRebuilding)).toEqual([true, true, false, false, false])
})

test('tells what was verified, and what is still kept', () => {
  const switched = rebuild({ status: 'switched', step: '', switchedAt: ago(2) }, { fromVersion: '17.12' })
  expect(rebuildState(switched, NOW)).toEqual({
    is: 'switched',
    title: 'Upgraded from 17.12',
    text: 'All 3,401 rows are there. The old data stays until you finish.',
    problem: undefined,
  })
  expect(rebuildState({ ...switched, doc: { ...switched.doc, toMajor: '17' } }, NOW)).toMatchObject({ title: 'Rebuilt 2 hr ago' })
  expect(rebuildState({ ...switched, doc: { ...switched.doc, rows: 0 } }, NOW)).toMatchObject({ text: 'The old data stays until you finish.' })
  expect(rebuildState({ ...switched, detail: 'Going back failed: no space' }, NOW)).toMatchObject({ problem: 'Going back failed: no space' })
  expect(rebuildState(rebuild({ status: 'finished', step: '' }), NOW)).toBeUndefined()
})

test('tells for three days why one failed, and that nothing changed', () => {
  const failed = (detail: string, h = 3) => rebuildState(rebuild({ status: 'failed', step: '', detail, finishedAt: ago(h) }), NOW)
  expect(failed('orders has 64,210 rows here and 64,208 in the copy')).toEqual({
    is: 'failed',
    text: 'The upgrade failed 3 hr ago: orders has 64,210 rows here and 64,208 in the copy. The database runs as before.',
    why: 'Orders has 64,210 rows here and 64,208 in the copy.',
    after: 'The database runs as before.',
  })
  expect(failed('Servera restarted during the rebuild; the database runs as before')).toMatchObject({ text: 'The upgrade failed 3 hr ago: Servera restarted during the rebuild; the database runs as before.' })
  // It takes no writes yet, or does not run: what it says has to stand alone.
  const readOnly = rebuild({ status: 'failed', step: '', detail: 'agent disconnected; the database takes no writes until it can be reached', finishedAt: ago(3) }, { readOnly: 'agent disconnected' })
  expect(rebuildState(readOnly, NOW)).toMatchObject({ text: expect.stringMatching(/takes no writes until it can be reached\.$/), after: undefined })
  expect(failed('the rebuilt database did not start (x), and going back failed too (y): deploy the database to retry')).toMatchObject({ text: expect.stringMatching(/to retry\.$/) })
  expect(failed('x', 80)).toBeUndefined()
})
