import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Archive, ArchiveRestore, Cloud, CloudOff, DatabaseBackup, DatabaseZap } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'
import { Badge, StatusBadge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { EmptyState, ErrorState } from '@/components/ui/EmptyState'
import { Field, Input } from '@/components/ui/Input'
import { SkeletonRows } from '@/components/ui/Skeleton'
import { Tooltip } from '@/components/ui/Tooltip'
import { api, errorMessage } from '@/lib/api'
import { describeSchedule, lossIfServerLost } from '@/lib/backupSchedule'
import { absoluteTime, bytes, relativeTime } from '@/lib/format'
import { finishedBackup, keys, useBackups, useRecovery, type BackupWatch } from '@/lib/queries'
import { engineInfo } from '@/lib/serviceKind'
import { backupStatusInfo, type Tone } from '@/lib/status'
import type { Backup } from '@/lib/types'
import { DrillsCard } from './DrillsCard'
import { PitrCard } from './PitrCard'
import type { ServicePanelContext } from './ServicePanel'

// The databases Import data from URL copies into (the server's import-data takes these engines), with
// the source URL's shape and the variable that holds it on Railway.
interface ImportSource {
  placeholder: string
  railwayVariable?: string
}
const IMPORT_SOURCES: Record<string, ImportSource | undefined> = {
  postgres: { placeholder: 'postgresql://user:password@host:port/db', railwayVariable: 'DATABASE_PUBLIC_URL' },
  mysql: { placeholder: 'mysql://root:password@host:port', railwayVariable: 'MYSQL_PUBLIC_URL' },
  mariadb: { placeholder: 'mysql://root:password@host:port' },
  mongo: { placeholder: 'mongodb://user:password@host:port', railwayVariable: 'MONGO_PUBLIC_URL' },
  valkey: { placeholder: 'redis://default:password@host:port', railwayVariable: 'REDIS_PUBLIC_URL' },
  redis: { placeholder: 'redis://default:password@host:port', railwayVariable: 'REDIS_PUBLIC_URL' },
}

export function BackupsTab({ ctx }: { ctx: ServicePanelContext }) {
  const { service, config } = ctx.node
  const envId = ctx.environment.id
  const isPostgres = service.template === 'postgres'
  const importSource = IMPORT_SOURCES[service.template]
  // When a backup was requested; polling continues until it shows up as finished.
  const [requested, setRequested] = useState<BackupWatch | null>(null)
  const backups = useBackups(service.id, envId, requested)
  const done = finishedBackup(backups.data, requested)
  const recovery = useRecovery(service.id, envId)
  const qc = useQueryClient()
  const [restoreTarget, setRestoreTarget] = useState<Backup | null>(null)
  const refresh = () => void qc.invalidateQueries({ queryKey: keys.backups(service.id, envId) })
  const announced = useRef(new Set<string>())

  useEffect(() => {
    if (!done || announced.current.has(done.id)) return
    announced.current.add(done.id)
    const what = done.kind === 'base' ? 'Base backup' : 'Backup'
    if (done.status === 'succeeded') toast.success(`${what} completed`)
    else toast.error(`${what} failed: ${done.statusDetail || 'unknown error'}`)
    void qc.invalidateQueries({ queryKey: keys.recovery(service.id, envId) })
  }, [done, qc, service.id, envId])

  const create = useMutation({
    mutationFn: (kind: 'logical' | 'base') =>
      kind === 'base' ? api.createBaseBackup(service.id, envId) : api.createBackup(service.id, envId),
    onSuccess: (_res, kind) => {
      setRequested({ since: Date.now(), kind })
      toast.message(kind === 'base' ? 'Base backup started' : 'Backup started', {
        description: 'It runs in the background; this list updates when it finishes.',
      })
      refresh()
    },
  })
  const restore = useMutation({
    mutationFn: (b: Backup) => api.restoreBackup(b.id),
    onSuccess: () => {
      setRestoreTarget(null)
      toast.success('Backup restored')
      refresh()
    },
    onError: refresh,
  })
  const busy = (kind: 'logical' | 'base') =>
    (create.isPending && create.variables === kind) || (requested?.kind === kind && !done)

  return (
    <div className="flex flex-col gap-8 px-7 pt-6 pb-10">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h3 className="text-[14px] font-semibold tracking-tight">Backups</h3>
          <p className="mt-0.5 text-[13px] text-fg-muted">
            {config.backup.schedule ? (
              <>
                Backed up {describeSchedule(config.backup.schedule)}, kept for {config.backup.retentionDays ?? 14} days. Change it in
                Settings.
              </>
            ) : (
              'No schedule configured. Set one in Settings to back up automatically.'
            )}{' '}
            {recovery.data?.offsite && 'Copies are encrypted and uploaded off-site.'}
          </p>
          {recovery.data && (
            <p className="mt-1.5 text-[13px] text-fg-muted">
              <span className="font-medium text-fg">If this server is lost,</span> you can lose{' '}
              {lossIfServerLost(config.backup.schedule, recovery.data.pitr, recovery.data.offsite)}
            </p>
          )}
        </div>
        <div className="flex shrink-0 gap-2">
          {isPostgres && (
            <Button
              icon={<DatabaseBackup className="size-3.5" />}
              loading={busy('base')}
              onClick={() => create.mutate('base')}
              title="Physical copy of the whole cluster; the starting point for point-in-time recovery"
            >
              Base backup
            </Button>
          )}
          <Button variant="primary" icon={<Archive className="size-3.5" />} loading={busy('logical')} onClick={() => create.mutate('logical')}>
            Back Up Now
          </Button>
        </div>
      </div>

      {backups.isPending ? (
        <SkeletonRows rows={3} />
      ) : backups.isError ? (
        <ErrorState message={errorMessage(backups.error)} onRetry={() => void backups.refetch()} />
      ) : backups.data.length === 0 ? (
        <EmptyState
          icon={<Archive className="size-5" />}
          title="No backups yet"
          description="Take a manual backup now, or wait for the schedule to run."
        />
      ) : (
        <ul className="divide-y divide-border rounded-[12px] bg-surface-2/60">
          {backups.data.map((b) => (
            <li key={b.id} className="flex items-center gap-3 px-3 py-2.5">
              <StatusBadge info={backupStatusInfo(b.status)} className="w-[92px] justify-start" />
              <div className="min-w-0 flex-1">
                <p className="text-[13px]">
                  <time dateTime={b.createdAt} title={absoluteTime(b.createdAt)}>
                    {relativeTime(b.createdAt)}
                  </time>
                  {b.sizeBytes > 0 && <span className="text-fg-muted"> · {bytes(b.sizeBytes)}</span>}
                </p>
                {b.statusDetail && (
                  <p className="truncate text-xs text-danger" title={b.statusDetail}>
                    {b.statusDetail}
                  </p>
                )}
              </div>
              <OffsiteBadge backup={b} />
              <Badge tone={b.kind === 'base' ? 'info' : 'neutral'}>{b.kind === 'base' ? 'base' : 'logical'}</Badge>
              <Badge>{b.trigger}</Badge>
              {b.kind === 'base' ? (
                <Tooltip content="Base backups are restored with point-in-time recovery below.">
                  <span tabIndex={0} className="w-[86px] text-center text-xs text-fg-subtle">
                    PITR only
                  </span>
                </Tooltip>
              ) : (
                <Button
                  size="sm"
                  variant="outline"
                  icon={<ArchiveRestore className="size-3.5" />}
                  disabled={b.status !== 'succeeded'}
                  onClick={() => setRestoreTarget(b)}
                >
                  Restore
                </Button>
              )}
            </li>
          ))}
        </ul>
      )}

      <DrillsCard ctx={ctx} intervalDays={config.backup.drillIntervalDays} />

      {(isPostgres || service.template === 'mysql' || service.template === 'mariadb') && (
        <PitrCard ctx={ctx} recovery={recovery.data} recoveryError={recovery.error} />
      )}

      {importSource && <ImportDataSection ctx={ctx} source={importSource} onDone={refresh} />}

      <ConfirmDialog
        open={restoreTarget !== null}
        onOpenChange={(o) => !o && setRestoreTarget(null)}
        title="Restore this backup?"
        description={
          restoreTarget
            ? `The database is replaced with the backup from ${absoluteTime(restoreTarget.createdAt)}. A safety backup of the current data is taken first, so you can undo this by restoring it.`
            : undefined
        }
        confirmLabel="Restore backup"
        danger
        loading={restore.isPending}
        onConfirm={() => restoreTarget && restore.mutate(restoreTarget)}
      />
    </div>
  )
}

const offsiteInfo: Record<string, { label: string; tone: Tone }> = {
  uploaded: { label: 'Off-site', tone: 'success' },
  pending: { label: 'Uploading', tone: 'info' },
  failed: { label: 'Off-site failed', tone: 'danger' },
}

function OffsiteBadge({ backup: b }: { backup: Backup }) {
  const info = offsiteInfo[b.offsiteStatus ?? 'none']
  if (!info) {
    return (
      <Tooltip content="Stored on this server only">
        <span tabIndex={0} aria-label="Local only" className="inline-flex text-fg-subtle">
          <CloudOff className="size-3.5" />
        </span>
      </Tooltip>
    )
  }
  const tip =
    b.offsiteStatus === 'uploaded'
      ? `Encrypted copy stored off-site${b.offsiteAt ? ` ${relativeTime(b.offsiteAt)}` : ''}`
      : b.offsiteStatus === 'failed'
        ? b.offsiteDetail || 'The upload failed; it is retried automatically.'
        : 'Waiting to upload the encrypted copy'
  return (
    <Tooltip content={tip}>
      <span tabIndex={0} className="inline-flex rounded-md">
        <Badge tone={info.tone}>
          <Cloud className="size-3" />
          {info.label}
        </Badge>
      </span>
    </Tooltip>
  )
}

function ImportDataSection({ ctx, source, onDone }: { ctx: ServicePanelContext; source: ImportSource; onDone: () => void }) {
  const { service } = ctx.node
  const [url, setUrl] = useState('')
  const [confirm, setConfirm] = useState(false)
  const engine = engineInfo(service)?.label ?? service.template
  const importData = useMutation({
    mutationFn: () => api.importData(service.id, ctx.environment.id, url.trim()),
    meta: { silent: true },
    onSuccess: () => {
      setConfirm(false)
      setUrl('')
      toast.success('Data imported')
      onDone()
    },
    onError: (err) => {
      setConfirm(false)
      toast.error(`Import failed: ${errorMessage(err)}`)
      onDone()
    },
  })

  return (
    <section className="flex flex-col gap-3 rounded-[12px] bg-surface-2/60 p-4" aria-labelledby="import-data-title">
      <div className="flex items-start gap-3">
        <DatabaseZap className="mt-0.5 size-4 text-fg-muted" aria-hidden />
        <div>
          <h3 id="import-data-title" className="text-[14px] font-semibold tracking-tight">
            Import data from URL
          </h3>
          <p className="mt-0.5 text-[13px] text-fg-muted">
            Copy a whole {engine} database from a connection URL into this service. The URL is used once and never
            stored.
            {source.railwayVariable && (
              <>
                {' '}
                On Railway, use the <code className="font-mono text-[12px]">{source.railwayVariable}</code> variable of the
                source database.
              </>
            )}
          </p>
        </div>
      </div>
      <form
        className="flex items-end gap-2"
        onSubmit={(e) => {
          e.preventDefault()
          setConfirm(true)
        }}
      >
        <Field label="Source connection URL" htmlFor="import-url" className="flex-1">
          <Input
            id="import-url"
            type="password"
            autoComplete="off"
            spellCheck={false}
            placeholder={source.placeholder}
            value={url}
            disabled={importData.isPending}
            onChange={(e) => setUrl(e.target.value)}
          />
        </Field>
        <Button type="submit" disabled={!url.trim()} loading={importData.isPending}>
          Import Data
        </Button>
      </form>
      {importData.isPending && (
        <p className="text-xs text-fg-muted" role="status">
          Importing… This can take several minutes for large databases. Keep this panel open to see the result.
        </p>
      )}
      <ConfirmDialog
        open={confirm}
        onOpenChange={(o) => !importData.isPending && setConfirm(o)}
        title="Replace this database's data?"
        description={`All current data in ${service.name} is replaced with the data from the source database. A safety backup is taken first.`}
        confirmLabel="Import and replace"
        danger
        loading={importData.isPending}
        onConfirm={() => importData.mutate()}
      />
    </section>
  )
}
