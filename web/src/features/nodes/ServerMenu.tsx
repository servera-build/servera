import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { Ban, BrushCleaning, Hammer, CircleArrowUp, CircleCheck, Ellipsis, House, Info, Plus, SquareTerminal, Trash2, Truck } from 'lucide-react'
import { Group, Row } from '@/components/Pane'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { ErrorState } from '@/components/ui/EmptyState'
import { IconButton } from '@/components/ui/IconButton'
import { MenuContent, MenuItem, MenuRoot, MenuSeparator, MenuTrigger } from '@/components/ui/Menu'
import { api, errorMessage } from '@/lib/api'
import { useDialog, type DialogState } from '@/lib/dialog'
import { pluralize } from '@/lib/format'
import { withViewTransition } from '@/lib/motion'
import { keys } from '@/lib/queries'
import type { ClusterNode, DrainResult, NodeContents, NodeSummary, NodeVolume } from '@/lib/types'
import { JoinDialog } from './AddServerDialog'
import { buildsLost, lostWith } from './contents'
import { DetailsDialog } from './DetailsDialog'
import { EmptyDialog } from './Emptying'
import { useNodeNames } from './useHome'

/** What can be done with a server, behind ⋯, and the dialogs that ask or show. */
export function ServerMenu({
  node: n,
  several,
  canMove,
  contents,
  behind,
  move,
  remove,
  servers,
  onFreeSpace,
  onMoveHome,
  onAdd,
  onRemoved,
}: {
  node: ClusterNode
  /** There are servers besides this one. */
  several: boolean
  /** One of them can take its services now. */
  canMove: boolean
  contents: NodeContents | undefined
  /** There is a newer Servera for it. */
  behind: boolean
  /** Asked for by a problem on the page as well. */
  move: DialogState<void>
  remove: DialogState<void>
  servers: ClusterNode[]
  onFreeSpace: () => void
  /** Offered on a server that Servera itself can move to. */
  onMoveHome?: () => void
  /** Offered where there is no list to add one to. */
  onAdd?: () => void
  /** Leaves its page. */
  onRemoved: () => Promise<void>
}) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const details = useDialog()
  const join = useDialog()
  // For whom it builds comes before the list says that it does. Not waited for: a question closes at once.
  const refresh = () => void qc.invalidateQueries({ queryKey: keys.nodeContents(n.id) }).then(() => qc.invalidateQueries({ queryKey: keys.nodes }))
  const takes = useMutation({
    mutationFn: (change: { schedulable: boolean } | { buildServer: boolean }) => api.updateNode(n.id, change),
    onSuccess: refresh,
  })
  const stop = useDialog()
  const lost = buildsLost(n, servers, contents)
  const joining = n.status === 'pending'
  return (
    <>
      <MenuRoot>
        <MenuTrigger asChild>
          <IconButton label={`More for ${n.name}`} tooltip={false} className="bg-surface-2 hover:bg-surface-3">
            <Ellipsis className="size-[18px]" />
          </IconButton>
        </MenuTrigger>
        <MenuContent>
          {!joining && (
            <>
              <MenuItem icon={<Info />} onSelect={details.show}>
                Details
              </MenuItem>
              <MenuItem icon={<BrushCleaning />} disabled={!n.online} onSelect={onFreeSpace}>
                Free Up Space
              </MenuItem>
              {behind && (
                <MenuItem icon={<CircleArrowUp />} onSelect={() => void navigate({ to: '/settings/$pane', params: { pane: 'updates' } })}>
                  Update…
                </MenuItem>
              )}
              {n.buildServer ? (
                <>
                  <MenuSeparator />
                  <MenuItem icon={<Hammer />} disabled={takes.isPending} onSelect={() => (lost ? stop.show() : takes.mutate({ buildServer: false }))}>
                    Stop Using as Build Server{lost && '…'}
                  </MenuItem>
                </>
              ) : (several || !n.schedulable) && (
                <>
                  <MenuSeparator />
                  <MenuItem icon={n.schedulable ? <Ban /> : <CircleCheck />} disabled={takes.isPending} onSelect={() => takes.mutate({ schedulable: !n.schedulable })}>
                    {n.schedulable ? 'Stop Taking New Services' : 'Take New Services'}
                  </MenuItem>
                  {several && n.canBuild && (
                    <MenuItem icon={<Hammer />} disabled={takes.isPending} onSelect={() => takes.mutate({ buildServer: true })}>
                      Use as Build Server
                    </MenuItem>
                  )}
                </>
              )}
              {canMove && (
                <MenuItem icon={<Truck />} onSelect={move.show}>
                  Move Services…
                </MenuItem>
              )}
              {onMoveHome && (
                <MenuItem icon={<House />} onSelect={onMoveHome}>
                  Move Servera Here…
                </MenuItem>
              )}
            </>
          )}
          {!n.controlPlane && (
            <MenuItem icon={<SquareTerminal />} onSelect={join.show}>
              New Join Command…
            </MenuItem>
          )}
          {onAdd && (
            <>
              <MenuSeparator />
              <MenuItem icon={<Plus />} onSelect={onAdd}>
                Add Server…
              </MenuItem>
            </>
          )}
          {!n.controlPlane && (
            <>
              <MenuSeparator />
              <MenuItem icon={<Trash2 />} danger onSelect={remove.show}>
                Remove…
              </MenuItem>
            </>
          )}
        </MenuContent>
      </MenuRoot>

      <ConfirmDialog
        open={stop.open}
        onOpenChange={(o) => !o && stop.close()}
        title={`Stop Using ${n.name} as Build Server?`}
        description={lost}
        confirmLabel="Stop"
        loading={takes.isPending}
        onConfirm={() => takes.mutate({ buildServer: false }, { onSettled: stop.close })}
      />
      <DetailsDialog node={n} open={details.open} onOpenChange={(o) => !o && details.close()} />
      <MoveDialog key={`move${move.key}`} node={n} servers={servers} contents={contents} open={move.open} close={move.close} />
      <NewJoinCommand key={`join${join.key}`} node={n} open={join.open} close={join.close} />
      <RemoveDialog key={`remove${remove.key}`} node={n} contents={contents} builds={contents ? lost : ''} canMove={canMove} open={remove.open} close={remove.close} onMove={move.show} onRemoved={onRemoved} />
    </>
  )
}

/** Everything on a server moves to another one, its data with it. Off one that is away only what keeps none. */
function MoveDialog({ node: n, servers, ...rest }: { node: ClusterNode; servers: ClusterNode[]; contents: NodeContents | undefined; open: boolean; close: () => void }) {
  return n.online ? <EmptyDialog node={n} servers={servers} open={rest.open} close={rest.close} /> : <LeaveDialog node={n} {...rest} />
}

/** Moves what can move by itself, then names what stays: its data is on the server that does not answer. */
function LeaveDialog({ node: n, contents, open, close }: { node: ClusterNode; contents: NodeContents | undefined; open: boolean; close: () => void }) {
  const qc = useQueryClient()
  const move = useMutation({
    mutationFn: () => api.drainNode(n.id),
    // The dialog shows a failure itself.
    meta: { silent: true },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.nodes })
      void qc.invalidateQueries({ queryKey: keys.nodeContents(n.id) })
      void qc.invalidateQueries({ queryKey: keys.allCanvases })
    },
  })
  if (move.data) {
    return (
      <DialogRoot open={open} onOpenChange={(o) => !o && close()}>
        <DialogContent
          title={moved(move.data)}
          description={
            !move.data.needsVolumeMove.length
              ? 'Nothing new starts here until you let it.'
              : 'These keep data here. Bring it back, or restore their latest backup on another server.'
          }
        >
          <Staying names={move.data.needsVolumeMove} volumes={contents?.volumes ?? []} />
          <DialogFooter>
            <DialogCancel variant="primary" onClick={close}>Done</DialogCancel>
          </DialogFooter>
        </DialogContent>
      </DialogRoot>
    )
  }
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={(o) => !o && close()}
      title={`Move Services From ${n.name}?`}
      description="They are deployed on your other servers, and it takes no new ones. Services with a volume stay: their data is on it."
      confirmLabel="Move"
      loading={move.isPending}
      onConfirm={() => move.mutate()}
    >
      {move.error && <ErrorState message={errorMessage(move.error)} />}
    </ConfirmDialog>
  )
}

function moved(r: DrainResult): string {
  if (r.moved.length) return `${pluralize(r.moved.length, 'service')} ${r.moved.length === 1 ? 'is' : 'are'} moving`
  return r.needsVolumeMove.length ? 'Nothing could move by itself' : 'Nothing runs on it'
}

/** The services that keep data here, each leading to where it is moved. */
function Staying({ names, volumes }: { names: string[]; volumes: NodeVolume[] }) {
  const kept = volumes.flatMap((v) => (v.users ?? [v]).map(({ serviceId, serviceName }) => ({ ...v, serviceId, serviceName })))
  const rows = names.flatMap((name) => kept.filter((v) => v.serviceId && v.serviceName === name))
  const once = rows.filter((v, i) => rows.findIndex((o) => o.serviceId === v.serviceId && o.environmentId === v.environmentId) === i)
  const unknown = names.filter((name) => !once.some((v) => v.serviceName === name))
  if (names.length === 0) return null
  return (
    <Group>
      {once.map((v) => (
        <Row
          key={`${v.serviceId}${v.environmentId}`}
          title={
            <>
              {v.serviceName} <span className="ml-1 font-normal text-fg-muted">{v.projectName}</span>
            </>
          }
          to={{ to: '/projects/$projectId', params: { projectId: v.projectId }, search: { env: v.environmentId, service: v.serviceId ?? undefined, tab: 'settings', section: 'scale' } }}
        />
      ))}
      {unknown.map((name) => (
        <Row key={name} title={name} />
      ))}
    </Group>
  )
}

/** A new join command replaces the one before it: asked first, then shown once. */
function NewJoinCommand({ node: n, open, close }: { node: ClusterNode; open: boolean; close: () => void }) {
  const qc = useQueryClient()
  const issue = useMutation({
    mutationFn: () => api.rotateNodeToken(n.id),
    // The dialog shows a failure itself.
    meta: { silent: true },
    // It has lost its connection, whatever was read before: the command waits for it to come back.
    onSuccess: async () => {
      await qc.cancelQueries({ queryKey: keys.nodes, exact: true })
      qc.setQueryData<(NodeSummary | ClusterNode)[]>(keys.nodes, (list) => list?.map((x) => (x.id === n.id ? { ...x, online: false } : x)))
    },
  })
  if (issue.data) {
    return (
      <DialogRoot open={open} onOpenChange={(o) => !o && close()}>
        <JoinDialog join={issue.data} close={close} here />
      </DialogRoot>
    )
  }
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={(o) => !o && close()}
      title={`New Join Command for ${n.name}?`}
      description={n.status === 'pending' ? 'The one before it stops working.' : 'For when it was installed anew. What runs on it now loses its connection at once.'}
      confirmLabel="Show"
      loading={issue.isPending}
      onConfirm={() => issue.mutate()}
    >
      {issue.error && <ErrorState message={errorMessage(issue.error)} />}
    </ConfirmDialog>
  )
}

function RemoveDialog({
  node: n,
  contents,
  builds,
  canMove,
  open,
  close,
  onMove,
  onRemoved,
}: {
  node: ClusterNode
  contents: NodeContents | undefined
  /** What cannot be deployed without it. */
  builds: string
  canMove: boolean
  open: boolean
  close: () => void
  onMove: () => void
  onRemoved: () => Promise<void>
}) {
  const qc = useQueryClient()
  const remove = useMutation({
    mutationFn: () => api.deleteNode(n.id),
    // The dialog shows a failure itself.
    meta: { silent: true },
    onSuccess: async () => {
      close()
      await onRemoved()
      // Its row leaves in place, before the list is read again.
      withViewTransition(() => qc.setQueryData<(NodeSummary | ClusterNode)[]>(keys.nodes, (list) => list?.filter((x) => x.id !== n.id)))
      void qc.invalidateQueries({ queryKey: keys.nodes })
    },
  })
  // A name that leads to a server stops with it.
  const names = useNodeNames(n.id, open && n.status !== 'pending' && !n.controlPlane)
  const leads = [...new Set(names.data?.names.map((v) => v.record))]
  const unread = names.data?.unread ?? []
  const services = contents?.services.length ?? n.services
  const volumes = contents?.volumes.length ?? n.volumes
  if (services + volumes > 0) {
    const holds = [services && pluralize(services, 'service'), volumes && pluralize(volumes, 'volume')].filter(Boolean).join(' and ')
    const one = services + volumes === 1
    // Data is copied off a server that answers, never off one that is away.
    const stuck = !n.online && volumes > 0
    const movable = canMove && !stuck
    const first = stuck
      ? 'Data is moved only while the server is online: bring it back, or delete what keeps data on it.'
      : movable
        ? `Move ${one ? 'it' : 'them'} to another server first.`
        : `No other server can take ${one ? 'it' : 'them'} now.`
    return (
      <DialogRoot open={open} onOpenChange={(o) => !o && close()}>
        <DialogContent title={`${n.name} Is Still in Use`} description={`${holds} ${one ? 'is' : 'are'} on it. ${first}`}>
          <DialogFooter>
            <DialogCancel onClick={close}>{movable ? 'Cancel' : 'Close'}</DialogCancel>
            {movable && (
              <Button
                variant="primary"
                onClick={() => {
                  close()
                  onMove()
                }}
              >
                Move Services…
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </DialogRoot>
    )
  }
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={(o) => !o && close()}
      title={`Remove ${n.name}?`}
      description={n.status === 'pending' ? 'Its join command stops working.' : `It leaves this Servera. ${(contents && lostWith(contents)) || 'To have it back, add it again.'}`}
      confirmLabel="Remove"
      danger
      // Not before it is known what goes with it.
      loading={remove.isPending || (n.status !== 'pending' && (!contents || names.isPending))}
      onConfirm={() => remove.mutate()}
    >
      {builds && <p className="text-body leading-relaxed text-danger">{builds}</p>}
      {leads.length > 0 && <p className="text-body leading-relaxed text-danger">{lead(leads)} still {leads.length === 1 ? 'leads' : 'lead'} here and will stop working.</p>}
      {(unread.length > 0 || names.isError) && (
        <p className="text-body leading-relaxed text-danger">Could not check whether {unread.length > 0 ? lead(unread) : 'names'} still {unread.length === 1 ? 'leads' : 'lead'} here.</p>
      )}
      {remove.error && <ErrorState message={errorMessage(remove.error)} />}
    </ConfirmDialog>
  )
}

const lead = (names: string[]) => (names.length > 3 ? `${names.length} names` : names.join(', ').replace(/, ([^,]*)$/, ' and $1'))
