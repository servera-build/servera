import { useMutation, useQueries, useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query'
import { useNavigate, useRouter, useSearch } from '@tanstack/react-router'
import { Ellipsis } from 'lucide-react'
import { useEffect, useEffectEvent, useRef, useState, type ReactNode } from 'react'
import { toast } from 'sonner'
import { CheckRow } from '@/components/CheckRow'
import { Page } from '@/components/Page'
import { EmptyRow, Group, Groups, Row } from '@/components/Pane'
import { ServiceIcon } from '@/components/ServiceIcon'
import { BackArrow } from '@/components/ui/BackArrow'
import { Button } from '@/components/ui/Button'
import { PageError } from '@/components/ui/EmptyState'
import { Form } from '@/components/ui/Form'
import { IconButton } from '@/components/ui/IconButton'
import { Switch } from '@/components/ui/Input'
import { MenuContent, MenuItem, MenuRoot, MenuTrigger } from '@/components/ui/Menu'
import { SearchField } from '@/components/ui/SearchField'
import { SkeletonRows } from '@/components/ui/Skeleton'
import { arrive, staying } from '@/features/add/arrive'
import { ADMIN_ONLY } from '@/features/add/choices'
import { OnlyLooking } from '@/features/add/OnlyLooking'
import { useMayAdd } from '@/features/add/useMayAdd'
import { ImportPill, ProjectName } from '@/features/compose/ImportPill'
import { errorMessage } from '@/lib/api'
import { cn } from '@/lib/cn'
import { dnsState } from '@/lib/domainState'
import { pluralize } from '@/lib/format'
import { repoProvider } from '@/lib/github'
import { isTypingTarget, overlayOpen } from '@/lib/platform'
import { githubQuery, keys, useIsAdmin } from '@/lib/queries'
import type { ImportPlan, RailwayProject } from '@/lib/types'
import { useWorkspace } from '@/lib/workspace'
import { allOrNone, importEach, isAboutKey, stillPicked, type Import } from './importing'
import { SOURCES, type Login, type Source } from './sources'
import { AddressField, TokenField } from './TokenField'
import { chosen, names, nothingLeftOut, toggled, whatComes, type Coming, type LeftOut } from './whatComes'

/** Lists longer than this get what a long list needs: a search, a way to start from nothing. */
const LONG = 10

export const ImportRailwayPage = () => <ImportPage from={SOURCES.railway} />
export const ImportDokployPage = () => <ImportPage from={SOURCES.dokploy} />

/**
 * Moving from another platform, one question at a time: what reads it, the projects, what of them comes
 * over. Each is an entry of the browser's history, so Back asks the one before. The platform is only
 * read, and nothing is made here until Import.
 */
function ImportPage({ from }: { from: Source }) {
  const { step } = useSearch({ strict: false }) as { step?: 'project' | 'review' }
  const mayAdd = useMayAdd()
  const isAdmin = useIsAdmin()
  const dokploy = from === SOURCES.dokploy
  const navigate = useNavigate()
  const router = useRouter()
  const qc = useQueryClient()

  const [login, setLogin] = useState<Login>({ token: '', url: '' })
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  // Made already: they are not made twice. Another account has other IDs, so a new token changes nothing.
  const [made, setMade] = useState<ReadonlySet<string>>(new Set())
  const [left, setLeft] = useState<Record<string, LeftOut>>({})
  const [without, setWithout] = useState<ReadonlySet<string>>(new Set())

  // Held here and not by its step: Back leaves the step, and the import goes on.
  const run = useMutation({
    mutationFn: ({ login, each }: { login: Login; projects: RailwayProject[]; each: Import[] }) =>
      importEach(
        each,
        ({ project, plan, wanted }) =>
          from.run(login, project.id, wanted).then((res) => {
            // What went wrong while it was made was not in the plan.
            const known = new Set(remarks(plan))
            const added = remarks(res.plan).filter((r) => !known.has(r))
            if (added.length > 0) toast.warning(added.join('\n'), { duration: 20_000, className: 'whitespace-pre-line' })
            return res
          }),
        (id) => setMade((m) => new Set(m).add(id)),
      ),
    onMutate: () => staying(router.history),
    onSuccess: (results, _, here) => {
      // Under way until they are there, so that nothing is pressed again.
      const waited = here()
      const [{ project, environment }] = results
      return results.length === 1
        ? arrive(waited, project.name, () => navigate({ to: '/projects/$projectId', params: { projectId: project.id }, search: { env: environment.id }, replace: waited }))
        : arrive(waited, pluralize(results.length, 'project'), () => navigate({ to: '/', replace: waited }))
    },
    onError: (err, _, here) => {
      if (!here?.()) toast.error(errorMessage(err))
    },
    onSettled: () => void qc.invalidateQueries({ queryKey: keys.projects }),
    // The pill says a failure itself.
    meta: { silent: true },
  })

  const ask = (next: 'project' | 'review') => {
    // Why the last import failed is not said over the next one.
    if (run.isError) run.reset()
    void navigate({ to: from.path, search: { step: next } })
  }
  const list = useMutation({
    mutationFn: (l: Login) => from.projects(l),
    // The question shows a failure itself.
    meta: { silent: true },
    onSuccess: (ps) => {
      qc.removeQueries({ queryKey: planKey(from) })
      setPicked((was) => stillPicked(ps, was))
      setLeft((was) => ({ ...Object.fromEntries(ps.map((p) => [p.id, nothingLeftOut(p)])), ...was }))
      if (ps.length > 0) ask(ps.length === 1 && !made.has(ps[0].id) ? 'review' : 'project')
    },
  })
  const projects = list.data
  // While an import runs its projects stand as they were, whatever is made or chosen meanwhile.
  const coming = run.isPending ? run.variables.projects : byName(projects ?? []).filter((p) => picked.has(p.id) && !made.has(p.id))
  const at = step === 'review' && coming.length > 0 ? 'review' : step && projects ? 'project' : 'token'

  // The answers are kept nowhere: a page opened in the middle starts at its first question.
  const lost = !!step && at === 'token'
  useEffect(() => {
    if (lost) void navigate({ to: from.path, search: {}, replace: true })
  }, [lost, navigate, from.path])

  const coarse = window.matchMedia('(pointer: coarse)').matches
  const change = (l: Partial<Login>) => {
    setLogin((was) => ({ ...was, ...l }))
    list.reset()
  }
  const back = () => router.history.back()
  const toAdd = () => void navigate({ to: '/new' })
  const onKey = useEffectEvent((e: KeyboardEvent) => {
    if (e.key !== 'Escape' || e.defaultPrevented || overlayOpen()) return
    if (at === 'token') return void (!login.token && !login.url && toAdd())
    if (!isTypingTarget(e.target)) back()
  })
  useEffect(() => {
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  if (!mayAdd || (dokploy && !isAdmin)) {
    return (
      <Page width="wide">
        <h1 className="sr-only">Move from {from.name}</h1>
        {mayAdd ? <p className="px-6 py-10 text-center text-lead text-balance text-fg-muted">{ADMIN_ONLY}</p> : <OnlyLooking />}
      </Page>
    )
  }
  if (at === 'review') {
    return (
      <Review
        from={from}
        login={login}
        projects={coming}
        run={run}
        onImport={(each) => run.mutate({ login, projects: coming, each })}
        left={left}
        onLeave={(id, change) => setLeft((l) => ({ ...l, [id]: change(l[id]) }))}
        without={without}
        onCopyData={(id) => setWithout((w) => toggled(w, id))}
        onBack={back}
      />
    )
  }
  if (at === 'project') return <Projects projects={projects!} picked={picked} onPick={setPicked} made={made} running={new Set(run.isPending ? run.variables.each.map((i) => i.project.id) : [])} onBack={back} onDone={() => ask('review')} />
  const failure = list.error ? errorMessage(list.error) : undefined
  const ofAddress = dokploy && failure && !isAboutKey(failure) ? failure : undefined
  // This one has a way out.
  const plain = ofAddress?.includes('a domain with HTTPS') ? list.variables?.url : undefined
  return (
    <Question title={`Move from ${from.name}`} line="Your apps keep running there until you switch" narrow onBack={toAdd}>
      <Form
        className="flex flex-col gap-6"
        onSend={() => list.mutate({ token: login.token.trim(), url: login.url.trim() })}
      >
        {dokploy && <AddressField value={login.url} onChange={(url) => change({ url })} plain={plain} error={plain ? undefined : ofAddress} autoFocus={!coarse} />}
        <TokenField
          {...(dokploy && { label: 'API key', create: '', wants: 'Paste the key' })}
          value={login.token}
          onChange={(token) => change({ token })}
          error={failure && !ofAddress ? failure : projects?.length === 0 ? (dokploy ? 'This key sees no projects' : 'This token sees no projects: choose their workspace when you create one') : undefined}
          note={dokploy ? 'From your profile in Dokploy. Used for the import only, and not kept' : 'Kept encrypted, and forgotten when the move is finished'}
          autoFocus={!dokploy && !coarse}
        />
        <Button type="submit" variant="primary" size="lg" className="w-full" loading={list.isPending}>
          Continue
        </Button>
      </Form>
    </Question>
  )
}

/** One question: what it asks, in the same place every time, and under it the answers. */
function Question({
  title,
  line,
  narrow,
  onBack,
  action,
  children,
  foot,
}: {
  title: string
  line?: string
  /** A field, not a list. */
  narrow?: boolean
  onBack: () => void
  action?: ReactNode
  children?: ReactNode
  foot?: ReactNode
}) {
  const heading = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    // Where nothing asks for the keyboard, it starts at the new question.
    if (document.activeElement === document.body) heading.current?.focus({ preventScroll: true })
  }, [])
  return (
    <div className="relative h-full">
      <div className="h-full overflow-y-auto overscroll-contain">
        <div className={cn('mx-auto w-full px-5 pt-8 pb-(--foot) sm:px-8 sm:pt-[9vh]', narrow ? 'max-w-[464px]' : 'max-w-[600px]')}>
          <header className="flex min-h-9 items-center gap-1">
            <BackArrow onBack={onBack} className="-ml-2.5" />
            <h1 ref={heading} tabIndex={-1} className="min-w-0 flex-1 text-heading leading-tight font-semibold tracking-[-0.025em] text-balance outline-none">
              {title}
            </h1>
            {action && <span className="-mr-2">{action}</span>}
          </header>
          {line && <p className="mt-2 text-lead text-balance text-fg-muted">{line}</p>}
          <div className="mt-8 animate-rise">{children}</div>
        </div>
      </div>
      {foot}
    </div>
  )
}

const byName = (projects: RailwayProject[]) => [...projects].sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' }))

function Projects({
  projects,
  picked,
  onPick,
  made,
  running,
  onBack,
  onDone,
}: {
  projects: RailwayProject[]
  picked: ReadonlySet<string>
  onPick: (ids: ReadonlySet<string>) => void
  made: ReadonlySet<string>
  /** Those of an import that is under way. */
  running: ReadonlySet<string>
  onBack: () => void
  onDone: () => void
}) {
  const [query, setQuery] = useState('')
  const all = byName(projects)
  const shown = all.filter((p) => p.name.toLowerCase().includes(query.trim().toLowerCase()))
  // Two of the same name are told apart by their size.
  const twin = (p: RailwayProject) => all.some((x) => x.id !== p.id && x.name === p.name)
  const isOpen = (p: RailwayProject) => !made.has(p.id) && !running.has(p.id)
  const count = all.filter((p) => isOpen(p) && picked.has(p.id)).length
  // A search hides the others, and what is pressed is about what is seen.
  const here = shown.filter(isOpen).map((p) => p.id)
  return (
    <Question
      title="Choose Projects"
      onBack={onBack}
      action={
        here.length > 0 && (
          <Button variant="ghost" size="sm" onClick={() => onPick(allOrNone(here, picked))}>
            {here.some((id) => picked.has(id)) ? 'Deselect All' : 'Select All'}
          </Button>
        )
      }
    >
      {all.length > LONG && (
        <SearchField
          label="Search projects"
          value={query}
          onChange={setQuery}
          onKeyDown={(e) => {
            if (e.key !== 'Enter' || shown.length !== 1 || here.length !== 1) return
            // Once ticks the only one there is, again goes on.
            if (picked.has(here[0])) onDone()
            else onPick(toggled(picked, here[0]))
          }}
          className="mb-3"
        />
      )}
      <Group>
        {shown.map((p) => (
          <CheckRow
            key={p.id}
            checked={!isOpen(p) || picked.has(p.id)}
            disabled={!isOpen(p)}
            onChange={() => onPick(toggled(picked, p.id))}
            title={p.name}
            value={made.has(p.id) ? 'Imported' : running.has(p.id) ? 'Importing' : twin(p) ? pluralize(p.services, 'service') : undefined}
          />
        ))}
        {shown.length === 0 && <EmptyRow>No project by that name</EmptyRow>}
      </Group>
      <Button variant="primary" size="lg" className="mt-6 w-full" disabled={count === 0 && running.size === 0} onClick={onDone}>
        {count > 1 && running.size === 0 ? `Continue with ${count} Projects` : 'Continue'}
      </Button>
    </Question>
  )
}

/** The plan of one project, without its token: a key is kept, and shown to tools. */
const planKey = (from: Source, projectId?: string) => ['import-plan', from.name, ...(projectId ? [projectId] : [])]

function Review({
  from,
  login,
  projects,
  left,
  onLeave,
  without,
  onCopyData,
  run,
  onImport,
  onBack,
}: {
  from: Source
  login: Login
  projects: RailwayProject[]
  /** What of each project stays, by its ID; so is whose data does. */
  left: Record<string, LeftOut>
  onLeave: (projectId: string, change: (l: LeftOut) => LeftOut) => void
  without: ReadonlySet<string>
  onCopyData: (projectId: string) => void
  run: { isPending: boolean; error: unknown; reset: () => void }
  onImport: (each: Import[]) => void
  onBack: () => void
}) {
  const { current: workspace } = useWorkspace()
  const plans = useQueries({
    queries: projects.map((p) => ({
      queryKey: planKey(from, p.id),
      queryFn: () => from.plan(login, p.id),
      retry: false,
      staleTime: 60_000,
    })),
  })
  const read = projects.flatMap((project, i) => {
    const plan = plans[i].data
    if (!plan) return []
    const { services, databases } = whatComes(plan, left[project.id])
    const coming = [...services, ...databases].filter((s) => s.comes)
    return [{ project, plan, coming, copies: databases.some((d) => d.comes && d.plan.dataCopy) }]
  })
  // A project of which nothing comes is not made.
  const wanted = read.filter((p) => p.coming.length > 0)
  const count = wanted.reduce((n, p) => n + p.coming.length, 0)
  const ready = read.length === projects.length

  const start = (deploy: boolean) =>
    onImport(
      wanted.map(({ project, plan, copies }) => ({
        project,
        plan,
        wanted: { ...chosen(plan, left[project.id]), deploy, copyData: deploy && copies && !without.has(project.id), workspaceId: workspace?.id },
      })),
    )

  return (
    <Question
      title="What Comes Over"
      onBack={onBack}
      action={
        ready &&
        count > 0 && (
          <MenuRoot>
            <MenuTrigger asChild>
              <IconButton label="More" tooltip={false}>
                <Ellipsis className="size-[18px]" />
              </IconButton>
            </MenuTrigger>
            <MenuContent align="end">
              <MenuItem disabled={run.isPending} onSelect={() => start(false)}>
                Import Without Deploying
              </MenuItem>
            </MenuContent>
          </MenuRoot>
        )
      }
      foot={
        read.some((p) => p.plan.environments.some((e) => e.services.length > 0)) && (
          <ImportPill
            project={projects.length > 1 ? <span className="shrink-0 text-fg-muted">{pluralize(wanted.length, 'project')}</span> : <ProjectName>{read[0].plan.projectName}</ProjectName>}
            count={count}
            run={run}
            onImport={ready ? () => start(true) : undefined}
          />
        )
      }
    >
      <div inert={run.isPending} className="flex flex-col gap-16">
        {projects.map((p, i) => (
          <ProjectPart
            key={p.id}
            from={from}
            project={p}
            named={projects.length > 1}
            plan={plans[i]}
            left={left[p.id]}
            onLeave={(change) => onLeave(p.id, change)}
            copyData={!without.has(p.id)}
            onCopyData={() => onCopyData(p.id)}
          />
        ))}
      </div>
    </Question>
  )
}

/** What of one project comes over. */
function ProjectPart({
  from,
  project,
  named,
  plan,
  left,
  onLeave,
  copyData,
  onCopyData,
}: {
  from: Source
  project: RailwayProject
  /** There are others beside it. */
  named: boolean
  plan: UseQueryResult<ImportPlan>
  left: LeftOut
  onLeave: (change: (l: LeftOut) => LeftOut) => void
  copyData: boolean
  onCopyData: () => void
}) {
  const { services, databases, domains } = plan.data ? whatComes(plan.data, left) : { services: [], databases: [], domains: [] }
  const coming = [...services, ...databases].filter((s) => s.comes)
  const copies = databases.some((d) => d.comes && d.plan.dataCopy)
  // Known before the plan is read; the main one first, as the plan has them.
  const environments = [...project.environments].sort((a, b) => Number(b.name === 'production') - Number(a.name === 'production'))
  const notes = plan.data?.environments.filter((e) => !left.environments.has(e.sourceId)).flatMap((e) => e.notes ?? []) ?? []
  const leave = (what: keyof LeftOut, key: string) => onLeave((l) => ({ ...l, [what]: toggled(l[what], key) }))

  return (
    <section aria-label={project.name}>
      {named && <h2 className="mb-6 px-1 text-title font-semibold tracking-[-0.02em] break-words">{project.name}</h2>}
      {plan.isError ? (
        <PageError title={named ? `${project.name} could not be read` : 'The project could not be read'} error={plan.error} onRetry={() => void plan.refetch()} />
      ) : (
        <Groups>
          {environments.length > 1 && (
            <Group title="Environments">
              {environments.map((e) => (
                <CheckRow key={e.id} checked={!left.environments.has(e.id)} onChange={() => leave('environments', e.id)} title={e.name} />
              ))}
            </Group>
          )}
          {plan.isPending && (
            <Group title="Services" className="animate-appear">
              <SkeletonRows rows={Math.min(Math.max(project.services, 1), 8)} mark />
            </Group>
          )}
          {services.length > 0 && (
            <Group title="Services" action={<AllOrNone list={services} onLeave={onLeave} />}>
              {services.map((s) => (
                <ServiceRow key={s.id} of={s} onChange={() => leave('services', s.id)} />
              ))}
              {coming.some((s) => s.plan.config.source.type === 'repo' && repoProvider(s.plan.config.source.repo) === 'github') && <GitHubRow />}
            </Group>
          )}
          {databases.length > 0 && (
            <Group title="Databases">
              {databases.map((s) => (
                <ServiceRow key={s.id} of={s} onChange={() => leave('services', s.id)} />
              ))}
              {from === SOURCES.dokploy && <Row title="They start empty" note="Copy their data from the project’s map once it is here" />}
              {databases.some((d) => d.plan.dataCopy) && (
                <Row title="Copy the data" note={copyData ? 'Opens each to the internet, behind its password, until it is copied' : 'The databases start empty'}>
                  <Switch checked={copyData && copies} disabled={!copies} onChange={onCopyData} label="Copy the data" />
                </Row>
              )}
            </Group>
          )}
          {domains.length > 0 && (
            <Group title="Domains">
              {domains.map((d) => (
                <CheckRow
                  key={d.hostname}
                  checked={d.comes}
                  disabled={d.fixed}
                  onChange={() => leave('domains', d.hostname)}
                  title={d.hostname}
                  value={d.taken ? 'On this Servera already' : dnsState(d.state, d.provider).label}
                />
              ))}
            </Group>
          )}
          {notes.length > 0 && (
            <Group title="To Look At">
              {[...new Set(notes)].map((n) => (
                <Row key={n} title={n} whole />
              ))}
            </Group>
          )}
          {plan.data && !plan.data.environments.some((e) => e.services.length > 0) && (
            <Group>
              <EmptyRow>{plan.data.projectName} has no services</EmptyRow>
            </Group>
          )}
        </Groups>
      )}
    </section>
  )
}

function ServiceRow({ of: s, onChange }: { of: Coming; onChange: () => void }) {
  const missed = !s.comes && s.usedBy.length > 0
  return (
    <CheckRow
      checked={s.comes}
      onChange={onChange}
      lead={<ServiceIcon service={{ kind: s.plan.kind, template: s.plan.template ?? '', icon: s.plan.template ?? '' }} source={s.plan.config.source} size="sm" />}
      title={s.name}
      note={s.remarks.length > 0 && s.remarks.map((r) => <span key={r} className="block">{r}</span>)}
      value={missed ? `${names(s.usedBy)} ${s.usedBy.length > 1 ? 'use' : 'uses'} it` : [s.only.length > 0 && `Only in ${names(s.only)}`, s.plan.becomes].filter(Boolean).join(' · ')}
      tone={missed ? 'warning' : undefined}
    />
  )
}

/** Of a long list, a person may want only two. */
function AllOrNone({ list, onLeave }: { list: Coming[]; onLeave: (change: (l: LeftOut) => LeftOut) => void }) {
  if (list.length <= LONG) return null
  const none = list.every((s) => !s.comes)
  const press = () =>
    onLeave((l) => {
      const services = new Set(l.services)
      list.forEach((s) => (none ? services.delete(s.id) : services.add(s.id)))
      return { ...l, services }
    })
  return (
    <Button variant="ghost" size="sm" onClick={press}>
      {none ? 'Select All' : 'Deselect All'}
    </Button>
  )
}

/** Its repositories are read through GitHub; a private one cannot be built before it is connected. */
function GitHubRow() {
  const github = useQuery(githubQuery)
  const isAdmin = useIsAdmin()
  if (!github.data || github.data.configured || github.data.staticToken) return null
  return (
    <Row title="GitHub is not connected" note="Private repositories cannot be built" tone="warning">
      {isAdmin && (
        <Button size="sm" onClick={() => window.open('/settings/sources', '_blank', 'noopener')}>
          Connect…
        </Button>
      )}
    </Row>
  )
}

const remarks = (p: ImportPlan) => p.environments.flatMap((e) => e.services.flatMap((s) => s.warnings.map((w) => `${s.name}: ${w}`)))
