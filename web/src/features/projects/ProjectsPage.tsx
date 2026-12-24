import { Link } from '@tanstack/react-router'
import { Star } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type PointerEvent } from 'react'
import { Page } from '@/components/Page'
import { ProjectLogo } from '@/components/ProjectLogo'
import { PageError } from '@/components/ui/EmptyState'
import { Skeleton } from '@/components/ui/Skeleton'
import { FirstApp } from '@/features/add/FirstApp'
import { RecentlyDeletedLink } from '@/features/deleted/RecentlyDeleted'
import type { Asked } from '@/features/project/MapMenus'
import { ProjectMap } from '@/features/project/ProjectMap'
import { useHold } from '@/features/project/useHold'
import { cn } from '@/lib/cn'
import { useToggleFavorite } from '@/lib/favorites'
import { pressedKey } from '@/lib/focus'
import { heldOrder } from '@/lib/projectOrder'
import { useProjects } from '@/lib/queries'
import { useRowsLastTime } from '@/lib/rowsLastTime'
import { lastStage, leftProject, stageStyle } from '@/lib/stage'
import type { ProjectListItem } from '@/lib/types'
import { useFailure } from '@/lib/useFailure'
import { useWorkspace } from '@/lib/workspace'
import { ProjectMenu } from './ProjectMenu'
import { projectNote, type ProjectNote } from './projectNote'

/** Projects (experience.md, "Projects"): each as its map, seen from afar, and its name. */
export function ProjectsPage() {
  const projects = useProjects()
  const { current } = useWorkspace()

  const failure = useFailure(projects)
  const all = useHeld(projects)
  // The current workspace's projects (ADR 0042); Search and the state cover every workspace.
  const list = useMemo(() => all.filter((p) => !current || p.workspaceId === current.id), [all, current])
  const before = useRowsLastTime('projects', projects.data && list.length, 6)
  const known = !!projects.data
  // The project stays with it: its dialog closes once the project is gone from the list, and still names it then.
  const [menu, setMenu] = useState<{ asked: Asked; project: ProjectListItem; open: boolean }>()
  const ask = (project: ProjectListItem, at: Ask) => setMenu((was) => ({ asked: { id: project.id, ...at, n: (was?.asked.n ?? 0) + 1 }, project, open: true }))
  const listed = menu && all.find((p) => p.id === menu.project.id)
  // A press that only closes the menu opens nothing, as on the map.
  const dismissing = useRef(false)
  // Coming back from a project, the keys go on from its card.
  useEffect(() => {
    const at = document.activeElement
    const from = known && (!at || at === document.body) && leftProject()
    if (from) document.querySelector<HTMLElement>(`[data-project="${CSS.escape(from)}"]`)?.focus({ focusVisible: pressedKey() })
  }, [known])

  return (
    <Page width="wide">
      <h1 className="sr-only">Projects</h1>
      {failure ? (
        <PageError page error={failure} onRetry={projects.refetch} />
      ) : !known ? (
        <div className={cn(grid(before), 'animate-appear')} role="status" aria-label="Loading projects">
          {Array.from({ length: before }, (_, i) => (
            <div key={i}>
              <Skeleton className="aspect-[1.7] rounded-card" />
              <div className="flex h-11 items-center px-1 pt-1.5">
                <Skeleton className="h-3 w-28 max-w-1/2" />
              </div>
            </div>
          ))}
        </div>
      ) : list.length === 0 ? (
        <FirstApp
          // A new workspace of someone with projects elsewhere is not their first app.
          workspace={(projects.data ?? []).length > 0 ? current?.name : undefined}
        />
      ) : (
        <ul
          className={grid(list.length)}
          onPointerDownCapture={() => (dismissing.current = !!menu?.open)}
          onClickCapture={(e) => {
            if (!dismissing.current || !e.detail) return // Return on a card says a click without a press
            e.preventDefault()
            e.stopPropagation()
          }}
        >
          {list.map((p) => (
            // Each card keeps its name when the order changes, so it glides to its new place.
            <li key={p.id} style={{ viewTransitionName: `project-${p.id}` }} className="project-row">
              <ProjectCard project={p} onAsk={(at) => ask(p, at)} />
            </li>
          ))}
        </ul>
      )}
      {menu && <ProjectMenu key={menu.project.id} project={listed ?? menu.project} listed={!!listed} asked={menu.asked} open={menu.open && !!listed} onClose={() => setMenu((was) => was && { ...was, open: false })} />}
      {known && <RecentlyDeletedLink className="mt-10 flex justify-center" />}
    </Page>
  )
}

/**
 * The projects in the order they had when the page opened. What the first answer brings that was not
 * known before stands in front, as the newest does; what appears later comes last.
 */
function useHeld({ data, isFetchedAfterMount }: ReturnType<typeof useProjects>): ProjectListItem[] {
  const [held, setHeld] = useState<{ ids: string[]; settled: boolean }>({ ids: [], settled: false })
  const all = useMemo(() => heldOrder(data ?? [], held.ids, !held.settled), [data, held])
  if (data && (held.settled !== isFetchedAfterMount || all.some((p) => !held.ids.includes(p.id)))) setHeld({ ids: all.map((p) => p.id), settled: isFetchedAfterMount })
  return all
}

/** One or two stand in the middle; many stand closer, so that they are still seen at once. */
const grid = (n: number) =>
  cn(
    'grid gap-x-3 gap-y-5 sm:gap-x-5 sm:gap-y-8',
    n < 3
      ? 'justify-center grid-cols-[repeat(auto-fit,minmax(min(300px,100%),360px))]'
      : n > MANY
        ? 'many grid-cols-2 sm:grid-cols-[repeat(auto-fill,minmax(200px,1fr))]'
        : 'grid-cols-2 sm:grid-cols-[repeat(auto-fill,minmax(300px,1fr))]',
  )
const MANY = 12

// ---- pieces -----------------------------------------------------------------------------------

/** A name that is cut, and what a word leaves out, are said when the pointer rests on the card. */
function sayWhole(e: PointerEvent<HTMLElement>, name: string, note: ProjectNote) {
  const h2 = e.currentTarget.querySelector('h2')!
  e.currentTarget.querySelector('a')!.title = [h2.scrollWidth > h2.clientWidth && name, note.text && note.whole].filter(Boolean).join(' · ')
}

/** Where a card's menu is asked for, and whether a finger did. */
type Ask = Pick<Asked, 'x' | 'y' | 'finger'>

/**
 * A project as its map shows it, from afar: opening it comes closer to the same picture. Under it the
 * name and its dot, and a word only when there is something to say.
 */
function ProjectCard({ project: p, onAsk }: { project: ProjectListItem; onAsk: (at: Ask) => void }) {
  const note = projectNote(p)
  const card = useRef<HTMLElement>(null)
  const under = () => {
    const { left, bottom } = card.current!.getBoundingClientRect()
    return { x: left, y: Math.min(bottom, window.innerHeight - 8) } // a card may end below the window
  }
  useHold(card, { ask: () => onAsk({ ...under(), finger: true }) })
  return (
    <article
      ref={card}
      className="project-card group relative select-none [-webkit-touch-callout:none]"
      onContextMenu={(e) => {
        e.preventDefault()
        if ((e.nativeEvent as globalThis.PointerEvent).pointerType === 'touch') return // some browsers say this too while a finger is held
        // The menu key has no place of its own: the card has.
        onAsk(e.clientX || e.clientY ? { x: e.clientX, y: e.clientY } : under())
      }}
      onPointerEnter={(e) => sayWhole(e, p.name, note)}
    >
      {/* The whole card opens the project; the star and the services sit above this link. An iPhone would drag a held link away. */}
      <Link to="/projects/$projectId" params={{ projectId: p.id }} search={{}} draggable={false} data-project={p.id} aria-label={`${p.name}, ${note.whole}`} className="absolute inset-0 z-[1] rounded-card" />
      <div
        data-stage={p.id}
        style={stageStyle(lastStage() === p.id)}
        className="pane pointer-events-none relative z-[2] aspect-[1.7] overflow-hidden transition-[box-shadow] duration-surface group-hover:shadow-[inset_0_0_0_1.5px_var(--border-strong)]"
      >
        <ProjectMap projectId={p.id} services={p.preview ?? []} connections={p.connections} />
      </div>
      <div className="pointer-events-none relative z-[2] flex h-11 items-center gap-2.5 px-1 pt-1.5">
        {p.logo && <ProjectLogo logo={p.logo} />}
        <h2 className="min-w-0 truncate text-lead font-semibold tracking-[-0.01em]">{p.name}</h2>
        <StarButton project={p} />
        <Note note={note} />
      </div>
    </article>
  )
}

/** The dot that says how a project is, and before it what is wrong or under way: the name takes its room first. */
function Note({ note }: { note: ProjectNote }) {
  return (
    <>
      {/* One line high: a word that does not fit beside the name falls under it, out of sight. */}
      {note.text && (
        <span aria-hidden className="-mr-0.5 ml-auto flex h-5 min-w-0 shrink-[9999] flex-wrap justify-end overflow-hidden text-caption leading-5 whitespace-nowrap">
          <span className="h-5 w-0" />
          <span className={cn('is-now-word', note.tone === 'danger' ? 'text-danger' : note.tone === 'warning' ? 'text-warning' : 'text-fg-muted')}>{note.text}</span>
        </span>
      )}
      <span aria-hidden className={cn('is-now size-2 shrink-0 rounded-full', !note.text && 'ml-auto', dot[note.tone], note.busy && 'animate-pulse-dot')} />
    </>
  )
}

const dot = { success: 'bg-success', warning: 'bg-warning', danger: 'bg-danger', neutral: 'bg-fg-subtle/60' }

function StarButton({ project: p }: { project: ProjectListItem }) {
  const toggle = useToggleFavorite()
  return (
    <button
      type="button"
      aria-pressed={p.favorite}
      aria-label={p.favorite ? `Remove ${p.name} from favorites` : `Add ${p.name} to favorites`}
      title={p.favorite ? 'Remove from Favorites' : 'Add to Favorites'}
      onClick={() => toggle(p)}
      className={cn(
        'pointer-events-auto relative z-10 -ml-1.5 inline-flex size-8 shrink-0 items-center justify-center rounded-full transition-[opacity,color] hover:text-fg',
        // Until it is there it takes no room from the name.
        p.favorite ? 'text-fg' : '-mr-[34px] bg-bg text-fg-subtle opacity-0 group-hover:opacity-100 focus-visible:opacity-100 pointer-coarse:hidden',
      )}
    >
      <Star className={cn('size-3.5', p.favorite && 'fill-current')} />
    </button>
  )
}
