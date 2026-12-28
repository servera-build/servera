import { useQueries, useQueryClient, type UseQueryResult } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { Check, ChevronDown, Plus } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { projectHealthRoute } from '@/app/router'
import { Page } from '@/components/Page'
import { Button } from '@/components/ui/Button'
import { EmptyState, PageError } from '@/components/ui/EmptyState'
import { MenuContent, MenuItem, MenuRoot, MenuTrigger } from '@/components/ui/Menu'
import { Skeleton } from '@/components/ui/Skeleton'
import { cn } from '@/lib/cn'
import { RANGES } from '@/lib/format'
import { useFresh } from '@/lib/motion'
import { isTypingTarget, overlayOpen } from '@/lib/platform'
import { environmentAt, useCanvas, useProject } from '@/lib/queries'
import type { CanvasService, DashboardBlock, Project, SeriesResult, UUID } from '@/lib/types'
import { useFailure } from '@/lib/useFailure'
import { useLate } from '@/lib/useLate'
import { useWorkspace } from '@/lib/workspace'
import { ActivityFeed } from '../project/ActivityFeed'
import { useInstead } from '../project/useInstead'
import { Board } from './Board'
import { HEIGHT } from './blocks'
import { COLORS, slotsOf } from './chart'
import { ClockContext, useNewClock } from './clock'
import { inMenu, isMetric, KINDS, nameOf } from './dashboard'
import { Legend } from './Legend'
import { Trouble } from './Trouble'
import { useDashboard } from './useDashboard'
import { useFailures } from './useFailures'
import { drawnOf, seriesQuery, type View } from './view'

/** How an environment does over time (experience.md, "Health"): it draws itself, and is always live. */
export function HealthPage() {
  const { projectId } = projectHealthRoute.useParams()
  const search = projectHealthRoute.useSearch()
  const navigate = useNavigate({ from: projectHealthRoute.fullPath })
  const project = useProject(projectId)
  const environments = project.data?.environments ?? []
  const env = environmentAt(environments, search.env)
  const canvas = useCanvas(projectId, env?.id)
  const instead = useInstead(projectId, search.env)
  const failed = useFailure(canvas)
  if (instead) return instead
  if (failed) return <PageError page error={failed} onRetry={() => canvas.refetch()} />
  if (!env || !project.data) return null
  const hours = RANGES.find((r) => `${r.hours}h` === search.from)?.hours ?? RANGES[0].hours
  return (
    <Health
      key={env.id}
      project={project.data.project}
      envId={env.id}
      services={canvas.data?.services}
      hours={hours}
      onHours={(h) => void navigate({ search: (prev) => ({ ...prev, from: h === RANGES[0].hours ? undefined : `${h}h` }), replace: true, resetScroll: false })}
    />
  )
}

/** What the charts cover, said and changed as in the logs. */
function RangeMenu({ hours, onHours }: { hours: number; onHours: (h: number) => void }) {
  return (
    <MenuRoot>
      <MenuTrigger asChild>
        <Button>
          {RANGES.find((r) => r.hours === hours)?.name}
          <ChevronDown aria-hidden className="-mr-1 size-4 text-fg-muted" />
        </Button>
      </MenuTrigger>
      <MenuContent>
        {RANGES.map((r) => (
          <MenuItem key={r.hours} onSelect={() => onHours(r.hours)}>
            <span className="flex-1">{r.name}</span>
            {r.hours === hours && <Check aria-label="Current" className="size-4" />}
          </MenuItem>
        ))}
      </MenuContent>
    </MenuRoot>
  )
}

/** How long the page waits for its charts before it shows those it has, in ms. */
const PATIENCE = 600
/** How long it waits for what went wrong: that stands above the charts, and would push them down. */
const LONGER = 4000

function Health({ project, envId, services, hours, onHours }: { project: Project; envId: UUID; services: CanvasService[] | undefined; hours: number; onHours: (h: number) => void }) {
  const projectId = project.id
  const navigate = useNavigate()
  const clock = useNewClock()
  const [chosen, setChosen] = useState<string[]>([])
  const [editing, setEditing] = useState(false)
  const [fresh, setFresh] = useFresh()
  const bar = useRef<HTMLDivElement>(null)
  /** Ends the editing, and gives the focus back to the button it began with. */
  const stop = useCallback((byKey: boolean) => {
    flushSync(() => setEditing(false))
    bar.current?.querySelector<HTMLElement>('[data-edit]')?.focus({ preventScroll: true, focusVisible: byKey })
  }, [])
  const { workspaces } = useWorkspace()
  const role = workspaces.find((w) => w.id === project.workspaceId)?.role
  const mayEdit = !!role && role !== 'viewer'

  const view = useMemo((): View => {
    const all = services ?? []
    const owner = new Map(all.flatMap((s) => s.volumes.map((v) => [v.id, v.serviceId ?? s.service.id])))
    const slots = slotsOf(
      all.map((s) => s.service.id),
      chosen,
    )
    const serviceOf = (id: string) => owner.get(id) ?? id
    return {
      projectId,
      envId,
      hours,
      names: new Map(all.map((s) => [s.service.id, s.service.name])),
      serviceOf,
      slotOf: (id) => (all.length > 1 ? (slots.get(serviceOf(id)) ?? COLORS) : -1),
      chosen,
    }
  }, [projectId, envId, hours, services, chosen])
  const domains = !!services?.some((s) => s.domains.length > 0)
  const dashboard = useDashboard(projectId, envId, domains)
  const { blocks } = dashboard
  const lines = useLines(view, blocks)
  const trouble = useFailures(view, domains, !!services)

  const known = !!services && !!blocks
  const late = useLate(known, PATIENCE)
  const [ready, setReady] = useState(false)
  const later = useLate(known, LONGER)
  if (!ready && known && (later || (trouble.settled && (late || lines.settled)))) setReady(true)

  if (dashboard.error) return <PageError page error={dashboard.error} onRetry={dashboard.retry} />
  if (services?.length === 0) {
    return (
      <EmptyState
        className="h-full"
        title="Nothing runs here yet"
        action={mayEdit && <Button onClick={() => void navigate({ to: '/projects/$projectId', params: { projectId }, search: { env: envId } })}>Add a Service</Button>}
      />
    )
  }

  const wrong = trouble.unread || trouble.failures.length + trouble.silent.length > 0
  // The charts it chose itself stand only where they have something to draw; those a person put there stay.
  const drawn = editing || dashboard.arranged ? blocks : blocks?.filter((b) => !lines.empty.includes(b.id))
  const names = ready && services && services.length > 1 && (
    <Legend services={services.filter((s) => lines.ids.includes(s.service.id)).map((s) => s.service)} chosen={chosen} onChoose={setChosen} slotOf={view.slotOf} clock={clock} />
  )
  return (
    <ClockContext value={clock}>
      <Page width="wide">
        {editing && blocks ? (
          <EditBar full={blocks.length >= 50} onAdd={(kind) => setFresh(dashboard.add(kind))} onReset={dashboard.arranged ? dashboard.reset : undefined} onDone={stop} />
        ) : (
          <div ref={bar} className="mb-5 flex min-h-9 items-start justify-between gap-x-6 gap-y-3 max-sm:flex-col-reverse">
            {/* The names stand right above the charts, so under what went wrong. */}
            <div className={cn('flex min-w-0 flex-1 items-center', wrong ? 'max-sm:hidden' : 'min-h-9')}>{!wrong && names}</div>
            <div className="flex shrink-0 items-center gap-2 max-sm:w-full max-sm:justify-between">
              <RangeMenu hours={hours} onHours={onHours} />
              {mayEdit && (
                <Button data-edit disabled={!blocks} onClick={() => setEditing(true)}>
                  Edit
                </Button>
              )}
            </div>
          </div>
        )}
        {!ready || !drawn ? (
          <Waiting />
        ) : (
          <>
            <div inert={editing} className={cn('transition-opacity duration-surface', editing && 'opacity-40')}>
              <Trouble trouble={trouble} view={view}>
                {names && <div className="flex min-h-9 items-center pb-3">{names}</div>}
              </Trouble>
            </div>
            {lines.failed && !editing ? (
              <PageError className="min-h-80" title="The charts could not be read" error={lines.failed} onRetry={lines.retry} />
            ) : drawn.length === 0 && !editing ? (
              <p className="flex min-h-40 items-center justify-center text-body text-fg-muted">Nothing measured in this range</p>
            ) : (
              <Board blocks={drawn} view={view} dashboard={dashboard} editing={editing} fresh={fresh} />
            )}
            <div inert={editing} className={cn('mt-10 transition-opacity duration-surface', editing && 'opacity-40')}>
              <ActivityFeed projectId={projectId} envId={envId} names={view.names} />
            </div>
          </>
        )}
      </Page>
    </ClockContext>
  )
}

/** What stands above the blocks while they are arranged. */
function EditBar({
  full,
  onAdd,
  onReset,
  onDone,
}: {
  full: boolean
  onAdd: (kind: DashboardBlock['kind']) => void
  /** Brings the first charts back; there is nothing to bring back while they stand. */
  onReset?: () => void
  onDone: (byKey: boolean) => void
}) {
  const bar = useRef<HTMLDivElement>(null)
  // What was focused, the button this came from, is gone.
  useEffect(() => bar.current?.focus({ preventScroll: true }), [])
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || isTypingTarget(e.target) || overlayOpen()) return
      // Escape ends this first, and only then leaves the page.
      e.stopImmediatePropagation()
      onDone(true)
    }
    window.addEventListener('keydown', onKey, { capture: true })
    return () => window.removeEventListener('keydown', onKey, { capture: true })
  }, [onDone])
  return (
    <div ref={bar} role="toolbar" aria-label="Edit" tabIndex={-1} className="mb-5 flex min-h-9 flex-wrap items-center justify-end gap-2 outline-none">
      {onReset && (
        <Button
          onClick={() => {
            onReset()
            // The button goes with what it did.
            bar.current?.focus({ preventScroll: true })
          }}
        >
          Default Charts
        </Button>
      )}
      <MenuRoot>
        <MenuTrigger asChild>
          <Button icon={<Plus className="size-4" />} disabled={full}>
            Add
          </Button>
        </MenuTrigger>
        <MenuContent>
          {KINDS.map((kind) => (
            <MenuItem key={kind} onSelect={() => onAdd(kind)}>
              {inMenu(nameOf({ kind }))}
            </MenuItem>
          ))}
        </MenuContent>
      </MenuRoot>
      <Button variant="primary" onClick={(e) => onDone(e.detail === 0)}>
        Done
      </Button>
    </div>
  )
}

/** The charts on their way, in the places they will stand. */
function Waiting() {
  return (
    <div role="status" aria-label="Loading" className="grid gap-3 animate-appear md:grid-cols-2">
      {[0, 1, 2, 3].map((i) => (
        <div key={i} className="pane">
          <div className="flex h-[50px] items-center px-5 pt-1">
            <Skeleton className="h-3 w-24" />
          </div>
          <div style={{ height: HEIGHT + 16 }} />
        </div>
      ))}
    </div>
  )
}

/** The services that have a line in one of the charts, the charts without any, whether all of these were read, and whether none could be. */
function useLines(view: View, blocks: DashboardBlock[] | undefined) {
  const qc = useQueryClient()
  const charts = useMemo(() => blocks?.flatMap((b) => (isMetric(b.kind) ? [{ id: b.id, metric: b.kind, services: b.services?.length ? b.services : undefined }] : [])) ?? [], [blocks])
  const { hours, serviceOf } = view
  // Asked again it has not failed yet: what was wrong stays until one of them has something to draw.
  const [lost, setLost] = useState<Error | null>(null)
  const combine = useCallback(
    (all: Array<UseQueryResult<SeriesResult>>) => ({
      settled: all.every((q) => !q.isPending),
      none: all.every((q) => !q.data),
      // eslint-disable-next-line no-restricted-syntax -- kept by `lost`
      failed: all.length > 0 && all.every((q) => q.isError && !q.data) ? all[0].error : null,
      empty: all.flatMap((q, i) => (q.data && !drawnOf(q.data, charts[i].metric, hours).series.length ? [charts[i].id] : [])),
      ids: [...new Set(all.flatMap((q, i) => (q.data ? drawnOf(q.data, charts[i].metric, hours).series.map((s) => serviceOf(s.id)) : [])))].sort(),
    }),
    [charts, hours, serviceOf],
  )
  const queries = charts.map((c) => seriesQuery(view, c.metric, c.services))
  const now = useQueries({ queries, combine })
  if (now.none ? now.failed && now.failed !== lost : lost) setLost(now.failed)
  // While another range is read the ones of the last stay.
  const [last, setLast] = useState(now)
  if (now.settled && (last.ids.join() !== now.ids.join() || last.empty.join() !== now.empty.join())) setLast(now)
  const { ids, empty } = now.settled ? now : last
  return { ...now, failed: lost, ids, empty, retry: () => Promise.all(queries.map((q) => qc.refetchQueries({ queryKey: q.queryKey }))) }
}
