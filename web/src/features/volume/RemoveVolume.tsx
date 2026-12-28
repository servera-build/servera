import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { MenuItem } from '@/components/ui/Menu'
import { api } from '@/lib/api'
import { keys } from '@/lib/queries'
import type { CanvasService, Volume } from '@/lib/types'
import { runsWith } from '@/lib/volumes'

/** Takes a shared volume away from one of the services beside its owner, in the menu of its row. */
export function RemoveItem({ node, volume, onSelect }: { node: CanvasService; volume: Volume; onSelect: () => void }) {
  const runs = runsWith(node, volume)
  return (
    <MenuItem disabled={runs} hint={runs ? `Stop ${node.service.name} first` : undefined} onSelect={onSelect}>
      Remove From {node.service.name}…
    </MenuItem>
  )
}

/** Asked first: nothing is deleted, but the service starts without the files. */
export function RemoveDialog({ asked, onClose, projectId, envId, volume, path, owner }: { /** The service it is taken from. */ asked: CanvasService | undefined; onClose: () => void; projectId: string; envId: string; volume: Volume; /** Where that service has it. */ path: string; owner: string }) {
  const qc = useQueryClient()
  // What it was about stays readable while the dialog closes.
  const [last, setLast] = useState({ asked, path })
  if (asked && (asked !== last.asked || path !== last.path)) setLast({ asked, path })
  const name = last.asked?.service.name
  const remove = useMutation({
    mutationFn: (serviceId: string) => api.deleteVolume(serviceId, envId, volume.id),
    onSuccess: () => {
      onClose()
      void qc.invalidateQueries({ queryKey: keys.canvas(projectId, envId) })
    },
  })
  return (
    <ConfirmDialog
      open={!!asked}
      onOpenChange={(o) => !o && onClose()}
      title={`Remove ${volume.name} From ${name}?`}
      description={`${name} starts without the files at ${last.path}. They stay with ${owner}.`}
      confirmLabel="Remove"
      loading={remove.isPending}
      onConfirm={() => asked && remove.mutate(asked.service.id)}
    />
  )
}
