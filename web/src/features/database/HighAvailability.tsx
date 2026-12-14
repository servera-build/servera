import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ShieldCheck } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { CopyButton } from '@/components/ui/CopyButton'
import { Switch } from '@/components/ui/Input'
import { api, errorMessage } from '@/lib/api'
import { cn } from '@/lib/cn'
import { bytes, relativeTime } from '@/lib/format'
import { useIsAdmin } from '@/lib/queries'
import type { StandbyStatus, TakeoverView } from '@/lib/types'
import { Setting } from '../service/settings/primitives'
import type { ServicePanelContext } from '../service/ServicePanel'

const stateWords: Record<string, { label: string; tone: string }> = {
  copying: { label: 'Copying the database', tone: 'bg-warning' },
  streaming: { label: 'Following', tone: 'bg-success' },
  'catching-up': { label: 'Catching up', tone: 'bg-warning' },
  disconnected: { label: 'Not connected', tone: 'bg-danger' },
  'needs-copy': { label: 'Fell too far behind: needs a new copy', tone: 'bg-danger' },
}

/**
 * High availability for Postgres (ADR 0032): a standby on another server that follows the database,
 * and, when the database's server is lost, one confirmed click that makes the standby the database.
 */
export function HighAvailabilitySetting({ ctx }: { ctx: ServicePanelContext }) {
  const { service } = ctx.node
  const envId = ctx.environment.id
  const qc = useQueryClient()
  const isOwner = useIsAdmin()
  const key = ['service', service.id, envId, 'standby']
  const status = useQuery({ queryKey: key, queryFn: () => api.standby(service.id, envId), refetchInterval: 5000, enabled: !service.standbyOf })
  const refresh = () => void qc.invalidateQueries({ queryKey: key })
  const [removing, setRemoving] = useState(false)
  const [promoting, setPromoting] = useState(false)
  const add = useMutation({
    mutationFn: () => api.addStandby(service.id, envId),
    onSuccess: () => {
      toast.success('Adding a standby: it copies the database, then follows it')
      refresh()
    },
    onError: (e) => toast.error(errorMessage(e)),
  })
  const remove = useMutation({
    mutationFn: () => api.removeStandby(service.id, envId),
    onSuccess: () => {
      setRemoving(false)
      toast.success('Standby removed')
      refresh()
    },
    onError: (e) => toast.error(errorMessage(e)),
  })
  const [turningOff, setTurningOff] = useState(false)
  const takeover = useMutation({
    mutationFn: (automatic: boolean) => api.setTakeover(service.id, envId, automatic),
    onSuccess: (st, automatic) => {
      setTurningOff(false)
      qc.setQueryData(key, st)
      toast.success(
        automatic
          ? 'Automatic takeover is on: it is ready once the standby has caught up'
          : 'Automatic takeover is off: a takeover needs your confirmation again',
      )
    },
    onError: (e) => toast.error(errorMessage(e)),
  })
  const promote = useMutation({
    mutationFn: () => api.promoteStandby(service.id, envId, service.name),
    onSuccess: (r) => {
      setPromoting(false)
      toast.success(r ? `${service.name} runs on ${r.node} now` : 'Takeover completed')
      refresh()
    },
    onError: (e) => toast.error(errorMessage(e)),
  })

  if (service.standbyOf) {
    return (
      <Setting
        title="High availability"
        description="This is a standby: a read-only copy that follows its database on another server. If the database's server is lost, its High availability setting makes this standby the database."
        keywords="standby replica failover"
      />
    )
  }

  const s: StandbyStatus | undefined = status.data
  const has = !!s && s.state !== 'none'
  const words = s ? stateWords[s.state] : undefined

  return (
    <Setting
      title="High availability"
      description={
        s?.takeover?.automatic ? (
          <>
            A standby on another server follows this database. If this server is lost, the standby takes over by itself; while it is in
            sync, no committed write is lost. It doubles the database's memory and disk.
          </>
        ) : (
          <>
            A standby on another server follows this database. If this server is lost, one confirmed click makes the standby the
            database; while it is in sync, no committed write is lost. It doubles the database's memory and disk.
          </>
        )
      }
      keywords="standby replica failover high availability ha"
      action={
        isOwner && s && !has ? (
          <Button size="sm" variant="outline" icon={<ShieldCheck className="size-3.5" />} loading={add.isPending} disabled={!s.canAdd} title={s.reason} onClick={() => add.mutate()}>
            Add Standby
          </Button>
        ) : undefined
      }
    >
      {s && !has && !s.canAdd && s.reason && <p className="text-body text-fg-muted">{s.reason}</p>}
      {s && has && (
        <div className="flex flex-col gap-3">
          {s.primaryLost && (
            <div className="rounded-card bg-danger-soft px-4 py-3 text-body">
              <p className="font-medium text-danger">{s.primaryNode ?? 'The database’s server'} is lost.</p>
              <p className="mt-0.5 text-fg-muted">
                {s.takeover?.automatic && s.takeover.fresh && s.takeover.mode === 'sync'
                  ? `The standby on ${s.node ?? 'another server'} takes over by itself once a majority of the servers agree it is lost.`
                  : `The standby on ${s.node ?? 'another server'} can take over. Do it only if ${s.primaryNode ?? 'that server'} is really off: if it is running cut off, the writes it takes would be lost.`}
              </p>
              {isOwner && (
                <Button size="sm" variant="danger" className="mt-3" onClick={() => setPromoting(true)}>
                  Make the Standby the Database
                </Button>
              )}
            </div>
          )}
          <ul className="divide-y divide-border overflow-hidden rounded-card bg-surface-2/50 text-body">
            <li className="flex items-center gap-3 px-4 py-2.5">
              <span className={cn('size-2 shrink-0 rounded-full', words?.tone ?? 'bg-fg-subtle')} aria-hidden />
              <span className="font-medium">{s.standby?.name ?? 'Standby'}</span>
              <span className="text-fg-muted">{words?.label ?? s.state}</span>
              <span className="ml-auto text-fg-muted">{s.node ? `on ${s.node}` : ''}</span>
            </li>
            {s.state === 'streaming' && (
              <li className="flex items-center gap-3 px-4 py-2.5 text-fg-muted">
                <span className="w-2 shrink-0" />
                <span>
                  {s.sync === 'sync'
                    ? 'In sync: every commit waits for it, so a takeover loses nothing.'
                    : 'Catching up: commits do not wait for it yet.'}
                </span>
                <span className="ml-auto tabular-nums">{s.lagBytes > 0 ? `${bytes(s.lagBytes)} behind` : 'up to date'}</span>
              </li>
            )}
          </ul>
          {s.takeover && (
            <AutomaticTakeover
              t={s.takeover}
              canChange={isOwner}
              pending={takeover.isPending}
              onChange={(on) => (on ? takeover.mutate(true) : setTurningOff(true))}
            />
          )}
          {isOwner && (
            <div>
              <Button size="sm" variant="destructive" onClick={() => setRemoving(true)}>
                Remove Standby
              </Button>
            </div>
          )}
        </div>
      )}
      {s?.takeover?.automatic && !has && (
        <div className="mt-3">
          <AutomaticTakeover
            t={s.takeover}
            canChange={isOwner}
            pending={takeover.isPending}
            onChange={(on) => (on ? takeover.mutate(true) : setTurningOff(true))}
          />
        </div>
      )}
      {s && s.previous.length > 0 && (
        <div className="mt-4 text-body text-fg-muted">
          <p>Data a takeover left behind, kept in case you need something from it. Remove it on its server once you do not.</p>
          <ul className="mt-2 flex flex-col gap-2">
            {s.previous.map((p) => (
              <li key={p.docker} className="rounded-card bg-surface-2/50 px-3 py-2">
                <p>
                  <span className="font-medium text-fg">{p.name}</span> on {p.node || 'an unknown server'}
                </p>
                <div className="mt-1 flex items-center gap-1">
                  <code className="min-w-0 flex-1 truncate font-mono text-caption">docker volume rm {p.docker}</code>
                  <CopyButton value={`docker volume rm ${p.docker}`} label="Copy the command" />
                </div>
              </li>
            ))}
          </ul>
        </div>
      )}
      <ConfirmDialog
        open={removing}
        onOpenChange={setRemoving}
        title="Remove the standby?"
        description="Its copy of the database is deleted, and this database stops keeping write-ahead log for it. You can add a standby again later; it copies the database anew."
        confirmLabel="Remove Standby"
        loading={remove.isPending}
        onConfirm={() => remove.mutate()}
      />
      <ConfirmDialog
        open={turningOff}
        onOpenChange={setTurningOff}
        title="Turn automatic takeover off?"
        description={`If this server is lost, the standby takes over only once you confirm that ${s?.primaryNode ?? 'the server'} is really off.`}
        confirmLabel="Turn Off"
        loading={takeover.isPending}
        onConfirm={() => takeover.mutate(false)}
      />
      <ConfirmDialog
        open={promoting}
        onOpenChange={setPromoting}
        title={`Make the standby ${service.name}?`}
        description={
          <>
            The standby on {s?.node ?? 'the other server'} becomes {service.name}: same name, address and variables, so apps reconnect on
            their own. The data on {s?.primaryNode ?? 'the lost server'} is kept, detached, and the old database never starts there again.
            Only do this if {s?.primaryNode ?? 'that server'} is really off.
          </>
        }
        confirmLabel="Make It the Database"
        confirmText={service.name}
        loading={promote.isPending}
        onConfirm={() => promote.mutate()}
      />
    </Setting>
  )
}

/** Automatic takeover (ADR 0033): a majority of the servers decides, and nothing acknowledged is lost. */
function AutomaticTakeover({
  t,
  canChange,
  pending,
  onChange,
}: {
  t: TakeoverView
  canChange: boolean
  pending: boolean
  onChange: (on: boolean) => void
}) {
  const known = t.automatic && t.fresh
  const ready = known && t.mode === 'sync'
  return (
    <div className="rounded-card bg-surface-2/50 px-4 py-3 text-body">
      <div className="flex items-start gap-3">
        <div className="min-w-0 flex-1">
          <p className="font-medium">Take over automatically</p>
          <p className="mt-0.5 text-fg-muted">
            A majority of the servers decides that this one is lost, and the standby takes over without waiting for anyone. Nothing
            acknowledged is lost: while the database commits without its standby, the standby does not take over.
          </p>
        </div>
        {canChange && (
          <Switch
            checked={t.automatic}
            disabled={pending || (!t.automatic && !t.available)}
            onChange={onChange}
            label="Take over automatically"
          />
        )}
      </div>
      {!t.automatic && !t.available && t.reason && <p className="mt-2 text-fg-muted">{t.reason}</p>}
      {pending && !t.automatic && <p className="mt-2 text-fg-muted">Asking the servers to vote: this takes up to a minute.</p>}
      {t.automatic && (
        <div className="mt-3 flex flex-col gap-2">
          <p className="flex items-start gap-2">
            <span className={cn('mt-[6px] size-2 shrink-0 rounded-full', !known ? 'bg-fg-subtle' : ready ? 'bg-success' : 'bg-warning')} aria-hidden />
            {!known
              ? `Unknown right now: the dashboard cannot reach a majority of the voters${t.readAt ? ` (last answer ${relativeTime(t.readAt)})` : ''}. The servers still decide among themselves.`
              : ready
                ? 'Ready: if this server is lost, the standby takes over within about half a minute.'
                : 'Not ready: the database commits without its standby until it has caught up, and meanwhile no takeover can happen.'}
          </p>
          {!!t.fenced?.length && (
            <p className="text-fg-muted">
              {t.fenced.join(', ')} stopped {t.fenced.length === 1 ? 'its copy' : 'their copies'} of the database after being cut off or
              replaced, and {t.fenced.length === 1 ? 'keeps it' : 'keep them'} stopped.
            </p>
          )}
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-fg-muted">
            <span>Voters</span>
            {t.voters.map((v) => (
              <span key={v.nodeId} className="inline-flex items-center gap-1.5" title={v.reason}>
                <span className={cn('size-1.5 rounded-full', v.voting ? 'bg-success' : v.online ? 'bg-warning' : 'bg-danger')} aria-hidden />
                <span className="text-fg">{v.name}</span>
                {!v.online && <span>offline</span>}
              </span>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}
