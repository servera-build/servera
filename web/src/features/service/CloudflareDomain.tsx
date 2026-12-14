import { useMutation } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ArrowRight, Cloud, Undo2 } from 'lucide-react'
import { useState } from 'react'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { api, errorMessage } from '@/lib/api'
import { cn } from '@/lib/cn'
import { relativeTime } from '@/lib/format'
import type { CloudflarePlan, CloudflareRecord, Domain } from '@/lib/types'

/** One record the way Cloudflare's own list shows it: type, target, proxy state. */
function RecordLine({ r, muted }: { r: CloudflareRecord; muted?: boolean }) {
  return (
    <span className={cn('flex min-w-0 items-center gap-2', muted && 'text-fg-muted line-through decoration-fg-subtle/60')}>
      <span className="w-12 shrink-0 font-mono text-micro text-fg-subtle">{r.type}</span>
      <span className="min-w-0 truncate font-mono text-caption" title={r.content}>
        {r.content}
      </span>
      <span
        className={cn(
          'shrink-0 rounded-xs px-1.5 py-px text-micro font-medium',
          r.proxied ? 'bg-[#f38020]/15 text-[#f38020]' : 'bg-surface-3 text-fg-muted',
        )}
      >
        {r.proxied ? 'Proxied' : 'DNS only'}
      </span>
    </span>
  )
}

const actionWords = { update: 'Change', create: 'Add', delete: 'Remove', keep: 'Keep' } as const

function PlanView({ plan }: { plan: CloudflarePlan }) {
  return (
    <ul className="overflow-hidden rounded-control text-caption shadow-[inset_0_0_0_1px_var(--border)]">
      {plan.changes.map((ch, i) => (
        <li key={i} className="grid grid-cols-[64px_minmax(0,1fr)] items-center gap-3 border-t border-border px-3 py-2 first:border-t-0">
          <span className={cn('text-caption font-medium', ch.action === 'delete' ? 'text-warning' : ch.action === 'keep' ? 'text-fg-subtle' : 'text-fg')}>
            {actionWords[ch.action]}
          </span>
          <span className="flex min-w-0 flex-col gap-1">
            {ch.before && <RecordLine r={ch.before} muted={ch.action !== 'keep'} />}
            {ch.after && (
              <span className="flex min-w-0 items-center gap-1.5">
                {ch.before && <ArrowRight className="size-3 shrink-0 text-fg-subtle" />}
                <RecordLine r={ch.after} />
              </span>
            )}
          </span>
        </li>
      ))}
    </ul>
  )
}

/**
 * Setting a custom domain up through Cloudflare (ADR 0023): the change is shown record by record
 * and applied only when confirmed; afterwards the proxy can be turned on and the old records put
 * back. Owners only, like the token itself.
 */
export function CloudflareDomain({ d, live, onDomain }: { d: Domain; live: boolean; onDomain: (d: Domain) => void }) {
  const [plan, setPlan] = useState<CloudflarePlan | null>(null)
  const [confirmBack, setConfirmBack] = useState(false)
  const review = useMutation({ mutationFn: () => api.domainCloudflarePlan(d.id), meta: { silent: true }, onSuccess: setPlan })
  const apply = useMutation({
    mutationFn: (hash: string) => api.applyDomainCloudflare(d.id, hash),
    meta: { silent: true },
    onSuccess: (fresh) => {
      setPlan(null)
      onDomain(fresh)
    },
  })
  const back = useMutation({
    mutationFn: () => api.revertDomainCloudflare(d.id),
    meta: { silent: true },
    onSuccess: (fresh) => {
      setConfirmBack(false)
      onDomain(fresh)
    },
  })
  const proxy = useMutation({
    mutationFn: (on: boolean) => api.proxyDomainCloudflare(d.id, on),
    meta: { silent: true },
    onSuccess: onDomain,
  })
  const error = review.error ?? apply.error ?? proxy.error

  const cf = d.cloudflare
  if (cf) {
    const proxied = cf.created?.some((r) => r.proxied)
    const previous = cf.previous ?? []
    return (
      <div className="flex flex-col gap-2.5 rounded-control bg-surface-2/60 p-3 shadow-[inset_0_0_0_1px_var(--border)]">
        <div className="flex items-start gap-2.5">
          <Cloud className="mt-px size-4 shrink-0 text-[#f38020]" />
          <p className="min-w-0 flex-1 text-caption">
            Set up through Cloudflare {relativeTime(cf.appliedAt)}
            {proxied ? ', proxied.' : ', DNS only.'}
            {!proxied && live && (
              <span className="mt-1 block text-caption text-fg-muted">
                The proxy needs the zone&apos;s SSL/TLS mode set to <span className="font-medium text-fg">Full (strict)</span>{' '}
                in Cloudflare; Servera checks the domain through it afterwards.
              </span>
            )}
          </p>
        </div>
        <div className="flex justify-end gap-2">
          {proxied ? (
            <Button size="sm" loading={proxy.isPending} onClick={() => proxy.mutate(false)}>
              Turn Off Proxy
            </Button>
          ) : (
            <Button
              size="sm"
              disabled={!live}
              loading={proxy.isPending}
              title={live ? undefined : 'Available once the domain is Live'}
              onClick={() => proxy.mutate(true)}
            >
              Turn On Proxy
            </Button>
          )}
          {previous.length > 0 && (
            <Button size="sm" icon={<Undo2 className="size-3.5" />} onClick={() => setConfirmBack(true)}>
              Move Back
            </Button>
          )}
        </div>
        {error && <p className="text-caption text-danger">{errorMessage(error)}</p>}
        <ConfirmDialog
          open={confirmBack}
          onOpenChange={setConfirmBack}
          title={`Move ${d.hostname} back?`}
          description="Servera removes the records it created and puts back the ones it replaced. The domain is served from wherever it was before."
          confirmLabel="Move Back"
          loading={back.isPending}
          onConfirm={() => back.mutate()}
        >
          <ul className="flex flex-col gap-1.5 rounded-control p-3 shadow-[inset_0_0_0_1px_var(--border)]">
            {previous.map((r) => (
              <li key={(r.id ?? '') + r.content}>
                <RecordLine r={r} />
              </li>
            ))}
          </ul>
          {back.error && <p className="mt-2 text-caption text-danger">{errorMessage(back.error)}</p>}
        </ConfirmDialog>
      </div>
    )
  }

  if (!plan) {
    return (
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-control bg-surface-2/60 p-3 shadow-[inset_0_0_0_1px_var(--border)]">
        <Cloud className="size-4 shrink-0 text-[#f38020]" />
        <p className="min-w-[12rem] flex-1 text-caption">
          <span className="font-medium">{d.cloudflareZone}</span> is on Cloudflare. Servera can set the record up for you.
          {error && <span className="mt-1 block text-danger">{errorMessage(error)}</span>}
        </p>
        <Button size="sm" variant="primary" loading={review.isPending} onClick={() => review.mutate()}>
          Set Up with Cloudflare
        </Button>
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-3 rounded-control bg-surface-2/60 p-3 shadow-[inset_0_0_0_1px_var(--border)] animate-expand">
      <p className="text-caption font-medium">
        {plan.done ? 'The records in Cloudflare already point here.' : `In ${plan.zone}, Servera will:`}
      </p>
      <PlanView plan={plan} />
      {!plan.done && (
        <p className="text-caption text-fg-muted">
          New records are DNS only until the certificate is issued. Other records of this name (TXT, MX…) stay as they are, and
          Move Back puts the old ones back.
        </p>
      )}
      {apply.error && <p className="text-caption text-danger">{errorMessage(apply.error)}</p>}
      <div className="flex justify-end gap-2">
        <Button size="sm" onClick={() => setPlan(null)}>
          {plan.done ? 'Close' : 'Cancel'}
        </Button>
        {!plan.done && (
          <Button size="sm" variant="primary" loading={apply.isPending} onClick={() => apply.mutate(plan.hash)}>
            Apply Change
          </Button>
        )}
      </div>
    </div>
  )
}

/** For owners without a token: where to connect Cloudflare. */
/** Offered on a custom domain when no Cloudflare token is configured. When the domain's
 * nameservers are Cloudflare's, it says so instead of asking. */
export function ConnectCloudflareHint({ onCloudflare = false }: { onCloudflare?: boolean }) {
  return (
    <p className="text-caption text-fg-muted">
      {onCloudflare ? 'Its DNS is on Cloudflare. ' : 'Is this domain on Cloudflare? '}
      <Link to="/settings" hash="cloudflare" className="font-medium text-fg underline underline-offset-2">
        Connect Cloudflare
      </Link>{' '}
      and Servera sets the record up for you.
    </p>
  )
}
