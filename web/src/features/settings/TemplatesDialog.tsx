import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Trash2 } from 'lucide-react'
import { Row } from '@/components/Pane'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { DialogContent, DialogRoot } from '@/components/ui/Dialog'
import { IconButton } from '@/components/ui/IconButton'
import { api } from '@/lib/api'
import { useDialog } from '@/lib/dialog'
import { keys } from '@/lib/queries'
import type { ProjectTemplate } from '@/lib/types'

/** The workspace's saved templates (ADR 0124), for who may delete them. They are used from Add. */
export function TemplatesDialog({ open, onOpenChange, workspaceId, templates }: { open: boolean; onOpenChange: (open: boolean) => void; workspaceId: string; templates: ProjectTemplate[] }) {
  const qc = useQueryClient()
  const deleting = useDialog<ProjectTemplate>()
  const remove = useMutation({
    mutationFn: (id: string) => api.deleteProjectTemplate(workspaceId, id),
    onSuccess: async () => {
      deleting.close()
      await qc.invalidateQueries({ queryKey: keys.projectTemplates(workspaceId) })
    },
  })
  return (
    <DialogRoot open={open} onOpenChange={onOpenChange}>
      <DialogContent title="Templates" description="Projects of this workspace, saved to be created again.">
        <div className="pane divide-y divide-border overflow-hidden">
          {templates.map((t) => (
            <Row key={t.id} title={t.name} note={t.description || t.services.map((s) => s.name).join(', ')}>
              <IconButton label={`Delete ${t.name}`} size="sm" onClick={() => deleting.show(t)}>
                <Trash2 className="size-4" />
              </IconButton>
            </Row>
          ))}
        </div>
        <ConfirmDialog
          open={deleting.open}
          onOpenChange={(o) => !o && deleting.close()}
          title={`Delete ${deleting.item?.name}?`}
          description="It cannot be put back. Projects created from it stay as they are."
          confirmLabel="Delete"
          danger
          loading={remove.isPending}
          onConfirm={() => deleting.item && remove.mutate(deleting.item.id)}
        />
      </DialogContent>
    </DialogRoot>
  )
}
