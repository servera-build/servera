import { describe, expect, test } from 'vitest'
import type { CanvasService, Environment, ProjectListItem, Role } from '@/lib/types'
import type { ServiceAction } from '../service/serviceActions'
import { beginning, find } from './find'
import type { Line, World } from './lines'

// ---- a small installation ---------------------------------------------------------------------------

const PROD = 'e1'
const STAGING = 'e2'

interface Sv {
  name: string
  kind?: string
  template?: string
  source?: string
  repo?: string
  volume?: string
  is?: string
}

const project = (name: string, services: Sv[], more: Partial<ProjectListItem> = {}) =>
  ({
    id: `p-${name}`,
    name,
    workspaceId: 'w1',
    favorite: false,
    updatedAt: '2026-01-01T00:00:00Z',
    environments: [{ id: PROD, name: 'production' }],
    preview: services.map((s) => ({
      id: `${name}/${s.name}`,
      name: s.name,
      kind: s.kind ?? 'app',
      template: s.template ?? '',
      icon: '',
      sourceType: s.source ?? 'repo',
      repo: s.repo,
      state: { is: s.is ?? 'online' },
      volumes: s.volume ? [{ id: `v-${s.volume}`, name: s.volume, environmentId: PROD }] : undefined,
    })),
    ...more,
  }) as unknown as ProjectListItem

const shop = project(
  'storefront',
  [
    { name: 'api', repo: 'https://github.com/acme/backend' },
    { name: 'web' },
    { name: 'worker' },
    { name: 'postgres', kind: 'database', template: 'postgres', source: 'image', volume: 'pgdata' },
  ],
  { environments: [{ id: PROD, name: 'production' }, { id: STAGING, name: 'staging' }] as never },
)
const analytics = project('analytics', [{ name: 'api' }, { name: 'ingest', source: 'code' }, { name: 'redis', kind: 'database', template: 'redis', source: 'image' }])

const environment = (id: string, slug: string) => ({ id, slug, name: slug }) as Environment

const node = (name: string, more: Partial<CanvasService> = {}) =>
  ({
    service: { id: `storefront/${name}`, name, kind: 'app', template: '' },
    config: { source: { type: 'repo' }, deploy: {} },
    state: { is: 'online' },
    deployment: { status: 'active', config: {} },
    domains: [],
    volumes: [],
    variablesChanged: false,
    settingsChanged: false,
    ...more,
  }) as unknown as CanvasService

const action = (id: ServiceAction['id'], label: string): ServiceAction => ({ id, label, icon: null, run: () => {}, danger: id === 'delete' })

const home: World = {
  admin: true,
  role: 'owner',
  projects: [shop, analytics],
  servers: [{ id: 'n1', name: 'fsn1-a' }],
  extensions: [{ id: 'x1', name: 'Tripwire' }],
  workspaces: [{ id: 'w1', name: 'Acme', slug: 'acme', role: 'owner' }],
  workspaceId: 'w1',
  theme: 'dark',
  visits: [],
  path: '/',
  map: false,
  environments: [],
  services: [],
  doings: {},
}
const map: World = {
  ...home,
  path: '/projects/p-storefront',
  projectId: 'p-storefront',
  map: true,
  environments: [environment(PROD, 'production'), environment(STAGING, 'staging')],
  services: ['api', 'web', 'worker', 'postgres'].map((n) => node(n)),
}
const api: World = {
  ...map,
  map: false,
  serviceId: 'storefront/api',
  doings: { 'storefront/api': [action('redeploy', 'Redeploy'), action('terminal', 'Terminal'), action('stop', 'Stop…'), action('delete', 'Delete Service…')] },
}

const says = (l: Line) => (l.where ? `${l.name} · ${l.where}` : l.name)
const top = (query: string, w: World, n = 1) => find(query, w).lines.slice(0, n).map(says)
const first = (query: string, w: World) => find(query, w).lines[0]

// ---- what it finds ----------------------------------------------------------------------------------

describe('things', () => {
  test('are found by name anywhere, with what they are in', () => {
    expect(top('storefront', home)).toEqual(['storefront'])
    expect(top('ingest', home)).toEqual(['ingest · analytics'])
    expect(first('ingest', home).href).toBe('/projects/p-analytics?service=analytics%2Fingest')
    expect(top('pgdata', home)).toEqual(['pgdata · postgres · storefront'])
    expect(top('fsn', home)).toEqual(['fsn1-a · Servers'])
    expect(first('fsn', home).href).toBe('/servers/n1')
  })

  test('a shared volume is found once, with the service it belongs to', () => {
    const volume = { id: 'v1', name: 'uploads', environmentId: PROD, serviceId: 'storefront/web' }
    const open: World = { ...map, services: [node('api', { volumes: [volume] as never }), node('web', { volumes: [volume] as never })] }
    expect(find('uploads', open).lines.filter((l) => l.id === 'volume:v1').map(says)).toEqual(['uploads · web'])
  })

  test('say which workspace they are in when that is another one', () => {
    const second: World = { ...home, projects: [shop, analytics, project('site', [], { workspaceId: 'w2' })], workspaces: [...home.workspaces, { id: 'w2', name: 'Northwind', slug: 'northwind' }] as World['workspaces'] }
    expect(top('site', second)).toEqual(['site · Northwind'])
    expect(top('storefront', second)).toEqual(['storefront'])
    expect(top('acme storefront', second)).toEqual(['storefront'])
  })

  test('are found by what they are and by their repository', () => {
    expect(top('sql', home)).toEqual(['postgres · storefront'])
    expect(top('function', home)).toEqual(['ingest · analytics'])
    expect(top('database', home, 3)).toEqual(['postgres · storefront', 'redis · analytics', 'New Project'])
    expect(top('volume', home)).toEqual(['pgdata · postgres · storefront'])
    expect(top('environment', map)).toEqual(['staging · Environments'])
    expect(top('server', home, 2)).toEqual(['fsn1-a · Servers', 'Servers'])
    expect(top('backend', home)).toEqual(['api · storefront'])
  })

  test('come before settings that begin the same', () => {
    expect(top('work', home, 2)).toEqual(['worker · storefront', 'Workspace · People'])
  })

  test('of the open project come before the same name elsewhere, then what was opened last', () => {
    const visited: World = { ...home, visits: [{ kind: 'service', id: 'analytics/api', project: 'p-analytics' }] }
    expect(top('api', visited, 2)).toEqual(['api · analytics', 'api · storefront'])
    // Nothing is said of what is here.
    expect(top('api', { ...map, visits: visited.visits }, 2)).toEqual(['api', 'api · analytics'])
    expect(top('analytics api', map)).toEqual(['api · analytics'])
  })
})

describe('settings', () => {
  test('lead to the pane they are in', () => {
    const at = (query: string) => [says(first(query, home)), first(query, home).href]
    expect(at('2fa')).toEqual(['Two-step sign-in · You', '/settings/you'])
    expect(at('password')).toEqual(['Password · You', '/settings/you'])
    expect(at('smtp')).toEqual(['Email server · Notifications', '/settings/notifications'])
    expect(at('gitlab')).toEqual(['Git servers · Sources', '/settings/sources'])
    expect(at('audit')).toEqual(['Activity Log · Settings', '/settings/activity'])
    expect(at('settings')).toEqual(['Settings', '/settings/you'])
    expect(at('servers')).toEqual(['Servers', '/servers'])
  })

  test('of what is open come first', () => {
    expect(top('memory', api)).toEqual(['Memory limit · api'])
    expect(first('memory', api).href).toBe('/projects/p-storefront?service=storefront%2Fapi&tab=settings&section=scale&target=deploy.resources.memoryMB')
    expect(top('dockerfile', api)).toEqual(['Dockerfile path · api'])
    expect(top('domain', api, 2)).toEqual(['Domains · api', 'Domains · Settings'])
    expect(top('settings', api, 2)).toEqual(['Settings · api', 'Settings · storefront'])
    expect(top('settings', map)).toEqual(['Settings · storefront'])
    expect(top('logs', api, 2)).toEqual(['Logs · api', 'Logs · storefront'])
    expect(top('webhook', map)).toEqual(['Webhooks · storefront'])
  })

  test('of something else are found by naming both', () => {
    expect(top('postgres password', home)).toEqual(['Password · postgres · storefront'])
    expect(top('web logs', api)).toEqual(['Logs · web'])
    expect(top('analytics health', map)).toEqual(['Health · analytics'])
    // Its name alone finds the thing, not everything in it.
    expect(find('worker', map).lines.filter((l) => l.where === 'worker')).toEqual([])
  })

  test('of what is neither open nor named are a guess, after what fits by itself', () => {
    expect(top('memory', home, 3)).toEqual(['Memory limit · api · storefront', 'Memory limit · web · storefront', 'Memory limit · worker · storefront'])
    expect(top('password', home, 2)).toEqual(['Password · You', 'Passwords · Sign-In'])
    const services = find('s', { ...home, projects: [shop, project('search-tools', [{ name: 'search' }])] }).lines
    expect(services.findIndex((l) => l.name === 'search')).toBeLessThan(services.findIndex((l) => l.part && l.where?.includes('·')))
  })

  test('are found in the nearest service that has them, when what is open does not', () => {
    expect(top('retention', api)).toEqual(['Keep for · postgres'])
    expect(top('postgis', api)).toEqual(['Extensions · postgres'])
    expect(top('bun', api)).toEqual(['Runtime · ingest · analytics'])
    expect(top('connection string', api)).toEqual(['Overview · postgres'])
    expect(top('endpoint', { ...home, projects: [shop, project('media', [{ name: 'uploads', kind: 'bucket', template: 'bucket', source: '' }])] })).toEqual(['Overview · uploads · media'])
    expect(top('dockerfile', { ...home, projects: [project('site', [{ name: 'web', source: 'image' }]), shop] })).toEqual(['Dockerfile path · api · storefront'])
  })

  test('are those of the thing typed in full, however lately another was open', () => {
    const more: World = { ...home, projects: [project('shop', [{ name: 'api-gateway' }, { name: 'api' }]), project('docs', [{ name: 'site' }])], visits: [{ kind: 'service', id: 'shop/api-gateway', project: 'p-shop' }] }
    expect(top('api logs', more)).toEqual(['Logs · api · shop'])
    expect(top('api gateway logs', more)).toEqual(['Logs · api-gateway · shop'])
    expect(top('docs memory', { ...more, projects: [...more.projects, analytics, shop] }, 2)).toEqual(['Health · docs', 'Memory limit · site · docs'])
    expect(top('delete docs', more)).toEqual(['Delete Project… · docs'])
    expect(top('docs name', more)).toEqual(['Project name · docs'])
  })

  test('are found the way one would ask somebody', () => {
    expect(top('logs of the api', api)).toEqual(['Logs · api'])
    expect(top('open settings', home)).toEqual(['Settings'])
    expect(top('project settings', api)).toEqual(['Settings · storefront'])
    expect(top('change password', home)).toEqual(['Password · You'])
    expect([top('new service', map), top('new service', home)]).toEqual([['Add… · storefront'], ['New Project']])
    // A name may have such a word.
    expect(top('the shop', { ...home, projects: [project('the-shop', []), project('shop', [])] })).toEqual(['the-shop'])
    expect(top('go', { ...home, projects: [project('go', [])] })).toEqual(['go'])
  })

  test('are first what a word means to those who type it', () => {
    expect(top('env', api, 2)).toEqual(['Variables · api', 'Environments · storefront'])
    expect(top('scale', api)).toEqual(['Replicas · api'])
    expect(top('restore', map)).toEqual(['Backups · postgres'])
  })

  test('are those that mean something for what it is', () => {
    const jobs = project('jobs', [{ name: 'nightly', is: 'scheduled' }, { name: 'resize', source: 'code' }, { name: 'uploads', kind: 'bucket', template: 'bucket' }])
    const elsewhere: World = { ...home, projects: [jobs] }
    // A schedule runs one at a time, and a function that comes with its requests needs no number.
    expect(top('nightly replicas', elsewhere)).toEqual([])
    expect(top('resize replicas', elsewhere)).toEqual([])
    expect(top('resize scale to zero', elsewhere)).toEqual(['Scale to zero · resize · jobs'])
    expect(top('uploads endpoint', elsewhere)).toEqual(['Overview · uploads · jobs'])

    // Of the open project more is known: this function keeps running.
    const always = { service: { id: 'jobs/resize', name: 'resize', kind: 'app', template: '' }, config: { source: { type: 'code', mode: 'worker' }, deploy: {} } } as never
    const open: World = { ...elsewhere, projectId: 'p-jobs', environments: [environment(PROD, 'production')], services: [node('resize', always)] }
    expect(top('resize replicas', open)).toEqual(['Replicas · resize'])
    expect(top('resize scale to zero', open)).toEqual([])
  })

  test('of a volume are its own, and those of its backups unless a database makes them', () => {
    const of = (service: string): World => ({ ...map, map: false, volumeId: 'v1', services: [node('api'), node(service, { volumes: [{ id: 'v1', name: 'uploads', serviceId: `storefront/${service}` }] } as never)] })
    expect(top('mount', of('web'))).toEqual(['Mounted at · uploads'])
    expect(first('retention', of('web'))).toMatchObject({ name: 'Keep for', where: 'uploads', href: '/projects/p-storefront?volume=v1&tab=backups' })
    const database = of('postgres')
    database.services[1] = { ...database.services[1], service: { ...database.services[1].service, kind: 'database', template: 'postgres' } }
    expect(top('retention', database, 9)).not.toContain('Keep for · uploads')
  })

  test('lead to a build server once there is one, or once it is set', () => {
    const rows = (w: World) => find('build server', w).lines.filter((l) => l.href?.includes('build.buildServer')).length
    const set: World = { ...api, services: api.services.map((s) => ({ ...s, config: { ...s.config, build: { buildServer: true } } })) as World['services'] }
    expect([rows(api) > 0, rows({ ...api, buildServer: true }) > 0, rows(set) > 0]).toEqual([false, true, true])
    // One that an extension adds is for the open project alone.
    expect([rows({ ...api, addsBuildServers: true }) > 0, rows({ ...api, addsBuildServers: true, projectId: 'another' }) > 0]).toEqual([true, false])
  })

  test('has the extensions that are installed, and the page they are on', () => {
    expect(find('tripwire', home).lines[0]).toMatchObject({ name: 'Tripwire', where: 'Extensions', href: '/settings/extensions/x1' })
    expect(top('plugins', home)).toContain('Extensions · Settings')
  })

  test('are only offered to those who may open them', () => {
    const member: World = { ...home, admin: false, role: 'member', servers: [] }
    expect(top('smtp', member)).toEqual([])
    expect(top('servers', member)).not.toContain('Servers')
    expect(top('new workspace', member)).not.toContain('New Workspace…')
    expect(top('2fa', member)).toEqual(['Two-step sign-in · You'])
  })
})

describe('doings', () => {
  test('are those of someone’s role', () => {
    const as = (role: Role): World => ({ ...api, role, workspaces: api.workspaces.map((ws) => ({ ...ws, role })) })
    const names = (w: World, query: string) => find(query, w).lines.map((l) => l.name)
    expect(names(as('admin'), 'environment')).toContain('New Environment…')
    expect(names(as('member'), 'environment')).not.toContain('New Environment…')
    expect(names(as('member'), 'add')).toContain('Add…')
    const viewer = as('viewer')
    expect(names(viewer, 'add')).not.toContain('Add…')
    expect(names(viewer, 'new project')).not.toContain('New Project')
    expect(names(viewer, 'compose')).toEqual([])
    // They hold secrets, so nobody who only looks may read them.
    expect(names(as('member'), 'variables')).toEqual(expect.arrayContaining(['Variables', 'Shared Variables']))
    expect(names(viewer, 'variables')).toEqual([])
    expect(find('stop', viewer).ask).toEqual([])
    expect(beginning(viewer, 9).ask).toEqual([])
  })

  test('are asked for the open service, and for others once they are typed', () => {
    expect(find('api', api).ask.map((a) => a.serviceId)).toEqual(['storefront/api'])
    expect(find('worker', map).ask).toEqual([])
    expect(find('stop worker', map).ask.map((a) => a.serviceId)).toEqual(['storefront/worker'])
    expect(find('restart ingest', home).ask).toEqual([{ projectId: 'p-analytics', serviceId: 'analytics/ingest', env: undefined }])
  })

  test('stand under the words people have for them', () => {
    expect(first('terminal', api)).toMatchObject({ name: 'Terminal', href: '/projects/p-storefront?service=storefront%2Fapi&terminal=true' })
    expect(first('shell', api)).toMatchObject({ name: 'Terminal' })
    expect(top('restart', api)).toEqual(['Redeploy · api'])
    expect(top('delete', api)).toEqual(['Delete Service… · api'])
    expect(first('stop', api).does).toEqual({ do: 'service', action: 'stop', at: { projectId: 'p-storefront', serviceId: 'storefront/api', env: undefined } })
    expect(first('dark', home).does).toEqual({ do: 'theme', theme: 'dark' })
    expect(top('theme', home, 3)).toEqual(['Light · Appearance', 'Dark · Appearance', 'Automatic · Appearance'])
    expect(top('logout', home)).toEqual(['Sign Out'])
    expect(top('trash', home)).toEqual(['Recently Deleted'])
    expect(top('new', map, 2)).toEqual(['New Environment… · storefront', 'New Project'])
    expect(top('new', home)).toEqual(['New Project'])
    expect(top('docker compose', map)).toEqual(['Compose File · storefront'])
    expect(top('railway', home)).toEqual(['Move from Railway · New Project'])
  })

  test('are not ready on Enter while nothing says to which service', () => {
    const redeploy = [action('redeploy', 'Redeploy'), action('stop', 'Stop…')]
    const some = (...ids: string[]) => Object.fromEntries(ids.map((id) => [id, redeploy]))
    const ready = (query: string, w: World) => {
      const { lines, ready } = find(query, w)
      return `${says(lines[0])}: ${ready}`
    }
    const doings = some('storefront/api', 'storefront/web', 'storefront/worker', 'storefront/postgres', 'analytics/api')
    expect(ready('redeploy', { ...api, doings })).toBe('Redeploy · api: true')
    expect(ready('redeploy', { ...map, doings })).toBe('Redeploy · api: false')
    expect(ready('redeploy web', { ...map, doings })).toBe('Redeploy · web: true')
    expect(ready('redeploy web', { ...home, projects: [shop, project('docs', [{ name: 'web' }])], doings: some('storefront/web') })).toBe('Redeploy · web · storefront: false')
    const many = ['a', 'b', 'c', 'd', 'e'].map((n) => project(n, [{ name: 'web' }]))
    expect(ready('redeploy web', { ...home, projects: many, doings: { ...some('a/web'), 'b/web': [], 'c/web': [] } })).toBe('Redeploy · web · a: false')
    expect(ready('redeploy', { ...home, projects: many, doings: { ...some('a/web'), 'b/web': [], 'c/web': [] } })).toBe('Redeploy · web · a: false')
    // The only one here that can be.
    expect(ready('redeploy', { ...map, projects: [project('storefront', [{ name: 'web' }, { name: 'api' }]), ...many], doings: { ...some('storefront/web'), 'storefront/api': [] } })).toBe('Redeploy · web: true')
    // The one here is meant, though another project has one too; from outside either may be.
    expect(ready('redeploy api', { ...map, doings })).toBe('Redeploy · api: true')
    expect(ready('redeploy api', { ...home, doings })).toBe('Redeploy · api · storefront: false')
    expect(ready('redeploy analytics api', { ...home, doings })).toBe('Redeploy · api · analytics: true')
    // This one asks first.
    expect(ready('stop', { ...map, doings })).toBe('Stop… · api: true')
  })

  test('deploy what waits, before the place that says it happened', () => {
    const waiting: World = { ...map, services: [node('api', { variablesChanged: true, changes: 2 }), node('web', { settingsChanged: true }), node('worker')] }
    expect(first('deploy', waiting)).toMatchObject({ name: 'Deploy 3 Changes', does: { do: 'deploy', services: [{ name: 'api' }, { name: 'web' }] } })
    expect(top('deploy', { ...waiting, serviceId: 'storefront/web' })).toEqual(['Deploy 3 Changes · storefront'])
    expect(top('deploy', map).join()).not.toContain('Change')
  })

  test('switch the environment and keep the place', () => {
    expect(first('staging', { ...api, tab: 'logs' }).href).toBe('/projects/p-storefront?env=e2&service=storefront%2Fapi&tab=logs')
    expect(first('production', { ...api, env: STAGING }).href).toBe('/projects/p-storefront?service=storefront%2Fapi')
    expect(first('sync', { ...api, env: STAGING }).name).toBe('Sync staging From…')
  })
})

// ---- nothing typed ----------------------------------------------------------------------------------

describe('nothing typed', () => {
  const visits: World['visits'] = [
    { kind: 'service', id: 'storefront/api', project: 'p-storefront' },
    { kind: 'project', id: 'p-storefront' },
    { kind: 'pane', id: 'backups' },
    { kind: 'service', id: 'storefront/web', project: 'p-storefront', env: STAGING },
    { kind: 'service', id: 'gone', project: 'p-storefront' },
    { kind: 'server', id: 'n1' },
  ]
  const recent = (w: World, rows = 9) => beginning(w, rows).recent.map(says)

  test('begins with what was opened last, without what is open or gone', () => {
    expect(recent({ ...home, visits }).slice(0, 5)).toEqual(['api · storefront', 'storefront', 'Backups · Settings', 'web · storefront · staging', 'fsn1-a · Servers'])
    expect(recent({ ...api, visits }).slice(0, 3)).toEqual(['Backups · Settings', 'web · staging', 'fsn1-a · Servers'])
    expect(recent({ ...home, path: '/settings/backups', visits })).not.toContain('Backups · Settings')
  })

  test('says the environment only of what is in another one', () => {
    const staging: World = { ...map, env: STAGING, visits: visits.slice(3, 4).concat(visits.slice(0, 1)) }
    const lines = beginning(staging, 9).recent
    expect(lines.slice(0, 2).map((l) => [says(l), l.href])).toEqual([
      ['web', '/projects/p-storefront?env=e2&service=storefront%2Fweb'],
      ['api · production', '/projects/p-storefront?service=storefront%2Fapi'],
    ])
  })

  test('goes on with what can be done here', () => {
    const here = (w: World) => beginning(w, 9).here.map((l) => l.name)
    expect(here(home)).toEqual(['New Project'])
    expect(here(map)).toEqual(['Add…', 'Arrange', 'Show Everything', 'staging'])
    expect(here({ ...home, path: '/settings/you' })).toEqual([])
    const changed = node('api', { variablesChanged: true, domains: [{ id: 'd1', hostname: 'api.example.com', kind: 'custom', dns: { state: 'live' } }] as never })
    // What deletes is there for those who type it.
    expect(here({ ...api, services: [changed] })).toEqual(['Deploy 1 Change', 'Open api.example.com', 'Redeploy', 'Terminal', 'Stop…'])
  })

  test('leads back to the environment one just left once', () => {
    const { recent, here } = beginning({ ...map, env: STAGING, visits: [{ kind: 'project', id: 'p-storefront' }] }, 9)
    expect(recent.map(says)[0]).toBe('storefront · production')
    expect(here.map(says)).not.toContain('production · Environments')
  })

  test('fills the list, and no more', () => {
    for (const w of [home, map, api, { ...home, visits }]) {
      const { recent, here } = beginning(w, 9)
      expect(recent.length + here.length).toBeLessThanOrEqual(9)
    }
    expect(beginning({ ...home, projects: [] }, 9)).toMatchObject({ recent: [], here: [{ name: 'New Project' }, { name: 'Servers' }, { name: 'Settings' }] })
  })
})

test('is quick with three hundred services', () => {
  const many = Array.from({ length: 30 }, (_, p) => project(`project-${p}`, Array.from({ length: 10 }, (_, s) => ({ name: `service-${p}-${s}` }))))
  const w: World = { ...home, projects: many }
  const typed = ['s', 'se', 'ser', 'service-29-9', 'memory', 'project-7 logs', 'zzzz']
  // The best round counts: the others say how busy the machine is.
  const rounds = Array.from({ length: 5 }, () => {
    const started = performance.now()
    for (const q of typed) find(q, w)
    return (performance.now() - started) / typed.length
  })
  expect(Math.min(...rounds)).toBeLessThan(25)
  expect(top('service-29-9', w)).toEqual(['service-29-9 · project-29'])
  expect(top('project-7 logs', w)[0]).toContain('project-7')
})
