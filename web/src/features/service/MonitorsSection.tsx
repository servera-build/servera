import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { BellRing, Plus, Trash2 } from 'lucide-react'
import { useState } from 'react'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { ErrorState } from '@/components/ui/EmptyState'
import { IconButton } from '@/components/ui/IconButton'
import { Field, Input, Select, Switch } from '@/components/ui/Input'
import { Skeleton } from '@/components/ui/Skeleton'
import { api, errorMessage } from '@/lib/api'
import type { ServicePanelContext } from './ServicePanel'
import { Setting } from './settings/primitives'

const UNITS: Record<string, string> = {
  cpu_percent: '% CPU',
  memory_mb: 'MB',
  memory_percent: '% of memory',
  restarts: 'restarts',
  http_error_rate: '% 5xx',
  http_p95_ms: 'ms p95',
  http_requests: 'req/min',
}

/** Threshold alerts for a service, delivered through the project's webhooks. */
export function MonitorsSection({ ctx }: { ctx: ServicePanelContext }) {
  const { service } = ctx.node
  const envId = ctx.environment.id
  const qc = useQueryClient()
  const key = ['service', service.id, envId, 'monitors']
  const monitors = useQuery({ queryKey: key, queryFn: () => api.monitors(service.id, envId), refetchInterval: 60_000 })
  const [adding, setAdding] = useState(false)
  const [metric, setMetric] = useState('cpu_percent')
  const [comparison, setComparison] = useState<'above' | 'below'>('above')
  const [threshold, setThreshold] = useState('')
  const [minutes, setMinutes] = useState('5')
  const refresh = () => void qc.invalidateQueries({ queryKey: key })
  const create = useMutation({
    mutationFn: () =>
      api.createMonitor(service.id, envId, { metric, comparison, threshold: Number(threshold), durationMinutes: Number(minutes) || 5 }),
    onSuccess: () => {
      setAdding(false)
      setThreshold('')
      refresh()
    },
  })
  const toggle = useMutation({ mutationFn: ({ id, enabled }: { id: string; enabled: boolean }) => api.updateMonitor(id, { enabled }), onSuccess: refresh })
  const del = useMutation({ mutationFn: api.deleteMonitor, onSuccess: refresh })

  return (
    <Setting
      title="Monitors"
      description="Notify the project's webhooks when a metric crosses a threshold."
      keywords="alert threshold cpu memory error rate notify webhook"
    >
      {monitors.isPending ? (
        <Skeleton className="h-11 w-full" />
      ) : monitors.isError ? (
        <ErrorState message={errorMessage(monitors.error)} />
      ) : (
        <>
          {monitors.data.monitors.length > 0 && (
            <ul className="divide-y divide-border overflow-hidden rounded-card bg-surface-2/60">
              {monitors.data.monitors.map((m) => (
                <li key={m.id} className="flex items-center gap-2 py-2.5 pr-2 pl-4 text-body">
                  <BellRing className="size-3.5 shrink-0 text-fg-muted" aria-hidden />
                  <span className="truncate">
                    {UNITS[m.metric] ?? m.metric} {m.comparison === 'below' ? '<' : '>'} {m.threshold}
                    <span className="text-fg-subtle"> for {m.durationMinutes}m</span>
                  </span>
                  <Badge tone={m.state === 'alerting' ? 'danger' : 'success'}>{m.state}</Badge>
                  {m.lastValue !== null && <span className="text-xs text-fg-subtle tabular-nums">now {m.lastValue.toFixed(1)}</span>}
                  <span className="ml-auto flex items-center gap-1">
                    <Switch checked={m.enabled} onChange={(v) => toggle.mutate({ id: m.id, enabled: v })} label="Enabled" />
                    <IconButton size="sm" label="Delete monitor" onClick={() => del.mutate(m.id)}>
                      <Trash2 className="size-3.5" />
                    </IconButton>
                  </span>
                </li>
              ))}
            </ul>
          )}
          {adding ? (
            <form
              className="grid grid-cols-[1.4fr_0.8fr_0.8fr_0.8fr] items-end gap-2 rounded-card bg-surface-2/60 p-4"
              onSubmit={(e) => {
                e.preventDefault()
                create.mutate()
              }}
            >
              <Field label="Metric" htmlFor="mon-metric">
                <Select id="mon-metric" value={metric} onChange={(e) => setMetric(e.target.value)}>
                  {Object.entries(monitors.data.metrics).map(([k, desc]) => (
                    <option key={k} value={k} title={desc}>
                      {k}
                    </option>
                  ))}
                </Select>
              </Field>
              <Field label="When" htmlFor="mon-cmp">
                <Select id="mon-cmp" value={comparison} onChange={(e) => setComparison(e.target.value === 'below' ? 'below' : 'above')}>
                  <option value="above">above</option>
                  <option value="below">below</option>
                </Select>
              </Field>
              <Field label={UNITS[metric] ?? 'Threshold'} htmlFor="mon-th">
                <Input id="mon-th" type="number" step="any" required value={threshold} onChange={(e) => setThreshold(e.target.value)} />
              </Field>
              <Field label="For (min)" htmlFor="mon-min">
                <Input id="mon-min" type="number" min={1} max={1440} value={minutes} onChange={(e) => setMinutes(e.target.value)} />
              </Field>
              <p className="col-span-4 text-xs text-fg-subtle">{monitors.data.metrics[metric]}</p>
              {create.error && (
                <div className="col-span-4">
                  <ErrorState message={errorMessage(create.error)} />
                </div>
              )}
              <div className="col-span-4 flex justify-end gap-2">
                <Button size="sm" variant="ghost" onClick={() => setAdding(false)}>
                  Cancel
                </Button>
                <Button size="sm" type="submit" variant="primary" loading={create.isPending} disabled={threshold === ''}>
                  Add Monitor
                </Button>
              </div>
            </form>
          ) : (
            <div>
              <Button size="sm" variant="outline" icon={<Plus className="size-3.5" />} onClick={() => setAdding(true)}>
                Monitor
              </Button>
            </div>
          )}
        </>
      )}
    </Setting>
  )
}
