import { describe, expect, test } from 'vitest'
import type { Deployment, DeploymentLogLine, ServiceConfig } from '@/lib/types'
import { asideOf, brokenNow, byWhom, canGoAnyway, imageName, isStopped, meantPublic, onlyByHand, problemOf, reachOf, reasonOf, runsWith, sendsRequest, settingsOf, shownSecrets, stepsOf, titleOf, waitsFor, wasLive, whoOf, wordOf } from './deployment'

const config = (c: Partial<ServiceConfig> = {}): ServiceConfig => ({
  source: { type: 'repo', autoDeploy: true, repo: 'https://github.com/acme/api', branch: 'main' },
  build: {},
  deploy: { resources: {} },
  networking: {},
  backup: {},
  ...c,
})

const at = (s: number) => new Date(Date.UTC(2026, 2, 4, 12) + s * 1000).toISOString()

const deployment = (d: Partial<Deployment> = {}): Deployment => ({
  id: 'd1',
  serviceId: 's1',
  environmentId: 'e1',
  nodeId: 'n1',
  status: 'active',
  statusDetail: '',
  trigger: 'push',
  triggeredBy: null,
  config: config(),
  source: { repo: 'https://github.com/acme/api', branch: 'main', commit: '3f2c1abdeadbeef', message: 'Fix the total\n\nWith a coupon it was wrong.', authorName: 'Ada Lovelace' },
  image: 'servera/api:3f2c1ab',
  createdAt: at(0),
  updatedAt: at(60),
  buildStartedAt: at(1),
  buildFinishedAt: at(40),
  startedAt: at(41),
  liveAt: at(50),
  finishedAt: null,
  ...d,
})

const failed = (statusDetail: string, d: Partial<Deployment> = {}) => deployment({ status: 'failed', statusDetail, liveAt: null, ...d })
const line = (seq: number, s: number, text: string, stream = 'deploy'): DeploymentLogLine => ({ seq, ts: at(s), stream, line: text })

describe('what was deployed', () => {
  test('the note of its changes, the commit, or the image', () => {
    const title = (d?: Partial<Deployment>) => titleOf(deployment(d), 'Ada')
    expect(title({ changeMessage: 'More memory' })).toBe('More memory')
    expect(title()).toBe('Fix the total')
    expect(title({ source: { commit: '3f2c1abdeadbeef' } })).toBe('Commit 3f2c1ab')
    expect(title({ source: { image: 'ghcr.io/acme/api:2.1' }, config: config({ source: { type: 'image', autoDeploy: false, image: 'ghcr.io/acme/api:2.1' } }) })).toBe('acme/api:2.1')
  })

  test('what it changed, where its code is the same', () => {
    const set = (path: string, to: unknown) => ({ path, from: null, to })
    const title = (changes: Partial<NonNullable<Deployment['changes']>>, d: Partial<Deployment> = {}) =>
      titleOf(deployment({ trigger: 'config', source: { image: 'acme/api:2.1' }, config: config({ source: { type: 'image', autoDeploy: false, image: 'acme/api:2.1' } }), changes: { code: false, settings: [], ...changes }, ...d }), 'you')
    expect(title({ settings: [set('networking.port', 9999)] })).toBe('Port 9999')
    expect(title({ settings: [set('deploy.startCommand', null)], variables: [{ key: 'GREETING', change: 'added' }] })).toBe('Start command removed, GREETING added')
    expect(title({ settings: [set('deploy.startCommand', `node ${'x'.repeat(40)}`)] })).toBe('Start command changed')
    expect(title({ settings: [set('deploy.replicas', null), set('deploy.resources.memoryMB', null)] })).toBe('Replicas 1, Memory limit removed')
    expect(title({ settings: [set('source.branch', 'next'), set('deploy.replicas', 3)], variables: [{ key: 'A', change: 'removed' }] })).toBe('Branch: next and 2 more')
    // The image is the title where it is what changed, and a commit where there is another one.
    expect(title({ settings: [set('source.image', 'acme/api:2.1'), set('networking.port', 80)] })).toBe('acme/api:2.1')
    expect(title({ code: true }, { source: { commit: '3f2c1abdeadbeef', message: 'Fix' } })).toBe('Fix')
    expect(title({}, { trigger: 'redeploy' })).toBe('Redeploy')
    expect(title({ code: true }, { trigger: 'manual', source: { message: 'Function code' }, config: config({ source: { type: 'code', autoDeploy: false } }) })).toBe('Code changed')
    expect(title({ settings: [set('networking.port', 80)] }, { changeMessage: 'Back to 80' })).toBe('Back to 80')
  })

  test('who deployed it, where nothing names it', () => {
    const code = { trigger: 'manual', config: config({ source: { type: 'code', autoDeploy: false } }) }
    expect(titleOf(deployment({ ...code, source: { message: 'index.ts +3 −1' } }), 'you')).toBe('index.ts +3 −1')
    expect(titleOf(deployment({ ...code, source: { message: 'Function code' } }), 'Grace')).toBe('Deployment by Grace')
    expect(titleOf(deployment({ ...code, source: {} }), undefined)).toBe('Deployment')
  })

  test('the one it puts back, however often', () => {
    const [first, second] = [deployment({ id: 'a', changeMessage: 'More memory' }), deployment({ id: 'b', trigger: 'rollback', source: { commit: '3f2c1ab', putBack: 'a' } })]
    const again = deployment({ id: 'c', trigger: 'rollback', source: { commit: '3f2c1ab', message: 'Fix the total', putBack: 'b' } })
    expect(titleOf(second, 'you', [second, first])).toBe('Put back: More memory')
    expect(titleOf(again, 'you', [again, second, first])).toBe('Put back: More memory')
    // One that is no longer in the list is told by its code.
    expect(titleOf(again, 'you', [again])).toBe('Put back: Fix the total')
    // One that was sent is called by what it brought, which is not what putting it back does.
    const sent = (message: string) => deployment({ id: 'a', trigger: 'cli', createdAt: '2026-12-22T17:04:00', source: { upload: 'u', message } })
    const back = (message: string) => titleOf(second, 'you', [second, sent(message)])
    for (const named of ['server.js changed', 'Dockerfile added', 'price list.csv deleted', '3 files changed', 'Uploaded shop', 'Uploaded']) expect(back(named)).toBe('Put back: 22 Dec, 17:04')
    for (const own of ['Fix the price', 'The price changed']) expect(back(own)).toBe(`Put back: ${own}`)
  })

  test('an image without its registry and digest', () => {
    expect(['postgres:16', 'ghcr.io/acme/api:2.1', 'localhost:5000/api', 'redis@sha256:1699d99cb4b9acc17f74', 'redis:8@sha256:1699d99c'].map(imageName)).toEqual([
      'postgres:16',
      'acme/api:2.1',
      'api',
      'redis@1699d99cb4b9',
      'redis:8',
    ])
  })

  test('by whom', () => {
    expect(whoOf(deployment(), undefined)).toBe('Pushed by Ada Lovelace')
    expect(whoOf(deployment({ trigger: 'rollback', triggeredBy: 'u1' }), 'you')).toBe('Put back')
    expect(whoOf(deployment({ trigger: 'rollback', triggeredBy: 'u2' }), 'Grace')).toBe('Put back by Grace')
    expect(whoOf(deployment({ trigger: 'manual', triggeredBy: 'u1' }), undefined)).toBe('Deployed')
    expect(whoOf(deployment({ trigger: 'config' }), undefined)).toBe('After a settings change')
    expect(['you', 'Grace', undefined].map((who) => byWhom(deployment({ trigger: 'manual', triggeredBy: 'u1' }), who))).toEqual(['', 'Deployed by Grace', ''])
    expect(byWhom(deployment({ trigger: 'image-update' }), undefined)).not.toBe('')
  })
})

describe('why it failed', () => {
  const says = (detail: string, d?: Partial<Deployment>) => {
    const p = problemOf(failed(detail, d))!
    return [p.title, p.line ?? p.detail, p.fix && ('section' in p.fix ? p.fix.section : 'tab' in p.fix ? p.fix.tab : 'pane' in p.fix ? p.fix.pane : Object.keys(p.fix)[1])]
  }

  test('every way a build on a build server fails', () => {
    expect(says('there is no build server: turn off Build on a build server, or make a server one in Servers')).toEqual(['There is no build server', undefined, 'ownServer'])
    expect(says('Temporary Build Servers adds no build server: no cx33 is free in nbg1')).toEqual(['Temporary Build Servers adds no build server', 'No cx33 is free in nbg1.', 'ownServer'])
    expect(says('Temporary Build Servers did not add a build server within 5 minutes')).toEqual(['Temporary Build Servers did not add a build server', undefined, 'ownServer'])
    expect(says('the build server of Temporary Build Servers did not connect within 10 minutes')).toEqual(['The build server of Temporary Build Servers did not connect', undefined, 'ownServer'])
    expect(says('no build server is online: deploy again when one is back')).toEqual(['No build server is online', 'Deploy again when one is back.', 'source'])
    // A directory that was sent has that row too; over an image it has none.
    const away = (type: '' | 'image') => says('no build server is online: deploy again when one is back', { config: config({ source: { type, autoDeploy: false } }) })[2]
    expect([away(''), away('image')]).toEqual(['source', undefined])
    expect(says('no build server has the processor of hel1 (amd64): turn off Build on a build server, or add one that has it')).toEqual(['No build server fits hel1', 'hel1 is amd64.', 'ownServer'])
    expect(says('fsn1 needs an update before it can build for other servers: update Servera on it (Settings → Updates → Update Servers), then deploy again')).toEqual(['The build server needs an update first', undefined, 'updates'])
    expect(says('fsn1 does not reach hel1: the firewall of hel1 has to let in UDP 51820')).toEqual(['fsn1 does not reach hel1', 'The firewall of hel1 has to let in UDP 51820.', undefined])
    expect(says('copy the image from fsn1: the server it runs on is offline')).toEqual(['The image could not be copied from fsn1', 'The server it runs on is offline.', undefined])
    expect(says('the disk of fsn1 is full. Make room on it, then deploy again')).toEqual(['The disk of fsn1 is full', 'Make room on it, then deploy again.', 'servers'])
    expect(says('fsn1: the agent restarted')).toEqual(['fsn1 does not answer', undefined, undefined])
  })

  test('every way a build fails', () => {
    expect(says("the server's disk is full. Make room on it, then deploy again")).toEqual(["The server's disk is full", 'Make room on it, then deploy again.', 'servers'])
    expect(says('build failed: process "/bin/sh -c npm run build" did not complete successfully: exit code: 2')).toEqual(['The build failed', '“npm run build” ended with exit code 2.', 'build'])
    expect(says('build failed: failed to solve: process "/bin/bash -o pipefail -c make" did not complete successfully: exit code: 137')).toEqual(['The build failed', '“make” was killed, usually for lack of memory.', 'build'])
    expect(says('build failed: failed to solve: dockerfile parse error on line 3')).toEqual(['The build failed', 'Dockerfile parse error on line 3.', 'build'])
    expect(says('railpack could not determine how to build the app')[0]).toBe('Servera cannot tell how to build this app')
    expect(says('root directory "apps/api" does not exist in the repository')).toEqual(['There is no folder apps/api in the repository', undefined, 'source'])
    expect(says('build failed: exit 1', { config: config({ source: { type: 'code', autoDeploy: false } }) })[2]).toBe('code')
    expect(says('build failed: exit 1', { config: config({ source: { type: 'image', autoDeploy: false } }) })[2]).toBeUndefined()
  })

  test('a function that cannot be prepared', () => {
    expect(says('preparing the function failed (exit code 1); it last printed: index.ts: Failed to scan imports')).toEqual(['The function could not be prepared', 'index.ts: Failed to scan imports', 'code'])
    expect(says('preparing the function failed (exit code 1)')).toEqual(['The function could not be prepared', 'Exit code 1.', 'code'])
  })

  test('what cannot be reached', () => {
    expect(says('cannot access https://github.com/acme/api.git: not found, or this installation may not read it')).toEqual(['The repository cannot be read', 'acme/api is private or does not exist.', 'sources'])
    expect(says('pull image: ghcr.io/acme/api:3 is private or does not exist: check the name')).toEqual(['The image cannot be pulled', 'ghcr.io/acme/api:3 is private or does not exist.', 'source'])
    const daemon = 'Error response from daemon: '
    expect(says(`pull image: pull acme/api:9: ${daemon}failed to resolve reference "docker.io/acme/api:9": docker.io/acme/api:9: not found`)).toEqual(['There is no acme/api:9', undefined, 'source'])
    expect(says(`pull image: pull ghcr.io/acme/api:9: ${daemon}manifest unknown`)).toEqual(['There is no acme/api:9', undefined, 'source'])
    expect(says(`pull image: pull nginx:1: ${daemon}toomanyrequests: You have reached your unauthenticated pull rate limit. https://www.docker.com/increase-rate-limit`)).toEqual(['Docker Hub lets no more be pulled for now', 'Wait a while, or give it an account.', 'sources'])
    expect(says(`pull image: there is no image acme/api:9 (${daemon}docker.io/acme/api:9: not found)`)).toEqual(['There is no acme/api:9', undefined, 'source'])
    expect(says('pull image: Docker Hub limits how often images can be pulled: try again later')[0]).toBe('Docker Hub lets no more be pulled for now')
    expect(says(`pull image: pull ghcr.io/acme/api:3: ${daemon}toomanyrequests: retry-after: 1s`)[0]).toBe('ghcr.io lets no more be pulled for now')
    expect(says(`pull image: pull nginx:1: ${daemon}Get "https://registry-1.docker.io/v2/": dial tcp: lookup registry-1.docker.io: no such host`)[1]).toBe('Get "https://registry-1.docker.io/v2/": dial tcp: lookup registry-1.docker.io: no such host.')
    expect(says('server offline: node hel1-b is not connected')).toEqual(['No server could take it', 'Node hel1-b is not connected.', 'servers'])
  })

  test('a container that stops says it in its own words, and where it is mended', () => {
    expect(says('deployment failed: container exited with code 1; it last printed: Error: DATABASE_URL is not set')).toEqual(['It stopped while starting', 'Error: DATABASE_URL is not set', 'variables'])
    expect(says("deployment failed: container exited with code 1; it last printed: Error: Cannot find module '/app/server.js'")).toEqual(['It stopped while starting', "Error: Cannot find module '/app/server.js'", 'deploy'])
    expect(says('deployment failed: container exited with code 1; it last printed: TypeError: x is not a function')[2]).toBeUndefined()
    expect(says('pre-deploy command exited with code 1; it last printed: ERROR: relation "orders" already exists')).toEqual(['The pre-deploy command failed', 'ERROR: relation "orders" already exists', 'deploy'])
    expect(says('pre-deploy command exited with code 2')).toEqual(['The pre-deploy command failed', 'Exit code 2.', 'deploy'])
    expect(says('deployment failed: container exited with code 127')).toEqual(['It stopped while starting', 'Exit code 127.', 'deploy'])
    expect(says('deployment failed: the container could not start: unable to find user app')).toEqual(['The container could not start', 'Unable to find user app.', undefined])
    expect(says('deployment failed: the container crashed 3 times while starting; check the deploy logs')).toEqual(['It keeps stopping while it starts', '3 times in a row.', undefined])
    expect(says('deployment failed: container was killed: out of memory')).toEqual(['It ran out of memory', undefined, 'scale'])
  })

  test('an image that ends at once, or has no shell', () => {
    const image = (deploy: Partial<ServiceConfig['deploy']> = {}) => ({ config: config({ source: { type: 'image', autoDeploy: false, image: 'acme/tool' }, deploy: { resources: {}, ...deploy } }) })
    const zero = 'deployment failed: container exited with code 0'
    expect(problemOf(failed(zero, image()))).toMatchObject({ title: 'It finished at once', detail: 'Nothing in this image keeps running.', fix: { label: 'Set Start Command', target: 'deploy.startCommand' } })
    expect(problemOf(failed(zero, image({ startCommand: 'true' })))).toMatchObject({ detail: 'Nothing in it keeps running.', fix: { label: 'Change Start Command' } })
    expect(problemOf(failed(zero, image({ startArgs: ['/tool', 'version'] })))).toMatchObject({ detail: 'Nothing in it keeps running.', fix: { label: 'Change Start Command' } })
    expect(says(zero, { config: config({ source: { type: 'code', autoDeploy: false } }) })[2]).toBe('code')
    const tini = '[FATAL tini (7)] exec /bin/sh failed: No such file or directory'
    expect(problemOf(failed(`deployment failed: container exited with code 127; it last printed: ${tini}`, image({ startCommand: 'serve' })))).toEqual({ title: 'This image has no shell, so it cannot run a start command', fix: { label: 'Change Start Command', tab: 'settings', section: 'deploy', target: 'deploy.startCommand' } })
    expect(says(`pre-deploy command exited with code 127; it last printed: ${tini}`)[0]).toBe('This image has no shell, so it cannot run a pre-deploy command')
  })

  test('a variable that its arguments use and it does not have', () => {
    expect(says('the start command uses ${{NOPE}}, which is not a variable of this service: add one under Variables and write ${{NAME}}')).toEqual([
      'The start command cannot run',
      'The start command uses ${{NOPE}}, which is not a variable of this service: add one under Variables and write ${{NAME}}.',
      'variables',
    ])
  })

  test('a password the registry does not take', () => {
    const refused = (ref: string) => says(`pull image: the registry refused the saved credentials for ${ref}, or they cannot read it: check them under Settings → Sources (denied)`)[0]
    expect(refused('ghcr.io/acme/api:3')).toBe('ghcr.io refused the saved password')
    expect(refused('acme/api:3')).toBe('Docker Hub refused the saved password')
  })

  test('a check that never passes', () => {
    expect(says('deployment failed: not healthy before timeout: health check /health returned 503')).toEqual(['It never passed its health check', '/health answered 503.', 'deploy'])
    expect(says('deployment failed: not healthy before timeout: health check /health: Get "http://x:3000/health": dial tcp 10.0.0.2:3000: connect: connection refused')).toEqual(['Nothing answers on port 3000', undefined, 'networking'])
    expect(says('deployment failed: not healthy before timeout: port 3000 is not accepting connections')).toEqual(['Nothing answers on port 3000', undefined, 'networking'])
    expect(says('deployment did not become healthy in time')[0]).toBe('It was not ready in time')
  })

  test('a port that never answered, with what the app printed', () => {
    const p = problemOf(failed('deployment failed: not healthy before timeout: port 9999 is not accepting connections; it last printed: Listening on :80'))
    expect(p).toMatchObject({ title: 'Nothing answers on port 9999', line: 'Listening on :80', fix: { section: 'networking' } })
  })

  test('a port nothing answers on, while it listens on another', () => {
    expect(problemOf(failed('deployment failed: not healthy before timeout: port 8080 is not accepting connections; it listens on 9000, 9001'))).toMatchObject({ title: 'Nothing answers on port 8080', detail: 'It listens on 9000, 9001.', fix: { label: 'Use Port 9000', port: 9000 } })
  })

  test('is over once something newer was live', () => {
    const [bad, live, old] = [failed('x', { id: 'bad' }), deployment({ id: 'live' }), failed('x', { id: 'old' })]
    expect(brokenNow([bad, live, old])?.id).toBe('bad')
    expect(brokenNow([deployment({ status: 'queued' }), bad, old])?.id).toBe('bad')
    expect(brokenNow([live, old])).toBeUndefined()
    expect(brokenNow([deployment({ status: 'removed' }), old])).toBeUndefined()
    expect(brokenNow([])).toBeUndefined()
  })

  test('its checks, when nothing was deployed', () => {
    const skipped = (statusDetail: string) => problemOf(deployment({ status: 'skipped', statusDetail }))
    expect(skipped('CI failed: unit tests (failure), lint (timed out)')).toMatchObject({ title: 'Its checks failed', detail: 'Unit tests and lint did not pass.' })
    expect(skipped('CI did not finish within 6 hours')).toMatchObject({ title: 'Its checks did not finish', detail: 'They had 6 hours.' })
    expect(skipped('a newer commit was pushed')).toBeNull()
  })

  test('one that ended without an error, and where it is told to start again', () => {
    const ended = (over: Partial<ServiceConfig> = {}) => problemOf(deployment({ status: 'crashed', statusDetail: 'exited with code 0', config: config(over) }))
    expect(ended()).toEqual({
      title: 'It stopped by itself',
      detail: 'It ended without an error, so it was not started again.',
      fix: { label: 'Change Restart Policy', tab: 'settings', section: 'deploy', target: 'deploy.restartPolicy' },
    })
    const code = { type: 'code' as const, autoDeploy: false }
    expect(ended({ source: code })?.fix).toMatchObject({ target: 'deploy.restartPolicy' })
    // It runs while requests come, so its settings have no such row.
    expect(ended({ source: code, deploy: { resources: {}, scale: {} as NonNullable<ServiceConfig['deploy']['scale']> } })?.fix).toBeUndefined()
  })

  test('whatever else the server says, and nothing when all is well', () => {
    expect(says('deployment failed: something new')).toEqual(['The deployment failed', 'Something new.', undefined])
    expect(says('servera.json: "replicas" must be a number')).toEqual(['servera.json has a mistake', '"replicas" must be a number.', undefined])
    expect(says('')).toEqual(['The deployment failed', undefined, undefined])
    expect(problemOf(deployment())).toBeNull()
    expect(problemOf(deployment({ status: 'crashed', statusDetail: 'exited with code 1' }))).toMatchObject({ title: 'It stopped by itself', detail: 'Exit code 1.' })
  })

  test('in a row, the app’s own words come first', () => {
    expect(reasonOf(failed('deployment failed: container exited with code 1; it last printed: Error: DATABASE_URL is not set'))).toBe('Error: DATABASE_URL is not set')
    expect(reasonOf(failed('deployment failed: not healthy before timeout: health check /health returned 503'))).toBe('It never passed its health check. /health answered 503.')
    expect(reasonOf(failed('deployment failed: not healthy before timeout: port 9999 is not accepting connections; it last printed: Listening on :80'))).toBe('Nothing answers on port 9999')
    expect(reasonOf(failed('deployment failed: not healthy before timeout: health command exited with code 1: database is locked'))).toBe('database is locked')
    expect(reasonOf(deployment())).toBeNull()
  })
})

// The server's sentences: internal/server/firstvisitor_test.go says the same ones.
describe('one that was held back', () => {
  const said = (what: string) => `Not switched: ${what}. Visitors still have the version before.`
  type Check = NonNullable<Deployment['check']>
  const page = (path: string, more: Partial<Check['pages'][number]> = {}) => ({ path, before: 200, after: 200, ms: 12, ...more })
  const held = (what: string, check: Partial<Check> = {}, d: Partial<Deployment> = {}) => failed(said(what), { check: { result: 'held', at: at(55), pages: [page('/')], ...check }, ...d })
  const checkout = held('/checkout answers 500 on the new version', {
    pages: [page('/'), page('/checkout', { after: 500, broken: true, lines: ['GET /checkout', 'TypeError: total is undefined', '    at render (/app/checkout.js:12:9)'] })],
  })

  test('says what was seen, and the line of the app that names the error', () => {
    expect(problemOf(checkout)).toEqual({ title: 'Held back', detail: '/checkout answers 500 on the new version.', line: 'TypeError: total is undefined', held: true })
    expect(reasonOf(checkout)).toBe('Held back. /checkout answers 500 on the new version.')
    const line = (lines?: string[]) => problemOf(held('/a answers 500 on the new version', { pages: [page('/a', { broken: true, lines })] }))?.line
    expect(line(['Traceback (most recent call last):', '  File "app.py", line 3', "KeyError: 'total'"])).toBe("KeyError: 'total'")
    expect(line(['java.lang.NullPointerException: total', '\tat shop.Cart'])).toBe('java.lang.NullPointerException: total')
    expect(line(['panic: runtime error: index out of range'])).toBe('panic: runtime error: index out of range')
    expect(line(['GET /a 500'])).toBeUndefined()
    expect(line()).toBeUndefined()
  })

  test('keeps the whole finding, whatever is in it', () => {
    expect(problemOf(held('KEY can be read in /assets/app.js; the source code can be read in /.git'))?.detail).toBe('KEY can be read in /assets/app.js; the source code can be read in /.git.')
    expect(problemOf(failed('Visitors still have the version before.'))?.held).toBeUndefined()
  })

  test('ends in amber where it was checked, not as a failure', () => {
    expect(stepsOf(checkout, []).at(-1)?.state).toBe('held')
    expect(stepsOf(failed('container exited with code 1'), []).at(-1)?.state).toBe('failed')
  })

  test('can go live as it is until something newer is live, or on its way', () => {
    const with_ = (d: Partial<Deployment>) => canGoAnyway(checkout, [checkout, deployment({ id: 'other', ...d })])
    expect(with_({ createdAt: at(-60), status: 'active' })).toBe(true)
    expect(with_({ createdAt: at(60), status: 'active' })).toBe(false)
    expect(with_({ createdAt: at(60), status: 'building' })).toBe(false)
    expect(with_({ createdAt: at(60), status: 'failed' })).toBe(true)
    expect(with_({ createdAt: at(60), status: 'removed' })).toBe(true)
    expect(with_({ createdAt: at(60), status: 'waiting' })).toBe(true)
    expect(canGoAnyway(failed('container exited with code 1'), [])).toBe(false)
  })

  test('asks about secrets only when they are all of it', () => {
    const leak = (name: string, path = '/app.js', more = {}) => ({ name, path, ...more })
    const names = (check: Partial<Check>) => meantPublic(held('x', check))
    expect(names({ leaks: [leak('MAPS_KEY'), leak('MAPS_KEY', '/')] })).toEqual(['MAPS_KEY'])
    expect(names({ leaks: [leak('A'), leak('OLD', '/', { before: true })] })).toEqual(['A'])
    expect(names({ leaks: [leak('A'), leak('B')] })).toEqual(['A', 'B'])
    expect(names({ leaks: [leak('A'), leak('B'), leak('C')] })).toEqual([])
    expect(names({ leaks: [leak('A'), leak('.git', '/.git/config')] })).toEqual([])
    expect(names({ leaks: [leak('A')], pages: [page('/', { broken: true })] })).toEqual([])
    expect(meantPublic(checkout)).toEqual([])
    expect(meantPublic(deployment())).toEqual([])
  })

  test('names what everybody can read of the version that serves, but for what may be read', () => {
    const check = { ...checkout.check!, leaks: [{ name: 'A', path: '/a.js' }, { name: 'B', path: '/' }] }
    expect(shownSecrets(deployment({ status: 'active', check }), ['A']).map((l) => l.name)).toEqual(['B'])
    expect(shownSecrets(deployment({ status: 'removed', check }))).toEqual([])
    expect(shownSecrets(deployment())).toEqual([])
  })
})

describe('its steps', () => {
  const log = [line(1, 1, 'Cloning https://github.com/acme/api', 'build'), line(2, 38, 'Image is ready: 118 MB', 'build'), line(3, 41, 'Starting 1 container'), line(4, 43, 'Checking /health'), line(5, 50, '✔ Deployment is live')]
  const read = (d: Deployment, lines: DeploymentLogLine[]) => stepsOf(d, lines).map((s) => [s.label, s.state, s.took === undefined ? undefined : s.took / 1000])

  test('once it is live, each with its time', () => {
    expect(read(deployment(), log)).toEqual([['Build', 'done', 40], ['Start', 'done', 2], ['Check', 'done', 7]])
  })

  test('while it is under way, with what is still to come', () => {
    const busy = { liveAt: null, startedAt: null, buildFinishedAt: null }
    expect(read(deployment({ ...busy, status: 'queued', buildStartedAt: null }), [])).toEqual([['Build', 'later', undefined], ['Start', 'later', undefined], ['Check', 'later', undefined], ['Live', 'later', undefined]])
    expect(read(deployment({ ...busy, status: 'building' }), log.slice(0, 1))).toEqual([['Build', 'now', undefined], ['Start', 'later', undefined], ['Check', 'later', undefined], ['Live', 'later', undefined]])
    expect(read(deployment({ status: 'deploying', liveAt: null }), log.slice(0, 4))).toEqual([['Build', 'done', 40], ['Start', 'done', 2], ['Check', 'now', undefined], ['Live', 'later', undefined]])
  })

  test('where it failed', () => {
    expect(read(failed('build failed: exit 1', { startedAt: null, buildFinishedAt: null, finishedAt: at(31) }), [log[0], line(2, 31, '✖ build failed')])).toEqual([['Build', 'failed', 30]])
    expect(read(failed('deployment failed: x', { finishedAt: at(58) }), log.slice(0, 4))).toEqual([['Build', 'done', 40], ['Start', 'done', 2], ['Check', 'failed', 15]])
  })

  test('the command before it starts has a step of its own', () => {
    const lines = [log[0], line(2, 38, 'Running pre-deploy command: npm run migrate'), line(3, 45, 'Starting 1 container'), line(4, 46, 'Checking /health')]
    const d = deployment({ config: config({ deploy: { resources: {}, preDeployCommand: 'npm run migrate' } }), startedAt: at(45) })
    expect(read(d, lines)).toEqual([['Build', 'done', 37], ['Pre-Deploy', 'done', 7], ['Start', 'done', 1], ['Check', 'done', 4]])

    const ofProcfile = [log[0], line(2, 38, 'Running pre-deploy command from the Procfile: npm run migrate'), ...lines.slice(2)]
    expect(read(deployment({ source: { release: 'npm run migrate' }, startedAt: at(45) }), ofProcfile)).toEqual(read(d, lines))
    // While it runs, the page may have the deployment from before it was built.
    expect(read(deployment({ liveAt: null, startedAt: null, buildFinishedAt: null, status: 'building' }), ofProcfile.slice(0, 2))[1]).toEqual(['Pre-Deploy', 'now', undefined])
  })

  test('an image is pulled, a cron job is not started, and without a log the server’s times do', () => {
    expect(read(deployment({ config: config({ source: { type: 'image', autoDeploy: false } }) }), [])).toEqual([['Pull', 'done', 39], ['Start', 'done', 10]])
    expect(read(deployment({ config: config({ deploy: { resources: {}, cronSchedule: '0 4 * * *' } }), startedAt: null, liveAt: at(40) }), [])).toEqual([['Build', 'done', 39]])
  })

  test('what sends a request is pulled, and a directory sent over it is built', () => {
    const request = config({ source: { type: 'http', autoDeploy: false }, deploy: { resources: {}, cronSchedule: '0 4 * * *' } })
    const label = (source: Deployment['source']) => stepsOf(deployment({ config: request, source }), [])[0].label
    expect([label({}), label({ upload: 'u1' })]).toEqual(['Pull', 'Build'])
  })

  test('the ring stops where it ended', () => {
    const reach = (d: Deployment, lines: DeploymentLogLine[]) => reachOf(stepsOf(d, lines))
    const early = reach(failed('x', { startedAt: null, buildFinishedAt: null, buildStartedAt: null }), [])
    const build = reach(failed('x', { startedAt: null, buildFinishedAt: null }), log.slice(0, 1))
    const check = reach(failed('x'), log.slice(0, 4))
    expect(early).toBeLessThan(build)
    expect(build).toBeLessThan(check)
    expect(check).toBeLessThan(1)
  })
})

test('what is over says how', () => {
  const stopped = deployment({ status: 'removed', statusDetail: 'stopped by user' })
  expect([wordOf(stopped, stopped).label, wordOf(deployment()).label, isStopped(stopped, stopped), wasLive(stopped)]).toEqual(['Stopped', 'Live', true, true])
  // Started since: it is one of the past, which is put back and not started.
  const since = { id: 'newer' }
  expect([wordOf(stopped, since).label, isStopped(stopped, since), asideOf(stopped).startsWith('live for')]).toEqual(['Removed', false, true])
  expect(asideOf(deployment({ status: 'cancelled', statusDetail: 'superseded by a newer deployment' }))).toBe('for a newer one')
  expect(asideOf(deployment({ status: 'removed', statusDetail: 'moving to hel1-b' }))).toBe('to move to hel1-b')
  expect(asideOf(deployment({ status: 'removed', statusDetail: 'replaced by a newer deployment', updatedAt: at(50 + 7200) }))).toBe('live for 2 hr')
  expect(asideOf(deployment({ status: 'removed', statusDetail: 'promoted to be its database' }))).toBe('promoted to be its database')
  expect(asideOf(deployment({ status: 'crashed', statusDetail: 'out of memory', updatedAt: at(0) }), Date.parse(at(600)))).toBe('10 min ago')
  expect(waitsFor(deployment({ status: 'waiting', statusDetail: 'Waiting for unit tests' }))).toBe('Unit tests')
  expect(waitsFor(deployment({ status: 'waiting', statusDetail: 'Waiting for CI' }))).toBe('')
  expect(waitsFor(deployment({ status: 'queued', statusDetail: 'Waiting for Postgres' }))).toBe('Waiting for Postgres')
  // It has no place on a build server yet, so nothing is built.
  expect(['Waiting for a build server', 'Copying the image to hel1'].map((statusDetail) => wordOf(deployment({ status: 'building', statusDetail })).label)).toEqual(['Queued', 'Building'])
  expect(waitsFor(deployment({ status: 'deploying', statusDetail: 'port 9999 is not accepting connections' }))).toBe('Port 9999 does not answer')
  expect(waitsFor(deployment({ status: 'deploying', statusDetail: 'health check /up returned 503' }))).toBe('/up answers 503')
  expect(waitsFor(deployment({ status: 'deploying', statusDetail: 'health check /: Get "http://srv-web-01a2-0:3000/": dial tcp 10.129.21.9:3000: connect: connection refused' }))).toBe('Port 3000 does not answer')
  expect(waitsFor(deployment({ status: 'deploying', statusDetail: 'health check /up: connection refused' }))).toBe('/up does not answer')
  // It stays while the new version is checked.
  expect(waitsFor(deployment({ status: 'deploying', statusDetail: 'starting containers' }))).toBe('')
  const image = config({ source: { type: 'image', autoDeploy: false } })
  expect((['building', 'queued'] as const).map((status) => wordOf(deployment({ status, config: image, source: {} })).label)).toEqual(['Deploying', 'Queued'])
  const request = config({ source: { type: 'http', autoDeploy: false } })
  // A directory sent over a request is built.
  expect([{}, { upload: 'u1' }].map((source) => wordOf(deployment({ status: 'building', config: request, source })).label)).toEqual(['Deploying', 'Building'])
  expect(waitsFor(deployment({ status: 'waiting', statusDetail: 'Waiting for Checks' }))).toBe('')
})

test('a request in a preview waits for a person', () => {
  const preview = { preview: { number: 7 } } as unknown as Parameters<typeof onlyByHand>[1]
  const http = config({ source: { type: 'http', autoDeploy: false } })
  const node = (d: Partial<Deployment> | null, saved = http) => ({ config: saved, deployment: d && deployment({ config: http, source: {}, ...d }) })
  expect([onlyByHand(node({}), preview), onlyByHand(node(null), preview), onlyByHand(node({}), {})]).toEqual([true, true, false])
  // What runs counts: a directory deployed over it, or another source.
  expect([onlyByHand(node({ source: { upload: 'u1' } }), preview), onlyByHand(node({ config: config() }), preview)]).toEqual([false, false])
  expect(sendsRequest(node({}, config()))).toBe(true)
})

test('a request that cannot be sent leads to its variables, and not to an image it does not name', () => {
  const http = { config: config({ source: { type: 'http', autoDeploy: false } }) }
  expect(problemOf(failed('the header Authorization uses ${{TOKEN}}, which has a line break in it: a header is one line', http))).toEqual({
    title: 'The request cannot be sent',
    detail: 'The header Authorization uses ${{TOKEN}}, which has a line break in it: a header is one line.',
    fix: { label: 'Edit Variables', tab: 'variables' },
  })
  // The sentences of requestCommand and wrongURL (internal/server/cronrequest.go).
  for (const why of [
    'the request uses ${{NOPE}}, which is not a variable of this service: add one under Variables and write ${{NAME}}',
    'the request uses ${{KEY}} in its URL, with a space or a line break in the value: a URL has none',
    'the request uses ${{BASE}} and ${{PATH}} in its URL, which is no http:// or https:// address once filled in',
    'the request is too long once its variables are filled in: 140 KiB, and at most 127 KiB can be sent (each \' in it counts as four characters)',
    'the header X-Key is empty once its variables are filled in',
  ])
    expect(problemOf(failed(why, http))).toMatchObject({ title: 'The request cannot be sent', fix: { label: 'Edit Variables', tab: 'variables' } })
  expect(problemOf(failed('pull image: curlimages/curl:8 is private or does not exist', http))?.fix).toBeUndefined()
})

test('a body as long as a file is not listed whole', () => {
  const body = config({ source: { type: 'http', autoDeploy: false, request: { url: 'https://a.dev', body: 'x'.repeat(5000) } } })
  expect(settingsOf(body, body).find((s) => s.name === 'Body')?.value).toHaveLength(301)
  const longer = config({ source: { type: 'http', autoDeploy: false, request: { url: 'https://a.dev', body: `${'x'.repeat(5000)}y` } } })
  expect(settingsOf(longer, body).find((s) => s.name === 'Body')).toEqual({ name: 'Body', value: `…${'x'.repeat(20)}y`, now: `…${'x'.repeat(20)}` })
  const command = 'echo a && '.repeat(50)
  const started = config({ deploy: { resources: {}, startCommand: command } })
  expect(settingsOf(started, started).find((s) => s.name === 'Start command')?.value).toBe(command)
  const listed = config({ deploy: { resources: {}, startArgs: ['/app', 'two words'] } })
  expect(settingsOf(listed, started).find((s) => s.name === 'Start command')).toEqual({ name: 'Start command', value: "/app 'two words'", now: command })
})

test('its settings, and where today differs', () => {
  const then = config({ networking: { port: 8080 }, deploy: { resources: { memoryMB: 1024 }, replicas: 2, startCommand: 'node a.js' } })
  const now = config({ networking: { port: 3000 }, deploy: { resources: {}, startCommand: 'node a.js', restartPolicy: 'always' }, source: { type: 'repo', autoDeploy: false, branch: 'main' } })
  expect(settingsOf(then, now)).toEqual([
    { name: 'Branch', value: 'main' },
    { name: 'Start command', value: 'node a.js' },
    { name: 'Port', value: '8080', now: '3000' },
    { name: 'Replicas', value: '2', now: '1' },
    { name: 'Memory limit', value: '1 GB', now: 'no limit' },
    { name: 'Restart policy', value: 'On failure', now: 'Always' },
  ])
})

test('what it runs with: a saved change is not deployed yet', () => {
  const [saved, deployed] = [config({ deploy: { resources: {}, cronSchedule: '0 * * * *' } }), config()]
  expect(runsWith({ config: saved, deployment: deployment({ config: deployed }) })).toBe(deployed)
  expect(runsWith({ config: saved, deployment: deployment({ config: deployed, status: 'removed' }) })).toBe(saved)
  expect(runsWith({ config: saved, deployment: null })).toBe(saved)
})
