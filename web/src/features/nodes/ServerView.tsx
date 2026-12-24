import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate, useRouterState } from '@tanstack/react-router'
import { Box, HardDrive, Layers, Package } from 'lucide-react'
import { useEffect, useState, type ReactNode } from 'react'
import { Page } from '@/components/Page'
import { Dot, EmptyRow, Group, Groups, Row, ShowMore } from '@/components/Pane'
import { ServiceIcon } from '@/components/ServiceIcon'
import { BackArrow } from '@/components/ui/BackArrow'
import { Unread } from '@/components/Unread'
import { Button } from '@/components/ui/Button'
import { Done } from '@/components/ui/DoneButton'
import { ErrorState } from '@/components/ui/EmptyState'
import { SkeletonRows } from '@/components/ui/Skeleton'
import { Segmented } from '@/components/ui/Tabs'
import { api, errorMessage } from '@/lib/api'
import { useCopy } from '@/lib/clipboard'
import { cn } from '@/lib/cn'
import { useDialog } from '@/lib/dialog'
import { bytes, percent, pluralize, stopwatch } from '@/lib/format'
import { useFlash } from '@/lib/motion'
import { isTypingTarget, overlayOpen } from '@/lib/platform'
import { keys } from '@/lib/queries'
import { toneBg } from '@/lib/status'
import type { ClusterNode, NodeContents, SourceConfig } from '@/lib/types'
import { useFailure } from '@/lib/useFailure'
import { useRunning } from '@/lib/useNow'
import { JoinCommand } from './AddServerDialog'
import { belongs, FEW, largestFew, takers, type Taker } from './contents'
import { DayLine } from './DayLine'
import { Meter } from './Meter'
import { behindRouter, inTone, meanwhile, MEASURES, publicAddress, share, standing, takesWork, toneOf, troubles, usage, whereabouts, type Measure, type Standing, type Trouble } from './node'
import { MOVE_HOME, moving } from './home'
import { EmptyingRows } from './Emptying'
import { FormerHome, HomeMoveRows, MoveHomeDialog } from './MoveHome'
import { ServerMenu } from './ServerMenu'
import type { useTold } from './servers'
import { useHome, useNodeNames } from './useHome'

/**
 * A server (experience.md, "Servers"): its name and address, how full it is, and what runs on it.
 * Choosing a meter shows how it went, and who takes it.
 */
export function ServerView({ node: n, servers, told, onAdd }: { node: ClusterNode; servers: ClusterNode[]; told: ReturnType<typeof useTold>; onAdd: () => void }) {
  const navigate = useNavigate()
  const wrong = n.online ? troubles(n, told) : []
  const diskTrouble = wrong.some((t) => t.id === 'disk' || t.id === 'disk-soon')
  // The meter whose day is open, and what the list under it is sorted by: until one is chosen it
  // follows the trouble.
  const [chosen, setChosen] = useState<Measure | null>(null)
  const [by, setBy] = useState<Measure | null>(null)
  const move = useDialog()
  const remove = useDialog()
  const { home, away: homeAway } = useHome()
  // Part of the address, so that the dialog a server joins with can lead to it.
  const homeAsked = useRouterState({ select: (s) => s.location.hash === MOVE_HOME })
  const [asks, setAsks] = useState({ on: homeAsked, n: 0 })
  if (homeAsked !== asks.on) setAsks({ on: homeAsked, n: asks.n + Number(homeAsked) })
  const askHome = (on: boolean) => void navigate({ to: '.', hash: on ? MOVE_HOME : '', replace: true })
  const others = servers.filter((s) => s.id !== n.id)
  const canMove = others.some(takesWork)
  const joining = n.status === 'pending'
  const now = standing(n, told)
  const away = !n.online && !now.busy
  const contents = useQuery({ queryKey: keys.nodeContents(n.id), queryFn: () => api.nodeContents(n.id), refetchInterval: 10_000, enabled: !joining })
  const unread = useFailure(contents)
  // Data is all there is to show of one that is away when nothing else is on it, or when Servera
  // itself was restarted since and only its volumes are known.
  const onlyData = away && contents.data?.services.length === 0 && contents.data.volumes.length > 0
  // Everything on it was moved away: what is left to do is to remove it.
  const emptying = contents.data?.emptying
  const emptied = emptying?.state === 'done' && !n.controlPlane && !n.schedulable && !n.buildServer && contents.data?.services.length === 0 && contents.data.volumes.length === 0
  const names = useNodeNames(n.id, emptied).data
  // What an IPv6 address leads to is not known: it is listed below, and does not hold the removal back.
  const leads = names?.names.filter((v) => v.type !== 'AAAA').length
  // Visitors come in through it until the address has moved.
  const through = home?.address?.throughId === n.id
  const space = useFreeSpace(n)
  const choose = (m: Measure | null) => {
    setChosen(m)
    setBy(m)
  }
  const free = () => {
    // The answer stands with what takes the disk.
    if (chosen && chosen !== 'disk') setChosen('disk')
    setBy('disk')
    space.free()
  }
  const lead = servers.find((s) => s.controlPlane)
  const behind = !!told.upgrade && !joining && (told.upgrade.available || (!!lead && n.version !== lead.version))

  const many = others.length > 0
  useEffect(() => {
    if (!many) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !isTypingTarget(e.target) && !overlayOpen()) void navigate({ to: '/servers' })
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [many, navigate])

  return (
    <Page>
      <Groups>
        <header className="flex items-center gap-3.5">
          {many && <BackArrow label="All servers" to={{ to: '/servers' }} className="-mr-2.5 -ml-2.5" />}
          <span role="img" aria-label={now.word ?? 'Online'} title={now.word ?? 'Online'} className={cn('is-now size-3 shrink-0 rounded-full', toneBg[now.tone === 'change' ? 'neutral' : now.tone], now.busy && 'animate-pulse-dot')} />
          <div className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-3">
            <h1 className="min-w-0 text-heading leading-tight font-semibold tracking-[-0.025em] break-words">{n.name}</h1>
            {now.busy ? <span className="text-lead text-fg-muted">{now.word}</span> : <Address node={n} />}
          </div>
          <ServerMenu
            node={n}
            several={many}
            onMoveHome={!n.controlPlane && !n.buildServer && n.online && !behindRouter(n) && home && home.nodeId !== n.id && !moving(home) ? () => askHome(true) : undefined}
            servers={servers}
            canMove={canMove}
            contents={contents.data}
            behind={behind}
            move={move}
            remove={remove}
            onFreeSpace={free}
            onAdd={many ? undefined : onAdd}
            onRemoved={() => navigate({ to: '/servers' })}
          />
        </header>
        {joining ? (
          <Joining node={n} />
        ) : (
          <>
            {home && <HomeMoveRows node={n} home={home} away={homeAway} onAgain={() => askHome(true)} />}
            {emptying && <EmptyingRows node={n} emptying={emptying} volumes={contents.data?.volumes ?? []} />}
            {emptied && (
              <Group>
                <Row whole lead={<Dot tone="success" />} title={`Everything moved to ${emptying.toName}`} note={leads ? `${pluralize(leads, 'name')} still ${leads === 1 ? 'leads' : 'lead'} here` : undefined}>
                  {leads === 0 && names?.unread.length === 0 && home && !through && (
                    <Button size="sm" onClick={() => remove.show()}>
                      Remove {n.name}…
                    </Button>
                  )}
                </Row>
              </Group>
            )}
            <Wrong node={n} servers={servers} now={now} away={away} found={wrong} contents={contents.data} canMove={canMove} leaving={emptied || emptying?.state === 'running'} space={space} onFree={free} onMove={move.show} />
            {!away && <Meters node={n} answers={now.answers} found={wrong} chosen={chosen} choose={choose} />}
            {n.buildServer && contents.data && !away && <Building contents={contents.data} />}
            <Takes
              node={n}
              contents={contents.data}
              error={unread}
              retry={contents.refetch}
              away={away}
              measure={by ?? (diskTrouble || onlyData ? 'disk' : 'memory')}
              // An open day goes along.
              onMeasure={(m) => (chosen ? choose(m) : setBy(m))}
              space={space}
              onFree={diskTrouble || !n.online ? undefined : free}
            />
            {home && <FormerHome node={n} home={home} emptied={emptied} />}
          </>
        )}
      </Groups>
      <MoveHomeDialog key={`home${asks.n}`} node={n} open={homeAsked && !joining} close={() => askHome(false)} />
    </Page>
  )
}

/** Where it is reached, copied when pressed; in words where nothing reaches it. */
function Address({ node: n }: { node: ClusterNode }) {
  const address = publicAddress(n)
  const { copied, copy } = useCopy(address)
  if (!address) return whereabouts(n) ? <span className="text-lead text-fg-muted">{whereabouts(n)}</span> : null
  return (
    <button type="button" onClick={copy} title="Copy" aria-label={copied ? 'Copied' : `Copy ${address}`} className="rounded-xs text-lead text-fg-muted tabular-nums transition-colors hover:text-fg">
      {copied ? <Done>Copied</Done> : address}
    </button>
  )
}

// ---- what is wrong ----------------------------------------------------------------------------

/** What is wrong, worst first, each with the button that mends it. Most servers have none of it. */
function Wrong({
  node: n,
  servers,
  now,
  away,
  found,
  contents,
  canMove,
  leaving,
  space,
  onFree,
  onMove,
}: {
  node: ClusterNode
  servers: ClusterNode[]
  now: Standing
  /** It does not answer, and is not just restarting. */
  away: boolean
  found: Trouble[]
  contents: NodeContents | undefined
  /** There is a server that can take its services. */
  canMove: boolean
  /** It is being emptied, or was: that it takes no new services goes without saying. */
  leaving?: boolean
  space: FreeSpace
  onFree: () => void
  onMove: () => void
}) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const take = useMutation({ mutationFn: () => api.updateNode(n.id, { schedulable: true }), onSuccess: () => void qc.invalidateQueries({ queryKey: keys.nodes }) })
  const paused = n.online && !n.schedulable && !n.buildServer && !leaving
  if (!away && found.length === 0 && !paused) return null
  const mend = (t: Trouble): ReactNode => {
    if (t.id === 'disk' || t.id === 'disk-soon')
      return (
        <Button size="sm" loading={space.pending} onClick={onFree}>
          Free Up Space
        </Button>
      )
    if (t.id === 'version')
      return (
        <Button size="sm" onClick={() => void navigate({ to: '/settings/$pane', params: { pane: 'updates' } })}>
          Update…
        </Button>
      )
    if ((t.id === 'failing-disk' || t.id === 'raid') && canMove)
      return (
        <Button size="sm" onClick={onMove}>
          Move Services…
        </Button>
      )
    return undefined
  }
  return (
    <Group>
      {away && (
        <Row whole lead={<Dot tone="danger" />} title={now.word} note={meanwhile(n, contents, canMove, servers)}>
          {/* What can move leaves a server with a public address by itself. */}
          {canMove && behindRouter(n) && !!contents?.services.length && (
            <Button size="sm" onClick={onMove}>
              Move Services…
            </Button>
          )}
        </Row>
      )}
      {found.map((t) => (
        <Row key={t.id + (t.detail ?? '')} whole lead={<Dot tone={t.tone} />} title={t.title} note={t.detail}>
          {mend(t)}
        </Row>
      ))}
      {paused && (
        <Row whole lead={<Dot tone="neutral" />} title="Takes no new services">
          <Button size="sm" loading={take.isPending} onClick={() => take.mutate()}>
            Take New Services
          </Button>
        </Row>
      )}
    </Group>
  )
}

interface FreeSpace {
  free: () => void
  pending: boolean
  /** What it just freed, in bytes: said for a moment. */
  freed: number | undefined
}

/** Removes at once what Servera removes by itself in time: old images, and volumes nobody can put back. */
function useFreeSpace(n: ClusterNode): FreeSpace {
  const qc = useQueryClient()
  const [said, say] = useFlash(8000)
  const run = useMutation({
    mutationFn: async () => {
      const outcomes = [...(await api.volumeGC()), ...(await api.imageGC())].filter((o) => o.node === n.name)
      const failed = outcomes.find((o) => o.error)
      if (failed?.error) throw new Error(failed.error)
      return outcomes.reduce((sum, o) => sum + o.bytes, 0)
    },
    onSuccess: () => {
      say()
      void qc.invalidateQueries({ queryKey: keys.nodes })
      void qc.invalidateQueries({ queryKey: keys.nodeContents(n.id) })
    },
  })
  return { free: () => run.mutate(), pending: run.isPending, freed: said ? run.data : undefined }
}

// ---- how full it is ---------------------------------------------------------------------------

/** The three meters; the one that is chosen opens its last day under them. */
function Meters({ node: n, answers, found, chosen, choose }: { node: ClusterNode; answers: boolean; found: Trouble[]; chosen: Measure | null; choose: (m: Measure | null) => void }) {
  const now = usage(n)
  // The day that closes stays until it is gone.
  const [last, setLast] = useState<Measure>('cpu')
  if (chosen && chosen !== last) setLast(chosen)
  const [opened, setOpened] = useState(false)
  if (chosen && !opened) setOpened(true)
  return (
    <section aria-label="Usage" className="pane overflow-hidden">
      <div className="grid grid-cols-3 divide-x divide-border">
        {MEASURES.map((m) => {
          const value = answers ? now[m.id] : undefined
          const tone = toneOf(m.id, found)
          return (
            <button
              key={m.id}
              type="button"
              aria-pressed={chosen === m.id}
              onClick={() => choose(chosen === m.id ? null : m.id)}
              className="px-5 pt-4 pb-5 text-left transition-colors hover:bg-surface-2/70 focus-visible:rounded-card focus-visible:-outline-offset-2 max-sm:px-4"
            >
              <span className={cn('block transition-opacity duration-surface', chosen && chosen !== m.id && 'opacity-50')}>
                <span className="block text-caption text-fg-muted">{m.label}</span>
                <span className={cn('mt-0.5 block text-heading leading-tight font-semibold tracking-[-0.025em] tabular-nums', tone && inTone[tone])}>{share(value)}</span>
                <Meter value={value} tone={tone} className="mt-3 h-1.5" />
              </span>
            </button>
          )
        })}
      </div>
      <div className="grid transition-[grid-template-rows] duration-panel" style={{ gridTemplateRows: chosen ? '1fr' : '0fr' }} inert={!chosen} onTransitionEnd={() => !chosen && setOpened(false)}>
        <div className="min-h-0 overflow-hidden">{opened && <DayLine node={n} measure={chosen ?? last} answers={answers} />}</div>
      </div>
    </section>
  )
}

// ---- what it builds ---------------------------------------------------------------------------

/** What a build server builds now, each leading to its deployment. */
function Building({ contents: c }: { contents: NodeContents }) {
  const now = useRunning(c.building.length > 0 ? 1000 : null)
  return (
    <Group title="Building">
      {c.building.map((b) => (
        <Row
          key={b.deploymentId}
          lead={<Mark of={b} />}
          title={<Named name={b.serviceName} of={belongs(b)} />}
          value={stopwatch(Math.max(0, now - Date.parse(b.startedAt)))}
          to={{ to: '/projects/$projectId', params: { projectId: b.projectId }, search: { env: b.environmentId, service: b.serviceId, tab: 'deployments', deployment: b.deploymentId } }}
        />
      ))}
      {c.building.length === 0 && <EmptyRow>{c.buildsFor.length ? 'Nothing is building' : 'Turn on “Build on a build server” in a service’s Source settings'}</EmptyRow>}
    </Group>
  )
}

// ---- what runs on it --------------------------------------------------------------------------

/** What takes the measure, the largest first, each leading to its service. */
function Takes({
  node: n,
  contents,
  error,
  retry,
  away,
  measure,
  onMeasure,
  space,
  onFree,
}: {
  node: ClusterNode
  contents: NodeContents | undefined
  error: unknown
  retry: () => unknown
  away: boolean
  measure: Measure
  onMeasure: (m: Measure) => void
  space: FreeSpace
  /** Offered here while it answers, unless a problem above offers it already. */
  onFree?: () => void
}) {
  const [all, setAll] = useState(false)
  // Of a server that is away only the names are known, not what they take.
  const headed = n.online || measure === 'disk'
  if (!contents) {
    // As many as there will be, where they will be.
    const count = measure === 'disk' ? n.volumes + 1 : n.services
    return error ? (
      <Group>
        <Unread title="What runs here" error={error} onRetry={retry} />
      </Group>
    ) : <SkeletonRows rows={Math.min(count, FEW) || 1} mark={count > 0} className={cn(count > 0 && headed && 'mt-[42px]')} />
  }
  const list = contents.reported || measure === 'disk' ? takers(n, contents, measure) : []
  // Said above: nothing waits for it, or it is there to build.
  if (list.length === 0 && contents.reported && (away || n.buildServer)) return null
  const rest = list.filter((t) => t.other === 'rest')
  const named = list.filter((t) => t.other !== 'rest')
  // Old images are what goes first: the button stands with them, or with the rest where they are not told apart.
  const frees = measure !== 'disk' ? undefined : list.some((t) => t.key === 'images') ? 'images' : 'rest'
  const shown = all ? named : largestFew(named, frees)
  const row = (t: Taker) => <TakerRow key={t.key} taker={t} {...(t.key === frees && { space, onFree })} />
  return (
    <Group
      title={list.length > 0 && headed && 'What uses it'}
      action={list.length > 0 && n.online && <Segmented label="Sorted by" value={measure} onChange={onMeasure} options={MEASURES.map((m) => ({ value: m.id, label: m.label }))} />}
    >
      {shown.map(row)}
      <ShowMore left={named.length - shown.length} onPress={() => setAll(true)} />
      {rest.map(row)}
      {list.length === 0 && <EmptyRow>{contents.reported ? 'Nothing runs here' : `What runs here shows ${n.online ? 'in a moment' : 'once it is back'}`}</EmptyRow>}
    </Group>
  )
}

/** The figures stand in one column, also where nothing leads on. */
const inLine = 'pr-12!'

const glyphs = { volume: HardDrive, container: Box, kept: Package, rest: Layers }

function Glyph({ other }: { other: NonNullable<Taker['other']> }) {
  const Icon = glyphs[other]
  return (
    <span className="flex size-6 items-center justify-center text-fg-muted">
      <Icon className="size-[18px]" aria-hidden />
    </span>
  )
}

function Mark({ of: s }: { of: NonNullable<Taker['service']> }) {
  return (
    <ServiceIcon
      service={{ kind: s.serviceKind as 'app', template: s.serviceTemplate, icon: s.serviceIcon }}
      source={{ type: s.sourceType, repo: s.repo, image: s.image } as SourceConfig}
      size="sm"
    />
  )
}

const Named = ({ name, of }: { name: string; of?: string }) => (
  <>
    {name} {of && <span className="ml-1 font-normal text-fg-muted">{of}</span>}
  </>
)

/** One of them; with `onFree` its space can be freed at once. */
function TakerRow({ taker: t, space, onFree }: { taker: Taker; space?: FreeSpace; onFree?: () => void }) {
  const freed = space?.freed
  return (
    <Row
      to={t.to}
      className={t.to || onFree ? undefined : inLine}
      lead={t.service ? <Mark of={t.service} /> : <Glyph other={t.other ?? 'volume'} />}
      title={<Named name={t.name} of={t.of} />}
      note={t.trouble?.text}
      tone={t.trouble && t.trouble.tone !== 'neutral' ? t.trouble.tone : undefined}
      value={freed != null ? <Done>{freed > 0 ? `${bytes(freed)} freed` : 'Nothing to free'}</Done> : <Figure taker={t} />}
    >
      {/* The answer takes its place while it stands: on a phone there is no room for both. */}
      {onFree && freed == null && (
        <Button size="sm" loading={space?.pending} onClick={onFree}>
          Free Up Space
        </Button>
      )}
    </Row>
  )
}

/** How much it takes, and how much of the whole server that is. */
function Figure({ taker: t }: { taker: Taker }) {
  if (t.share == null || !t.figure) return t.figure
  return (
    <span className="flex items-center justify-end gap-3">
      {t.figure}
      <Meter value={t.share} className="w-20 shrink-0 max-sm:hidden" />
      <span className="w-12 shrink-0 text-right text-fg-subtle max-sm:w-auto">{percent(t.share)}</span>
    </span>
  )
}

// ---- one that has not joined ------------------------------------------------------------------

/** Its command was shown once, when it was added: a new one takes its place. */
function Joining({ node: n }: { node: ClusterNode }) {
  const issue = useMutation({
    mutationFn: () => api.rotateNodeToken(n.id),
    // It is said here.
    meta: { silent: true },
  })
  if (issue.data) return <JoinCommand join={issue.data} />
  return (
    <div className="flex flex-col gap-3">
      <Group>
        <EmptyRow
          action={
            <Button size="sm" variant="primary" loading={issue.isPending} onClick={() => issue.mutate()}>
              New Join Command
            </Button>
          }
        >
          Its join command was shown once
        </EmptyRow>
      </Group>
      {issue.error && <ErrorState message={errorMessage(issue.error)} />}
    </div>
  )
}
