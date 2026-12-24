import {
  createRootRouteWithContext,
  createRoute,
  createRouter,
  Outlet,
  redirect,
} from '@tanstack/react-router'
import type { QueryClient } from '@tanstack/react-query'
import { api, isApiError } from '@/lib/api'
import { canvasQuery, environmentAt, lossesQuery, meQuery, projectQuery, setupQuery } from '@/lib/queries'
import { projectGroup, projectPane, serviceTab, settingsPane, type ServiceTab } from '@/lib/places'
import { isEdge, signInOptionsQuery } from '@/lib/signIn'
import { noteLeaving, stageTransition } from '@/lib/stage'
import { AuthLayout } from '@/features/auth/AuthLayout'
import { LoginPage } from '@/features/auth/LoginPage'
import { SignedInPage } from '@/features/auth/SignedInPage'
import { SetupPage } from '@/features/auth/SetupPage'
import { CliLoginPage } from '@/features/auth/CliLoginPage'
import { InvitePage } from '@/features/auth/InvitePage'
import { ApprovePage } from '@/features/approve/ApprovePage'
import { ProjectsPage } from '@/features/projects/ProjectsPage'
import { AppShell } from './AppShell'
import { lazyRouteComponent } from './lazyRouteComponent'
import { MarkLoader } from './Logo'
import { NotFound, RouteError } from './RouteStates'
import { queryClient } from './queryClient'

interface RouterContext {
  queryClient: QueryClient
}

const rootRoute = createRootRouteWithContext<RouterContext>()({
  component: Outlet,
  notFoundComponent: NotFound,
  errorComponent: RouteError,
})

/** The pages of the entrance: their mark stays where it stood while something is still read. */
const entrance = { pendingComponent: () => <AuthLayout />, pendingMs: 0, pendingMinMs: 0 }

const setupRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/setup',
  ...entrance,
  beforeLoad: async ({ context }) => {
    const s = await context.queryClient.fetchQuery(setupQuery)
    if (!s.needsSetup) throw redirect({ to: '/login' })
  },
  component: SetupPage,
})

/**
 * A path on this host, never one a browser reads as another: "//evil", "/\\evil", or a control
 * character it drops ("/\t/evil" is "//evil" to a browser). The server checks the same.
 */
function isLocalPath(p: string) {
  // eslint-disable-next-line no-control-regex
  return p.startsWith('/') && !p.startsWith('//') && !/[\u0000-\u001f\u007f\\]/.test(p)
}

const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/login',
  ...entrance,
  validateSearch: (s: Record<string, unknown>): { redirect?: string; sso_error?: string } => ({
    redirect: typeof s.redirect === 'string' && isLocalPath(s.redirect) ? s.redirect : undefined,
    // Why a trip through an identity provider did not sign in (ADR 0065).
    sso_error: typeof s.sso_error === 'string' ? s.sso_error : undefined,
  }),
  beforeLoad: async ({ context, search }) => {
    // Asked together: the page stands there whole after one wait.
    const [s, user] = await Promise.all([
      context.queryClient.fetchQuery(setupQuery),
      api.me().catch(() => null),
      context.queryClient.prefetchQuery(signInOptionsQuery),
    ])
    if (s.needsSetup) throw redirect({ to: '/setup' })
    // Someone who is signed in goes on: they came by an old bookmark.
    if (user && !isEdge(search.redirect)) throw redirect({ href: search.redirect ?? '/', replace: true })
  },
  component: LoginPage,
})

// Where a provider leads back to in a tab that was opened beside a page (SignInButtons).
const signedInRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/signed-in',
  ...entrance,
  beforeLoad: async () => {
    if (!(await api.me().catch(() => null))) throw redirect({ to: '/login' })
  },
  component: SignedInPage,
})

// Approval page for `servera login`. It needs a session but renders outside the app shell.
const cliLoginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/cli-login',
  ...entrance,
  validateSearch: (s: Record<string, unknown>): { code?: string } => ({
    code: typeof s.code === 'string' ? s.code : undefined,
  }),
  beforeLoad: async ({ context, location }) => {
    const s = await context.queryClient.ensureQueryData(setupQuery)
    if (s.needsSetup) throw redirect({ to: '/setup' })
    try {
      await context.queryClient.ensureQueryData(meQuery)
    } catch (err) {
      if (isApiError(err) && err.status === 401) throw redirect({ to: '/login', search: { redirect: location.href } })
      throw err
    }
  },
  component: CliLoginPage,
})

// What an API token asks a person first (ADR 0108): signed in like the CLI's page, outside the app shell.
const approveRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/approve/$id',
  beforeLoad: async ({ context, location }) => {
    try {
      await context.queryClient.ensureQueryData(meQuery)
    } catch (err) {
      if (isApiError(err) && err.status === 401) throw redirect({ to: '/login', search: { redirect: location.href } })
      throw err
    }
  },
  component: function Approve() {
    const { id } = approveRoute.useParams()
    return <ApprovePage key={id} id={id} />
  },
})

// Joining a workspace from an invitation link (ADR 0043): public, outside the app shell.
const inviteRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/invite/$token',
  component: function Invite() {
    const { token } = inviteRoute.useParams()
    return <InvitePage token={token} />
  },
})

const appRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: 'app',
  beforeLoad: async ({ context, location }) => {
    const s = await context.queryClient.ensureQueryData(setupQuery)
    if (s.needsSetup) throw redirect({ to: '/setup' })
    try {
      await context.queryClient.ensureQueryData(meQuery)
    } catch (err) {
      if (isApiError(err) && err.status === 401) {
        throw redirect({ to: '/login', search: { redirect: location.href === '/' ? undefined : location.href } })
      }
      throw err
    }
  },
  component: AppShell,
})

const projectsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/',
  beforeLoad: ({ location }) => {
    // Where guides and earlier versions opened the import.
    if (location.hash === 'import') throw redirect({ to: '/import/railway', replace: true })
  },
  component: ProjectsPage,
})

// The projects list lives at "/"; "/projects" is what people type, and what a project's own address
// starts with.
const projectsAliasRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects',
  beforeLoad: () => {
    throw redirect({ to: '/' })
  },
})

const serversRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/servers',
  component: lazyRouteComponent(() => import('@/features/nodes/NodesPage'), 'NodesPage'),
})

export const serverRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/servers/$serverId',
  component: lazyRouteComponent(() => import('@/features/nodes/NodePage'), 'NodePage'),
})

export const settingsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/settings/$pane',
  validateSearch: (s: Record<string, unknown>): { github?: string } => ({
    // How a trip through GitHub went, for the Sources pane to say.
    github: typeof s.github === 'string' ? s.github : undefined,
  }),
  beforeLoad: ({ params: { pane }, search }) => {
    if (settingsPane(pane) !== pane) throw redirect({ to: '/settings/$pane', params: { pane: settingsPane(pane) }, search, replace: true })
  },
  component: lazyRouteComponent(() => import('@/features/settings/SettingsPage'), 'SettingsPage'),
})

// Settings opens on its first pane; before the panes had addresses, an anchor named one.
const settingsIndexRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/settings',
  validateSearch: (s: Record<string, unknown>): { github?: string } => ({ github: typeof s.github === 'string' ? s.github : undefined }),
  beforeLoad: ({ location, search }) => {
    throw redirect({ to: '/settings/$pane', params: { pane: settingsPane(location.hash) }, search, replace: true })
  },
})

// Where earlier versions had things (ADR 0102): bookmarks and links in old messages keep working.
const oldServersRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/nodes',
  beforeLoad: () => {
    throw redirect({ to: '/servers', replace: true })
  },
})
const oldServerRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/nodes/$serverId',
  beforeLoad: ({ params }) => {
    throw redirect({ to: '/servers/$serverId', params, replace: true })
  },
})
const oldAgentsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/agents',
  beforeLoad: () => {
    throw redirect({ to: '/settings/$pane', params: { pane: 'agents' }, replace: true })
  },
})
const oldWelcomeRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/welcome',
  beforeLoad: () => {
    throw redirect({ to: '/new', replace: true })
  },
})

const newProjectRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/new',
  validateSearch: (s: Record<string, unknown>): { github?: string } => ({ github: typeof s.github === 'string' ? s.github : undefined }),
  component: lazyRouteComponent(() => import('@/features/new/NewProjectPage'), 'NewProjectPage'),
})

export const composeImportRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/import/compose',
  // project: the project the services join; without it, the import makes a new project.
  validateSearch: (s: Record<string, unknown>): { project?: string } => ({
    project: typeof s.project === 'string' ? s.project : undefined,
  }),
  component: lazyRouteComponent(() => import('@/features/compose/ComposeImportPage'), 'ComposeImportPage'),
})

const railwayImportRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/import/railway',
  // step: the question that is open; without it, the token.
  validateSearch: (s: Record<string, unknown>): { step?: 'project' | 'review' } => ({
    step: s.step === 'project' || s.step === 'review' ? s.step : undefined,
  }),
  component: lazyRouteComponent(() => import('@/features/railway/ImportRailwayPage'), 'ImportRailwayPage'),
})

const dokployImportRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/import/dokploy',
  validateSearch: (s: Record<string, unknown>): { step?: 'project' | 'review' } => ({
    step: s.step === 'project' || s.step === 'review' ? s.step : undefined,
  }),
  component: lazyRouteComponent(() => import('@/features/railway/ImportRailwayPage'), 'ImportDokployPage'),
})

export interface ProjectSearch {
  env?: string
  service?: string
  tab?: ServiceTab
  deployment?: string
  /** The pane of its settings that is open. */
  section?: string
  /** What to show inside that: "5xx" of its HTTP requests, a setting or a domain to light up once. */
  target?: string
  /** A shell in the service, over its panel. */
  terminal?: boolean
  /** A volume open in its own sheet, instead of a service. */
  volume?: string
  /** In a service's Logs, as in a project's: the search, its span and the open line. */
  q?: string
  from?: string
  until?: string
  log?: number
  /** In its Requests: the one that is open. */
  request?: string
  /** What is open in a database's Data: a table or a collection ("public.orders"), a key. */
  open?: string
}

export const projectRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId',
  validateSearch: (s: Record<string, unknown>): ProjectSearch => ({
    env: typeof s.env === 'string' ? s.env : undefined,
    service: typeof s.service === 'string' ? s.service : undefined,
    // A deployment is in the list of them, also where an address does not say so.
    tab: serviceTab(s.tab) ?? (typeof s.deployment === 'string' ? 'deployments' : undefined),
    terminal: s.terminal === true || s.tab === 'terminal' || undefined,
    target: typeof s.target === 'string' && /^[\w.*:-]{1,253}$/.test(s.target) ? s.target : undefined,
    deployment: typeof s.deployment === 'string' ? s.deployment : undefined,
    section: typeof s.section === 'string' && /^[a-z-]{1,32}$/.test(s.section) ? s.section : undefined,
    volume: typeof s.volume === 'string' ? s.volume : undefined,
    ...logsSearch(s),
    request: typeof s.request === 'string' && /^[0-9a-z]{1,16}$/.test(s.request) ? s.request : undefined,
    open: typeof s.open === 'string' && s.open.length <= 1024 ? s.open : undefined,
  }),
  // Read while the pointer is still on the project's card, so the canvas is there when it opens.
  // A slow answer does not hold the page back.
  loader: ({ context: { queryClient }, params: { projectId }, location }) =>
    Promise.race([
      queryClient
        .ensureQueryData(projectQuery(projectId))
        .then(({ environments }) => {
          const env = environmentAt(environments ?? [], (location.search as ProjectSearch).env)
          // A database's page has them above its address: later than the page they would push it down.
          if (env) void queryClient.prefetchQuery(lossesQuery(projectId, env.id))
          return env && queryClient.ensureQueryData(canvasQuery(projectId, env.id))
        })
        .then(() => undefined, () => undefined),
      new Promise<void>((done) => setTimeout(done, 300)),
    ]),
  // The canvas (React Flow) and command palette load on demand.
  component: lazyRouteComponent(() => import('@/features/project/ProjectPage'), 'ProjectPage'),
})

const envSearch = (s: Record<string, unknown>): { env?: string } => ({ env: typeof s.env === 'string' ? s.env : undefined })

// Places of a project beside its services (experience.md, "The places"): one per word in its rail.
export const projectHealthRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/health',
  validateSearch: (s: Record<string, unknown>): { env?: string; /** Its range: 6h, 24h, 168h. */ from?: string } => ({ ...envSearch(s), from: typeof s.from === 'string' ? s.from : undefined }),
  component: lazyRouteComponent(() => import('@/features/observability/HealthPage'), 'HealthPage'),
})

export const projectSettingsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/settings/$pane',
  validateSearch: envSearch,
  beforeLoad: ({ params, search }) => {
    const pane = projectPane(params.pane)
    if (pane !== params.pane) throw redirect({ to: '/projects/$projectId/settings/$pane', params: { ...params, pane }, search, hash: projectGroup(params.pane), replace: true })
  },
  component: lazyRouteComponent(() => import('@/features/project/settings/SettingsPage'), 'SettingsPage'),
})

const projectSettingsIndexRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/settings',
  validateSearch: (s: Record<string, unknown>): { env?: string; section?: string } => ({
    ...envSearch(s),
    section: typeof s.section === 'string' ? s.section : undefined,
  }),
  beforeLoad: ({ params, search: { env, section } }) => {
    throw redirect({ to: '/projects/$projectId/settings/$pane', params: { ...params, pane: projectPane(section) }, search: { env }, hash: projectGroup(section), replace: true })
  },
})

const oldProjectHealthRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/observability',
  validateSearch: envSearch,
  beforeLoad: ({ params, search }) => {
    throw redirect({ to: '/projects/$projectId/health', params, search, replace: true })
  },
})

export interface LogsSearch {
  env?: string
  /** The search, in the log query language (docs/guides/logs.md). */
  q?: string
  /** A relative range (15m, 1h…) or, with until, a start as RFC 3339. */
  from?: string
  until?: string
  /** A line to open with the lines around it (permalinks). */
  log?: number
}

const logsSearch = (s: Record<string, unknown>): Omit<LogsSearch, 'env'> => ({
  // The address holds a search for a number as one.
  q: (typeof s.q === 'string' || typeof s.q === 'number') && s.q !== '' ? String(s.q) : undefined,
  from: typeof s.from === 'string' ? s.from : undefined,
  until: typeof s.until === 'string' ? s.until : undefined,
  log: typeof s.log === 'number' ? s.log : typeof s.log === 'string' && /^\d+$/.test(s.log) ? Number(s.log) : undefined,
})

export const projectLogsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/projects/$projectId/logs',
  validateSearch: (s: Record<string, unknown>): LogsSearch => ({ ...envSearch(s), ...logsSearch(s) }),
  component: lazyRouteComponent(() => import('@/features/logs/LogsPage'), 'LogsPage'),
})

const routeTree = rootRoute.addChildren([
  setupRoute,
  loginRoute,
  signedInRoute,
  cliLoginRoute,
  approveRoute,
  inviteRoute,
  appRoute.addChildren([
    projectsRoute,
    projectsAliasRoute,
    newProjectRoute,
    composeImportRoute,
    railwayImportRoute,
    dokployImportRoute,
    serversRoute,
    serverRoute,
    settingsIndexRoute,
    settingsRoute,
    projectRoute,
    projectHealthRoute,
    projectLogsRoute,
    projectSettingsIndexRoute,
    projectSettingsRoute,
    oldServersRoute,
    oldServerRoute,
    oldAgentsRoute,
    oldWelcomeRoute,
    oldProjectHealthRoute,
  ]),
])

export const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreload: 'intent',
  defaultPreloadStaleTime: 0,
  scrollRestoration: true,
  // A page that takes longer than a moment to load shows the mark opening and closing its road;
  // a quick one shows nothing, and once shown it stays long enough not to flicker.
  defaultPendingComponent: () => <MarkLoader className="min-h-dvh" />,
  defaultPendingMs: 400,
  defaultPendingMinMs: 600,
  // Without types a browser would run every navigation as a transition, so those go without.
  defaultViewTransition: globalThis.CSS?.supports?.('selector(:active-view-transition-type(a))') ? { types: stageTransition } : false,
})

router.subscribe('onBeforeNavigate', noteLeaving)

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router
  }
}
