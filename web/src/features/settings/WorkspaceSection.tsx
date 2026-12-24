import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { Pencil, Plus, Trash2 } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'
import { NewWorkspaceDialog } from '@/app/NewWorkspaceDialog'
import { Group, Row } from '@/components/Pane'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { MenuItem } from '@/components/ui/Menu'
import { api } from '@/lib/api'
import { pluralize } from '@/lib/format'
import { keys, projectTemplatesQuery, useIsAdmin, useProjects } from '@/lib/queries'
import type { Workspace } from '@/lib/types'
import { setCurrentWorkspace, useWorkspace } from '@/lib/workspace'
import { NamePictureDialog } from './NamePictureDialog'
import { TemplatesDialog } from './TemplatesDialog'

/**
 * The rest of Settings → People: the workspace itself (ADR 0042), how people sign in and what they
 * did, and a second workspace. Each row is there for who may use it.
 */
export function WorkspaceSection({ workspace }: { workspace: Workspace }) {
  const qc = useQueryClient()
  const isAdmin = useIsAdmin()
  const { workspaces } = useWorkspace()
  const projects = (useProjects().data ?? []).filter((p) => p.workspaceId === workspace.id).length
  // What the server would refuse is said before anybody asks.
  const kept = workspaces.length === 1 ? 'It is your only one' : projects > 0 ? `It has ${pluralize(projects, 'project')}` : undefined
  const manages = workspace.role === 'owner' || workspace.role === 'admin'
  const { data: templates } = useQuery({ ...projectTemplatesQuery(workspace.id), enabled: manages })
  const [open, setOpen] = useState<'workspace' | 'delete' | 'new' | 'templates'>()
  const close = () => setOpen(undefined)
  // With the last one the dialog goes, and does not come back with the next.
  if (open === 'templates' && templates && !templates.length) close()
  const save = useMutation({
    mutationFn: async ({ name, picture }: { name?: string; picture?: Blob | null }) => {
      if (picture) await api.setWorkspaceLogo(workspace.id, picture)
      if (picture === null) await api.deleteWorkspaceLogo(workspace.id)
      if (name) await api.renameWorkspace(workspace.id, name)
    },
    // The dialog shows a failure itself.
    meta: { silent: true },
    onSettled: () => qc.invalidateQueries({ queryKey: keys.me }),
  })
  if (!manages && !isAdmin) return null
  // Workspaces run on the installation's servers: its administrator makes them. Owners delete theirs.
  const more = (isAdmin || workspace.role === 'owner') && (
    <>
      {manages && (
        <MenuItem icon={<Pencil />} onSelect={() => setOpen('workspace')}>
          Name and Picture…
        </MenuItem>
      )}
      {isAdmin && (
        <MenuItem icon={<Plus />} onSelect={() => setOpen('new')}>
          New Workspace…
        </MenuItem>
      )}
      {workspace.role === 'owner' && (
        <MenuItem danger icon={<Trash2 />} disabled={!!kept} hint={kept} onSelect={() => setOpen('delete')}>
          Delete Workspace…
        </MenuItem>
      )}
    </>
  )
  return (
    <Group>
      <Row title="Workspace" value={<span className="block max-w-40 truncate sm:max-w-80">{workspace.name}</span>} onPress={manages ? () => setOpen('workspace') : undefined} menuLabel="More for the workspace" menu={more} />
      {isAdmin && <Row title="Sign-In" to={{ to: '/settings/$pane', params: { pane: 'sign-in' } }} />}
      {manages && <Row title="Activity Log" to={{ to: '/settings/$pane', params: { pane: 'activity' } }} />}

      {manages && !!templates?.length && <Row title="Templates" value={templates.length} onPress={() => setOpen('templates')} />}

      <TemplatesDialog open={open === 'templates'} onOpenChange={(o) => !o && close()} workspaceId={workspace.id} templates={templates ?? []} />
      <NamePictureDialog
        open={open === 'workspace'}
        onOpenChange={(o) => !o && close()}
        title="Name and Picture"
        name={workspace.name}
        picture={workspace.logo}
        maxLength={60}
        save={save.mutateAsync}
      />
      <DeleteWorkspace open={open === 'delete'} onOpenChange={(o) => !o && close()} workspace={workspace} />
      <NewWorkspaceDialog open={open === 'new'} onOpenChange={(o) => !o && close()} />
    </Group>
  )
}

/** The question before an empty workspace goes, for everybody in it. */
function DeleteWorkspace({ open, onOpenChange, workspace }: { open: boolean; onOpenChange: (open: boolean) => void; workspace: Workspace }) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { workspaces } = useWorkspace()
  const next = workspaces.find((w) => w.id !== workspace.id)
  const remove = useMutation({
    mutationFn: () => api.deleteWorkspace(workspace.id),
    onSuccess: async () => {
      if (next) setCurrentWorkspace(next.id)
      await qc.invalidateQueries({ queryKey: keys.me })
      onOpenChange(false)
      toast.success(`${workspace.name} deleted`)
      void navigate({ to: '/' })
    },
  })
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title={`Delete ${workspace.name}?`}
      description="Everyone in it loses it. It cannot be put back."
      confirmLabel="Delete"
      confirmText={workspace.name}
      danger
      loading={remove.isPending}
      onConfirm={() => remove.mutate()}
    />
  )
}
