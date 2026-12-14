import { useMutation, useQuery } from '@tanstack/react-query'
import { Archive, History, Play } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/Button'
import { ErrorState } from '@/components/ui/EmptyState'
import { Switch } from '@/components/ui/Input'
import { PopoverContent, PopoverRoot, PopoverTrigger } from '@/components/ui/Popover'
import { api, errorMessage } from '@/lib/api'
import { cn } from '@/lib/cn'
import { modKey } from '@/lib/platform'
import type { MongoDocument, MongoResult } from '@/lib/types'
import type { BrowserEngine } from './DatabaseTab'
import { DataGrid } from './DataGrid'
import { count, queryHistory, remember } from './format'
import { JsonTree } from './JsonTree'

const EDITOR: Record<BrowserEngine, { label: string; rows: number; first: string; placeholder: string }> = {
  postgres: { label: 'SQL', rows: 6, first: 'select * from information_schema.tables limit 20', placeholder: 'select * from users where email like $$%@example.com$$' },
  mysql: { label: 'SQL', rows: 6, first: 'show tables', placeholder: "select * from users where email like '%@example.com'" },
  mongo: { label: 'Expression', rows: 4, first: 'db.getCollectionNames()', placeholder: 'db.users.find({ email: /@example\\.com$/ }).sort({ createdAt: -1 })' },
  redis: { label: 'Command', rows: 2, first: 'INFO keyspace', placeholder: 'HGETALL user:1' },
}

/**
 * A query, a mongosh expression or a Redis command, and its result. Read-only unless Allow
 * Writes is on: the database refuses a change rather than Servera guessing what a statement
 * does. With writes on, the editor wears the change colour and a backup is one click away.
 */
export function QueryView({ serviceId, envId, engine, canEdit }: { serviceId: string; envId: string; engine: BrowserEngine; canEdit: boolean }) {
  const histKey = `servera.query.${serviceId}.${envId}`
  const ed = EDITOR[engine]
  const [text, setText] = useState(() => queryHistory(histKey)[0] ?? ed.first)
  const [write, setWrite] = useState(false)
  const [history, setHistory] = useState(() => queryHistory(histKey))
  const dbKey = `servera.query-db.${serviceId}.${envId}`
  const [database, setDatabase] = useState(() => localStorage.getItem(dbKey) ?? '')
  const databases = useQuery({
    queryKey: ['service', serviceId, envId, 'db', 'databases'],
    queryFn: () => api.dbDatabases(serviceId, envId),
    enabled: engine === 'mongo',
  })
  const dbList = databases.data ?? []
  const db = dbList.includes(database) ? database : (dbList[0] ?? 'test')
  const area = useRef<HTMLTextAreaElement>(null)
  const started = useRef(0)
  const [took, setTook] = useState<number>()
  const run = useMutation({
    mutationFn: (q: string) => {
      started.current = performance.now()
      return api.dbQuery(serviceId, envId, { query: q, write, database: engine === 'mongo' ? db : undefined })
    },
    meta: { silent: true },
    onSuccess: (_, q) => {
      setTook(Math.round(performance.now() - started.current))
      remember(histKey, q)
      setHistory(queryHistory(histKey))
    },
  })
  const backup = useMutation({
    mutationFn: () => api.createBackup(serviceId, envId),
    onSuccess: () => toast.success('Backup started: it shows in Backups'),
  })
  const submit = () => {
    if (text.trim()) run.mutate(text)
  }
  useEffect(() => area.current?.focus(), [])

  const r = run.data
  const sql = r && 'columns' in r ? r : undefined
  const mongo = r && 'result' in r ? r : undefined
  const redis = r && 'reply' in r ? r : undefined
  const rowCount = sql?.rows.length ?? 0
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3">
      <div
        className={cn(
          'overflow-hidden rounded-card bg-surface-2/60 shadow-[inset_0_0_0_1px_var(--border)] transition-shadow',
          write && 'shadow-[inset_0_0_0_1.5px_var(--change)]',
        )}
      >
        <textarea
          ref={area}
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
              e.preventDefault()
              submit()
            }
          }}
          spellCheck={false}
          aria-label={ed.label}
          rows={ed.rows}
          placeholder={ed.placeholder}
          className="block w-full resize-y bg-transparent px-4 py-3 font-mono text-body leading-relaxed outline-none"
        />
        <div className="flex items-center gap-3 border-t border-border px-3 py-2">
          {engine === 'mongo' && (
            <label className="flex items-center gap-2 text-caption text-fg-muted">
              db
              <select
                value={db}
                onChange={(e) => {
                  setDatabase(e.target.value)
                  localStorage.setItem(dbKey, e.target.value)
                }}
                aria-label="Database"
                className="h-7 rounded-control bg-surface-3 px-2 font-mono text-caption text-fg outline-none focus:ring-2 focus:ring-accent/40"
              >
                {(dbList.length ? dbList : [db]).map((d) => (
                  <option key={d} value={d}>
                    {d}
                  </option>
                ))}
              </select>
            </label>
          )}
          {canEdit && (
            <label className="flex items-center gap-2 text-caption">
              <Switch checked={write} onChange={setWrite} label="Allow writes" />
              <span className={write ? 'font-medium text-change' : 'text-fg-muted'}>{write ? 'Writes allowed' : 'Read-only'}</span>
            </label>
          )}
          {write && (
            <Button size="xs" variant="ghost" icon={<Archive className="size-3" />} loading={backup.isPending} onClick={() => backup.mutate()}>
              Back Up First
            </Button>
          )}
          <div className="ml-auto flex items-center gap-1.5">
            {history.length > 0 && (
              <PopoverRoot>
                <PopoverTrigger asChild>
                  <Button size="sm" variant="ghost" icon={<History className="size-3.5" />}>
                    History
                  </Button>
                </PopoverTrigger>
                <PopoverContent align="end" className="w-96 p-1.5">
                  {history.map((h) => (
                    <button
                      key={h}
                      type="button"
                      onClick={() => setText(h)}
                      className="block w-full truncate rounded-control px-2.5 py-1.5 text-left font-mono text-caption text-fg-muted hover:bg-surface-2 hover:text-fg"
                    >
                      {h}
                    </button>
                  ))}
                </PopoverContent>
              </PopoverRoot>
            )}
            <Button size="sm" variant="primary" icon={<Play className="size-3.5" />} loading={run.isPending} onClick={submit} title={`Run (${modKey}↵)`}>
              Run
            </Button>
          </div>
        </div>
      </div>

      {run.isError && <ErrorState message={errorMessage(run.error)} />}
      {r && !run.isPending && (
        <div className="flex min-h-0 flex-1 flex-col gap-2">
          <p className="px-1 text-caption text-fg-muted tabular-nums">
            {sql ? sql.status || `${count(rowCount)} ${rowCount === 1 ? 'row' : 'rows'}` : mongo ? mongoSummary(mongo) : 'Reply'}
            {took !== undefined && ` · ${took} ms`}
            {sql?.truncated && ' · shortened: the result is larger than the browser takes, add a LIMIT'}
          </p>
          {sql && sql.columns.length > 0 && (
            <DataGrid className="min-h-0" columns={sql.columns.map((name) => ({ name }))} rows={sql.rows} cut={sql.cut} />
          )}
          {mongo && <MongoReply result={mongo.result} />}
          {redis && (
            <pre className="min-h-0 overflow-auto rounded-card bg-surface-2/60 px-4 py-3 font-mono text-caption leading-relaxed whitespace-pre-wrap">
              {redis.text ?? JSON.stringify(redis.reply, null, 2)}
            </pre>
          )}
        </div>
      )}
    </div>
  )
}

function mongoSummary(r: MongoResult): string {
  if (!Array.isArray(r.result)) return 'Result'
  const n = r.result.length
  return `${count(n)} ${n === 1 ? 'document' : 'documents'}${r.more ? ', the first 200: add a filter or .limit() for the rest' : ''}`
}

/** A list of documents as cards, anything else as one value; both in the shell's notation. */
function MongoReply({ result }: { result: unknown }) {
  const docs = Array.isArray(result) && result.every((d): d is MongoDocument => typeof d === 'object' && d !== null && !Array.isArray(d)) ? result : null
  if (docs && docs.length > 0) {
    return (
      <ul className="-mx-1 flex min-h-0 flex-col gap-2 overflow-y-auto px-1 pb-1">
        {docs.map((d, i) => (
          <li key={i}>
            <JsonTree value={d} className="overflow-auto rounded-card bg-surface-2/60 py-2 pr-4 pl-2 shadow-[inset_0_0_0_1px_var(--border)]" />
          </li>
        ))}
      </ul>
    )
  }
  return (
    <JsonTree value={result} className="min-h-0 overflow-auto rounded-card bg-surface-2/60 py-2.5 pr-4 pl-3" />
  )
}
