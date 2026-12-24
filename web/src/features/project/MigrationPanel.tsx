import { Link } from '@tanstack/react-router'
import { ArrowLeftRight, ArrowUpRight, Check, ChevronDown, ChevronRight, DatabaseZap, Ellipsis, ExternalLink, SquareTerminal } from 'lucide-react'
import { Fragment, useId, useRef, useState, type ReactNode } from 'react'
import { Button } from '@/components/ui/Button'
import { DrawnCheck } from '@/components/ui/DoneButton'
import { IconButton } from '@/components/ui/IconButton'
import { MenuContent, MenuItem, MenuRoot, MenuSeparator, MenuTrigger } from '@/components/ui/Menu'
import { Ext } from '@/components/ui/Steps'
import { Tooltip } from '@/components/ui/Tooltip'
import { SOURCES } from '@/features/railway/sources'
import { names } from '@/features/railway/whatComes'
import { cn } from '@/lib/cn'
import { domainHref, domainState } from '@/lib/domainState'
import { duration, relativeTime } from '@/lib/format'
import { useMigration } from '@/lib/queries'
import type { CanvasService, Environment, Migration, MigrationEnv, UUID } from '@/lib/types'
import { useNow } from '@/lib/useNow'
import { CommandDialog } from './CommandDialog'
import { canMoveBack, customDomains, envOf, health, leftByHand, missing, readMove, rememberStepsOpen, startedEmpty, stepsOpen, withoutProxy, type Moving, type Step } from './migration'
import { CopyQuestion, FinishQuestion, MoveBackQuestion } from './MoveQuestions'
import { SwitchDialog } from './SwitchDialog'
import { useCopyData, useMoveRights } from './useMove'

interface Props {
  projectId: UUID
  environment: Environment
  services: CanvasService[]
  onSelect: (serviceId: UUID) => void
}

/**
 * "Moving from Railway" (experience.md): a pill over the map that says how far the environment in
 * view is, and opens into the steps. It is there until the move is finished.
 */
export function MigrationPanel(props: Props) {
  const m = useMigration(props.projectId).data
  const env = envOf(m, props.environment.id)
  useNow(env?.command ? 30_000 : null) // a command is waited for only so long
  const move = env && readMove(env, props.services, undefined, m?.source)
  if (!m || m.finishedAt || !env || !move) return null
  return <Steps key={props.projectId} {...props} m={m} env={env} move={move} />
}

type Asking = 'switch' | 'copy' | 'again' | 'back' | 'finish'

function Steps({ projectId, environment, services, onSelect, m, env, move }: Props & { m: Migration; env: MigrationEnv; move: Moving }) {
  const [open, setOpen] = useState(() => stepsOpen(projectId))
  const [asking, setAsking] = useState<Asking>()
  const list = useId()
  const title = useRef<HTMLButtonElement>(null)
  const rights = useMoveRights()
  const { steps, now, done, tone, data } = move
  const co = env.cutover
  const fold = (next: boolean) => {
    setOpen(next)
    rememberStepsOpen(projectId, next)
  }
  const ask = (what: Asking) => () => setAsking(what)
  // The button that started it is gone by now: the title takes its focus, once a dialog has left.
  const started = () => {
    setAsking(undefined)
    setTimeout(() => document.activeElement === document.body && title.current?.focus({ preventScroll: true }), 320)
  }
  const question = (what: Asking) => ({ open: asking === what, onOpenChange: (o: boolean) => setAsking(o ? what : undefined) })
  const about = { projectId, m, env, onDone: started }

  const acting = co?.state === 'running' || co?.state === 'moving-back'
  const switched = steps.some((s) => s.id === 'switch' && s.state === 'done')
  const domains = customDomains(env, services)
  const { name: from } = SOURCES[m.source]
  const dokploy = m.source === 'dokploy'
  const empty = dokploy ? startedEmpty(env, services) : []
  const there = m.source === 'railway' ? `https://railway.com/project/${encodeURIComponent(m.sourceProjectId)}/settings` : m.sourceUrl!

  const details: Record<Step['id'], ReactNode> = {
    import: null,
    data: <Data projectId={projectId} m={m} env={env} move={move} onSelect={onSelect} onAsk={ask('copy')} onStarted={started} />,
    services: <Services env={env} environment={environment} services={services} />,
    switch: <SwitchStep env={env} environment={environment} services={services} onSwitch={ask('switch')} onBack={ask('back')} />,
    finish: (
      <>
        <ProxyOff env={env} environment={environment} services={services} />
        {empty.length > 0 && (
          <p className="mb-2">
            {names(empty.map((s) => s.service.name), 4)} started without {empty.length > 1 ? 'their' : 'its'} data: copy it yourself, or import the project again
          </p>
        )}
        <p>
          {dokploy && domains.length > 0 && 'Point the domains here yourself. '}
          Once {m.environments.length > 1 ? 'every environment' : 'everything'} works here, remove <Ext href={there}>{m.sourceProjectName}</Ext> on {from}
          {m.source === 'railway' && ' so that it stops billing'}
        </p>
        {rights.manages && (
          <Actions>
            <Button size="sm" variant="primary" onClick={ask('finish')}>
              Finish…
            </Button>
            {canMoveBack(co) && rights.switches && (
              <Button size="sm" onClick={ask('back')}>
                Move Back…
              </Button>
            )}
          </Actions>
        )}
      </>
    ),
  }

  // What else can be done with the move, whichever step it is at.
  const menu = [
    // Past a service that will not run, or data that will not copy.
    rights.switches && domains.length > 0 && steps.some((s) => s.id === 'switch' && s.state === 'later') && (
      <MenuItem key="switch" icon={<ArrowLeftRight />} onSelect={ask('switch')}>
        Switch Now…
      </MenuItem>
    ),
    // The step has no button while something runs, though its command may have been broken off.
    rights.manages && dokploy && data.some((d) => d.state === 'running') && (
      <MenuItem key="command" icon={<SquareTerminal />} onSelect={ask('copy')}>
        New Command…
      </MenuItem>
    ),
    rights.manages && !acting && !switched && data.length > 0 && (now.id !== 'data' || (dokploy && data.some((d) => d.state === 'done'))) && (
      <MenuItem key="copy" icon={<DatabaseZap />} onSelect={ask(dokploy ? 'again' : 'copy')}>
        Copy the Data Again…
      </MenuItem>
    ),
    now.id !== 'finish' && (
      <MenuItem key="railway" icon={<ExternalLink />} onSelect={() => window.open(there, '_blank', 'noopener')}>
        Open on {from}
      </MenuItem>
    ),
    rights.manages && !acting && now.id !== 'finish' && (
      <Fragment key="finish">
        <MenuSeparator />
        <MenuItem icon={<Check />} onSelect={ask('finish')}>
          Finish…
        </MenuItem>
      </Fragment>
    ),
  ].filter(Boolean)

  return (
    <section
      aria-label={`Moving from ${from}`}
      onKeyDown={(e) => {
        if (e.key !== 'Escape' || !open || e.defaultPrevented) return
        e.preventDefault()
        fold(false)
      }}
      className={cn(
        'pointer-events-auto flex max-h-[calc(100dvh-9rem)] w-fit max-w-full flex-col overflow-hidden rounded-card bg-material text-body shadow-float backdrop-blur-xl backdrop-saturate-150 transition-colors duration-surface animate-rise max-md:max-h-[calc(100dvh-13rem)]',
        !open && 'hover:bg-surface',
      )}
    >
      <header className="flex h-10 shrink-0 items-center pr-1.5">
        <button ref={title} type="button" aria-expanded={open} aria-controls={list} onClick={() => fold(!open)} className="flex h-full min-w-0 flex-1 items-center gap-2.5 rounded-card pl-4 focus-visible:-outline-offset-2">
          {/* Open, the step it is about wears the same mark. */}
          <span aria-hidden className={cn('-mr-2.5 flex items-center overflow-hidden transition-[width,opacity] duration-panel ease-out-soft', tone && !open ? 'w-[18px]' : 'w-0 opacity-0')}>
            <Mark state="now" tone={tone} />
          </span>
          <span className="truncate font-semibold">Moving from {from}</span>
          <span aria-live="polite" className="text-fg-muted tabular-nums">
            {done} of {steps.length}
          </span>
        </button>
        {menu.length > 0 && (
          <span inert={!open} className={cn('flex justify-end overflow-hidden transition-[width,opacity] duration-panel ease-out-soft', open ? 'w-10' : 'w-0 opacity-0')}>
            <MenuRoot>
              <MenuTrigger asChild>
                <IconButton label="More" tooltip={false} size="sm" className="focus-visible:-outline-offset-2">
                  <Ellipsis className="size-[18px]" />
                </IconButton>
              </MenuTrigger>
              <MenuContent align="end">{menu}</MenuContent>
            </MenuRoot>
          </span>
        )}
        {/* The title does the same, for the keyboard and for whoever listens. */}
        <button type="button" tabIndex={-1} aria-hidden onClick={() => fold(!open)} className="flex size-8 shrink-0 items-center justify-center text-fg-muted">
          <ChevronDown className={cn('size-4 transition-transform duration-panel', open && 'rotate-180')} />
        </button>
      </header>
      <Unfold open={open} both className="min-h-0">
        {/* Its material is as grey as a pane, so what stands on it takes a pane's steps. */}
        <ol id={list} className="pane flex w-[340px] flex-col bg-transparent! px-4 pt-1 pb-3.5 max-sm:w-[calc(100vw-24px)]">
          {steps.map((s) => (
            <li key={s.id} aria-current={s.state === 'now' ? 'step' : undefined} className="grid grid-cols-[16px_minmax(0,1fr)] gap-x-2.5">
              <span className="flex h-8 items-center justify-center">
                <Mark state={s.state} tone={s.state === 'now' ? tone : undefined} />
              </span>
              <div className="min-w-0">
                <p className="flex min-h-8 items-center justify-between gap-4">
                  <span className={cn('truncate transition-colors duration-panel', s.state === 'now' ? 'font-medium' : 'text-fg-muted')}>{s.title}</span>
                  {s.id === 'switch' && s.state === 'now' && env.cutover?.state === 'running' ? <Clock since={env.cutover.startedAt} /> : <Result {...s.result} />}
                </p>
                <Unfold open={s.state === 'now'}>
                  <div className="pb-3 text-caption text-pretty text-fg-muted">{details[s.id]}</div>
                </Unfold>
              </div>
            </li>
          ))}
        </ol>
      </Unfold>

      <SwitchDialog {...about} {...question('switch')} environment={environment} several={m.environments.length > 1} leads={domains.length > 0} />
      {dokploy ? (
        <>
          <CommandDialog {...question('copy')} projectId={projectId} env={env} data={missing(data)} />
          <CommandDialog {...question('again')} projectId={projectId} env={env} data={data} />
        </>
      ) : (
        <CopyQuestion {...about} {...question('copy')} />
      )}
      <MoveBackQuestion {...about} {...question('back')} />
      <FinishQuestion {...about} {...question('finish')} elsewhere={domains.flatMap((d) => (d.here ? [] : [d.hostname]))} />
    </section>
  )
}

/** Opens downwards, or for the panel itself both ways, out of the line it belongs to. */
function Unfold({ open, both, className, children }: { open: boolean; both?: boolean; className?: string; children: ReactNode }) {
  return (
    <div
      inert={!open}
      className={cn(
        'grid overflow-hidden transition-[grid-template-rows,grid-template-columns,opacity] duration-panel ease-out-soft',
        open ? 'grid-rows-[1fr]' : 'grid-rows-[0fr] opacity-0',
        both && (open ? 'grid-cols-[1fr]' : 'grid-cols-[0fr]'),
        className,
      )}
    >
      <div className={cn('min-h-0 min-w-0 overflow-hidden', both && open && 'overflow-y-auto overscroll-contain')}>{children}</div>
    </div>
  )
}

/** Done, where it stands, or still to come: a check or a dot. */
function Mark({ state, tone, small }: { state: Step['state']; tone?: Moving['tone']; small?: boolean }) {
  // The check draws itself for whoever saw it happen.
  const [seen] = useState(state !== 'done')
  if (state === 'done') return <DrawnCheck className={cn('shrink-0 text-success', small ? 'size-3.5' : 'size-4', !seen && '[&_path]:animate-none')} />
  return (
    <span
      aria-hidden
      className={cn(
        'shrink-0 rounded-full transition-colors duration-panel',
        small ? 'size-1.5' : 'size-2',
        state === 'later' ? 'bg-border-strong' : tone === 'danger' ? 'bg-danger' : tone === 'warning' ? 'animate-pulse-dot bg-warning' : 'bg-fg',
      )}
    />
  )
}

/** What came of a step, or when it was; the numbers behind it for whoever points at it. */
function Result({ text, at, tone, detail }: NonNullable<Step['result']>) {
  const said = text ?? (at && relativeTime(at))
  if (!said) return null
  const line = <span className={cn('min-w-0 truncate text-caption', tone === 'warning' ? 'text-warning' : 'text-fg-muted')}>{said}</span>
  if (!detail?.length) return line
  return (
    <Tooltip
      side="right"
      content={
        <>
          {detail.slice(0, 10).map((d) => (
            <span key={d} className="block tabular-nums">
              {d}
            </span>
          ))}
          {detail.length > 10 && `and ${detail.length - 10} more`}
        </>
      }
    >
      {line}
    </Tooltip>
  )
}

function Clock({ since }: { since: string }) {
  const now = useNow(1000)
  return <span className="shrink-0 text-caption text-fg-muted tabular-nums">{duration(Math.max(1000, Math.floor((now - Date.parse(since)) / 1000) * 1000))}</span>
}

const Actions = ({ children }: { children: ReactNode }) => <div className="mt-2.5 flex flex-wrap gap-2">{children}</div>

/** One of several things a step is made of. */
function Part({ state, tone, name, value, note, onPress }: { state: Step['state']; tone?: Moving['tone']; name: string; value?: ReactNode; note?: string; onPress?: () => void }) {
  const body = (
    <>
      <span className="flex h-7 w-4 shrink-0 items-center justify-center">
        <Mark state={state} tone={tone} small />
      </span>
      <span className="min-w-0 flex-1">
        <span className="flex min-h-7 items-center justify-between gap-3">
          <span className={cn('truncate transition-colors duration-panel', state !== 'later' && 'text-fg')}>{name}</span>
          {value}
        </span>
        {note && <span className="block pb-1.5 leading-snug break-words text-danger">{note}</span>}
      </span>
    </>
  )
  if (!onPress) return <li className="flex gap-2">{body}</li>
  return (
    <li>
      <button type="button" onClick={onPress} className="-mx-1.5 flex w-[calc(100%+12px)] gap-2 rounded-xs px-1.5 text-left transition-colors hover:bg-surface-2 pointer-coarse:py-1.5">
        {body}
      </button>
    </li>
  )
}

const partState = { none: 'later', pending: 'later', skipped: 'later', running: 'now', failed: 'now', done: 'done' } as const
const partTone = (state: keyof typeof partState) => (state === 'failed' ? 'danger' : 'warning')

function Data({ projectId, m, env, move, onSelect, onAsk, onStarted }: { projectId: UUID; m: Migration; env: MigrationEnv; move: Moving; onSelect: (id: UUID) => void; onAsk: () => void; onStarted: () => void }) {
  const { manages } = useMoveRights()
  const all = move.data
  const failed = all.filter((d) => d.state === 'failed')
  const running = all.some((d) => d.state === 'running')
  const copy = useCopyData(projectId, env, onStarted)
  // Nothing of it is here yet, so there is nothing to warn of; only a missing token is asked for. From
  // Dokploy a person runs a command.
  const start = () => (m.hasToken && m.source === 'railway' ? copy.mutate({ only: failed.map((d) => d.serviceId) }) : onAsk())
  // Of many, those that are here already need one line together.
  const here = all.filter((d) => d.state === 'done').length
  const together = all.length > 5 && here > 1
  const none = all.every((d) => d.state === 'none')
  const waiting = move.waiting && !running && failed.length === 0
  return (
    <>
      {none ? (
        !waiting && <p>{names(all.map((d) => d.name), 4)}</p>
      ) : (
        <ul>
          {all.filter((d) => !together || d.state !== 'done').map((d) => (
            <Part
              key={d.id}
              name={d.name}
              state={partState[d.state]}
              tone={partTone(d.state)}
              value={d.state === 'running' && <Clock since={d.since!} />}
              note={d.state === 'failed' ? (d.error ?? 'It could not be copied') : undefined}
              onPress={() => onSelect(d.serviceId)}
            />
          ))}
          {together && <Part name={`${here} copied`} state="done" />}
        </ul>
      )}
      {waiting && <p>Waiting for the command on Dokploy’s server</p>}
      {manages && !running && (
        <Actions>
          <Button size="sm" variant={waiting ? 'secondary' : 'primary'} loading={copy.isPending} onClick={start}>
            {(waiting ? 'New Command' : failed.length > 0 ? 'Try Again' : 'Copy') + (m.source === 'dokploy' ? '…' : '')}
          </Button>
        </Actions>
      )}
    </>
  )
}

/** A name in a sentence that leads to what it names. */
const inline = 'rounded-xs font-medium break-words text-fg underline decoration-border-strong underline-offset-2 hover:decoration-fg'

function Services({ env, environment, services }: { env: MigrationEnv; environment: Environment; services: CanvasService[] }) {
  const { all, well, problems } = health(env, services)
  if (problems.length === 0) {
    return (
      <p className="tabular-nums">
        {well} of {all} online
      </p>
    )
  }
  // As a sentence, each name a way to its service.
  const said = problems.length > 4 ? problems.slice(0, 3) : problems
  const more = problems.length - said.length
  return (
    <p>
      {said.map((s, i) => (
        <Fragment key={s.id}>
          {i > 0 && (i === said.length - 1 && more === 0 ? ' and ' : ', ')}
          <Link to="/projects/$projectId" params={{ projectId: environment.projectId }} search={{ env: environment.id, service: s.id }} className={inline}>
            {s.name}
          </Link>
        </Fragment>
      ))}
      {more > 0 && ` and ${more} more`} {problems.length > 1 ? 'are' : 'is'} not online
    </p>
  )
}

function SwitchStep({ env, environment, services, onSwitch, onBack }: { env: MigrationEnv; environment: Environment; services: CanvasService[]; onSwitch: () => void; onBack: () => void }) {
  const { manages, switches } = useMoveRights()
  const co = env.cutover
  const domains = customDomains(env, services)

  if (co && (co.state === 'running' || co.state === 'moving-back')) {
    return (
      <ul>
        {co.steps.map((s) => (
          <Part key={s.id} name={s.title} state={partState[s.state]} tone={partTone(s.state)} note={s.state === 'failed' ? s.detail : undefined} />
        ))}
      </ul>
    )
  }

  const left = leftByHand(env, services)
  if (left.length > 0) {
    return (
      <>
        <p>Change {left.length > 1 ? 'these records' : 'this record'} at your DNS provider</p>
        <ul className="mt-1">
          {left.map((d) => (
            <li key={d.id}>
              <Link
                {...toDomain(environment, d)}
                className="-mx-1.5 flex min-h-7 items-center gap-3 rounded-xs px-1.5 transition-colors hover:bg-surface-2 pointer-coarse:min-h-10"
              >
                <span className="min-w-0 flex-1 truncate text-fg">{d.hostname}</span>
                {domainState(d).label}
                <ChevronRight className="-ml-1.5 size-3.5 shrink-0 text-fg-subtle" aria-hidden />
              </Link>
            </li>
          ))}
        </ul>
        {switches && canMoveBack(co) && (
          <Actions>
            <Button size="sm" onClick={onBack}>
              Move Back…
            </Button>
          </Actions>
        )}
      </>
    )
  }

  const stuck = co?.state === 'failed' && canMoveBack(co)
  return (
    <>
      <p className="break-words">
        {co?.state === 'failed'
          ? co.error
          : co?.state === 'moved-back' && co.finishedAt
            ? `Moved back ${relativeTime(co.finishedAt)}`
            : domains.length > 0
              ? 'Visitors still go to Railway'
              : 'So that nothing written on Railway since is lost'}
      </p>
      {(switches || (domains.length > 0 && co?.state !== 'failed')) && (
        <Actions>
          {switches && (
            <Button size="sm" variant="primary" onClick={stuck ? onBack : onSwitch}>
              {stuck ? 'Move Back…' : co?.state === 'failed' ? 'Try Again…' : domains.length > 0 ? 'Switch…' : 'Copy…'}
            </Button>
          )}
          {domains.length > 0 && co?.state !== 'failed' && <TryFirst env={env} services={services} />}
        </Actions>
      )}
      {manages && !switches && <p className="mt-2">An administrator of this Servera can switch</p>}
    </>
  )
}

/** The settings of a domain, where its record is and its proxy is turned on. */
const toDomain = (environment: Environment, d: { serviceId: string; hostname: string }) =>
  ({
    to: '/projects/$projectId',
    params: { projectId: environment.projectId },
    search: { env: environment.id, service: d.serviceId, tab: 'settings', section: 'networking', target: d.hostname },
  }) as const

/** The switch stands without Cloudflare's proxy, so a proxy that stayed off is told, not undone. */
function ProxyOff({ env, environment, services }: { env: MigrationEnv; environment: Environment; services: CanvasService[] }) {
  const off = withoutProxy(env, services)
  if (off.length === 0) return null
  return (
    <p className="mb-1.5 text-warning">
      Cloudflare’s proxy could not be turned back on for{' '}
      {off.map((d, i) => (
        <Fragment key={d.id}>
          {i > 0 && (i === off.length - 1 ? ' and ' : ', ')}
          <Link {...toDomain(environment, d)} className={inline}>
            {d.hostname}
          </Link>
        </Fragment>
      ))}
    </p>
  )
}

/** The services on the addresses they have here: their own domains still lead to Railway. */
function TryFirst({ env, services }: { env: MigrationEnv; services: CanvasService[] }) {
  const here = services.flatMap((s) => {
    const d = env.services.some((x) => x.serviceId === s.service.id) && s.domains.find((x) => x.kind === 'generated')
    return d ? [{ id: s.service.id, name: s.service.name, href: domainHref(d) }] : []
  })
  if (here.length === 0) return null
  const visit = (href: string) => window.open(href, '_blank', 'noopener')
  if (here.length === 1) {
    return (
      <Button size="sm" onClick={() => visit(here[0].href)}>
        Try It First
        <ArrowUpRight className="-mr-1 size-3.5 text-fg-muted" aria-hidden />
      </Button>
    )
  }
  return (
    <MenuRoot>
      <MenuTrigger asChild>
        <Button size="sm">
          Try It First
          <ChevronDown className="-mr-1 size-3.5 text-fg-muted" aria-hidden />
        </Button>
      </MenuTrigger>
      <MenuContent align="start" className="max-h-[min(22rem,var(--radix-dropdown-menu-content-available-height))]! max-w-72">
        {here.map((s) => (
          <MenuItem key={s.id} onSelect={() => visit(s.href)}>
            <span className="min-w-0 flex-1 truncate">{s.name}</span>
            <ArrowUpRight className="size-4 shrink-0 text-fg-subtle" aria-hidden />
          </MenuItem>
        ))}
      </MenuContent>
    </MenuRoot>
  )
}
