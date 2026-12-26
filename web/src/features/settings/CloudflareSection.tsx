import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ChevronRight } from 'lucide-react'
import { useState } from 'react'
import { Row, ShowMore } from '@/components/Pane'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { DialogStep } from '@/components/ui/DialogStep'
import { ErrorState } from '@/components/ui/EmptyState'
import { Form } from '@/components/ui/Form'
import { Field, Input } from '@/components/ui/Input'
import { Ext } from '@/components/ui/Steps'
import { api, errorMessage } from '@/lib/api'
import { cloudflareQuery, keys, meQuery } from '@/lib/queries'
import type { CloudflareStatus, CloudflareZoneDomain } from '@/lib/types'
import { publishToken } from './domains/publish'
import { NameLine } from './NameLine'

/** Every service's domain list (keys.domains): the zones decide which domains Servera offers to set up. */
const isDomainsQuery = (q: { queryKey: readonly unknown[] }) => q.queryKey[0] === 'service' && q.queryKey[3] === 'domains'

/**
 * Cloudflare as one line of Settings → Domains (ADR 0023): with an API token, Servera sets up the
 * DNS of services' own domains there. The dialog connects it, or lists what it is used for.
 */
export function CloudflareRow() {
  const status = useQuery(cloudflareQuery)
  const [dialog, setDialog] = useState({ open: false, n: 0 })
  const st = status.data
  const value = !st ? undefined : !st.connected ? 'Not connected' : st.zones.length === 0 ? 'Connected' : st.zones.length === 1 ? st.zones[0] : `${st.zones[0]} and ${st.zones.length - 1} more`
  const error = status.error ? errorMessage(status.error) : st?.error
  return (
    <>
      <Row
        title={<NameLine name="Cloudflare" value={value && !error && <span className="animate-fade-in">{value}</span>} />}
        note={error}
        tone="danger"
        onPress={() => (st ? setDialog((x) => ({ open: true, n: x.n + 1 })) : void status.refetch())}
      />
      {st && <CloudflareDialog key={dialog.n} st={st} open={dialog.open} onOpenChange={(open) => setDialog((x) => ({ ...x, open }))} />}
    </>
  )
}

function CloudflareDialog({ st, open, onOpenChange }: { st: CloudflareStatus; open: boolean; onOpenChange: (open: boolean) => void }) {
  const qc = useQueryClient()
  const [step, setStep] = useState<'connect' | 'zones'>(st.connected ? 'zones' : 'connect')
  const [asking, setAsking] = useState(false)
  const disconnect = useMutation({
    mutationFn: api.disconnectCloudflare,
    onSuccess: () => {
      setAsking(false)
      onOpenChange(false)
      void qc.invalidateQueries({ queryKey: keys.cloudflare })
      void qc.invalidateQueries({ predicate: isDomainsQuery })
    },
  })
  const head =
    step === 'zones'
      ? { title: 'Cloudflare', description: st.error }
      : { title: st.connected ? 'Replace Token' : 'Connect Cloudflare', description: st.connected ? undefined : 'Servera then sets up the DNS of your services’ domains there, each after you confirm it.' }
  return (
    <>
      <DialogRoot open={open && !asking} onOpenChange={onOpenChange}>
        <DialogContent size={step === 'zones' ? 'lg' : 'md'} title={head.title} description={head.description}>
          <DialogStep step={step}>
            {step === 'zones' ? (
              <>
                <Zones st={st} />
                <DialogFooter
                  aside={
                    <Button variant="destructive" onClick={() => setAsking(true)}>
                      Disconnect…
                    </Button>
                  }
                >
                  <Button variant={st.error ? 'primary' : 'secondary'} onClick={() => setStep('connect')}>
                    Replace Token…
                  </Button>
                </DialogFooter>
              </>
            ) : (
              <TokenForm replacing={st.connected} onCancel={() => (st.connected ? setStep('zones') : onOpenChange(false))} onSaved={() => setStep('zones')} />
            )}
          </DialogStep>
        </DialogContent>
      </DialogRoot>
      <ConfirmDialog
        open={asking}
        onOpenChange={setAsking}
        title="Disconnect Cloudflare?"
        description="Servera forgets the token. The records it set up stay in Cloudflare and keep working; moving a domain back needs the token again."
        confirmLabel="Disconnect"
        danger
        loading={disconnect.isPending}
        onConfirm={() => disconnect.mutate()}
      />
    </>
  )
}

const FIRST = 6

/** The domains of services that are on Cloudflare, each leading to its service, and the zones still free. */
function Zones({ st }: { st: CloudflareStatus }) {
  const publishes = usePublishes()
  const [all, setAll] = useState(false)
  // One that does not arrive here comes first.
  const domains = [...(st.domains ?? [])].sort((a, b) => Number(isLive(a)) - Number(isLive(b)))
  const shown = all || domains.length <= FIRST + 1 ? domains : domains.slice(0, FIRST)
  const free = st.zones.filter((z) => !domains.some((d) => d.zone === z))
  return (
    <div className="flex flex-col gap-5">
      {domains.length > 0 && (
        <ul className="-mx-3 flex flex-col">
          {shown.map((d) => (
            <li key={`${d.hostname}-${d.environmentId}`}>
              <Domain d={d} />
            </li>
          ))}
          {shown.length < domains.length && (
            <li>
              <ShowMore left={domains.length - shown.length} onPress={() => setAll(true)} />
            </li>
          )}
        </ul>
      )}
      {free.length > 0 && (
        <p className="text-body text-fg-muted">
          {domains.length > 0 ? 'Also ready for services: ' : 'Ready for services: '}
          <span className="text-fg">{free.slice(0, 12).join(', ')}</span>
          {free.length > 12 && ` and ${free.length - 12} more`}
        </p>
      )}
      {st.zones.length === 0 && !st.error && (
        <p className="text-body text-fg-muted">{publishes ? 'It reaches no domains, and the free name needs none.' : 'The token reaches no domains. Add them to it in Cloudflare, or replace it.'}</p>
      )}
    </div>
  )
}

const isLive = (d: CloudflareZoneDomain) => d.dnsState === 'live' || d.dnsState === 'ready'

function Domain({ d }: { d: CloudflareZoneDomain }) {
  const place = `${d.projectName} / ${d.serviceName}${d.environmentName !== 'production' ? ` · ${d.environmentName}` : ''}`
  const state = isLive(d)
    ? null
    : d.setUpByServera && d.dnsState !== 'proxied'
      ? 'Set up by Servera, waiting for DNS'
      : ({ elsewhere: 'Points elsewhere', proxied: 'Not seen through Cloudflare', missing: 'No DNS record yet', error: 'Could not be checked' }[d.dnsState as string] ?? 'Not checked yet')
  return (
    <Link
      to="/projects/$projectId"
      params={{ projectId: d.projectId }}
      search={{ env: d.environmentId, service: d.serviceId, tab: 'settings' }}
      className="flex min-h-[52px] items-center gap-4 rounded-control px-3 py-2.5 transition-colors hover:bg-surface-2"
    >
      <span className="min-w-0 flex-1">
        <span className="block text-body font-medium break-words">{d.hostname}</span>
        <span className="block text-caption break-words text-fg-muted sm:hidden">{place}</span>
        {state && <span className="mt-0.5 block text-caption text-warning">{state}</span>}
      </span>
      <span className="max-w-[45%] shrink-0 text-right text-body break-words text-fg-muted max-sm:hidden">{place}</span>
      <ChevronRight aria-hidden className="size-4 shrink-0 text-fg-subtle" />
    </Link>
  )
}

/** Cloudflare's form for a token with these two permissions chosen. */
const newToken = `https://dash.cloudflare.com/profile/api-tokens?permissionGroupKeys=${encodeURIComponent(
  JSON.stringify([
    { key: 'zone', type: 'read' },
    { key: 'dns', type: 'edit' },
  ]),
)}&accountId=*&zoneId=all&name=Servera`

/** Visitors come, or will come, through the account at Cloudflare: the token has to carry that too. */
function usePublishes() {
  const door = useQuery(meQuery).data?.door
  return door === 'none' || door === 'cloudflare'
}

function TokenForm({ replacing, onCancel, onSaved }: { replacing: boolean; onCancel: () => void; onSaved: () => void }) {
  const qc = useQueryClient()
  const publishes = usePublishes()
  const [token, setToken] = useState('')
  const save = useMutation({
    mutationFn: () => api.saveCloudflare(token.trim()),
    meta: { silent: true }, // shown in the form
    onSuccess: (st) => {
      onSaved()
      qc.setQueryData(keys.cloudflare, st)
      void qc.invalidateQueries({ predicate: isDomainsQuery })
    },
  })
  return (
    <Form
      className="flex flex-col gap-5"
      onSend={() => save.mutate()}
    >
      <Field
        label="API token"
        htmlFor="cf-token"
        wants={!token.trim() && 'Paste the token'}
        hint={
          publishes ? (
            <>
              <Ext href={publishToken}>Create one in Cloudflare</Ext>: what it needs is chosen there.
            </>
          ) : (
            <>
              <Ext href={newToken}>Create one in Cloudflare</Ext> with Zone Read and DNS Edit, for the domains you use here.
            </>
          )
        }
      >
        <Input id="cf-token" type="password" autoComplete="off" spellCheck={false} value={token} aria-invalid={!!save.error} onChange={(e) => setToken(e.target.value)} />
      </Field>
      {save.error && <ErrorState message={errorMessage(save.error)} />}
      <DialogFooter>
        <DialogCancel onClick={onCancel} />
        <Button type="submit" variant="primary" loading={save.isPending}>
          {replacing ? 'Replace' : 'Connect'}
        </Button>
      </DialogFooter>
    </Form>
  )
}
