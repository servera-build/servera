import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { toast } from 'sonner'
import { Unread } from '@/components/Unread'
import { Dot, Row } from '@/components/Pane'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { Skeleton } from '@/components/ui/Skeleton'
import { api, errorMessage } from '@/lib/api'
import { bytes } from '@/lib/format'
import { keys, useIsAdmin, useNodes } from '@/lib/queries'
import { deploymentNodeNames } from '@/lib/replicas'
import { moveProgress } from '@/lib/status'
import type { ClusterNode, NodeSummary } from '@/lib/types'
import { useFailure } from '@/lib/useFailure'
import { whyItStays } from '@/lib/volumes'
import { useIsProjectAdmin } from '@/lib/workspace'
import { ChoiceRow, SettingRow, type Option } from './fields'
import { useSettings } from './useSettings'

type Server = NodeSummary | ClusterNode

/** What to know of a server before something is moved to it. */
function about(n: Server, admin: boolean): Pick<Option<string>, 'hint' | 'disabled'> {
  if (!n.online) return { hint: 'Offline', disabled: true }
  if (!n.schedulable && !admin) return { hint: 'Takes no new services', disabled: true }
  const { memoryBytes = 0, memoryUsed = 0 } = ('capacity' in n && n.capacity) || {}
  const free = memoryBytes > 0 && `${bytes(memoryBytes - memoryUsed)} of ${bytes(memoryBytes)} free`
  return { hint: [!n.public && 'Behind a router', !n.schedulable && (n.buildServer ? 'Build server' : 'Takes no new services'), free].filter(Boolean).join(' · ') || undefined }
}

/** The server it runs on. Another one is a move, which asks first and shows here how far it is (ADR 0090). */
export function ServerRow() {
  const { ctx } = useSettings()
  const { service, deployment, next, volumes } = ctx.node
  const env = ctx.environment.id
  const qc = useQueryClient()
  const admin = useIsAdmin()
  const may = useIsProjectAdmin(ctx.projectId)
  const nodes = useNodes(10_000)
  const failure = useFailure(nodes)
  const [to, setTo] = useState<Server>()
  const [asking, setAsking] = useState(false)
  const latest = next ?? deployment
  const move = useMutation({
    mutationFn: (n: Server) => api.moveService(service.id, env, n.id),
    // What refuses it, a takeover or a port on the internet, is said under the setting.
    meta: { silent: true },
    onSuccess: (_, n) => {
      // Nothing is deployed that could show where it went.
      if (!latest) toast.success(`${service.name} will run on ${n.name}`)
      void qc.invalidateQueries({ queryKey: keys.canvas(ctx.projectId, env) })
      void qc.invalidateQueries({ queryKey: keys.serviceScoped(service.id, env) })
      void qc.invalidateQueries({ queryKey: keys.nodes })
    },
    onSettled: () => setAsking(false),
  })
  const row = { id: 'server', title: 'Server' }
  // Nothing to light yet for an address that leads here: this row is not the one that follows.
  if (failure) return <Unread title={row.title} error={failure} onRetry={nodes.refetch} />
  if (!nodes.data) return <Row title={row.title} value={<Skeleton className="h-3 w-24 animate-appear" />} />
  const names = deploymentNodeNames(latest, nodes.data).join(', ')
  if (latest?.status === 'moving') {
    // Most steps name the server themselves.
    const said = !!names && !!latest.statusDetail?.includes(names)
    return <SettingRow {...row} value={said ? 'Moving' : `Moving to ${names || 'another server'}`} note={<Progress detail={latest.statusDetail} />} />
  }

  const before = next && next.nodeId !== deployment?.nodeId ? deploymentNodeNames(deployment, nodes.data).join(', ') : ''
  const problem = move.error ? errorMessage(move.error) : undefined
  const others = nodes.data.filter((n) => n.id !== latest?.nodeId && !about(n, admin).disabled)
  const stays = whyItStays(ctx.allServices, ctx.node)
  const note = before ? `It runs on ${before} until the new deployment is live` : may && others.length > 0 && stays
  // With more than one volume it stays where it is, and so it does with a shared one.
  const candidates = stays || volumes.length > 1 ? [] : others
  if (!may || candidates.length === 0) {
    return (
      <SettingRow
        {...row}
        note={note}
        problem={problem}
        value={names || 'Chosen when it is deployed'}
        to={admin && latest?.nodeId ? { to: '/servers/$serverId', params: { serverId: latest.nodeId } } : undefined}
      />
    )
  }
  return (
    <>
      <ChoiceRow
        {...row}
        note={note}
        problem={problem}
        value={latest?.nodeId ?? ''}
        shown={names}
        placeholder="Chosen when it is deployed"
        options={nodes.data.map((n) => ({ value: n.id, label: n.name, icon: <Dot tone={n.online ? 'success' : 'neutral'} className="is-now" />, ...about(n, admin) }))}
        onPick={(id) => {
          setTo(nodes.data.find((n) => n.id === id))
          setAsking(true)
          move.reset()
        }}
      />
      <ConfirmDialog
        open={asking}
        onOpenChange={(o) => !move.isPending && setAsking(o)}
        title={latest ? `Move ${service.name} to ${to?.name}?` : `Run ${service.name} on ${to?.name}?`}
        description={
          to &&
          [
            volumes.some((v) => v.nodeId)
              ? `It stops while its volume is copied${service.kind === 'database' ? ', after a backup,' : ''} and checked, then starts on ${to.name}. The old copy stays on ${names || 'the server it was on'}.`
              : latest
                ? 'It is deployed again there, and runs here until that is live.'
                : 'It starts there when it is deployed.',
            !to.public && `${to.name} is behind a router: while it is off, ${service.name} is down, and it does not move by itself.`,
          ]
            .filter(Boolean)
            .join(' ')
        }
        confirmLabel={latest ? 'Move' : 'Choose'}
        loading={move.isPending}
        onConfirm={() => to && move.mutate(to)}
      />
    </>
  )
}

/** The step a move is at, and how much of the volume is copied. */
function Progress({ detail }: { detail?: string }) {
  const share = moveProgress(detail)
  return (
    <>
      {detail}
      {share !== null && (
        <span role="progressbar" aria-label="Copied" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(share * 100)} className="mt-2 block h-1 overflow-hidden rounded-full bg-surface-3">
          <span className="block h-full rounded-full bg-fg transition-[width] duration-travel" style={{ width: `${share * 100}%` }} />
        </span>
      )}
    </>
  )
}
