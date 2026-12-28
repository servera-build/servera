import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { toast } from 'sonner'
import { ActionRow, Group, Groups, Row } from '@/components/Pane'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { Form } from '@/components/ui/Form'
import { Field, Select } from '@/components/ui/Input'
import { api } from '@/lib/api'
import { sayDeleted, useWayBack } from '@/lib/deleted'
import { listed } from '@/lib/format'
import { keys, useNodes } from '@/lib/queries'
import { moveProgress } from '@/lib/status'
import type { CanvasService, ClusterNode, NodeSummary, Volume } from '@/lib/types'
import { runsWith, usersOf, volumeWaits, whyItStays } from '@/lib/volumes'
import { useIsProjectAdmin } from '@/lib/workspace'
import { RemoveDialog, RemoveItem } from './RemoveVolume'

/** Which services mount a volume and where, and on which server it stands; moving it, and deleting it. A database's has no such page: the two are moved and deleted together, in the database's own Settings. */
export function VolumeSettings({ projectId, envId, services, node, volume, onDeleted, onOpenService }: { projectId: string; envId: string; services: CanvasService[]; node: CanvasService; volume: Volume; onDeleted: () => void; onOpenService: (id: string) => void }) {
  const { service, deployment } = node
  const admin = useIsProjectAdmin(projectId)
  const nodes = useNodes(10_000)
  const [open, setOpen] = useState<'move' | 'delete' | null>(null)
  const [removing, setRemoving] = useState<string>()
  const users = usersOf(services, volume)
  const [, ...beside] = users
  const taken = beside.find((u) => u.node.service.id === removing)
  const list = nodes.data ?? []
  const here = list.find((n) => n.id === volume.nodeId)
  const elsewhere = list.filter((n) => n.id !== volume.nodeId && n.online && n.schedulable)
  const stays = whyItStays(services, node)
  // The server moves a service with one volume only, and none that is shared.
  const others = stays || node.volumes.length > 1 ? [] : elsewhere
  // A move copies the data (ADR 0090): its deployment is on the new server already, and says each step.
  const moving = deployment?.status === 'moving' ? deployment : null
  const copied = moveProgress(moving?.statusDetail)
  const running = deployment?.status === 'active' || !!moving
  return (
    <Groups>
      {beside.length > 0 && (
        <Group title="Services">
          {users.map(({ node: user, mountPath }, i) => {
            const waits = volumeWaits(user, volume)
            return (
              <Row
                key={user.service.id}
                title={user.service.name}
                note={waits ? 'Not deployed yet' : i === 0 && 'The volume belongs to it'}
                tone={waits ? 'change' : undefined}
                value={<span className="font-mono text-caption">{mountPath}</span>}
                onPress={() => onOpenService(user.service.id)}
                menu={i > 0 && admin && <RemoveItem node={user} volume={volume} onSelect={() => setRemoving(user.service.id)} />}
                menuLabel={`More for ${user.service.name}`}
              />
            )
          })}
        </Group>
      )}
      <Group>
        {beside.length === 0 && (
          <>
            <Row title="Mounted at" value={<span className="font-mono">{volume.mountPath}</span>} />
            <Row title="Service" value={service.name} onPress={() => onOpenService(service.id)} />
          </>
        )}
        <Row
          title="Server"
          note={admin && !moving && elsewhere.length > 0 && stays}
          value={
            moving ? (
              <span className="text-warning">
                Moving to {list.find((n) => n.id === moving.nodeId)?.name ?? 'another server'}
                {copied !== null ? `, ${Math.round(copied * 100)}%` : '…'}
              </span>
            ) : (
              (here?.name ?? (nodes.isPending ? '' : 'None yet'))
            )
          }
        >
          {admin && !moving && others.length > 0 && (
            <Button size="sm" onClick={() => setOpen('move')}>
              {volume.nodeId ? 'Move…' : 'Choose…'}
            </Button>
          )}
        </Row>
      </Group>
      {admin && (
        <Group>
          {beside.length > 0 ? (
            <Row
              title={<span className="text-fg-muted">Delete Volume…</span>}
              value={`Remove it from ${listed(beside.map((u) => u.node.service.name))} first`}
              // The way there: what removes it, or the service that has to be stopped for that.
              onPress={() => (runsWith(beside[0].node, volume) ? onOpenService : setRemoving)(beside[0].node.service.id)}
            />
          ) : running && volume.nodeId ? (
            <Row title={<span className="text-fg-muted">Delete Volume…</span>} value={`Stop ${service.name} first`} />
          ) : (
            <ActionRow danger onPress={() => setOpen('delete')}>
              Delete Volume…
            </ActionRow>
          )}
        </Group>
      )}
      <MoveDialog open={open === 'move'} onClose={() => setOpen(null)} projectId={projectId} envId={envId} node={node} stored={!!volume.nodeId} from={here?.name} to={others} />
      <RemoveDialog asked={taken?.node} onClose={() => setRemoving(undefined)} projectId={projectId} envId={envId} volume={volume} path={taken?.mountPath ?? ''} owner={service.name} />
      <DeleteDialog open={open === 'delete'} onClose={() => setOpen(null)} envId={envId} node={node} volume={volume} onDeleted={onDeleted} />
    </Groups>
  )
}

function DeleteDialog({ open, onClose, envId, node: { service }, volume, onDeleted }: { open: boolean; onClose: () => void; envId: string; node: CanvasService; volume: Volume; onDeleted: () => void }) {
  const qc = useQueryClient()
  const back = useWayBack(volume.name)
  const remove = useMutation({
    mutationFn: () => api.deleteVolume(service.id, envId, volume.id),
    onSuccess: () => {
      onClose()
      sayDeleted(qc, volume)
      void qc.invalidateQueries({ queryKey: keys.allCanvases })
      onDeleted()
    },
  })
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={(o) => !o && onClose()}
      title={`Delete ${volume.name}?`}
      description={`${volume.nodeId ? `${service.name} starts without what it stored at ${volume.mountPath}.` : 'Nothing is stored on it yet.'} ${back.says}`}
      confirmLabel="Delete"
      confirmText={back.confirmText}
      danger
      loading={remove.isPending}
      onConfirm={() => remove.mutate()}
    />
  )
}

function MoveDialog({ open, onClose, projectId, envId, node: { service }, stored, from, to }: { open: boolean; onClose: () => void; projectId: string; envId: string; node: CanvasService; /** There is something to copy. */ stored: boolean; from?: string; to: Array<NodeSummary | ClusterNode> }) {
  const qc = useQueryClient()
  const [id, setId] = useState('')
  const target = to.find((n) => n.id === id) ?? to[0]
  const move = useMutation({
    mutationFn: (nodeId: string) => api.moveService(service.id, envId, nodeId),
    onSuccess: (r) => {
      onClose()
      if (!r.deploymentId) toast.success(`${service.name} is on ${r.node}`)
      void qc.invalidateQueries({ queryKey: keys.canvas(projectId, envId) })
      void qc.invalidateQueries({ queryKey: keys.serviceScoped(service.id, envId) })
      void qc.invalidateQueries({ queryKey: keys.nodes })
    },
  })
  return (
    <DialogRoot open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={stored ? `Move ${service.name}` : 'Choose a Server'}>
        <Form onSend={() => target && move.mutate(target.id)}>
          <Field label={stored ? 'To' : `${service.name} runs on`} htmlFor="move-to">
            <Select id="move-to" value={target?.id} onChange={(e) => setId(e.target.value)}>
              {to.map((n) => (
                <option key={n.id} value={n.id}>
                  {n.public ? n.name : `${n.name} (behind a router)`}
                </option>
              ))}
            </Select>
          </Field>
          <p className="mt-4 text-body leading-relaxed text-fg-muted">
            {stored ? (
              <>
                {service.name} stops while its volume is copied and checked, then starts on <Name>{target?.name}</Name>. The old copy stays on <Name>{from ?? 'its server'}</Name>.
              </>
            ) : (
              'It starts there when it is deployed.'
            )}
            {target && !target.public && ` While ${target.name} is off, ${service.name} is down.`}
          </p>
          <DialogFooter>
            <DialogCancel onClick={onClose} />
            <Button type="submit" variant="primary" loading={move.isPending}>
              {stored ? 'Move' : 'Choose'}
            </Button>
          </DialogFooter>
        </Form>
      </DialogContent>
    </DialogRoot>
  )
}

/** A server's name, never broken at its hyphen. */
const Name = ({ children }: { children: ReactNode }) => <span className="whitespace-nowrap">{children}</span>
