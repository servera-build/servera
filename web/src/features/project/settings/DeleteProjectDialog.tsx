import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { api } from '@/lib/api'
import { sayDeleted, useWayBack } from '@/lib/deleted'
import { keys, useProjects } from '@/lib/queries'
import type { Project, ProjectListItem } from '@/lib/types'
import { DeleteDialog } from './DeleteDialog'
import { whatStops } from './stops'

/** Deletes a project, which can be put back for a week (ADR 0100). */
export function DeleteProjectDialog({ project, open, onClose }: { project: Pick<Project, 'id' | 'name'>; open: boolean; onClose: () => void }) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const projects = useProjects().data
  const back = useWayBack(project.name)
  const del = useMutation({
    mutationFn: (skipFinalBackup: boolean) => api.deleteProject(project.id, project.name, skipFinalBackup),
    // The dialog shows a failure itself.
    meta: { silent: true },
    onSuccess: () => {
      onClose()
      // Home opens without it, before the list is fetched again.
      qc.setQueryData<ProjectListItem[]>(keys.projects, (list) => list?.filter((p) => p.id !== project.id))
      void qc.invalidateQueries({ queryKey: keys.projects })
      sayDeleted(qc, project)
      void navigate({ to: '/' })
    },
  })
  return (
    <DeleteDialog
      name={project.name}
      title={`Delete ${project.name}?`}
      description={whatStops(projects, project.id) + back.says}
      confirmText={back.confirmText}
      del={del}
      open={open}
      onClose={onClose}
    />
  )
}
