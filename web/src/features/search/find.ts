// What Search finds. Nothing here draws or fetches, so all of it can be tested.
import { domainHref, openHost, primaryDomain } from '@/lib/domainState'
import { fold } from '@/lib/fold'
import { GUIDES } from '@/lib/guides'
import { pendingChanges } from '@/lib/pending'
import { SETTINGS_PANES, servicePlaces, volumePlaces, type Place, type ProjectPane, type ServiceTab, type SettingsPane } from '@/lib/places'
import { byUse } from '@/lib/projectOrder'
import { openingEnvironment } from '@/lib/queries'
import { isInProgress } from '@/lib/status'
import type { ThemePreference } from '@/lib/theme'
import type { CanvasService, EnvironmentSummary, ProjectListItem, SourceConfig } from '@/lib/types'
import { findVolume, isOwn } from '@/lib/volumes'
import type { ServiceAction } from '../service/serviceActions'
import { address, projectAddress, type Deed, type Glyph, type Line, type ServiceAt, type World } from './lines'
import { CALLED, fit, hasWord, rank, typedWords } from './rank'
import { FIRST_WORDS, INSTALLATION, mayDo, mayOpen, PLACE_IS, PLACE_WORDS, PROJECT, PROJECT_PLACES, SERVICE, VOLUME, VOLUME_BACKUPS, type Entry, type Kind } from './settings'
import type { Visit } from './visits'

/** How near a line is when two fit what is typed just as well: what is open, what is around it, then the whole installation. */
const HERE = 70
const AROUND = 55
const EVERYWHERE = 10
/** And between lines that are just as near: a thing before a place in it, a place before a setting. */
const THING = 25
const PLACE = 10

/** What was opened last comes first; 0 for what never was. */
const seen = (w: World, kind: Visit['kind'], id: string) => {
  const i = w.visits.findIndex((v) => v.kind === kind && v.id === id)
  return i < 0 ? 0 : 60 - i * 2
}

const part = (line: Line): Line => ({ ...line, part: true })

// ---- things: what people gave a name ----------------------------------------------------------------

/** The environment a project of the list opens on; the list does not say an environment's slug. */
const opening = (p: ProjectListItem): EnvironmentSummary | undefined => openingEnvironment((p.environments ?? []).map((e) => ({ ...e, slug: fold(e.name) })))

/** Something that has parts of its own. */
interface Host {
  id: string
  name: string
  words: string
  near: number
  /** The name of the project it is in. */
  project?: string
}
interface ServiceHost extends Host {
  at: ServiceAt
  kind: Kind
  project: string
  /** It is in the open project, whose name need not be said. */
  here: boolean
  /** A viewer of its project may only look. */
  look: boolean
}

const TEMPLATE_WORDS: Record<string, string> = {
  postgres: 'postgresql pg psql sql',
  mysql: 'sql',
  mariadb: 'mysql sql',
  redis: 'valkey cache queue',
  valkey: 'redis cache queue',
  mongo: 'mongodb documents',
  bucket: 's3 object storage files',
}

const called = (k: Kind) => (k.kind === 'database' || k.kind === 'bucket' ? k.kind : k.source === 'code' ? 'function' : undefined)
/** Of a service in another project it is not known whether its function keeps running: most do not. */
function kindOf(s: NonNullable<ProjectListItem['preview']>[number], buildServer: boolean | undefined, live?: CanvasService): Kind {
  const { source, deploy, build } = live?.config ?? {}
  const code = s.sourceType === 'code'
  const cron = live ? !!deploy?.cronSchedule : s.state.is === 'scheduled'
  const worker = code && source?.mode === 'worker'
  return { kind: s.kind, template: s.template, source: s.sourceType, standby: !!live?.service.standbyOf, cron, worker, serverless: code && !cron && !worker && (!live || !!deploy?.scale), volume: !!live?.volumes.length, buildServer: buildServer || !!build?.buildServer }
}
const wordsFor = (k: Kind, repo?: string) =>
  [k.template, TEMPLATE_WORDS[k.template], k.kind === 'database' && 'db', repo?.replace(/^https?:\/\/[^/]+\//, '').replace(/\.git$/, '')].filter(Boolean).join(' ')

function things(w: World) {
  const lines: Line[] = []
  const services: ServiceHost[] = []
  // Of several with one name, the one in the project that was worked on last comes first.
  for (const p of [...w.projects].sort(byUse)) {
    const open = p.id === w.projectId
    const first = opening(p)?.id
    const env = open ? w.env : undefined
    // Grey says where something is, when that is not here.
    const place = open ? { within: p.name } : { where: p.name }
    const workspace = w.workspaces.find((ws) => ws.id === p.workspaceId)?.name
    lines.push({
      id: `project:${p.id}`,
      name: p.name,
      words: 'project',
      ...(p.workspaceId === w.workspaceId ? { within: workspace } : { where: workspace }),
      icon: p.logo ? { logo: p.logo } : { glyph: 'project' },
      href: projectAddress(p.id),
      near: THING + (open ? 0 : seen(w, 'project', p.id)),
    })
    const environments = p.environments ?? []
    for (const e of environments) {
      if (environments.length < 2 || (open && e.id === (w.env ?? first))) continue // the only one, or the one in view
      const preview = open ? w.environments.find((x) => x.id === e.id)?.preview : undefined
      lines.push({
        id: `environment:${e.id}`,
        name: preview ? `#${preview.number} ${preview.title}` : e.name,
        is: 'environment',
        words: e.preview ? 'switch environment pull request pr preview' : 'switch environment',
        ...(open ? { where: 'Environments', within: p.name } : place),
        of: [p.name],
        icon: { glyph: e.preview ? 'preview' : 'environment' },
        // In the open project the place stays, as in its own menu of environments.
        href: address(open ? w.path : `/projects/${p.id}`, { env: e.id === first ? undefined : e.id, ...(open && { service: w.serviceId, tab: w.serviceId && w.tab }) }),
        near: open ? HERE : 0,
      })
    }
    for (const s of p.preview ?? []) {
      const live = open ? w.services.find((x) => x.service.id === s.id) : undefined
      const kind = kindOf(s, w.buildServer || (open && w.addsBuildServers), live)
      const name = live?.service.name ?? s.name
      const last = seen(w, 'service', s.id)
      const words = wordsFor(kind, s.repo)
      const near = s.id === w.serviceId ? HERE : open ? AROUND - 5 + last / 12 : last / 4
      services.push({ id: s.id, name, words, near, kind, project: p.name, here: open, look: roleIn(p, w) === 'viewer', at: { projectId: p.id, serviceId: s.id, env } })
      lines.push({
        id: `service:${s.id}`,
        name,
        is: called(kind),
        words: `${words} ${called(kind) ?? ''}`,
        ...place,
        of: [p.name],
        icon: { service: s, source: live?.config.source ?? ({ type: s.sourceType, repo: s.repo, image: s.image } as SourceConfig) },
        href: projectAddress(p.id, { env, service: s.id }),
        near: THING + (s.id === w.serviceId ? 0 : open ? 62 + last / 12 : last),
      })
      // A shared one is found once, with the service it belongs to; another project's list has only those.
      for (const v of live?.volumes.filter((v) => isOwn(live, v)) ?? s.volumes ?? []) {
        if (open && v.environmentId !== (w.env ?? first)) continue
        lines.push({
          id: `volume:${v.id}`,
          name: v.name,
          is: 'volume',
          words: 'volume disk storage',
          where: open ? name : `${name} · ${p.name}`,
          within: p.name,
          of: [name, p.name],
          icon: { glyph: 'volume' },
          href: projectAddress(p.id, { env: v.environmentId === first ? undefined : v.environmentId, volume: v.id }),
          near: PLACE + (v.id === w.volumeId ? 0 : open ? 62 : seen(w, 'volume', v.id)),
        })
      }
    }
  }
  for (const n of w.servers) {
    lines.push({ id: `server:${n.id}`, name: n.name, is: 'server', words: 'server node machine host', where: 'Servers', icon: { glyph: 'server' }, href: `/servers/${n.id}`, near: PLACE + seen(w, 'server', n.id) })
  }
  for (const x of w.extensions) {
    lines.push({ id: `extension:${x.id}`, name: x.name, is: 'extension', words: 'extension add-on plugin', where: 'Extensions', icon: { glyph: 'extension' }, href: `/settings/extensions/${x.id}`, near: PLACE + seen(w, 'extension', x.id) })
  }
  return { lines, services }
}

// ---- parts: the places and settings of a thing ------------------------------------------------------

type Of = Pick<Line, 'id' | 'where' | 'within' | 'of' | 'far'> & { near: number }

const placesOf = (kind: string, places: Place<ServiceTab>[], { id, near, ...of }: Of, href: (tab?: ServiceTab) => string): Line[] =>
  places.map((p, i) =>
    part({ ...of, id: `${id}:${p.id}`, name: p.label, is: PLACE_IS[p.id], words: (!i && FIRST_WORDS[kind]) || PLACE_WORDS[p.id], icon: { glyph: p.id }, near: near + PLACE - i / 10, href: href(i ? p.id : undefined) }),
  )

const placed = (s: ServiceHost) => ({ where: s.here ? s.name : `${s.name} · ${s.project}`, within: `${s.project} ${s.words}`, of: [s.name, s.project] })

function serviceParts(s: ServiceHost, guess: boolean): Line[] {
  const { projectId, serviceId: service, env } = s.at
  const of = { id: `service:${service}`, ...placed(s), near: s.near, far: guess && !s.here }
  return [
    ...placesOf(
      s.kind.kind,
      servicePlaces({ kind: s.kind.kind, standbyOf: s.kind.standby ? 'its database' : null }, s.kind.source === 'code', !s.look),
      of,
      (tab) => projectAddress(projectId, { env, service, tab }),
    ),
    ...SERVICE.filter((e) => e.fits(s.kind)).map((e) =>
      part({ ...of, id: `${of.id}:${e.section}:${e.name}`, name: e.name, words: e.words, icon: { glyph: 'settings' }, href: projectAddress(projectId, { env, service, tab: 'settings', section: e.section, target: e.target }) }),
    ),
  ]
}

/** What none of these has, in the nearest service that has it: "dockerfile" where nothing is built. */
function otherParts(these: ServiceHost[], all: ServiceHost[]): Line[] {
  // The Overview of a bucket is another one than that of an app: its words tell them apart.
  const what = (l: Line) => `${l.id.split(':').slice(2).join(':')} ${l.words}`
  const has = new Set(these.flatMap((s) => serviceParts(s, true).map(what)))
  const kinds = new Map<string, ServiceHost>()
  for (const s of [...all].sort((a, b) => b.near - a.near)) {
    const kind = JSON.stringify([s.kind, s.look])
    if (!kinds.has(kind)) kinds.set(kind, s)
  }
  return [...kinds.values()].flatMap((s) => serviceParts(s, true).filter((l) => !has.has(what(l))))
}

function volumeParts(w: World): Line[] {
  const { node, volume } = findVolume(w.services, w.volumeId) ?? {}
  if (!node || !volume || !w.projectId) return []
  const ofDatabase = node.service.kind === 'database'
  const of = { id: `volume:${volume.id}`, where: volume.name, of: [volume.name], near: HERE }
  const href = (tab?: ServiceTab) => projectAddress(w.projectId!, { env: w.env, volume: volume.id, tab })
  const set = (tab: ServiceTab) => (e: Entry) => part({ ...of, ...e, id: `${of.id}:${e.name}`, icon: { glyph: 'settings' }, href: href(tab) })
  return [...placesOf('volume', volumePlaces(ofDatabase), of, href), ...(ofDatabase ? [] : [...VOLUME.map(set('settings')), ...VOLUME_BACKUPS.map(set('backups'))])]
}

function projectParts(p: Host, far: boolean, w: World): Line[] {
  const env = p.id === w.projectId ? w.env : undefined
  const line = (e: Entry & { at?: string }, glyph: Glyph, path: string, near = p.near): Line =>
    part({ ...e, id: `project:${p.id}:${path}:${e.name}`, where: p.name, of: [p.name], icon: { glyph }, near, far, href: address(`/projects/${p.id}${path}`, { env }) + (e.at ? `#${e.at}` : '') })
  const { map, logs, health, settings } = PROJECT_PLACES
  const role = roleIn(w.projects.find((x) => x.id === p.id), w)
  const panes = (Object.keys(PROJECT) as ProjectPane[]).filter((pane) => pane !== 'variables' || role !== 'viewer')
  return [
    line(map, 'map', '', p.near + PLACE),
    line(logs, 'logs', '/logs', p.near + PLACE),
    line(health, 'health', '/health', p.near + PLACE),
    line(settings, 'settings', '/settings/general', p.near + PLACE - 1),
    // Its own name comes before that of a service nobody named.
    ...panes.flatMap((pane) => PROJECT[pane].filter((e) => mayDo(e, { role })).map((e) => line(e, 'settings', `/settings/${pane}`, p.near + (pane === 'general' && !e.at ? PLACE - 1 : 0)))),
  ]
}

/**
 * The things whose parts are worth looking through: the open one, and those that a second word names
 * ("postgres password"). When there is neither, the three that are nearest, as a guess.
 */
function meant<T extends Host>(typed: string[], all: T[], open: string | undefined): { of: T[]; guess: boolean } {
  const inFull = (name?: string) => (name && fold(name).split(' ').every((n) => typed.includes(n)) ? 1 : 0)
  const named = (h: T) => {
    const [name, words] = [fold(h.name), fold(h.words)]
    return inFull(h.name) + inFull(h.project) + typed.reduce((n, t) => n + (t.length < 2 ? 0 : ` ${name} `.includes(` ${t} `) ? 3 : hasWord(name, t) ? 2 : hasWord(words, t) ? 1 : 0), 0)
  }
  const best = (typed.length < 2 ? [] : all)
    .map((h) => ({ h, n: named(h) }))
    .filter((x) => x.n > 0 && x.h.id !== open)
    .sort((a, b) => b.n - a.n || b.h.near - a.h.near)
    .slice(0, 8)
    .map((x) => x.h)
  const of = [...all.filter((h) => h.id === open), ...best]
  return of.length ? { of, guess: false } : { of: [...all].sort((a, b) => b.near - a.near).slice(0, 3), guess: true }
}

// ---- what is always there ---------------------------------------------------------------------------

const does = (id: string, name: string, words: string, glyph: Glyph, deed: Deed, more: Partial<Line> = {}): Line => ({ id, name, words, icon: { glyph }, does: deed, near: 2, ...more })
const page = (id: string, name: string, words: string, glyph: Glyph, href: string): Line => ({ id, name, words, icon: { glyph }, href, near: EVERYWHERE + PLACE })

function pages(w: World): Line[] {
  return [
    page('page:projects', 'Projects', 'home dashboard all', 'project', '/'),
    ...(w.admin ? [page('page:servers', 'Servers', 'nodes machines cluster capacity', 'server', '/servers')] : []),
    page('page:settings', 'Settings', 'preferences options configuration', 'settings', '/settings/you'),
  ]
}

const KINDS = 'service create database bucket function template postgres redis mysql mongodb'
const newProject = page('page:new', 'New Project', `${KINDS} add deploy start`, 'add', '/new')
/** The ways to begin that have a page of their own. */
const beginnings = (w: World): Line[] => [
  // Without a project to add it to, a new service begins one.
  { ...newProject, is: w.projectId ? undefined : 'new service' },
  { ...page('page:compose', 'Compose File', 'docker import yaml yml stack', 'add', address('/import/compose', { project: w.projectId })), where: w.projects.find((p) => p.id === w.projectId)?.name ?? newProject.name },
  { ...page('page:railway', 'Move from Railway', 'import migrate migration', 'add', '/#import'), where: newProject.name },
  ...(w.admin ? [{ ...page('page:dokploy', 'Move from Dokploy', 'import migrate migration', 'add', '/import/dokploy'), where: newProject.name }] : []),
]

function always(w: World): Line[] {
  const theme = (t: ThemePreference, name: string): Line =>
    does(`theme:${t}`, name, 'theme appearance mode color look', t, { do: 'theme', theme: t }, { where: 'Appearance', on: w.theme === t })
  return [
    ...pages(w),
    ...SETTINGS_PANES.filter((p) => mayOpen(p, w)).flatMap((p) => paneLines(p, w)),
    ...(w.role === 'viewer' ? [] : beginnings(w)),
    ...(w.admin ? [page('page:add-server', 'Add Server…', 'new server join node machine', 'add', '/servers#add')] : []),
    theme('light', 'Light'),
    theme('dark', 'Dark'),
    theme('system', 'Automatic'),
    ...w.workspaces.filter((ws) => ws.id !== w.workspaceId).map((ws) =>
      does(`workspace:${ws.id}`, ws.name, 'workspace switch team', 'workspace', { do: 'workspace', id: ws.id }, { where: 'Workspaces', ...(ws.logo && { icon: { logo: ws.logo } }) }),
    ),
    ...(w.admin ? [does('new-workspace', 'New Workspace…', 'create team', 'add', { do: 'new-workspace' })] : []),
    does('shortcuts', 'Keyboard Shortcuts', 'keys hotkeys help', 'shortcuts', { do: 'shortcuts' }),
    { ...page('guides', 'Guides', 'documentation docs help manual', 'guides', GUIDES), out: true, near: 2 },
    does('deleted', 'Recently Deleted', 'trash bin put back restore undelete', 'deleted', { do: 'deleted' }),
    does('sign-out', 'Sign Out', 'log out logout', 'sign-out', { do: 'sign-out' }),
  ]
}

function paneLines(pane: SettingsPane, w: World): Line[] {
  const href = `/settings/${pane}`
  const [itself, ...inIt] = INSTALLATION[pane] ?? []
  if (!itself) return []
  const near = EVERYWHERE + (w.path === href ? 0 : seen(w, 'pane', pane) / 10)
  return [
    { ...itself, id: `pane:${pane}`, where: 'Settings', icon: { glyph: 'settings' }, href, near: near + PLACE - 1 },
    ...inIt.filter((e) => mayDo(e, w)).map((e) => part({ ...e, id: `pane:${pane}:${e.name}`, where: itself.name, within: 'Settings', icon: { glyph: 'settings' }, href, near })),
  ]
}

// ---- what can be done -------------------------------------------------------------------------------

const DOING_WORDS: Record<ServiceAction['id'], string> = {
  deploy: 'release ship build',
  redeploy: 'deploy restart again rebuild',
  run: 'cron job trigger execute',
  wake: 'start sleeping',
  cancel: 'stop abort build',
  terminal: 'shell ssh console bash exec command line',
  stop: 'pause shut down turn off',
  delete: 'remove destroy',
}
/** What people mean by it, when its name says it in another way or in more words. */
const DOING: Partial<Record<ServiceAction['id'], string>> = { redeploy: 'restart', run: 'run', wake: 'start', delete: 'delete' }
/** One of these typed asks what can be done to the services it could mean. */
const ASKS = `deploy redeploy start run now wake up terminal stop delete ${Object.values(DOING_WORDS).join(' ')}`

const doingsOf = (s: ServiceHost, guess: boolean, w: World): Line[] =>
  (w.doings[s.id] ?? []).map((a) =>
    part({
      id: `doing:${s.id}:${a.id}`,
      name: a.label,
      is: DOING[a.id],
      words: DOING_WORDS[a.id],
      ...placed(s),
      icon: { drawn: a.icon },
      danger: a.danger,
      near: s.near + PLACE + 5,
      far: guess && !s.here,
      // A terminal has an address, so it can stand in a tab of its own.
      ...(a.id === 'terminal'
        ? { href: projectAddress(s.at.projectId, { env: s.at.env, service: s.id, terminal: 'true' }) }
        : { does: { do: 'service', at: s.at, action: a.id } }),
    }),
  )

/** The addresses of the open project's services: they open the app itself. */
const websites = (w: World): Line[] =>
  w.services.flatMap(({ service, domains }) => {
    const first = primaryDomain(domains)
    return domains
      .filter((d) => !d.hostname.startsWith('*.'))
      .map((d) =>
        part({
          id: `web:${d.id}`,
          name: `Open ${openHost(d)}`,
          words: `visit website url address link ${openHost(d)} ${d.hostname}`,
          where: service.name,
          of: [service.name],
          icon: { glyph: 'web' },
          href: domainHref(d),
          out: true,
          near: (service.id === w.serviceId ? HERE + PLACE : AROUND) + (d === first ? 5 : 0),
        }),
      )
  })

/** "Deploy 3 Changes", when so many wait in these services. */
function deployChanges(services: CanvasService[], where: string, within?: string): Line[] {
  const waiting = services.filter((s) => pendingChanges(s).any && !isInProgress(s.deployment?.status ?? ''))
  const n = waiting.reduce((sum, s) => sum + pendingChanges(s).count, 0)
  if (n === 0) return []
  const deed: Deed = { do: 'deploy', services: waiting.map((s) => ({ id: s.service.id, name: s.service.name })) }
  return [does(`deploy:${where}`, `Deploy ${n} ${n === 1 ? 'Change' : 'Changes'}`, 'release ship apply pending waiting', 'deploy', deed, { where, within, part: true, near: 90 })]
}

/** What can be done in the open project, whatever is open in it. */
function projectDoings(w: World): Line[] {
  const project = w.projects.find((p) => p.id === w.projectId)
  if (!project) return []
  const role = roleIn(project, w)
  const more = { where: project.name, part: true, near: AROUND }
  const env = w.environments.find((e) => e.id === w.env) ?? openingEnvironment(w.environments)
  const cards = w.map && w.services.length > 1
  const fit = cards ? [does('fit', 'Show Everything', 'zoom fit center map', 'fit', { do: 'fit' }, more)] : []
  if (role === 'viewer') return fit
  const changes = deployChanges(w.services, project.name)
  return [
    ...changes,
    ...(changes.length ? [does('review', 'Review Changes…', 'diff pending compare discard', 'review', { do: 'review' }, more)] : []),
    does('add', 'Add…', `new ${KINDS} image repository volume cron`, 'add', { do: 'add' }, { ...more, is: 'new service' }),
    ...(cards ? [does('arrange', 'Arrange', 'tidy layout order cards map', 'arrange', { do: 'arrange' }, more)] : []),
    ...fit,
    ...(role === 'member' ? [] : [does('new-environment', 'New Environment…', 'create add staging branch copy', 'new-environment', { do: 'new-environment' }, more)]),
    ...(w.environments.length > 1 && env ? [does('sync', `Sync ${env.preview ? 'This Environment' : env.name} From…`, 'copy settings variables environment', 'sync', { do: 'sync' }, more)] : []),
  ]
}

/** Who one is in a project's workspace: a viewer looks, its owners and admins keep its environments. */
const roleIn = (p: ProjectListItem | undefined, w: World) => w.workspaces.find((ws) => ws.id === p?.workspaceId)?.role

// ---- the list ---------------------------------------------------------------------------------------

/** Nothing typed: what was opened last, then what can be done where one is. As many lines as the list shows. */
export function beginning(w: World, rows: number): { recent: Line[]; here: Line[]; ask: ServiceAt[] } {
  const { lines, services } = things(w)
  const service = services.find((s) => s.id === w.serviceId)
  const here = doingsHere(w, lines, service).slice(0, rows - 3)

  const by = new Map(lines.map((l) => [l.id, l]))
  for (const pane of SETTINGS_PANES) for (const l of mayOpen(pane, w) ? paneLines(pane, w).slice(0, 1) : []) by.set(l.id, l)
  const recent = new Map<string, Line>()
  const add = (line: Line | undefined, at?: Visit) => {
    if (!line || recent.size === rows - here.length) return
    const other = at && environmentOf(at, w)
    if (!other && isOpen(line, w)) return
    // The same thing in another environment is another line, which says where it is.
    const l = other
      ? { ...line, id: `${line.id}@${other.id}`, where: [line.where, other.name].filter(Boolean).join(' · '), href: withEnv(line.href!, other.opens ? undefined : other.id) }
      : line
    recent.set(l.id, l)
  }
  for (const v of w.visits) add(by.get(`${v.kind}:${v.id}`), v)
  // Little was opened yet: then what is here, and the projects that were worked on last.
  if (!w.volumeId) for (const s of w.projects.find((p) => p.id === w.projectId)?.preview ?? []) add(by.get(`service:${s.id}`))
  for (const p of [...w.projects].sort(byUse)) add(by.get(`project:${p.id}`))
  // What can be done here is done to what is open; only another environment is not that.
  // The environment one just left is there already, as what was opened last.
  const led = new Set([...recent.values()].map((l) => l.href))
  return { recent: [...recent.values()], here: here.filter((l) => !l.href || !led.has(l.href)).map((l) => (l.is === 'environment' ? l : { ...l, where: undefined })), ask: service && !service.look ? [service.at] : [] }
}

function doingsHere(w: World, lines: Line[], service?: ServiceHost): Line[] {
  if (service) {
    const node = w.services.find((s) => s.service.id === service.id)
    const web = node && primaryDomain(node.domains)
    return [
      ...(node && !service.look ? deployChanges([node], service.name) : []),
      ...websites(w).filter((l) => l.id === `web:${web?.id}`),
      ...doingsOf(service, false, w).filter((l) => !l.danger),
    ]
  }
  if (w.volumeId) return []
  // An installation that has nothing yet begins with what there is to begin with.
  if (!w.projectId) return w.path !== '/' || w.role === 'viewer' ? [] : w.projects.length ? [newProject] : [newProject, ...pages(w).slice(1)]
  const others = lines.filter((l) => w.environments.some((e) => l.id === `environment:${e.id}`))
  return [...projectDoings(w).filter((l) => l.id !== 'new-environment' && l.id !== 'sync'), ...others.slice(0, 3)]
}

function withEnv(href: string, env: string | undefined) {
  const [path, search] = href.split('?')
  return address(path, { ...Object.fromEntries(new URLSearchParams(search)), env })
}

/** The environment something was opened in, when that is not the one it would open in now. */
function environmentOf({ project, id, env }: Visit, w: World): { id: string; name: string; opens: boolean } | undefined {
  const p = w.projects.find((x) => x.id === (project ?? id))
  const first = p && opening(p)
  const was = p?.environments?.find((e) => e.id === (env ?? first?.id))
  const now = (p?.id === w.projectId && w.env) || first?.id
  return was && was.id !== now ? { id: was.id, name: was.name, opens: was.id === first?.id } : undefined
}

/** It is what is open, or the project that is in: a step back leads there anyway. */
const isOpen = (line: Line, w: World) => [`project:${w.projectId}`, `service:${w.serviceId}`, `volume:${w.volumeId}`].includes(line.id) || line.href === w.path

interface Found {
  lines: Line[]
  /** Enter may take the first one. */
  ready: boolean
  /** The services whose doings it asks about. */
  ask: ServiceAt[]
}

/** Said to Search as one would say it to somebody: "logs of the api", "change password". */
const ASIDE = new Set('open go to show see view find get me the my a an in of for on at from with change edit set configure manage how do i where is'.split(' '))

/** What fits what is typed, best first. */
export function find(query: string, w: World): Found {
  const typed = typedWords(query)
  if (typed.length === 0) return { lines: [], ready: false, ask: [] }
  const found = look(query, typed, w)
  const said = typed.filter((t) => !ASIDE.has(t))
  const taken = found.lines.length > 0 && fit(query, { ...found.lines[0], near: 0 }) >= CALLED
  if (taken || said.length === 0 || said.length === typed.length) return found
  const short = look(said.join(' '), said, w)
  return short.lines.length > 0 ? short : found
}

function look(query: string, typed: string[], w: World): Found {
  const { lines, services } = things(w)
  const inServices = meant(typed, services, w.serviceId)
  const inProjects = meant(typed, w.projects.map((p) => ({ id: p.id, name: p.name, words: '', near: p.id === w.projectId ? AROUND : seen(w, 'project', p.id) / 4 })), w.projectId)
  const asks = typed.some((t) => t.length > 1 && hasWord(ASKS, t))
  const asked = (asks ? inServices.of.slice(0, 3) : inServices.of.filter((s) => s.id === w.serviceId)).filter((s) => !s.look)
  const found = rank(query, [
    ...lines,
    ...inServices.of.flatMap((s) => serviceParts(s, inServices.guess)),
    ...otherParts(inServices.of, services),
    ...volumeParts(w),
    ...inProjects.of.flatMap((p) => projectParts(p, inProjects.guess, w)),
    ...asked.flatMap((s) => doingsOf(s, inServices.guess, w)),
    ...websites(w),
    ...projectDoings(w),
    ...always(w),
  ])
  return { lines: found, ready: clear(query, found[0], inServices.guess ? services : inServices.of, w), ask: asked.map((s) => s.at) }
}

/** "restart", and nothing says which: what is done at once is only ready when no other service fits as well. */
function clear(query: string, first: Line | undefined, services: ServiceHost[], w: World): boolean {
  if (first?.does?.do !== 'service' || first.name.endsWith('…')) return true
  const { action, at } = first.does
  const of = services.find((s) => s.id === at.serviceId)!
  const fits = (s: ServiceHost) => fit(query, { ...first, ...placed(s), near: 0 })
  // One that was not asked or has not answered yet may have it too.
  const has = (s: ServiceHost) => !s.look && (w.doings[s.id]?.some((a) => a.id === action) ?? true)
  return of.id === w.serviceId || !services.some((s) => s !== of && has(s) && (s.here || !of.here) && fits(s) === fits(of))
}
