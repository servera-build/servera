import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { KeyRound, Plus, RefreshCw, Search, Trash2, X } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { CopyButton } from '@/components/ui/CopyButton'
import { EmptyState, ErrorState } from '@/components/ui/EmptyState'
import { IconButton } from '@/components/ui/IconButton'
import { SkeletonRows } from '@/components/ui/Skeleton'
import { api, errorMessage } from '@/lib/api'
import { cn } from '@/lib/cn'
import { bytes } from '@/lib/format'
import type { RedisKey, RedisValue } from '@/lib/types'
import { count, prettyJSON, ttlText } from './format'

const TYPE_TONE: Record<string, string> = {
  string: 'bg-surface-3 text-fg-muted',
  hash: 'bg-info-soft text-info',
  list: 'bg-success-soft text-success',
  set: 'bg-warning-soft text-warning',
  zset: 'bg-warning-soft text-warning',
  stream: 'bg-danger-soft text-danger',
}

function itemsText(type: string, n: number): string {
  const word = type === 'hash' ? 'field' : type === 'stream' ? 'entry' : type === 'zset' ? 'member' : 'item'
  return `${count(n)} ${n === 1 ? word : word === 'entry' ? 'entries' : `${word}s`}`
}

function textHex(s: string): string {
  return [...new TextEncoder().encode(s)].map((b) => b.toString(16).padStart(2, '0')).join('')
}

/** A value in one line: its text, or what kind of bytes it holds. */
export function ValueText({ v, className }: { v: RedisValue; className?: string }) {
  if (v.kind === 'text') return <span className={cn('font-mono', className)}>{v.text}</span>
  return (
    <span className={cn('font-sans text-micro text-fg-subtle italic', className)}>
      {v.mime ? `${v.mime.replace('image/', '').toUpperCase()} ${v.kind === 'image' ? 'image' : 'data'}` : 'Binary'} · {bytes(v.bytes)}
    </span>
  )
}

/**
 * Redis: keys found with SCAN (never KEYS, which blocks a busy server), each with its type, expiry
 * and size; a key opens with its value shown by type.
 */
export function RedisData({ serviceId, envId, canEdit }: { serviceId: string; envId: string; canEdit: boolean }) {
  const [input, setInput] = useState('*')
  const [pattern, setPattern] = useState('*')
  const [open, setOpen] = useState<RedisKey | 'new'>()
  const keys = useInfiniteQuery({
    queryKey: ['service', serviceId, envId, 'db', 'keys', pattern],
    queryFn: ({ pageParam }) => api.dbKeys(serviceId, envId, { pattern, cursor: pageParam, limit: 100 }),
    initialPageParam: '0',
    getNextPageParam: (last) => (last.cursor === '0' ? undefined : last.cursor),
  })
  // SCAN returns keys in no order; the loaded ones are shown by name.
  const all = (keys.data?.pages.flatMap((p) => p.keys) ?? []).sort((a, b) => (a.key.text ?? a.hex).localeCompare(b.key.text ?? b.hex))
  const total = keys.data?.pages[0]?.total ?? 0

  return (
    <div className="relative flex min-h-0 flex-1 flex-col gap-2.5">
      <form
        className="flex items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault()
          setPattern(input.trim() || '*')
        }}
      >
        <label className="relative min-w-0 flex-1">
          <Search className="pointer-events-none absolute top-1/2 left-3 size-3.5 -translate-y-1/2 text-fg-subtle" aria-hidden />
          <input
            value={input}
            onChange={(e) => setInput(e.target.value)}
            aria-label="Key pattern"
            placeholder="user:*"
            className="h-9 w-full rounded-control bg-surface-2 pr-3 pl-9 font-mono text-body outline-none focus:ring-2 focus:ring-accent/40"
          />
        </label>
        <Button size="sm" variant="secondary" type="submit">
          Find
        </Button>
        {canEdit && (
          <Button size="sm" variant="outline" icon={<Plus className="size-3.5" />} onClick={() => setOpen('new')}>
            Key
          </Button>
        )}
        <IconButton size="sm" label="Reload keys" onClick={() => void keys.refetch()}>
          <RefreshCw className={cn('size-3.5', keys.isFetching && 'animate-spin')} />
        </IconButton>
      </form>
      <p className="px-1 text-caption text-fg-muted">
        {count(total)} {total === 1 ? 'key' : 'keys'} in the database
        {pattern !== '*' && keys.data && ` · ${count(all.length)} found for ${pattern}${keys.hasNextPage ? ' so far' : ''}`}. Wildcards: * any text, ? one
        character, [^a] any but a.
      </p>
      {keys.isError ? (
        <ErrorState message={errorMessage(keys.error)} onRetry={() => void keys.refetch()} />
      ) : keys.isPending ? (
        <SkeletonRows rows={10} />
      ) : all.length === 0 && !keys.hasNextPage ? (
        <EmptyState icon={<KeyRound />} title={pattern === '*' ? 'No keys yet' : 'No key matches'} description={pattern === '*' ? 'Keys your app writes show here.' : 'Try a broader pattern, like user:*.'} />
      ) : (
        <div className="min-h-0 flex-1 overflow-auto rounded-card bg-surface-2/40 shadow-[inset_0_0_0_1px_var(--border)]">
          <table className="w-full border-separate border-spacing-0 text-caption">
            <thead>
              <tr className="text-left text-caption text-fg-muted">
                {['Key', 'Value', 'Type', 'Expires', 'Size'].map((h) => (
                  <th key={h} scope="col" className="sticky top-0 z-10 border-b border-border bg-surface/95 px-3 py-2 font-semibold backdrop-blur">
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {all.map((k) => (
                <tr
                  key={k.hex}
                  onClick={() => setOpen(k)}
                  className={cn('cursor-pointer', open !== 'new' && open?.hex === k.hex ? 'bg-accent-soft' : 'hover:bg-surface-2')}
                >
                  <td className="max-w-[260px] truncate border-b border-border/60 px-3 py-1.5" title={k.key.text}>
                    <ValueText v={k.key} />
                  </td>
                  <td className="max-w-[300px] truncate border-b border-border/60 px-3 py-1.5 text-fg-muted">
                    {k.type === 'string' ? <ValueText v={k.preview} /> : <span className="text-caption">{itemsText(k.type, k.size)}</span>}
                  </td>
                  <td className="border-b border-border/60 px-3 py-1.5">
                    <span className={cn('rounded-xs px-1.5 py-0.5 text-micro font-medium', TYPE_TONE[k.type] ?? 'bg-surface-3 text-fg-muted')}>{k.type}</span>
                  </td>
                  <td className="border-b border-border/60 px-3 py-1.5 whitespace-nowrap text-fg-muted tabular-nums">{ttlText(k.ttl)}</td>
                  <td className="border-b border-border/60 px-3 py-1.5 whitespace-nowrap text-fg-muted tabular-nums">
                    {k.type === 'string' ? bytes(k.size) : count(k.size)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {keys.hasNextPage && (
            <div className="p-3 text-center">
              <Button size="sm" variant="secondary" loading={keys.isFetchingNextPage} onClick={() => void keys.fetchNextPage()}>
                Load More
              </Button>
            </div>
          )}
        </div>
      )}
      {open && (
        <KeySheet
          key={open === 'new' ? 'new' : open.hex}
          serviceId={serviceId}
          envId={envId}
          item={open === 'new' ? undefined : open}
          canEdit={canEdit}
          onClose={() => setOpen(undefined)}
        />
      )}
    </div>
  )
}

function KeySheet({
  serviceId,
  envId,
  item,
  canEdit,
  onClose,
}: {
  serviceId: string
  envId: string
  item?: RedisKey
  canEdit: boolean
  onClose: () => void
}) {
  const qc = useQueryClient()
  const detail = useQuery({
    queryKey: ['service', serviceId, envId, 'db', 'key', item?.hex],
    queryFn: () => api.dbKey(serviceId, envId, item!.hex),
    enabled: !!item,
  })
  const d = detail.data
  const [name, setName] = useState('')
  const [value, setValue] = useState<string>()
  const [ttl, setTtl] = useState('')
  const [confirmDelete, setConfirmDelete] = useState(false)
  const done = (msg: string) => {
    toast.success(msg)
    void qc.invalidateQueries({ queryKey: ['service', serviceId, envId, 'db'] })
  }
  const write = useMutation({
    mutationFn: (w: Parameters<typeof api.dbWriteKey>[2]) => api.dbWriteKey(serviceId, envId, w),
    meta: { silent: true },
    onError: (e) => toast.error(errorMessage(e)),
  })
  const text = d?.value?.kind === 'text' ? (d.value.text ?? '') : undefined
  const json = text !== undefined ? prettyJSON(text) : null

  return (
    <aside
      aria-label="Key"
      className="absolute inset-y-0 right-0 z-20 flex w-[min(460px,100%)] flex-col overflow-hidden rounded-card bg-surface shadow-[0_20px_60px_-20px_rgb(0_0_0/0.5),0_0_0_0.5px_var(--border-strong)] animate-slide-in"
    >
      <header className="flex items-start gap-2 border-b border-border px-4 py-3">
        <div className="min-w-0 flex-1">
          <h4 className="text-body font-semibold break-all">{item ? <ValueText v={item.key} /> : 'New key'}</h4>
          {d && (
            <p className="mt-0.5 text-caption text-fg-muted">
              {d.type} · {d.type === 'string' ? bytes(d.size) : itemsText(d.type, d.size)}
              {d.memory >= 0 && ` · ${bytes(d.memory)} in memory`} · expires {ttlText(d.ttl).toLowerCase()}
            </p>
          )}
        </div>
        {item?.key.text && <CopyButton value={item.key.text} label="Copy key" />}
        <IconButton size="sm" label="Close" onClick={onClose}>
          <X className="size-4" />
        </IconButton>
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3">
        {!item ? (
          <form
            className="flex flex-col gap-3"
            onSubmit={(e) => {
              e.preventDefault()
              write.mutate(
                { op: 'create', key: textHex(name), value: value ?? '', ttl: ttl ? Number(ttl) * 1000 : 0 },
                {
                  onSuccess: () => {
                    done(`Created ${name}`)
                    onClose()
                  },
                },
              )
            }}
          >
            <label className="flex flex-col gap-1 text-caption font-semibold">
              Key
              <input required autoFocus value={name} onChange={(e) => setName(e.target.value)} className="h-8 rounded-control bg-surface-2 px-2.5 font-mono text-caption font-normal outline-none focus:ring-2 focus:ring-accent/40" />
            </label>
            <label className="flex flex-col gap-1 text-caption font-semibold">
              Value
              <textarea rows={5} value={value ?? ''} onChange={(e) => setValue(e.target.value)} className="rounded-control bg-surface-2 px-2.5 py-1.5 font-mono text-caption font-normal outline-none focus:ring-2 focus:ring-accent/40" />
            </label>
            <label className="flex flex-col gap-1 text-caption font-semibold">
              Expires after (seconds)
              <input inputMode="numeric" placeholder="Never" value={ttl} onChange={(e) => setTtl(e.target.value.replace(/\D/g, ''))} className="h-8 rounded-control bg-surface-2 px-2.5 text-caption font-normal outline-none focus:ring-2 focus:ring-accent/40" />
            </label>
            <Button size="sm" variant="primary" type="submit" loading={write.isPending} disabled={!name}>
              Create String Key
            </Button>
          </form>
        ) : detail.isError ? (
          <ErrorState message={errorMessage(detail.error)} onRetry={() => void detail.refetch()} />
        ) : !d ? (
          <SkeletonRows rows={6} />
        ) : (
          <div className="flex flex-col gap-3">
            {d.type === 'string' && d.value && (
              <>
                {d.value.kind === 'image' && d.value.base64 ? (
                  <img src={`data:${d.value.mime};base64,${d.value.base64}`} alt="" className="max-h-72 min-h-16 min-w-16 self-start rounded-control bg-surface-2 object-contain [image-rendering:pixelated]" />
                ) : d.value.kind !== 'text' ? (
                  <p className="rounded-control bg-surface-2 px-3 py-2.5 text-caption text-fg-muted">
                    <ValueText v={d.value} /> — not text, so it is not shown.
                  </p>
                ) : canEdit && value !== undefined ? (
                  <textarea
                    rows={12}
                    value={value}
                    onChange={(e) => setValue(e.target.value)}
                    className="rounded-control bg-surface-2 px-3 py-2 font-mono text-caption shadow-[inset_0_0_0_1px_var(--change)] outline-none"
                  />
                ) : (
                  <pre className="max-h-96 overflow-auto rounded-control bg-surface-2 px-3 py-2 font-mono text-caption leading-relaxed break-words whitespace-pre-wrap">
                    {json ?? text}
                  </pre>
                )}
                {d.partial && <p className="text-caption text-fg-muted">Showing the first megabyte.</p>}
              </>
            )}
            {d.fields && (
              <PairTable
                left={d.type === 'zset' ? 'Member' : 'Field'}
                right={d.type === 'zset' ? 'Score' : 'Value'}
                pairs={d.fields}
              />
            )}
            {d.items && (
              <ol className="divide-y divide-border overflow-hidden rounded-control bg-surface-2/60 text-caption">
                {d.items.map((v, i) => (
                  <li key={i} className="flex gap-3 px-3 py-1.5">
                    {d.type === 'list' && <span className="w-8 shrink-0 text-right text-fg-subtle tabular-nums">{i}</span>}
                    <ValueText v={v} className="min-w-0 break-all" />
                  </li>
                ))}
              </ol>
            )}
            {d.entries && (
              <div className="flex flex-col gap-2">
                {d.entries.map((e) => (
                  <div key={e.id}>
                    <p className="mb-1 font-mono text-micro text-fg-subtle">{e.id}</p>
                    <PairTable left="Field" right="Value" pairs={e.fields ?? []} />
                  </div>
                ))}
              </div>
            )}
            {d.partial && d.type !== 'string' && <p className="text-caption text-fg-muted">Showing the first {count((d.fields ?? d.items ?? d.entries ?? []).length)}; use Query for the rest.</p>}
          </div>
        )}
      </div>
      {item && d && canEdit && (
        <footer className="flex flex-wrap items-center gap-2 border-t border-border px-4 py-3">
          <Button size="sm" variant="destructive" icon={<Trash2 className="size-3.5" />} onClick={() => setConfirmDelete(true)}>
            Delete
          </Button>
          <form
            className="ml-auto flex items-center gap-1.5"
            onSubmit={(e) => {
              e.preventDefault()
              write.mutate({ op: 'expire', key: item.hex, ttl: ttl ? Number(ttl) * 1000 : 0 }, { onSuccess: () => { setTtl(''); done(ttl ? `Expires in ${ttl} s` : 'Never expires') } })
            }}
          >
            <input
              inputMode="numeric"
              value={ttl}
              onChange={(e) => setTtl(e.target.value.replace(/\D/g, ''))}
              placeholder="TTL (s)"
              aria-label="Expires after, in seconds; empty never expires"
              className="h-7 w-20 rounded-control bg-surface-2 px-2 text-caption outline-none focus:ring-2 focus:ring-accent/40"
            />
            <Button size="sm" variant="outline" type="submit" disabled={!ttl && d.ttl < 0}>
              {ttl || d.ttl < 0 ? 'Set Expiry' : 'Never Expire'}
            </Button>
          </form>
          {d.type === 'string' && d.value?.kind === 'text' && (
            value === undefined ? (
              <Button size="sm" variant="secondary" onClick={() => setValue(text ?? '')}>
                Edit
              </Button>
            ) : (
              <Button
                size="sm"
                variant="primary"
                loading={write.isPending}
                onClick={() => write.mutate({ op: 'set', key: item.hex, value }, { onSuccess: () => { setValue(undefined); done('Saved'); void detail.refetch() } })}
              >
                Save
              </Button>
            )
          )}
        </footer>
      )}
      {item && (
        <ConfirmDialog
          open={confirmDelete}
          onOpenChange={setConfirmDelete}
          title="Delete this key?"
          description={`${item.key.text ?? 'The key'} and its value are removed now. This cannot be undone, except from a backup.`}
          confirmLabel="Delete Key"
          danger
          loading={write.isPending}
          onConfirm={() =>
            write.mutate({ op: 'delete', key: item.hex }, { onSuccess: () => { setConfirmDelete(false); done('Deleted'); onClose() } })
          }
        />
      )}
    </aside>
  )
}

function PairTable({ left, right, pairs }: { left: string; right: string; pairs: Array<[RedisValue, RedisValue]> }) {
  return (
    <table className="w-full overflow-hidden rounded-control bg-surface-2/60 text-caption">
      <thead>
        <tr className="text-left text-micro text-fg-muted">
          <th className="px-3 py-1.5 font-semibold">{left}</th>
          <th className="px-3 py-1.5 font-semibold">{right}</th>
        </tr>
      </thead>
      <tbody className="divide-y divide-border">
        {pairs.map(([a, b], i) => (
          <tr key={i} className="align-top">
            <td className="max-w-[160px] px-3 py-1.5 break-all">
              <ValueText v={a} />
            </td>
            <td className="px-3 py-1.5 break-all">
              <ValueText v={b} />
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}
