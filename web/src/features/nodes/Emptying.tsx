import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { Dot, Group, Row } from '@/components/Pane'
import { Button } from '@/components/ui/Button'
import { Choice, Choices } from '@/components/ui/Choice'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { ErrorState } from '@/components/ui/EmptyState'
import { api, errorMessage } from '@/lib/api'
import { keys } from '@/lib/queries'
import type { ClusterNode, NodeEmptying, NodeVolume } from '@/lib/types'
import { mounts } from '@/lib/volumes'
import { publicAddress, takesWork } from './node'

/** Where everything on a server goes, asked only when there is a choice. */
export function EmptyDialog({ node: n, servers, open, close }: { node: ClusterNode; servers: ClusterNode[]; open: boolean; close: () => void }) {
  const qc = useQueryClient()
  // The one Servera runs on first: it is the one that stays.
  const takers = servers.filter((s) => s.id !== n.id && takesWork(s)).sort((a, b) => Number(b.controlPlane) - Number(a.controlPlane))
  const [chosen, choose] = useState<string>()
  // One that was chosen and went away is waited for: another never takes its place unasked.
  const to = chosen ? takers.find((s) => s.id === chosen) : takers[0]
  const start = useMutation({
    mutationFn: () => api.emptyNode(n.id, to!.id),
    // The dialog shows a failure itself.
    meta: { silent: true },
    onSuccess: async () => {
      void qc.invalidateQueries({ queryKey: keys.nodes })
      void qc.invalidateQueries({ queryKey: keys.allCanvases })
      await qc.refetchQueries({ queryKey: keys.nodeContents(n.id) })
      close()
    },
  })
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={(o) => !o && close()}
      title={takers.length === 1 && to ? `Move Everything to ${to.name}?` : `Move Everything From ${n.name}?`}
      description="Services with data go one after the other, and each is away while its data is copied. Nothing new starts here."
      confirmLabel="Move"
      loading={start.isPending}
      onConfirm={() => to && start.mutate()}
    >
      {(takers.length > 1 || (takers.length === 1 && !to)) && (
        <Choices label="Where to" className="grid gap-2">
          {takers.map((s) => (
            <Choice key={s.id} on={s.id === to?.id} onSelect={() => choose(s.id)} title={s.name} badge={publicAddress(s)} />
          ))}
        </Choices>
      )}
      {start.error && <ErrorState message={errorMessage(start.error)} />}
    </ConfirmDialog>
  )
}

/** How far the move of everything is, and what could not move, each with why. */
export function EmptyingRows({ node: n, emptying: e, volumes }: { node: ClusterNode; emptying: NodeEmptying; volumes: NodeVolume[] }) {
  const qc = useQueryClient()
  const stop = useMutation({ mutationFn: () => api.stopEmptying(n.id), onSettled: () => void qc.invalidateQueries({ queryKey: keys.nodeContents(n.id) }) })
  const running = e.state === 'running'
  // What was moved by hand since is no longer worth a word.
  const left = e.left.filter((l) => volumes.some((v) => mounts(l.serviceId, v) && v.environmentId === l.environmentId))
  if (!running && left.length === 0) return null
  const at = Math.min(e.total, e.moved + e.left.length + 1)
  return (
    <Group>
      {running && (
        <Row whole lead={<Dot tone="warning" className="animate-pulse-dot" />} title={`Moving ${e.now || 'everything'} to ${e.toName}, ${at} of ${e.total}`} note={e.detail}>
          <Button size="sm" loading={stop.isPending} onClick={() => stop.mutate()}>
            Stop
          </Button>
        </Row>
      )}
      {left.map((l) => {
        const v = volumes.find((v) => mounts(l.serviceId, v) && v.environmentId === l.environmentId)!
        return (
          <Row
            key={l.serviceId + l.environmentId}
            lead={<Dot tone="warning" />}
            title={`${l.name} stayed`}
            note={l.why}
            to={{ to: '/projects/$projectId', params: { projectId: v.projectId }, search: { env: v.environmentId, service: l.serviceId, tab: 'settings', section: 'scale' } }}
          />
        )
      })}
    </Group>
  )
}
