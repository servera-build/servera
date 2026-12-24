import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { Row } from '@/components/Pane'
import { Button } from '@/components/ui/Button'
import { Choice, Choices } from '@/components/ui/Choice'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { ErrorState } from '@/components/ui/EmptyState'
import { Skeleton } from '@/components/ui/Skeleton'
import { Spinner } from '@/components/ui/Spinner'
import { Steps } from '@/components/ui/Steps'
import { Tooltip } from '@/components/ui/Tooltip'
import { api, errorMessage } from '@/lib/api'
import { bytes, relativeTime } from '@/lib/format'
import { keys } from '@/lib/queries'
import type { DBVersionInfo, MongoVersionInfo, MySQLVersionInfo, PGVersionInfo, RedisVersionInfo } from '@/lib/types'
import { useIsProjectAdmin } from '@/lib/workspace'
import type { ServiceContext } from '../service/ServicePage'
import { Anchor } from '../service/settings/fields'
import { RebuildDialog } from './RebuildDialog'
import { useStaged } from './useStaged'
import { useVersion } from './useVersion'
import { buildChange, imageWaits, modulesOf, nameOfImage, rebuildState, redisOffer, supportOf, unfinished, upgrades, versionName } from './versions'

/** On a phone, what a row has to say takes its whole width, and the controls go under it. */
const wide = 'max-sm:[&>span:first-child]:basis-full'

/** What a database runs, by its engine, and the way to a newer one. */
export function VersionRows({ ctx }: { ctx: ServiceContext }) {
  const info = useVersion(ctx)
  const d = info.data
  if (d && 'targets' in d) return <PostgresVersion ctx={ctx} info={d} readAt={info.dataUpdatedAt} />
  if (d && 'flavor' in d) {
    return (
      <InPlaceVersion
        ctx={ctx}
        info={d}
        name={d.flavor === 'mariadb' ? 'MariaDB' : 'MySQL'}
        does={(to) => [`It restarts on ${to} and converts its data.`, 'The only way back is that backup, in a new database.']}
      />
    )
  }
  if (d && 'compatibility' in d) {
    return (
      <>
        <InPlaceVersion
          ctx={ctx}
          info={d}
          name="MongoDB"
          does={(to) => [`It restarts on ${to}, with its data as it is.`, `You can go back to ${d.compatibility} until you finish the upgrade.`]}
        />
        <FinishUpgrade ctx={ctx} info={d} />
      </>
    )
  }
  if (d && 'modules' in d) return <RedisVersion ctx={ctx} info={d} />
  if (info.isError) {
    return (
      <Row title="Version" note={errorMessage(info.error)} tone="danger">
        <Button size="sm" onClick={() => void info.refetch()}>
          Try Again
        </Button>
      </Row>
    )
  }
  return <VersionRow ctx={ctx} info={d} value={info.isLoading ? <Skeleton className="h-3 w-28 animate-appear" /> : undefined} />
}

/**
 * The version, how long it gets security fixes to whoever points at it, and under it whatever is not
 * as it should be: what the row was given, an image that waits for a deploy, support that ends.
 */
function VersionRow({
  ctx,
  info,
  facts = [],
  value,
  children,
  ...row
}: {
  ctx: ServiceContext
  info?: DBVersionInfo
  /** What else to say to whoever points at it. */
  facts?: string[]
  value?: ReactNode
  note?: ReactNode
  tone?: 'danger'
  onPress?: () => void
  children?: ReactNode
}) {
  const { node } = ctx
  const support = supportOf(info?.support)
  const next = node.config.source.image ?? ''
  const waiting = imageWaits(node) && (info && nameOfImage(info.image) === nameOfImage(next) ? 'A newer image waits for a deploy' : `${nameOfImage(next)} waits for a deploy`)
  const note: { note?: string; tone?: 'change' | 'warning' } = row.note ? {} : waiting ? { note: waiting, tone: 'change' } : support?.ends ? { note: support.text, tone: 'warning' } : {}
  const more = [support && !support.ends && support.text, ...facts].filter(Boolean).join(' · ')
  const name = <span>{info ? versionName(info) : nameOfImage(node.deployment?.config.source.image ?? next)}</span>
  return (
    <Anchor id="version">
      <Row title="Version" value={value ?? (more ? <Tooltip content={more}>{name}</Tooltip> : name)} {...row} {...note} className={row.note || note.note ? `${wide} max-sm:[&>span:nth-child(2)]:flex-1` : undefined}>
        {children}
      </Row>
    </Anchor>
  )
}

function Busy({ children }: { children: ReactNode }) {
  return (
    <span className="flex items-center gap-2" role="status">
      <Spinner className="size-3.5" />
      {children}
    </span>
  )
}

function PostgresVersion({ ctx, info, readAt }: { ctx: ServiceContext; info: PGVersionInfo; readAt: number }) {
  const admin = useIsProjectAdmin(ctx.projectId)
  const [open, setOpen] = useState(false)
  const state = rebuildState(info.rebuild, readAt)
  const running = state?.is === 'running'
  const free = admin && !running && state?.is !== 'switched' && !imageWaits(ctx.node)
  const newer = info.targets.some((v) => v !== info.major)
  return (
    <>
      <VersionRow
        ctx={ctx}
        info={info}
        facts={[`Sorted ${info.codePoint ? 'by code point' : `as ${info.collation}`}`]}
        value={running ? <Busy>{state.title}</Busy> : undefined}
        note={running ? state.step : state?.is === 'failed' ? state.text : undefined}
        tone={state?.is === 'failed' ? 'danger' : undefined}
        // Going back is one step; there is nothing more to see of it.
        onPress={running && info.rebuild?.step !== 'rolling-back' ? () => setOpen(true) : undefined}
      >
        {free && (
          <Button size="sm" onClick={() => setOpen(true)}>
            {newer ? 'Upgrade…' : 'Rebuild…'}
          </Button>
        )}
      </VersionRow>
      {state?.is === 'switched' && <OldData ctx={ctx} info={info} title={state.title} note={state.problem ?? state.text} failed={!!state.problem} readAt={readAt} />}
      {free && info.updateImage && <NewerBuild ctx={ctx} info={info} />}
      <RebuildDialog ctx={ctx} info={info} readAt={readAt} open={open} onOpenChange={setOpen} />
    </>
  )
}

/** After a rebuild: the old data is there until it is finished, and can be put back until then. */
function OldData({ ctx, info, title, note, failed, readAt }: { ctx: ServiceContext; info: PGVersionInfo; title: string; note: string; failed: boolean; readAt: number }) {
  const { service } = ctx.node
  const envId = ctx.environment.id
  const qc = useQueryClient()
  const admin = useIsProjectAdmin(ctx.projectId)
  const [asking, setAsking] = useState<'back' | 'finish'>()
  const rb = info.rebuild!
  const what = upgrades(rb) ? 'upgrade' : 'rebuild'
  const answer = useMutation({
    mutationFn: (to: 'back' | 'finish') => (to === 'back' ? api.dbRebuildRollback(service.id, envId) : api.dbRebuildFinish(service.id, envId)),
    onSuccess: (now) => {
      setAsking(undefined)
      qc.setQueryData<DBVersionInfo>(keys.dbVersion(service.id, envId), (i) => i && { ...i, rebuild: now })
    },
  })
  return (
    <>
      <Row title={title} note={note} tone={failed ? 'danger' : undefined} className={wide}>
        {admin && (
          <>
            <Button size="sm" onClick={() => setAsking('back')}>
              Put Back…
            </Button>
            <Button size="sm" onClick={() => setAsking('finish')}>
              Finish…
            </Button>
          </>
        )}
      </Row>
      <ConfirmDialog
        open={asking === 'back'}
        onOpenChange={() => setAsking(undefined)}
        title={upgrades(rb) ? `Put ${service.name} Back on ${rb.doc.fromVersion}?` : `Put the Old Data of ${service.name} Back?`}
        description={`It restarts on the data from before the ${upgrades(rb) ? 'upgrade' : 'rebuild'}, ${relativeTime(rb.switchedAt, readAt)}. What was written since then is lost.`}
        confirmLabel="Put Back"
        danger
        loading={answer.isPending}
        onConfirm={() => answer.mutate('back')}
      />
      <ConfirmDialog
        open={asking === 'finish'}
        onOpenChange={() => setAsking(undefined)}
        title={`Finish the ${what === 'upgrade' ? 'Upgrade' : 'Rebuild'}?`}
        description={`The old data (${bytes(rb.doc.sizeBytes)}) is deleted and can no longer be put back.`}
        confirmLabel="Finish"
        loading={answer.isPending}
        onConfirm={() => answer.mutate('finish')}
      />
    </>
  )
}

/** Servera builds its image anew with each release: the same PostgreSQL, taken with the next deploy. */
function NewerBuild({ ctx, info }: { ctx: ServiceContext; info: PGVersionInfo }) {
  const staged = useStaged(ctx)
  const update = useMutation({ mutationFn: () => api.dbUpdateImage(ctx.node.service.id, ctx.environment.id), onSuccess: staged })
  return (
    <Row title="Newer image" value={buildChange(info.image, info.updateImage)}>
      <Button size="sm" loading={update.isPending} onClick={() => update.mutate()}>
        Update
      </Button>
    </Row>
  )
}

/** MySQL, MariaDB and MongoDB upgrade on the data they have: the newer server opens it. */
function InPlaceVersion({
  ctx,
  info,
  name,
  does,
}: {
  ctx: ServiceContext
  info: MySQLVersionInfo | MongoVersionInfo
  name: string
  /** What the deploy does after the backup, and the way back from it. */
  does: (to: string) => string[]
}) {
  const { service } = ctx.node
  const admin = useIsProjectAdmin(ctx.projectId)
  const staged = useStaged(ctx)
  const [open, setOpen] = useState(false)
  const [picked, setPicked] = useState<string>()
  const to = picked ?? info.upgrades[0]
  const upgrade = useMutation({
    mutationFn: () => api.dbUpgrade(service.id, ctx.environment.id, to),
    meta: { silent: true },
    onSuccess: () => {
      setOpen(false)
      staged()
    },
  })
  return (
    <>
      <VersionRow ctx={ctx} info={info}>
        {admin && to && !imageWaits(ctx.node) && (
          <Button size="sm" onClick={() => setOpen(true)}>
            Upgrade…
          </Button>
        )}
      </VersionRow>
      <DialogRoot
        open={open}
        onOpenChange={(o) => {
          setOpen(o)
          if (o) setPicked(undefined)
          upgrade.reset()
        }}
      >
        <DialogContent title={`Upgrade to ${name} ${to}`}>
          <div className="flex flex-col gap-6">
            {info.upgrades.length > 1 && (
              <Choices label="Version" className="grid gap-2 sm:grid-cols-2">
                {info.upgrades.map((v, i) => (
                  <Choice key={v} on={v === to} onSelect={() => setPicked(v)} title={`${name} ${v}`} badge={i === 0 ? 'Newest' : undefined} />
                ))}
              </Choices>
            )}
            <Steps>
              {[
                'Nothing changes until you deploy it.',
                'Then it is backed up first.',
                ...does(`${name} ${to}`),
              ]}
            </Steps>
            {upgrade.error && <ErrorState message={errorMessage(upgrade.error)} />}
          </div>
          <DialogFooter>
            <DialogCancel />
            <Button variant="primary" loading={upgrade.isPending} onClick={() => upgrade.mutate()}>
              Upgrade
            </Button>
          </DialogFooter>
        </DialogContent>
      </DialogRoot>
    </>
  )
}

/** After an upgrade MongoDB keeps its data as the older release has it, until it is told that all is well. */
function FinishUpgrade({ ctx, info }: { ctx: ServiceContext; info: MongoVersionInfo }) {
  const { service } = ctx.node
  const envId = ctx.environment.id
  const qc = useQueryClient()
  const admin = useIsProjectAdmin(ctx.projectId)
  const [asking, setAsking] = useState(false)
  const to = unfinished(info)
  const finish = useMutation({
    mutationFn: () => api.dbAction(service.id, envId, 'finish-upgrade'),
    onSuccess: () => {
      setAsking(false)
      void qc.invalidateQueries({ queryKey: keys.dbVersion(service.id, envId) })
    },
  })
  if (!to || imageWaits(ctx.node)) return null
  return (
    <>
      <Row title={`Upgrade to ${to}`} note={`You can go back to ${info.compatibility} until you finish it. Do that once your apps work.`} className={wide}>
        {admin && (
          <Button size="sm" onClick={() => setAsking(true)}>
            Finish…
          </Button>
        )}
      </Row>
      <ConfirmDialog
        open={asking}
        onOpenChange={setAsking}
        title={`Finish the Upgrade to ${to}?`}
        description={`Its data moves to the format of ${to}, and MongoDB ${info.compatibility} can no longer open it. Nothing restarts.`}
        confirmLabel="Finish"
        loading={finish.isPending}
        onConfirm={() => finish.mutate()}
      />
    </>
  )
}

function RedisVersion({ ctx, info }: { ctx: ServiceContext; info: RedisVersionInfo }) {
  const { service } = ctx.node
  const admin = useIsProjectAdmin(ctx.projectId)
  const staged = useStaged(ctx)
  const [asking, setAsking] = useState(false)
  const offer = redisOffer(info)
  const update = useMutation({
    mutationFn: () => api.dbUpdateImage(service.id, ctx.environment.id),
    onSuccess: () => {
      setAsking(false)
      staged()
    },
  })
  return (
    <>
      <VersionRow ctx={ctx} info={info}>
        {admin && offer && !imageWaits(ctx.node) && (
          <Button size="sm" onClick={() => setAsking(true)}>
            Update…
          </Button>
        )}
      </VersionRow>
      {info.modules.length > 0 && <Row title="Modules" value={<span className="block whitespace-normal max-sm:max-w-52 max-sm:text-right">{modulesOf(info.modules)}</span>} />}
      <ConfirmDialog
        open={asking}
        onOpenChange={setAsking}
        title={`Update ${service.name} to ${offer?.name}?`}
        description={`${offer?.brings ? `It brings ${offer.brings}. ` : ''}The next deploy restarts it on the new image. If that cannot load the data, it keeps running as it is.`}
        confirmLabel="Update"
        loading={update.isPending}
        onConfirm={() => update.mutate()}
      />
    </>
  )
}
