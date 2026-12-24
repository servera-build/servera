import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { ArrowRight, ArrowUpRight } from 'lucide-react'
import { useState, type ComponentProps, type ReactNode } from 'react'
import { Page } from '@/components/Page'
import { Dot, Group, Groups, Row, ShowMore } from '@/components/Pane'
import { Button } from '@/components/ui/Button'
import { CopyButton } from '@/components/ui/CopyButton'
import { Trend } from '@/components/ui/Trend'
import { lastAnswer, useAway } from '@/lib/answers'
import { api, errorMessage } from '@/lib/api'
import { cn } from '@/lib/cn'
import { describeSchedule } from '@/lib/cron'
import { usePutBack } from '@/lib/deleted'
import { domainCopy, domainHref, domainState, openHost, orderDomains } from '@/lib/domainState'
import { absoluteTime, bytes, megabytes, percent, perMinute, relativeTime, span, stopwatch } from '@/lib/format'
import { useFunctionActivity } from '@/lib/functionActivity'
import { pendingChanges } from '@/lib/pending'
import { keys, useNodes, useTCPProxies, useVariables } from '@/lib/queries'
import { replicasWithNodes } from '@/lib/replicas'
import { isInProgress, serves, serviceWord, toneBg } from '@/lib/status'
import type { Deployment } from '@/lib/types'
import { useFailure } from '@/lib/useFailure'
import { useNow, useRunning } from '@/lib/useNow'
import { serviceWords } from '@/lib/words'
import { useCanDeploy, useIsProjectAdmin } from '@/lib/workspace'
import { ConnectButton, ConnectionString } from '../database/Connect'
import { LostTables } from '../database/LostTables'
import { RestoredFrom } from '../database/RestoredFrom'
import { FunctionRequests } from '../functions/FunctionActivity'
import { ActionsMenu } from './ActionsMenu'
import { attentionPlace, useOpenAttention } from './openAttention'
import { CronRuns } from './CronRuns'
import { ONLY_BY_HAND, onlyByHand, problemOf, runningSince, runsWith, silentPort, waitsFor, type Problem } from './deployment'
import { useDeploymentActions } from './deploymentActions'
import { FixButton } from './FixButton'
import { requestRate } from './requestRate'
import { useServiceActions } from './serviceActions'
import type { ServiceContext } from './ServicePage'
import { Host } from './settings/Host'
import { useSetAndDeploy } from './useSetAndDeploy'

/**
 * What a service shows first (experience.md, "A service"): how it is, what happened when something
 * did, how to reach it, and how much it uses. Everything else has a place of its own.
 */
export function OverviewTab({ ctx, onShowLogs }: { ctx: ServiceContext; onShowLogs: () => void }) {
  const { service, config, state } = ctx.node
  // What is only worth doing is in the one list; but without a source this row is the only way on.
  // A domain that does not lead here and tables that are gone have rows of their own.
  const attention = ctx.node.attention?.filter((a) => (!a.idea || a.kind === 'source') && a.kind !== 'domain' && a.kind !== 'tables')
  const cron = !!runsWith(ctx.node).deploy.cronSchedule
  const serverless = config.source.type === 'code' && !!config.deploy.scale
  const openAttention = useOpenAttention(ctx.projectId)
  const admin = useIsProjectAdmin(ctx.projectId)
  const member = useCanDeploy(ctx.projectId)
  const putBack = usePutBack()
  return (
    <Page>
      <Groups>
        <Head ctx={ctx} />
        <Failure ctx={ctx} onShowLogs={onShowLogs} />
        {(attention?.length ?? 0) > 0 && (
          <Group>
            {attention!.map((a) => {
              const needs = { lead: !a.idea && <Dot tone="warning" />, title: a.title, note: a.detail || undefined }
              // A viewer has no variables to be taken to.
              if (a.tab === 'variables' && !member) return <Row key={a.kind + a.title} {...needs} />
              if (a.kind === 'port' && member && a.ports?.length && ctx.node.domains.some((d) => !d.targetPort)) return <SilentPort key={a.kind} ctx={ctx} port={a.ports[0]} {...needs} note={a.ports.length > 1 && a.detail} />
              if (a.kind === 'open' && member) return <OpenedAddress key={a.kind + a.title} ctx={ctx} host={a.target} {...needs} />
              // What it misses comes back from here; everything else is mended where it is set.
              return a.deleted && admin ? (
                <Row key={a.kind + a.title} {...needs}>
                  <Button size="sm" loading={putBack.isPending} onClick={() => putBack.mutate(a.deleted!)}>
                    Put Back
                  </Button>
                </Row>
              ) : (
                <Row key={a.kind + a.title} {...needs} value={<span className="text-caption">{attentionPlace(a)}</span>} onPress={() => openAttention(service.id, a)} />
              )
            })}
          </Group>
        )}
        {service.database?.engine === 'postgres' && <LostTables ctx={ctx} />}
        {service.restoredFrom && <RestoredFrom ctx={ctx} />}
        {service.kind === 'database' ? <ConnectionString ctx={ctx} otherwise={<Reach ctx={ctx} />} /> : <Reach ctx={ctx} />}
        {/* Nothing measures the runs of a cron job, and between them there is nothing to measure. */}
        {serves(state) && !cron && <Usage ctx={ctx} />}
        {cron && <CronRuns ctx={ctx} />}
        {serverless && serves(state) && <FunctionRequests ctx={ctx} />}
        <Replicas ctx={ctx} />
      </Groups>
    </Page>
  )
}

/** Nothing takes the requests it gets, and it listens somewhere else: one press sends them there. Its button says where; of several, all are told. */
function SilentPort({ ctx, port, ...needs }: { ctx: ServiceContext; port: number } & Pick<ComponentProps<typeof Row>, 'lead' | 'title' | 'note'>) {
  const it = useSetAndDeploy(ctx, { onlySave: pendingChanges(ctx.node).any })
  return (
    <Row {...needs}>
      <Button size="sm" loading={it.isPending || !!ctx.node.next} onClick={() => it.use('networking.port', port)}>
        Use Port {port}
      </Button>
    </Row>
  )
}

/** An address nothing had asked for, which an earlier version opened by itself: a person says whether it stays. */
function OpenedAddress({ ctx, host, ...needs }: { ctx: ServiceContext; host?: string } & Pick<ComponentProps<typeof Row>, 'lead' | 'title' | 'note'>) {
  const qc = useQueryClient()
  const id = ctx.node.domains.find((d) => d.hostname === host)?.id
  const settled = () => {
    void qc.invalidateQueries({ queryKey: keys.domains(ctx.node.service.id, ctx.environment.id) })
    return qc.invalidateQueries({ queryKey: keys.canvas(ctx.projectId, ctx.environment.id) })
  }
  const keep = useMutation({ mutationFn: () => api.keepDomain(id!), onSuccess: settled })
  const remove = useMutation({ mutationFn: () => api.deleteDomain(id!), onSuccess: settled })
  return (
    <Row {...needs}>
      <Button size="sm" variant="ghost" loading={keep.isPending} disabled={!id || remove.isPending} onClick={() => keep.mutate()}>
        Keep
      </Button>
      <Button size="sm" loading={remove.isPending} disabled={!id || keep.isPending} onClick={() => remove.mutate()}>
        Remove
      </Button>
    </Row>
  )
}

// ---- how it is --------------------------------------------------------------------------------

/** A state that has held for a while, and since when exactly on hover. */
const Held = ({ since }: { since: string | null | undefined }) => (since ? <span title={`Since ${absoluteTime(since)}`}>{span(since)}</span> : null)

/** How far the deployment on its way is: what it waits for or found, else its running clock. */
function Under({ d }: { d: Deployment }) {
  const now = useRunning(1000)
  if (silentPort(d)) {
    return (
      <Link to="." search={(prev) => ({ ...prev, tab: 'settings', section: 'networking' })} className="hover:text-fg hover:underline">
        {waitsFor(d)}
      </Link>
    )
  }
  return waitsFor(d) || (d.buildStartedAt ? stopwatch(now - runningSince(d)) : null)
}

/** Servera itself does not answer: since when nobody can say how it is. */
function LastHeard() {
  const now = useNow(5000)
  return `Servera last answered ${relativeTime(new Date(lastAnswer()).toISOString(), now)}`
}

/** Its server does not answer, so nobody can say how it is: since when, on the way to that server. */
function LastAnswer({ nodeId }: { nodeId: string | null | undefined }) {
  const server = useNodes(30_000).data?.find((n) => n.id === nodeId)
  if (!server) return null
  // Only an admin of the installation is told more about a server than its name.
  if (!('lastSeenAt' in server)) return `${server.name} does not answer`
  return (
    <Link to="/servers/$serverId" params={{ serverId: server.id }} className="hover:text-fg hover:underline">
      {server.lastSeenAt ? `${server.name} last answered ${relativeTime(server.lastSeenAt)}` : `${server.name} does not answer`}
    </Link>
  )
}

function Head({ ctx }: { ctx: ServiceContext }) {
  const { service, config, deployment: d, state, next } = ctx.node
  const { actions, dialogs } = useServiceActions(ctx.projectId, ctx.environment.id, ctx.node)
  const serverless = config.source.type === 'code' && !!config.deploy.scale
  const running = useFunctionActivity(service.id, ctx.environment.id, serverless).data?.running ?? 0
  const away = useAway()
  const word = away ? serviceWords.unknown : serviceWord(state)
  const going = next ?? (d && isInProgress(d.status) ? d : undefined)
  const schedule = runsWith(ctx.node).deploy.cronSchedule
  const button = actions.find((a) => a.button)
  // Deleting it is in its settings: nothing here can be mistaken for it.
  const more = actions.filter((a) => a !== button && a.id !== 'delete')
  const aside = () => {
    if (away) return <LastHeard />
    if (word.busy) return going && <Under d={going} />
    if (state?.is === 'unknown') return <LastAnswer nodeId={d?.nodeId} />
    if (schedule && serves(state)) return onlyByHand(ctx.node, ctx.environment) ? ONLY_BY_HAND : describeSchedule(schedule)
    // A function comes and goes with its requests: how long its deployment is live is not how long it runs.
    if (serverless && serves(state)) return running > 1 && `${running} instances`
    if (state?.is === 'online') return <Held since={d?.liveAt ?? d?.startedAt} />
    if (state?.is === 'down' || state?.is === 'stopped') return <Held since={d?.finishedAt ?? d?.updatedAt} />
    return null
  }
  return (
    <header className="flex flex-wrap items-center gap-x-4 gap-y-4">
      {/* As wide as its longest word, so that a narrow screen puts the button under it, not over it. */}
      <div className="flex min-w-min flex-1 gap-3.5">
        <span aria-hidden className="flex h-9 items-center">
          <span className={cn('is-now size-3 rounded-full', toneBg[word.tone], word.busy && 'animate-pulse-dot')} />
        </span>
        <h1 className="flex min-h-9 min-w-0 flex-wrap items-baseline gap-x-3 text-heading leading-tight font-semibold tracking-[-0.025em]">
          <span role="status">{word.label}</span>
          <span className="min-w-0 text-lead font-normal tracking-normal text-fg-muted tabular-nums empty:hidden">{aside()}</span>
        </h1>
      </div>
      <div className="flex shrink-0 items-center gap-2">
        {going && (
          <Link
            to="/projects/$projectId"
            params={{ projectId: ctx.projectId }}
            search={(prev) => ({ ...prev, service: service.id, deployment: going.id })}
            className="inline-flex h-9 items-center rounded-full bg-surface-2 px-4 text-body font-medium transition-[background-color,scale] hover:bg-surface-3 active:scale-[0.98]"
          >
            View Log
          </Link>
        )}
        {button && (
          <Button variant={button.button === 'main' ? 'primary' : 'secondary'} loading={button.pending} onClick={button.run}>
            {button.label}
          </Button>
        )}
        {service.kind === 'database' && serves(state) && <ConnectButton ctx={ctx} />}
        <ActionsMenu actions={more} />
      </div>
      {dialogs}
    </header>
  )
}

// ---- what happened ----------------------------------------------------------------------------

/** Why it is down, or why its newest deployment did not take over, with the button to what mends it. */
function Failure({ ctx, onShowLogs }: { ctx: ServiceContext; onShowLogs: () => void }) {
  const { service, state, replicas, deployment, failed } = ctx.node
  const navigate = useNavigate()
  const open = (id: string) => void navigate({ to: '/projects/$projectId', params: { projectId: ctx.projectId }, search: (prev) => ({ ...prev, service: service.id, deployment: id }) })
  const actions = useDeploymentActions(ctx, (started) => open(started.id))
  const down = state?.is === 'down'
  const d = down ? deployment : failed
  if (!down && !d) return null
  const oom = down && replicas?.some((r) => r.oomKilled)
  const problem: Problem = (d && problemOf(oom ? { ...d, status: 'crashed', statusDetail: 'out of memory' } : d)) ?? { title: 'It stopped by itself' }
  return (
    <section role="alert" className="pane px-5 py-5">
      {!down && <h2 className="mb-1 text-body font-semibold">The last deployment {problem.held ? 'was held back' : 'failed'}</h2>}
      <p className="text-lead leading-relaxed break-words">{problem.held ? problem.detail : problem.detail ? `${problem.title}. ${problem.detail}` : problem.title}</p>
      {problem.line && <p className="mt-1.5 font-mono text-caption leading-relaxed break-words">{problem.line}</p>}
      <div className="mt-4 flex flex-wrap gap-2">
        {d && <FixButton ctx={ctx} d={d} fix={problem.fix} actions={actions} />}
        {/* What a running one printed is in the service's log, not in its deployment's. */}
        {d?.status === 'failed' ? <Button onClick={() => open(d.id)}>View Log</Button> : <Button onClick={onShowLogs}>View Logs</Button>}
      </div>
    </section>
  )
}

// ---- how to reach it --------------------------------------------------------------------------

/** Its addresses, each to open and to copy. The private one shows only where nothing is public. */
function Reach({ ctx }: { ctx: ServiceContext }) {
  const { service, domains, config, state } = ctx.node
  const envId = ctx.environment.id
  const proxies = useTCPProxies(service.id, envId)
  const qc = useQueryClient()
  const mayDeploy = useCanDeploy(ctx.projectId)
  const [all, setAll] = useState(false)
  const generate = useMutation({
    mutationFn: () => api.createDomain(service.id, envId, {}),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.domains(service.id, envId) })
      void qc.invalidateQueries({ queryKey: keys.canvas(ctx.projectId, envId) })
    },
  })
  const ordered = orderDomains(domains)
  const shown = all ? ordered : ordered.slice(0, 3)
  const open = domains.length > 0 || (proxies.data?.length ?? 0) > 0
  const port = config.networking.port
  const privateHost = `${service.slug}.servera.internal${port ? `:${port}` : ''}`
  // A cron job answers nobody.
  if (runsWith(ctx.node).deploy.cronSchedule && !open) return null
  if (state?.is === 'none' && !open) return null
  return (
    <Group>
      {shown.map((dm) => {
        const live = dm.dns?.state === 'live' || dm.dns?.state === 'local' || dm.dns?.state === 'unchecked'
        const word = domainState(dm)
        return (
          <Row
            key={dm.id}
            title={
              dm.hostname.startsWith('*.') ? (
                <Host>{dm.hostname}</Host>
              ) : (
                <a href={domainHref(dm)} target="_blank" rel="noreferrer noopener" className="hover:underline">
                  <Host>{openHost(dm)}</Host>
                  <ArrowUpRight aria-hidden className="ml-1 inline size-4 align-[-3px] text-fg-subtle" />
                </a>
              )
            }
            value={
              live ? undefined : (
                <Link to="." search={(prev) => ({ ...prev, tab: 'settings', section: 'networking', target: dm.hostname })} className={cn('hover:underline', word.tone === 'danger' ? 'text-danger' : 'text-warning')}>
                  {word.label}
                </Link>
              )
            }
          >
            <Copy value={domainCopy(dm)} />
          </Row>
        )
      })}
      <ShowMore left={all ? 0 : ordered.length - 3} onPress={() => setAll(true)} />
      <SignIn ctx={ctx} />
      {(proxies.data ?? []).map((p) => (
        <Row
          key={p.id}
          title={<Host>{`${p.domain}:${p.publicPort}`}</Host>}
          value={
            <span className="inline-flex items-center gap-1.5">
              <ArrowRight className="size-3.5 text-fg-subtle" aria-label="to port" />
              {p.applicationPort}
            </span>
          }
        >
          <Copy value={`${p.domain}:${p.publicPort}`} />
        </Row>
      ))}
      {!open && (
        <Row whole title={<Host>{privateHost}</Host>} value="Private">
          {service.kind === 'app' && mayDeploy && (
            <Button size="sm" loading={generate.isPending} onClick={() => generate.mutate()}>
              Generate Domain
            </Button>
          )}
          <Copy value={privateHost} />
        </Row>
      )}
    </Group>
  )
}

/** Who to sign in as the first time, where the template made an account: nobody else would say. */
function SignIn({ ctx }: { ctx: ServiceContext }) {
  const { service, domains, signIn } = ctx.node
  const mayRead = useCanDeploy(ctx.projectId)
  const variables = useVariables(service.id, ctx.environment.id, !!signIn && mayRead)
  if (!signIn || !mayRead) return null
  const { resolved, sealed } = variables.data ?? {}
  const password = resolved?.[signIn.passwordVariable]
  // One that is sealed is shown to nobody, and one that was taken away since leads nowhere.
  if (sealed?.includes(signIn.passwordVariable) || (resolved && !password)) return null
  const user = signIn.userVariable ? resolved?.[signIn.userVariable] : signIn.user
  const at = orderDomains(domains).find((d) => !d.hostname.startsWith('*.'))
  return (
    <Row
      title={
        signIn.path && at ? (
          <a href={domainHref(at) + signIn.path} target="_blank" rel="noreferrer noopener" className="hover:underline">
            First sign-in at {signIn.path}
          </a>
        ) : (
          'First sign-in'
        )
      }
      value={password && [user, '••••••••'].filter(Boolean).join('  ')}
    >
      {password && <Copy value={password} label="Copy Password" />}
    </Row>
  )
}

const Copy = ({ value, label = `Copy ${value}` }: { value: string; label?: string }) => (
  <span className="-mr-2">
    <CopyButton value={value} label={label} />
  </span>
)

// ---- how much it uses -------------------------------------------------------------------------

const DAY = 24 * 3_600_000

/** Requests, CPU and memory: how much now, and the line of the last day, all three over the same hours. */
function Usage({ ctx }: { ctx: ServiceContext }) {
  const { service, config, domains, cpuPercent, memoryMB } = ctx.node
  const envId = ctx.environment.id
  const hasHTTP = service.kind !== 'database' && domains.length > 0
  const to = useNow(60_000)
  const window = { from: to - DAY, to }
  const metrics = useQuery({
    queryKey: keys.serviceMetrics(service.id, envId, '24h'),
    queryFn: () => api.serviceMetrics(service.id, envId, '24h'),
    refetchInterval: 60_000,
  })
  const http = useQuery({
    queryKey: keys.httpMetrics(service.id, envId, '24h'),
    queryFn: () => api.httpMetrics(service.id, envId, '24h'),
    refetchInterval: 30_000,
    enabled: hasHTTP,
  })
  const noHTTP = useFailure(http)
  const pts = metrics.data?.points ?? []
  const rate = requestRate(http.data?.points ?? [])
  const { memoryMB: limitMB, cpus } = config.deploy.resources
  return (
    <section aria-label="Usage over the last day" className={cn('grid grid-cols-2 gap-3', hasHTTP && 'max-sm:*:first:col-span-2 sm:grid-cols-3')}>
      {hasHTTP && (
        <Tile>
          <Trend
            {...window}
            label="Requests"
            value={rate.length > 0 ? perMinute(rate[rate.length - 1].value) : http.isPending && !noHTTP ? undefined : null}
            error={noHTTP ? errorMessage(noHTTP) : undefined}
            times={rate.map((r) => r.ts)}
            values={rate.map((r) => r.value)}
            format={perMinute}
          />
        </Tile>
      )}
      <Tile>
        <Trend {...window} label="CPU" value={percent(cpuPercent)} times={pts.map((p) => p.ts)} values={pts.map((p) => p.cpuPercent)} limit={cpus ? cpus * 100 : undefined} format={percent} />
      </Tile>
      <Tile>
        <Trend
          {...window}
          label="Memory"
          value={megabytes(memoryMB)}
          times={pts.map((p) => p.ts)}
          values={pts.map((p) => p.memoryBytes / 2 ** 20)}
          limit={limitMB || undefined}
          format={(v) => megabytes(v)}
        />
      </Tile>
    </section>
  )
}

const Tile = ({ children }: { children: ReactNode }) => <div className="pane overflow-hidden px-5 pt-4 [&_svg]:-mx-5 [&_svg]:w-[calc(100%+2.5rem)]">{children}</div>

// ---- replicas ---------------------------------------------------------------------------------

/** Only the replicas that are not well, while the others keep it online. */
function Replicas({ ctx }: { ctx: ServiceContext }) {
  const nodes = useNodes(30_000)
  const { deployment, config, state } = ctx.node
  const replicas = replicasWithNodes(deployment, ctx.node.replicas ?? [], nodes.data)
  // A serverless function's instances come and go with its requests: Requests says what runs.
  if ((config.source.type === 'code' && config.deploy.scale) || !serves(state) || replicas.length < 2) return null
  const unwell = replicas.map((r, i) => ({ ...r, n: (r.index >= 0 ? r.index : i) + 1 })).filter((r) => r.oomKilled || !['healthy', 'idle'].includes(r.state))
  if (unwell.length === 0) return null
  return (
    <Group>
      {unwell.map((r) => (
        <Row
          key={r.name}
          lead={<Dot tone={r.state === 'starting' ? 'warning' : 'danger'} />}
          title={`Replica ${r.n}${r.node ? ` on ${r.node}` : ''}`}
          note={[r.oomKilled ? 'Out of memory' : r.state, r.detail].filter(Boolean).join(': ')}
          value={r.state === 'starting' ? undefined : bytes(r.memoryBytes)}
        />
      ))}
    </Group>
  )
}
