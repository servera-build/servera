import { queryOptions, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { useEffect, useMemo, useState } from 'react'
import { useWindowActions } from '@/app/windowActions'
import { COMPOSE_HANDOFF } from '@/features/compose/composeText'
import { answers } from '@/features/compose/values'
import { api, errorMessage, isApiError } from '@/lib/api'
import type { RequestMethod } from '@/lib/cron'
import { useFlash } from '@/lib/motion'
import { functionRuntimesQuery, githubQuery, keys, projectTemplatesQuery, stacksQuery, useIsAdmin, useProject, useTemplates } from '@/lib/queries'
import type { FunctionRuntime, ProjectTemplate, Stack } from '@/lib/types'
import { githubReposQuery, useWorkspace } from '@/lib/workspace'
import type { FoundRepo } from './find'
import { agentPrompt } from './prompt'
import type { Code, Step, Use } from './steps'
import { beginTrip, sendManifest } from './trip'
import { understand } from './understand'
import { useCreate, type Place } from './useCreate'
import { needsALook } from './views/compose'
import { YOURS } from './views/catalogue'
import { code } from './views/git'
import type { ComposeFile, Reading, World } from './world'

/** Where the files of a function in each language end. */
const ENDS: Record<string, string[]> = { bun: ['ts', 'js', 'tsx'], node: ['ts', 'js'], deno: ['ts', 'js', 'tsx'], python: ['py'], go: ['go'], php: ['php'] }

const FRESH = 10_000

/** What was read once stays when reading it again fails. */
const reading = <T,>(q: { data?: T; isPending: boolean; error: unknown }): Reading<T> => ({ data: q.data, pending: q.isPending, error: q.error && !q.data ? sentence(errorMessage(q.error)) : undefined })
const sentence = (text: string) => text.charAt(0).toUpperCase() + text.slice(1)

export function useWorld({
  step,
  text,
  begun,
  place,
  trip,
  go,
  settle,
  still,
  chooseFile,
  ask,
  nameProject,
  done,
}: {
  step: Step
  text: string
  begun: string
  place?: Place
  trip?: string
  go: (step: Step) => void
  /** Goes back to the repositories, once an account was connected. */
  settle: () => void
  /** Takes note of what is asked, and tells later whether the person still waits for it. */
  still: () => () => boolean
  chooseFile: () => void
  /** Asks for the values a saved template was saved without, and says what it could not carry. */
  ask: (template: ProjectTemplate) => void
  nameProject: () => void
  done?: () => void
}): World {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { folder } = useWindowActions()
  const project = useProject(place?.projectId ?? '')
  const { current, workspaces } = useWorkspace()
  const workspace = place ? workspaces.find((w) => w.id === project.data?.project.workspaceId) : current
  const workspaceId = workspace?.id
  const admin = useIsAdmin()

  const databases = useTemplates()
  const templates = useQuery(stacksQuery)
  const saved = useQuery({ ...projectTemplatesQuery(workspaceId ?? ''), enabled: !!workspaceId })
  const runtimes = useQuery(functionRuntimesQuery)
  const repos = useQuery({ ...githubReposQuery(workspaceId), staleTime: FRESH })
  // A repository made a moment ago is in the list without a button to read it again.
  const listing = step.at === 'git' || step.at === 'cron'
  useEffect(() => {
    if (listing) void qc.prefetchQuery({ ...githubReposQuery(workspaceId), staleTime: FRESH })
  }, [listing, workspaceId, qc])
  const patient = usePatience(2500)
  const github = useQuery({ ...githubQuery, enabled: admin })

  const file = ['start', 'image', 'compose'].includes(step.at) ? understand(text).find((m) => m.is === 'compose') : undefined
  // A command is asked about once it stands still, not with every letter.
  const calm = useCalm(text, 250)
  const compose = useQuery({ ...composeQuery(place?.projectId, file ?? {}), enabled: !!file && (calm || !file.image) })

  const [copied, flash] = useFlash(4000)
  const [method, setMethod] = useState<RequestMethod>('GET')
  const create = useCreate({ place, workspaceId, still, done })
  const projectName = project.data?.project.name

  const catalogue = [databases, templates, runtimes, ...(workspaceId ? [saved] : [])]
  const unread = catalogue.find((q) => q.error && !q.data)?.error
  const all = useMemo(
    () => ({ databases: databases.data ?? [], templates: [...(saved.data ?? []).map(asStack), ...(templates.data ?? [])], repos: repos.data ?? [], runtimes: runtimes.data ?? [] }),
    [databases.data, saved.data, templates.data, repos.data, runtimes.data],
  )

  const tree = (repo: FoundRepo) => {
    const branch = repo.branch ?? repo.known?.defaultBranch ?? ''
    return queryOptions({ queryKey: keys.gitTree(repo.repo, branch, workspaceId ?? ''), queryFn: () => api.gitTree(repo.repo, branch, workspaceId!), staleTime: 60_000, retry: false })
  }
  const begin = (from: Code, what: Use) => {
    if (what.for === 'app') return create.repo(from)
    if (what.for === 'cron') return go({ at: 'when', job: { is: 'repo', code: from } })
    return create.functionOf(what.runtime, from)
  }
  const pick = async (repo: FoundRepo, what: Use) => {
    // Which folder was meant is said by an address that names one.
    if (repo.rootDir) return begin(code(repo), what)
    const here = still()
    let read
    try {
      read = await qc.fetchQuery(tree(repo))
    } catch (err) {
      if (!here()) return
      if (isApiError(err) && err.status === 404) return go({ at: 'unread', repo, use: what })
      throw err
    }
    if (!here()) return
    if (what.for === 'function') {
      const folders = read.folders.filter((f) => f.path === '' || has(what.runtime, f.extensions)).map((f) => f.path)
      return folders.length > 1 ? go({ at: 'folder', repo, folders, runtime: what.runtime }) : begin(code(repo), what)
    }
    if (read.apps.length > 1) return go({ at: 'apps', repo, apps: read.apps, use: what })
    return begin({ ...code(repo), rootDir: read.apps[0] || undefined }, what)
  }

  const openCompose = async (given?: ComposeFile) => {
    const here = still()
    const content = given?.content ?? (given?.url ? (await qc.fetchQuery(composeQuery(place?.projectId, given))).content : undefined)
    if (!here()) return
    if (content) sessionStorage.setItem(COMPOSE_HANDOFF, content)
    await navigate({ to: '/import/compose', search: { project: place?.projectId } })
    done?.()
  }
  const leave = (pane: 'agents' | 'sources') => navigate({ to: '/settings/$pane', params: { pane } }).then(done)
  /** The page is left for GitHub, so the row works until it is gone. */
  const travel = async (off: () => void) => {
    beginTrip({ projectId: place?.projectId, dialog: !!done })
    off()
    await new Promise((r) => setTimeout(r, 10_000))
  }

  return {
    home: !place,
    project: projectName,
    admin,
    workspace: workspace?.name,
    workspaceId,
    begun,
    all,
    ready: catalogue.every((q) => !q.isPending),
    unread: unread ? sentence(errorMessage(unread)) : undefined,
    readAll: () => Promise.all(catalogue.filter((q) => q.error).map((q) => q.refetch())),
    repos: reading(repos),
    patient,
    github: { ...reading(github), pending: admin && github.isPending },
    compose: reading(compose),
    trip,
    copied,
    method,
    setMethod,

    create,
    template: (t) => (!t.saved ? create.template(t) : t.saved.asks.length || t.saved.notes?.length ? ask(t.saved) : create.saved(t.saved, {})),
    nameProject,
    go,
    pick,
    peek: (repo) => void qc.prefetchQuery(tree(repo)),
    begin,
    folder,
    chooseFile,
    openCompose,
    importCompose: async (given) => {
      const here = still()
      const { content, plan } = await qc.fetchQuery(composeQuery(place?.projectId, given))
      if (!here()) return
      if (needsALook(plan)) return openCompose({ content })
      const app = plan.services.find((s) => !s.managed && !s.database) ?? plan.services[0]
      return create.compose(app?.name ?? 'compose', content, answers(plan.variables, {}))
    },
    railway: () => navigate({ to: '/import/railway' }).then(done),
    dokploy: () => navigate({ to: '/import/dokploy' }).then(done),
    copyPrompt: async (wish) => {
      try {
        await navigator.clipboard.writeText(agentPrompt(wish, window.location.origin, projectName))
      } catch {
        throw new Error('The browser did not let it be copied')
      }
      flash()
    },
    openAgents: () => leave('agents'),
    openSources: () => leave('sources'),
    connectGitHub: async (organization) => {
      const { url, manifest } = await api.githubManifest(organization, 'new', undefined, workspaceId)
      await travel(() => sendManifest(url, manifest))
    },
    installGitHub: async () => {
      const { url } = await api.githubInstallLink('new', workspaceId)
      await travel(() => window.location.assign(url))
    },
    connectServer: async (kind, address, token) => {
      await api.createGitConnection({ kind, baseUrl: address, token, workspaces: workspaceId ? [workspaceId] : [] })
      await Promise.all([qc.invalidateQueries({ queryKey: keys.gitConnections }), qc.invalidateQueries({ queryKey: keys.githubRepos(workspaceId ?? '') })])
      settle()
    },
    readRepos: () => repos.refetch(),
    readCompose: () => compose.refetch(),
  }
}

/** A saved template as one of the list. */
const asStack = (t: ProjectTemplate): Stack => ({
  key: t.id,
  name: t.name,
  description: t.description || t.services.map((s) => s.name).join(', '),
  category: YOURS,
  website: '',
  license: '',
  icon: '',
  mark: {},
  services: [],
  saved: t,
})

function usePatience(ms: number): boolean {
  const [patient, setPatient] = useState(true)
  useEffect(() => {
    const t = setTimeout(() => setPatient(false), ms)
    return () => clearTimeout(t)
  }, [ms])
  return patient
}

/** Whether a text has stood still for a while. */
function useCalm(text: string, ms: number): boolean {
  const [last, setLast] = useState(text)
  useEffect(() => {
    const t = setTimeout(() => setLast(text), ms)
    return () => clearTimeout(t)
  }, [text, ms])
  return last === text
}

const has = (runtime: FunctionRuntime, extensions: string[]) => extensions.some((e) => (ENDS[runtime.key] ?? []).includes(e))

const composeQuery = (projectId: string | undefined, { content, url }: ComposeFile) =>
  queryOptions({ queryKey: keys.composePreview(projectId, { content, url }), queryFn: () => api.composePreview({ content, url, projectId }), staleTime: Infinity, retry: false })
