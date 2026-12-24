import { describe, expect, it, vi } from 'vitest'
import type { ComposePlan, ComposePreview, FunctionRuntime, GitHubRepo, GitHubStatus, Stack, Template } from '@/lib/types'
import type { Step, View } from '../steps'
import type { World } from '../world'
import { databaseView, imageView, templateView, YOURS } from './catalogue'
import { commandView, cronView, languageView, promptView, starterView, urlView, whenView } from './code'
import { composeView } from './compose'
import { appsView, connectView, folderView, gitView, organizationView, serverView, tokenView, unreadView } from './git'
import { promptItem, startView } from './start'

const repo = (fullName: string, provider: GitHubRepo['provider'] = 'github') => ({ fullName, provider, pushedAt: '2026-12-20T00:00:00Z', cloneUrl: `https://github.com/${fullName}.git` }) as GitHubRepo
const repos = [repo('acme/shop'), repo('acme/api')]
const bun = { key: 'bun', name: 'Bun', version: '1.3', entry: 'index.ts' } as FunctionRuntime
const catalogue = {
  repos,
  runtimes: [bun, { key: 'python', name: 'Python', version: '3.14-1', entry: 'main.py' } as FunctionRuntime],
  databases: [{ key: 'postgres', name: 'PostgreSQL', license: 'PostgreSQL', image: 'postgres:18', versions: ['18', '17'] }, { key: 'mongo', name: 'MongoDB', license: 'SSPL-1.0', image: 'mongo:8' }] as Template[],
  templates: [{ key: 'mealie', name: 'Mealie', category: 'Productivity', description: 'Recipe manager with shopping lists.' }, { key: 'wordpress', name: 'WordPress', category: 'Publishing', description: 'Websites and blogs.' }] as Stack[],
}
const github = (more: object = {}) =>
  ({ configured: true, app: { public: false, advancedUrl: 'https://github.com/settings/apps/x/advanced' }, installations: [{ id: 1 }], workspaces: [{ id: 'w', accounts: ['*'] }], ...more }) as unknown as GitHubStatus

function world(more: Partial<World> = {}): World {
  const nothing = vi.fn()
  return {
    home: true,
    admin: true,
    workspace: 'Acme',
    workspaceId: 'w',
    begun: '',
    all: catalogue,
    ready: true,
    patient: true,
    repos: { data: repos, pending: false },
    github: { data: { configured: false } as GitHubStatus, pending: false },
    compose: { pending: false },
    copied: false,
    method: 'GET',
    setMethod: vi.fn(),
    template: nothing,
    create: { bucket: nothing, emptyService: vi.fn(), emptyProject: nothing, image: nothing, database: nothing, template: nothing, function: nothing, functionOf: nothing, job: nothing, repo: nothing, apps: nothing, compose: nothing } as unknown as World['create'],
    nameProject: vi.fn(),
    go: vi.fn(),
    pick: vi.fn(),
    begin: vi.fn(),
    peek: nothing,
    folder: nothing,
    chooseFile: nothing,
    importCompose: vi.fn(),
    openCompose: vi.fn(),
    railway: nothing,
    dokploy: nothing,
    copyPrompt: nothing,
    openAgents: nothing,
    openSources: nothing,
    connectGitHub: vi.fn(),
    installGitHub: nothing,
    connectServer: vi.fn(),
    readAll: vi.fn(),
    readRepos: vi.fn(),
    readCompose: vi.fn(),
    ...more,
  }
}
type At<T extends Step['at']> = Extract<Step, { at: T }>
/** The rows as they are read. */
const rows = (v: View) => v.items.map((i) => [i.verb, `${i.of ?? ''}${i.name}`].filter(Boolean).join(' '))
const press = (v: View, name: string) => v.items.find((i) => i.name === name)!.act!()

describe('what is typed', () => {
  it('begins with the ways to start', () => {
    expect(rows(startView('', world({ admin: true })))).toHaveLength(13)
    // Only an administrator moves a project from Dokploy.
    expect(rows(startView('', world({ admin: false })))).toHaveLength(12)
    expect(rows(startView('', world())).at(-1)).toBe('Empty Project')
    expect(rows(startView('', world({ home: false }))).at(-1)).toBe('Empty Service')
  })
  it('asks for the name of an empty project, and not for that of an empty service', () => {
    const [home, inside] = [world(), world({ home: false })]
    press(startView('', home), 'Empty Project')
    expect(home.nameProject).toHaveBeenCalled()
    press(startView('', inside), 'Empty Service')
    expect(inside.create.emptyService).toHaveBeenCalled()
    expect(inside.nameProject).not.toHaveBeenCalled()
  })
  it('says so when a link leads to nothing that can be added', () => {
    expect(startView('https://example.com', world())).toMatchObject({ items: [], note: { text: expect.stringMatching(/^This is not a link/) as string } })
    expect(startView('https://github.com/acme/shop', world()).note).toBeUndefined()
  })
  it('says who may move from Dokploy to whoever may not', () => {
    const member = world({ admin: false })
    for (const typed of ['dokploy', 'move from dokploy']) {
      expect(startView(typed, member)).toMatchObject({ items: [], note: { text: expect.stringMatching(/^Only an administrator/) as string } })
      expect(rows(startView(typed, world()))[0]).toBe('Move from Dokploy')
      expect(startView(typed, world()).note).toBeUndefined()
    }
    expect(rows(startView('migrate', member))).toContain('Move from Railway')
    expect(startView('migrate', member).note).toBeUndefined()
  })
  it('waits for the repositories only when they could answer it better', () => {
    const w = world({ repos: { pending: true }, all: { ...catalogue, repos: [] } })
    expect(startView('shop', w)).toMatchObject({ waiting: true, items: [] })
    expect(rows(startView('word', w))[0]).toBe('Deploy WordPress')
    expect(rows(startView('postgres', w))[0]).toBe('Create PostgreSQL 18')
    expect(rows(startView('nginx:1.27', w))[0]).toBe('Run nginx:1.27')
    expect(rows(startView('shop', { ...w, patient: false }))[0]).toBe('Deploy Mealie')
    expect(rows(startView('shop', world()))[0]).toBe('Deploy acme/shop')
  })
})

describe('a Git repository', () => {
  const step: At<'git'> = { at: 'git', use: { for: 'app' } }
  it('lists what the accounts have, and a way to another for who may connect it', () => {
    expect(rows(gitView('', step, world()))).toEqual(['acme/shop', 'acme/api', 'Connect Another Account…'])
    expect(rows(gitView('', step, world({ admin: false })))).toEqual(['acme/shop', 'acme/api'])
    expect(rows(gitView('api', step, world()))).toEqual(['acme/api'])
  })
  it('leads on to another account when none has what is typed', () => {
    expect(rows(gitView('nothing', step, world()))).toEqual(['Connect Another Account…'])
    expect(gitView('nothing', step, world({ admin: false }))).toMatchObject({ items: [], note: { text: 'None of your repositories is called “nothing”' } })
    const none = world({ repos: { data: [], pending: false } })
    expect(rows(gitView('shop', step, none))).toEqual(['Connect an Account…'])
    expect(gitView('shop', step, none).note?.text).toBe('This is not a link to a repository')
  })
  it('takes a link whatever is connected', () => {
    for (const w of [world(), world({ repos: { data: [], pending: false } }), world({ repos: { pending: true } }), world({ repos: { pending: false, error: 'No' } })])
      expect(rows(gitView('https://github.com/other/thing/tree/main/apps/web', step, w))).toEqual(['Deploy other/thing'])
  })
  it('offers the ways to connect while there is no account', () => {
    const none = { repos: { data: [], pending: false } }
    expect(rows(gitView('', step, world(none)))).toEqual(['Connect GitHub', 'Connect a GitHub Organization…', 'Connect GitLab…', 'Connect Gitea or Forgejo…'])
    expect(gitView('', step, world({ ...none, admin: false }))).toMatchObject({ items: [], note: { text: expect.stringMatching(/administrator/) as string } })
  })
  it('shows no way to connect before it knows which one', () => {
    const asking = world({ repos: { data: [], pending: false }, github: { pending: true } })
    expect(gitView('', step, asking)).toMatchObject({ waiting: true, items: [] })
    expect(connectView('', asking)).toMatchObject({ waiting: true, items: [] })
  })
  it('says why it cannot list them, and how a trip to GitHub went', () => {
    const failed = gitView('', step, world({ repos: { pending: false, error: 'GitHub answered 503' } }))
    expect(failed).toMatchObject({ note: { text: 'GitHub answered 503', bad: true } })
    expect(rows(failed)).toEqual(['Try Again'])
    expect(gitView('', step, world({ trip: 'It failed' })).note).toEqual({ text: 'It failed', bad: true })
    expect(gitView('shop', step, world({ trip: 'It failed' })).note).toEqual({ text: 'It failed', bad: true })
  })
  it('goes on with GitHub from wherever its app stands', () => {
    const first = (status: GitHubStatus) => connectView('', world({ github: { data: status, pending: false } })).items[0]
    expect(first(github({ installations: [] })).name).toBe('Choose Repositories on GitHub')
    expect(first(github({ workspaces: [{ id: 'w', accounts: [] }] })).name).toBe('Choose the Accounts of Acme…')
    expect(first(github())).toMatchObject({ name: 'Another GitHub Account', href: 'https://github.com/settings/apps/x/advanced' })
    expect(first(github({ app: { public: true } })).href).toBeUndefined()
    // An installation that uses a token of its own has no app to install.
    expect(first(github({ app: undefined })).name).toBe('GitLab…')
    expect(rows(connectView('forg', world()))).toEqual(['Connect Gitea or Forgejo…'])
    expect(connectView('bitbucket', world())).toMatchObject({ items: [], note: { text: 'Nothing here is called “bitbucket”' } })
  })
  it('asks which app of a repository with several', () => {
    const w = world()
    const at: At<'apps'> = { at: 'apps', repo: { is: 'repo', repo: 'acme/platform', branch: 'next' }, apps: ['apps/api', 'apps/web'], use: { for: 'app' } }
    expect(rows(appsView('', at, w))).toEqual(['All 2 Apps', 'apps/api', 'apps/web', 'The Whole Repository'])
    expect(rows(appsView('web', at, w))).toEqual(['apps/web'])
    expect(rows(appsView('/services/mail/', at, w))).toEqual(['services/mail'])
    expect(rows(appsView('', { ...at, use: { for: 'cron' } }, w))).toEqual(['apps/api', 'apps/web', 'The Whole Repository'])
    expect(rows(appsView('', { ...at, apps: ['', 'worker'] }, w))).toEqual(['All 2 Apps', 'The Whole Repository', 'worker'])
    expect(appsView('', at, w).ask).toBe('Which app of platform?')
    void press(appsView('', at, w), 'apps/web')
    expect(w.begin).toHaveBeenCalledWith({ repo: 'acme/platform', branch: 'next', rootDir: 'apps/web' }, { for: 'app' })
  })
  it('asks which folder a function is in', () => {
    const at: At<'folder'> = { at: 'folder', repo: { is: 'repo', repo: 'acme/api' }, folders: ['', 'functions/hello'], runtime: bun }
    expect(folderView('', at, world()).ask).toBe('Which folder has index.ts?')
    expect(rows(folderView('', at, world()))).toEqual(['The Whole Repository', 'functions/hello'])
    expect(rows(folderView('jobs', at, world()))).toEqual(['jobs'])
  })
  it('says when nobody here can read it, and goes on', () => {
    const at: At<'unread'> = { at: 'unread', repo: { is: 'repo', repo: 'acme/secret' }, use: { for: 'app' } }
    expect(unreadView('', at, world()).note?.text).toBe('acme/secret is private, or it does not exist')
    expect(rows(unreadView('', at, world()))).toEqual(['Connect GitHub', 'Connect a GitHub Organization…', 'Deploy It Anyway'])
    expect(rows(unreadView('', at, world({ admin: false })))).toEqual(['Deploy It Anyway'])
    expect(unreadView('', at, world({ admin: false })).note?.text).toMatch(/administrator/)
    expect(unreadView('', at, world({ github: { pending: true } }))).toMatchObject({ waiting: true, items: [] })
    expect(rows(unreadView('github.com/acme/open', at, world()))).toEqual(['Deploy acme/open'])
  })
  it('connects the server of a link, and calls only what it could have read private', () => {
    const w = world()
    const on = (repo: string) => unreadView('', { at: 'unread', repo: { is: 'repo', repo }, use: { for: 'app' } }, w)
    expect(on('https://gitlab.com/acme/secret').note?.text).toBe('gitlab.com/acme/secret is private, or it does not exist')
    expect(rows(on('https://gitlab.com/acme/secret'))).toEqual(['Connect GitLab…', 'Deploy It Anyway'])
    expect(rows(on('https://codeberg.org/acme/secret'))).toEqual(['Connect Codeberg…', 'Deploy It Anyway'])
    void press(on('https://gitlab.com/acme/secret'), 'GitLab…')
    expect(w.go).toHaveBeenLastCalledWith({ at: 'token', kind: 'gitlab', address: 'https://gitlab.com' })
    expect(on('https://git.acme.dev/team/app').note?.text).toBe('Nobody has connected git.acme.dev: only a public repository can be deployed from it')
    expect(rows(on('https://git.acme.dev/team/app'))).toEqual(['Connect GitLab on git.acme.dev…', 'Connect Gitea or Forgejo on git.acme.dev…', 'Deploy It Anyway'])
    expect(rows(on('http://gitea.lan:3000/team/app'))).toEqual(['Connect Gitea or Forgejo on gitea.lan:3000…', 'Deploy It Anyway'])
    expect(rows(on('https://bitbucket.org/acme/app'))).toEqual(['Deploy It Anyway'])
  })
})

describe('connecting an account', () => {
  it('takes an organization by its name or address', () => {
    for (const text of ['acme', '@acme', 'https://github.com/acme']) expect(rows(organizationView(text, world()))).toEqual(['Connect acme'])
    expect(organizationView('not a name', world())).toMatchObject({ items: [], note: { text: expect.any(String) as string } })
  })
  it('has the best-known server ready, and takes any other', () => {
    expect(rows(serverView('', { at: 'server', kind: 'gitlab' }, world()))).toEqual(['gitlab.com'])
    expect(rows(serverView('git.acme.dev/', { at: 'server', kind: 'gitea' }, world()))).toEqual(['git.acme.dev'])
    expect(rows(serverView('http://10.0.0.4:3000', { at: 'server', kind: 'gitea' }, world()))).toEqual(['http://10.0.0.4:3000'])
    expect(serverView('two words', { at: 'server', kind: 'gitlab' }, world()).items).toEqual([])
  })
  it('hides the token, leads to where it is made, and warns where it would travel open', () => {
    const w = world()
    const at: At<'token'> = { at: 'token', kind: 'gitlab', address: 'https://gitlab.com' }
    expect(tokenView('', at, w)).toMatchObject({ secret: true, note: undefined, items: [{ href: expect.stringContaining('scopes=api,read_repository') as string }] })
    void press(tokenView(' glpat-1 ', at, w), 'gitlab.com')
    expect(w.connectServer).toHaveBeenCalledWith('gitlab', 'https://gitlab.com', 'glpat-1')
    expect(tokenView('', { ...at, address: 'http://10.0.0.4' }, w).note?.text).toMatch(/HTTPS/)
  })
})

describe('databases, templates and images', () => {
  it('lists each once, and a named one in all its versions', () => {
    expect(rows(databaseView('', world()))).toEqual(['PostgreSQL', 'MongoDB'])
    expect(rows(databaseView('postgres', world()))).toEqual(['PostgreSQL 18', 'PostgreSQL 17'])
    expect(rows(databaseView('mongo', world()))).toEqual(['MongoDB 8'])
  })
  it('has templates under their categories until one is looked for', () => {
    expect(templateView('', world()).items.map((i) => i.heading)).toEqual(['Publishing', 'Productivity'])
    expect(templateView('blog', world()).items).toMatchObject([{ name: 'WordPress', heading: undefined }])
  })
  it('has the workspace’s own templates first, and finds them', () => {
    const own = { key: 'id', name: 'Shop', category: YOURS, description: 'api, worker', icon: '', saved: { description: '' } } as unknown as Stack
    const w = world({ all: { ...catalogue, templates: [...catalogue.templates, own] } })
    expect(templateView('', w).items[0]).toMatchObject({ name: 'Shop', heading: YOURS, about: 'api, worker' })
    expect(rows(templateView('shop', w))[0]).toBe('Shop')
  })
  it('waits for all of them before it lists any', () => {
    expect(templateView('', world({ ready: false }))).toMatchObject({ items: [], waiting: true })
  })
  it('says why there is nothing', () => {
    expect(databaseView('oracle', world())).toMatchObject({ items: [], note: { text: 'Nothing here is called “oracle”' } })
    const unread = world({ all: { ...catalogue, databases: [], templates: [], runtimes: [] }, unread: 'Servera did not answer' })
    for (const v of [databaseView('', unread), templateView('', unread), languageView('', { at: 'language' }, unread)]) {
      expect(v.note).toEqual({ text: 'Servera did not answer', bad: true })
      expect(rows(v)).toEqual(['Try Again'])
    }
    expect(databaseView('', { ...unread, ready: false, unread: undefined })).toMatchObject({ waiting: true })
  })
  it('lists the templates that could be read beside why the others could not', () => {
    const w = world({ unread: 'Servera did not answer' })
    expect(templateView('', w).note).toEqual({ text: 'Servera did not answer', bad: true })
    expect(rows(templateView('', w))).toEqual(['Try Again', 'WordPress', 'Mealie'])
    // Enter still takes what was looked for.
    expect(rows(templateView('blog', w))).toEqual(['WordPress', 'Try Again'])
    void press(templateView('blog', w), 'Try Again')
    expect(w.readAll).toHaveBeenCalled()
  })
  it('runs an image by its name', () => {
    expect(rows(imageView('ghcr.io/acme/web:2', world()))).toEqual(['Run ghcr.io/acme/web:2'])
    expect(rows(imageView('NOT AN IMAGE', world()))).toEqual([])
  })
})

describe('functions and cron jobs', () => {
  it('asks for the language, then for the work', () => {
    const w = world()
    void press(languageView('', { at: 'language' }, w), 'Bun')
    expect(w.go).toHaveBeenLastCalledWith({ at: 'starter', runtime: bun })
    void press(languageView('typescript', { at: 'language', schedule: true }, w), 'Bun')
    expect(w.go).toHaveBeenLastCalledWith({ at: 'when', job: { is: 'function', runtime: bun } })
    expect(rows(starterView('', { at: 'starter', runtime: bun }, w))).toEqual(['HTTP API', 'Webhook Receiver', 'Cron Job…', 'From a Repository…'])
  })
  it('hands any other work to an agent, in the language that was chosen', () => {
    const copyPrompt = vi.fn()
    void press(starterView('resize images', { at: 'starter', runtime: bun }, world({ copyPrompt })), 'Copy a Prompt for Your Agent')
    expect(copyPrompt).toHaveBeenCalledWith('a Bun function: resize images')
  })
  it('asks what runs, then when', () => {
    const w = world()
    expect(rows(cronView('', w))).toEqual(['A New Function…', 'A Request to a URL…', 'acme/shop', 'acme/api'])
    expect(rows(cronView('', world({ repos: { data: [], pending: false } })))).toEqual(['A New Function…', 'A Request to a URL…', 'A Git Repository…'])
    expect(rows(cronView('busybox:1.37', w))).toEqual(['busybox:1.37'])
    expect(rows(cronView('busybox', w))).toEqual(['busybox'])
    expect(rows(cronView('shop', w))).toEqual(['acme/shop'])
    expect(cronView('two words', w)).toMatchObject({ items: [], note: { text: 'Nothing here is called “two words”' } })
    expect(cronView('busy', world({ repos: { pending: true } }))).toMatchObject({ items: [], waiting: true, note: undefined })
    void press(cronView('busybox:1.37', w), 'busybox:1.37')
    expect(w.go).toHaveBeenLastCalledWith({ at: 'command', image: 'busybox:1.37' })
    const at: At<'when'> = { at: 'when', job: { is: 'image', image: 'busybox:1.37' } }
    expect(rows(whenView('', at, w))).toHaveLength(4)
    expect(rows(whenView('weekdays at 8', at, w))).toEqual(['Weekdays at 08:00'])
    expect(whenView('soon', at, w)).toMatchObject({ items: [], note: { text: expect.any(String) as string } })
  })
  it('takes a URL to call, with its method beside it', () => {
    const w = world()
    const url = 'https://api.example.com/jobs/daily'
    expect(rows(cronView(url, w))[0]).toBe(`Call ${url}`)
    expect(rows(cronView('https://github.com/acme/shop', w))[0]).not.toMatch(/^Call/)
    expect(rows(urlView('api.example.com/jobs', w))).toEqual(['Call https://api.example.com/jobs'])
    expect(rows(urlView('ftp://a.dev', w))).toEqual([])
    expect(urlView('not a url', w)).toMatchObject({ items: [], note: { text: expect.any(String) as string } })
    void press(urlView(url, w), url)
    expect(w.go).toHaveBeenLastCalledWith({ at: 'when', job: { is: 'request', url, method: 'GET' } })
    const post = world({ method: 'POST' })
    void press(cronView(url, post), url)
    expect(post.go).toHaveBeenLastCalledWith({ at: 'when', job: { is: 'request', url, method: 'POST' } })
    expect([urlView('', w), cronView(url, w), cronView('', w), cronView('shop', w)].map((v) => !!v.call)).toEqual([true, true, false, false])
  })
  it('reaches the private network without a certificate', () => {
    expect(rows(urlView('api.servera.internal:8080/jobs', world()))).toEqual(['Call http://api.servera.internal:8080/jobs'])
    expect(rows(urlView('internal.example.com/jobs', world()))).toEqual(['Call https://internal.example.com/jobs'])
  })
  it('asks an image’s command, and takes its own', () => {
    const w = world()
    const at: At<'command'> = { at: 'command', image: 'alpine:3' }
    void press(commandView('', at, w), 'The Image’s Own Command')
    expect(w.go).toHaveBeenLastCalledWith({ at: 'when', job: { is: 'image', image: 'alpine:3', command: undefined } })
    expect(rows(commandView(' echo hi ', at, w))).toEqual(['Run echo hi'])
    void press(commandView(' echo hi ', at, w), 'echo hi')
    expect(w.go).toHaveBeenLastCalledWith({ at: 'when', job: { is: 'image', image: 'alpine:3', command: 'echo hi' } })
  })
  it('names UTC only for what is written for cron', () => {
    const at: At<'when'> = { at: 'when', job: { is: 'image', image: 'busybox:1.37' } }
    expect(whenView('weekdays at 8', at, world()).items[0].hint).toBeUndefined()
    expect(whenView('0 8 * * 1-5', at, world()).items[0].hint).toMatch(/^UTC/)
    expect(startView('every night at 2 utc', world()).items[0].hint).toBe('Daily at 02:00 UTC')
  })
  it('has the hour that was said at the start ready', () => {
    const at: At<'when'> = { at: 'when', job: { is: 'image', image: 'busybox:1.37' } }
    const w = world({ begun: 'every night at 2' })
    expect(startView('every night at 2', w).items).toMatchObject([{ name: 'Cron Job', hint: 'Daily at 02:00' }])
    expect(rows(whenView('', at, w))).toEqual(['Daily at 02:00', 'Every 15 minutes', 'Hourly', 'Daily at 03:00', 'Mondays at 03:00'])
    expect(rows(whenView('', at, world({ begun: 'daily' })))).toHaveLength(4)
    expect(rows(whenView('hourly', at, w))).toEqual(['Hourly'])
  })
})

describe('a Compose file', () => {
  const text = 'services:\n  web:\n    image: nginx\n'
  const plan = (required: boolean, name = 'API_KEY') => ({ data: { content: text, plan: { services: [{ name: 'web' }, { name: 'db' }], variables: [{ name, required, secret: true }] } as unknown as ComposePlan } as ComposePreview, pending: false })
  it('is imported at once, or first asked for what it lacks', () => {
    expect(rows(composeView(text, world({ compose: plan(false) })))).toEqual(['Import 2 Services', 'Look It Over First…'])
    expect(rows(composeView(text, world({ compose: plan(true) })))).toEqual(['Import 2 Services…'])
    // A password only its services share is made, not asked for.
    expect(rows(composeView(text, world({ compose: plan(true, 'DB_PASSWORD') })))).toEqual(['Import 2 Services', 'Look It Over First…'])
    expect(rows(composeView('', world()))).toEqual(['Choose a File…', 'Write One…'])
    expect(composeView('hello', world()).note?.text).toMatch(/neither a Compose file/)
  })
  it('is looked over first when something in it would be left behind', () => {
    const leaving = (what: string, why = '') => {
      const { data } = plan(false)
      return world({ compose: { pending: false, data: { ...data, plan: { ...data.plan, services: [{ name: 'web', notCarried: [{ what, why }] }] } } as unknown as ComposePreview } })
    }
    for (const what of ['build: .', 'image acme/web', 'env_file', 'extends: common.yml', 'privileged', 'network_mode: host', 'file ./nginx.conf']) expect(rows(composeView(text, leaving(what)))).toEqual(['Import 1 Service…'])
    expect(rows(composeView(text, leaving('host directory ./conf', 'a host’s directories are not given to services; /etc/app gets a volume instead')))).toEqual(['Import 1 Service…'])
    expect(rows(composeView(text, leaving('host directory ./data', 'a host’s directories are not given to services; /data gets a volume instead')))).toEqual(['Import 1 Service', 'Look It Over First…'])
    for (const what of ['container_name', 'label_file', 'healthcheck', 'routing labels', 'network_mode: bridge', 'PGDATA']) expect(rows(composeView(text, leaving(what)))).toEqual(['Import 1 Service', 'Look It Over First…'])
  })
  it('is made of a docker run command, wherever an image is asked for', () => {
    const command = 'docker run -d -p 80:80 -e KEY nginx:1.27'
    for (const view of [startView, imageView, composeView]) {
      expect(rows(view(command, world({ compose: plan(false) })))).toEqual(['Run nginx:1.27', 'Look It Over First…'])
      expect(rows(view(command, world({ compose: plan(true) })))).toEqual(['Run nginx:1.27…'])
    }
  })
  it('says what is wrong with it, and where to put it right', () => {
    const w = world({ compose: { pending: false, error: 'line 2: bad' } })
    expect(composeView(text, w).items).toMatchObject([{ name: 'Correct the Compose File…', problem: 'line 2: bad' }])
    expect(composeView('https://example.com/compose.yaml', w).items).toMatchObject([{ name: 'Read the File Again', problem: 'line 2: bad' }])
  })
})

it('hands the work to an agent, and says that it did', () => {
  const view = (text: string, w: World) => rows(promptView(text, w, promptItem(text, w)))
  expect(view('', world())).toEqual(['Copy a Prompt for Existing Code', 'Set Up an Agent'])
  expect(view('a booking page', world())).toEqual(['Copy a Prompt for Your Agent', 'Set Up an Agent'])
  expect(view('', world({ copied: true }))).toEqual(['Copied', 'Set Up an Agent'])
})
