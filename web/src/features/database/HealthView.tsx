import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckCircle2, CircleAlert, Info, RefreshCw, TriangleAlert } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/Button'
import { CopyButton } from '@/components/ui/CopyButton'
import { ErrorState } from '@/components/ui/EmptyState'
import { IconButton } from '@/components/ui/IconButton'
import { SkeletonRows } from '@/components/ui/Skeleton'
import { api, errorMessage } from '@/lib/api'
import { cn } from '@/lib/cn'
import { bytes, duration, relativeTime } from '@/lib/format'
import type { DBFinding, EngineHealth, PGHealth, RedisHealth } from '@/lib/types'
import type { BrowserEngine } from './DatabaseTab'
import { compact, count } from './format'

/**
 * Health: what the numbers mean first, in words, each with its fix; then the numbers. A
 * healthy database says so and stays quiet.
 */
export function HealthView({
  serviceId,
  envId,
  engine,
  canEdit,
  onPendingDeploy,
}: {
  serviceId: string
  envId: string
  engine: BrowserEngine
  canEdit: boolean
  onPendingDeploy: () => void
}) {
  const qc = useQueryClient()
  const key = ['service', serviceId, envId, 'db', 'health']
  const health = useQuery({
    queryKey: key,
    queryFn: () => api.dbHealth(serviceId, envId),
    refetchInterval: 30_000,
  })
  const action = useMutation({
    mutationFn: ({ action, table }: { action: string; table?: string }) => api.dbAction(serviceId, envId, action, table),
    meta: { silent: true },
    onSuccess: (r) => {
      if (r.pendingDeploy) {
        onPendingDeploy()
        toast.info(r.message)
      } else toast.success(r.message)
      void qc.invalidateQueries({ queryKey: key })
    },
    onError: (e) => toast.error(errorMessage(e)),
  })

  if (health.isError) return <ErrorState message={errorMessage(health.error)} onRetry={() => void health.refetch()} />
  if (!health.data) return <SkeletonRows rows={8} />
  const h = health.data
  return (
    <div className="flex flex-col gap-7 pb-6">
      <section>
        <div className="mb-2.5 flex items-center px-1">
          <h3 className="text-body font-semibold text-fg-muted">Findings</h3>
          <IconButton size="sm" label="Check again" className="ml-auto" onClick={() => void health.refetch()}>
            <RefreshCw className={cn('size-3.5', health.isFetching && 'animate-spin')} />
          </IconButton>
        </div>
        <Findings items={h.findings ?? []} canEdit={canEdit && engine !== 'redis'} busy={action.isPending ? action.variables?.action : undefined} onAction={(a) => action.mutate({ action: a })} />
      </section>
      {'cache' in h && (
        <PgDetails h={h} canEdit={canEdit} onVacuum={(t) => action.mutate({ action: 'vacuum', table: t })} />
      )}
      {'info' in h && <RedisDetails h={h} />}
      {'engine' in h && <EngineDetails h={h} />}
    </div>
  )
}

const LEVEL: Record<DBFinding['level'], { icon: ReactNode; tone: string }> = {
  critical: { icon: <CircleAlert className="size-4" />, tone: 'text-danger' },
  warning: { icon: <TriangleAlert className="size-4" />, tone: 'text-warning' },
  info: { icon: <Info className="size-4" />, tone: 'text-fg-muted' },
  good: { icon: <CheckCircle2 className="size-4" />, tone: 'text-success' },
}

function actionLabel(a: string): string {
  if (a === 'vacuum') return 'Vacuum'
  if (a === 'enable-statements') return 'Turn On'
  if (a.startsWith('cancel:')) return 'Cancel Query'
  return a
}

function Findings({ items, canEdit, busy, onAction }: { items: DBFinding[]; canEdit: boolean; busy?: string; onAction: (a: string) => void }) {
  if (items.length === 0) {
    return (
      <p className="flex items-center gap-2.5 rounded-panel bg-surface-2/50 px-4 py-3.5 text-body">
        <CheckCircle2 className="size-4 text-success" /> Nothing needs attention.
      </p>
    )
  }
  return (
    <ul className="divide-y divide-border overflow-hidden rounded-panel bg-surface-2/50">
      {items.map((f) => (
        <li key={f.title} className="flex items-start gap-3 px-4 py-3.5">
          <span className={cn('mt-0.5 shrink-0', LEVEL[f.level].tone)} aria-label={f.level}>
            {LEVEL[f.level].icon}
          </span>
          <div className="min-w-0 flex-1">
            <p className="text-body font-medium">{f.title}</p>
            {f.detail && <p className="mt-0.5 line-clamp-3 text-caption leading-snug break-words text-fg-muted">{f.detail}</p>}
          </div>
          {f.action && canEdit && (
            <Button size="sm" variant="outline" loading={busy === f.action} onClick={() => onAction(f.action!)}>
              {actionLabel(f.action)}
            </Button>
          )}
        </li>
      ))}
    </ul>
  )
}

function Tile({ label, value, sub, tone }: { label: string; value: ReactNode; sub?: ReactNode; tone?: string }) {
  return (
    <div className="rounded-card bg-surface-2/50 px-3.5 py-3">
      <p className="text-caption text-fg-muted">{label}</p>
      <p className={cn('mt-0.5 text-title font-semibold tracking-tight tabular-nums', tone)}>{value}</p>
      {sub && <p className="mt-0.5 text-micro text-fg-subtle">{sub}</p>}
    </div>
  )
}

function Section({ title, children, aside }: { title: string; children: ReactNode; aside?: ReactNode }) {
  return (
    <section>
      <div className="mb-2.5 flex items-baseline gap-2 px-1">
        <h3 className="text-body font-semibold text-fg-muted">{title}</h3>
        {aside && <span className="ml-auto text-caption text-fg-subtle">{aside}</span>}
      </div>
      {children}
    </section>
  )
}

function uptime(iso: string): string {
  return relativeTime(iso).replace(/ ago$/, '')
}

function PgDetails({ h, canEdit, onVacuum }: { h: PGHealth; canEdit: boolean; onVacuum: (table: string) => void }) {
  const [allTables, setAllTables] = useState(false)
  const reads = h.cache.hit + h.cache.read
  const hit = reads > 0 ? (h.cache.hit / reads) * 100 : null
  const tables = allTables ? h.tables : h.tables.slice(0, 8)
  return (
    <>
      <div className="grid grid-cols-[repeat(auto-fill,minmax(150px,1fr))] gap-2">
        <Tile label="Version" value={`PostgreSQL ${h.version.split(' ')[0]}`} sub={`running ${uptime(h.startedAt)}`} />
        <Tile label="Size" value={bytes(h.databaseBytes)} sub={h.database} />
        <Tile label="Connections" value={`${h.connections.total} / ${h.maxConnections}`} sub={`${h.connections.active} active · ${h.connections.idle} idle`} />
        <Tile label="Reads from memory" value={hit === null ? '—' : `${hit.toFixed(1)}%`} sub={`${compact(reads)} reads`} tone={hit !== null && hit < 99 && reads > 100000 ? 'text-warning' : undefined} />
        <Tile label="Transactions" value={compact(h.cache.commits)} sub={`${compact(h.cache.rollbacks)} rolled back`} />
      </div>

      {h.statements && h.statements.length > 0 && (
        <Section title="Slowest queries" aside="by total time">
          <ul className="divide-y divide-border overflow-hidden rounded-panel bg-surface-2/50">
            {h.statements.map((s, i) => (
              <li key={i} className="flex items-start gap-3 px-4 py-2.5">
                <code className="line-clamp-2 min-w-0 flex-1 font-mono text-caption leading-snug break-all">{s.query}</code>
                <span className="shrink-0 text-right text-caption text-fg-muted tabular-nums">
                  <span className="block font-medium text-fg">{s.meanMs.toFixed(s.meanMs < 10 ? 2 : 0)} ms avg</span>
                  {compact(s.calls)} calls · {(s.totalMs / 1000).toFixed(1)} s
                </span>
              </li>
            ))}
          </ul>
        </Section>
      )}

      <Section title="Tables" aside={`${h.tables.length} · largest first`}>
        <div className="overflow-hidden rounded-panel bg-surface-2/50">
          <table className="w-full text-caption">
            <thead>
              <tr className="text-left text-micro text-fg-muted">
                <th className="px-4 py-2 font-semibold">Table</th>
                <th className="px-2 py-2 text-right font-semibold">Rows</th>
                <th className="px-2 py-2 text-right font-semibold">Data</th>
                <th className="px-2 py-2 text-right font-semibold">Indexes</th>
                <th className="px-2 py-2 text-right font-semibold">Dead rows</th>
                <th className="px-2 py-2 font-semibold">Vacuumed</th>
                <th className="px-3 py-2" />
              </tr>
            </thead>
            <tbody className="divide-y divide-border">
              {tables.map((t) => {
                const bloated = t.dead > 1000 && t.dead * 5 > t.rows
                return (
                  <tr key={`${t.schema}.${t.name}`}>
                    <td className="max-w-[200px] truncate px-4 py-2 font-medium">
                      {t.schema !== 'public' && <span className="text-fg-subtle">{t.schema}.</span>}
                      {t.name}
                    </td>
                    <td className="px-2 py-2 text-right tabular-nums">{compact(t.rows)}</td>
                    <td className="px-2 py-2 text-right text-fg-muted tabular-nums">{bytes(t.dataBytes)}</td>
                    <td className="px-2 py-2 text-right text-fg-muted tabular-nums">{bytes(t.indexBytes)}</td>
                    <td className={cn('px-2 py-2 text-right tabular-nums', bloated ? 'text-warning' : 'text-fg-muted')}>{compact(t.dead)}</td>
                    <td className="px-2 py-2 whitespace-nowrap text-fg-muted">{t.lastVacuum ? relativeTime(t.lastVacuum) : 'Never'}</td>
                    <td className="px-3 py-1.5 text-right">
                      {canEdit && bloated && (
                        <Button size="xs" variant="outline" onClick={() => onVacuum(`${t.schema}.${t.name}`)}>
                          Vacuum
                        </Button>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
          {h.tables.length > 8 && !allTables && (
            <button type="button" onClick={() => setAllTables(true)} className="w-full border-t border-border px-4 py-2.5 text-left text-caption text-fg-muted hover:text-fg">
              Show all {h.tables.length}
            </button>
          )}
        </div>
      </Section>

      {(h.unusedIndexes ?? []).length > 0 && (
        <Section title="Indexes never used" aside={bytes(h.unusedIndexes.reduce((n, i) => n + i.bytes, 0))}>
          <ul className="divide-y divide-border overflow-hidden rounded-panel bg-surface-2/50">
            {h.unusedIndexes.slice(0, 12).map((i) => {
              const drop = `drop index concurrently ${i.schema === 'public' ? '' : `"${i.schema}".`}"${i.name}";`
              return (
                <li key={`${i.schema}.${i.name}`} className="flex items-center gap-3 px-4 py-2">
                  <span className="min-w-0 flex-1 truncate font-mono text-caption">{i.name}</span>
                  <span className="shrink-0 text-caption text-fg-muted">
                    on {i.table} · {bytes(i.bytes)}
                  </span>
                  <CopyButton value={drop} label="Copy the DROP statement" />
                </li>
              )
            })}
          </ul>
          <p className="mt-2 px-1 text-caption text-fg-muted">
            Counted since the statistics were last reset. Copy a DROP statement and run it in Query once you are sure.
          </p>
        </Section>
      )}
    </>
  )
}

function RedisDetails({ h }: { h: RedisHealth }) {
  const i = h.info
  const n = (s: string, k: string) => Number(i[s]?.[k] ?? 0)
  const hits = n('stats', 'keyspace_hits')
  const misses = n('stats', 'keyspace_misses')
  const maxmem = n('memory', 'maxmemory')
  const keyspace = Object.entries(i.keyspace ?? {}).map(([db, v]) => ({ db, ...Object.fromEntries(v.split(',').map((p) => p.split('='))) }) as { db: string; keys?: string; expires?: string; avg_ttl?: string })
  const commands = Object.entries(i.commandstats ?? {})
    .map(([k, v]) => {
      const f = Object.fromEntries(v.split(',').map((p) => p.split('=')))
      return { name: k.replace(/^cmdstat_/, '').toUpperCase(), calls: Number(f.calls ?? 0), usec: Number(f.usec_per_call ?? 0) }
    })
    .sort((a, b) => b.calls - a.calls)
    .slice(0, 8)
  const lastSave = n('persistence', 'rdb_last_save_time')
  return (
    <>
      <div className="grid grid-cols-[repeat(auto-fill,minmax(150px,1fr))] gap-2">
        <Tile label="Version" value={`${i.server?.server_name === 'valkey' ? 'Valkey' : 'Redis'} ${i.server?.valkey_version ?? i.server?.redis_version ?? ''}`} sub={`running ${duration(n('server', 'uptime_in_seconds') * 1000)}`} />
        <Tile label="Memory" value={i.memory?.used_memory_human ?? '—'} sub={maxmem > 0 ? `of ${i.memory?.maxmemory_human} · ${i.memory?.maxmemory_policy}` : `no limit · ${i.memory?.maxmemory_policy ?? ''}`} />
        <Tile label="Keys" value={count(keyspace.reduce((s, k) => s + Number(k.keys ?? 0), 0))} sub={`${count(keyspace.reduce((s, k) => s + Number(k.expires ?? 0), 0))} expire`} />
        <Tile label="Key reads found" value={hits + misses > 0 ? `${((hits / (hits + misses)) * 100).toFixed(1)}%` : '—'} sub={`${compact(hits)} hits · ${compact(misses)} misses`} />
        <Tile label="Clients" value={count(n('clients', 'connected_clients'))} sub={`${n('stats', 'instantaneous_ops_per_sec')} ops/s now`} />
      </div>
      <Section title="Persistence">
        <ul className="divide-y divide-border overflow-hidden rounded-panel bg-surface-2/50 text-body">
          <li className="flex items-center justify-between px-4 py-2.5">
            <span>Last snapshot</span>
            <span className={cn(i.persistence?.rdb_last_bgsave_status === 'ok' ? 'text-fg-muted' : 'text-danger')}>
              {lastSave ? relativeTime(new Date(lastSave * 1000).toISOString()) : 'Never'} · {i.persistence?.rdb_last_bgsave_status}
            </span>
          </li>
          <li className="flex items-center justify-between px-4 py-2.5">
            <span>Append-only file</span>
            <span className="text-fg-muted">{i.persistence?.aof_enabled === '1' ? 'On: every write is kept' : 'Off: up to the last snapshot is kept'}</span>
          </li>
        </ul>
      </Section>
      {commands.length > 0 && (
        <Section title="Commands" aside="most called since the start">
          <ul className="divide-y divide-border overflow-hidden rounded-panel bg-surface-2/50 text-caption">
            {commands.map((c) => (
              <li key={c.name} className="flex items-center gap-3 px-4 py-2">
                <span className="min-w-0 flex-1 font-mono">{c.name}</span>
                <span className="w-24 text-right tabular-nums">{compact(c.calls)}</span>
                <span className="w-24 text-right text-fg-muted tabular-nums">{c.usec.toFixed(1)} µs</span>
              </li>
            ))}
          </ul>
        </Section>
      )}
      {keyspace.length > 0 && (
        <Section title="Databases">
          <ul className="divide-y divide-border overflow-hidden rounded-panel bg-surface-2/50 text-caption">
            {keyspace.map((k) => (
              <li key={k.db} className="flex items-center gap-3 px-4 py-2">
                <span className="flex-1 font-mono">{k.db}</span>
                <span className="tabular-nums">{count(Number(k.keys ?? 0))} keys</span>
                <span className="w-40 text-right text-fg-muted tabular-nums">{count(Number(k.expires ?? 0))} expire</span>
              </li>
            ))}
          </ul>
        </Section>
      )}
    </>
  )
}

/** MySQL, MariaDB and MongoDB: the server's numbers, then its largest tables or collections. */
function EngineDetails({ h }: { h: EngineHealth }) {
  const [all, setAll] = useState(false)
  const mongo = h.engine === 'mongo'
  const product = mongo ? 'MongoDB' : /mariadb/i.test(h.version) ? 'MariaDB' : 'MySQL'
  const objects = all ? h.objects : h.objects.slice(0, 8)
  const full = h.connections.max > 0 && h.connections.current / h.connections.max >= 0.8
  return (
    <>
      <div className="grid grid-cols-[repeat(auto-fill,minmax(150px,1fr))] gap-2">
        <Tile label="Version" value={`${product} ${h.version.split('-')[0]}`} sub={h.uptimeSeconds > 0 ? `running ${duration(h.uptimeSeconds * 1000)}` : undefined} />
        <Tile label="Size" value={bytes(h.sizeBytes)} sub={mongo ? 'on disk, every database' : 'data and indexes'} />
        <Tile
          label="Connections"
          value={count(h.connections.current)}
          sub={h.connections.max > 0 ? `open, of ${count(h.connections.max)} allowed` : 'open'}
          tone={full ? 'text-warning' : undefined}
        />
        {h.numbers.map((n) => (
          <Tile key={n.label} label={n.label} value={n.value || '—'} sub={n.hint} />
        ))}
      </div>

      {h.objects.length > 0 && (
        <Section title={mongo ? 'Collections' : 'Tables'} aside={`${h.objects.length} · largest first`}>
          <div className="overflow-hidden rounded-panel bg-surface-2/50">
            <table className="w-full text-caption">
              <thead>
                <tr className="text-left text-micro text-fg-muted">
                  <th className="px-4 py-2 font-semibold">{mongo ? 'Collection' : 'Table'}</th>
                  <th className="px-2 py-2 text-right font-semibold">{mongo ? 'Documents' : 'Rows'}</th>
                  <th className="px-2 py-2 text-right font-semibold">Size</th>
                  <th className="px-4 py-2 text-right font-semibold">Indexes</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-border">
                {objects.map((o) => (
                  <tr key={`${o.schema}.${o.name}`}>
                    <td className="max-w-[260px] truncate px-4 py-2 font-medium">
                      <span className="font-normal text-fg-subtle">{o.schema}.</span>
                      {o.name}
                      {!mongo && !o.hasPk && <span className="ml-2 text-micro font-normal text-fg-subtle">no primary key</span>}
                    </td>
                    <td className="px-2 py-2 text-right tabular-nums">
                      {mongo ? '' : '~'}
                      {compact(o.rows)}
                    </td>
                    <td className="px-2 py-2 text-right text-fg-muted tabular-nums">{bytes(o.bytes)}</td>
                    <td className="px-4 py-2 text-right text-fg-muted tabular-nums">{bytes(o.indexBytes)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            {h.objects.length > 8 && !all && (
              <button type="button" onClick={() => setAll(true)} className="w-full border-t border-border px-4 py-2.5 text-left text-caption text-fg-muted hover:text-fg">
                Show all {h.objects.length}
              </button>
            )}
          </div>
        </Section>
      )}
    </>
  )
}
