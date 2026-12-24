import { useQueryClient } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { LogoPicker } from '@/components/LogoPicker'
import { NameRow } from '@/components/NameRow'
import { ActionRow, Group, Groups, Row } from '@/components/Pane'
import { ProjectLogo } from '@/components/ProjectLogo'
import { RecentlyDeletedDialog } from '@/features/deleted/RecentlyDeleted'
import { api } from '@/lib/api'
import { useDeleted } from '@/lib/deleted'
import { useDialog } from '@/lib/dialog'
import { keys } from '@/lib/queries'
import type { Project } from '@/lib/types'
import { useWorkspace } from '@/lib/workspace'
import { DeleteProjectDialog } from './DeleteProjectDialog'
import { MoveProjectDialog } from './MoveProjectDialog'
import { SaveTemplateDialog } from './SaveTemplateDialog'

/** What a project is called and looks like, where it is, what it has (`children`), and its end. */
export function GeneralSection({ project, children }: { project: Project; children: ReactNode }) {
  const qc = useQueryClient()
  const { workspaces } = useWorkspace()
  const here = workspaces.find((w) => w.id === project.workspaceId)
  const admin = here?.role === 'owner' || here?.role === 'admin'
  // Only the workspaces its admin may put it into.
  const elsewhere = admin ? workspaces.filter((w) => w !== here && (w.role === 'owner' || w.role === 'admin')) : []
  const deleted = useDeleted()
  const gone = deleted.data?.items.filter((d) => d.projectId === project.id).length ?? 0
  const moving = useDialog()
  const saving = useDialog()
  const deleting = useDialog()
  const recent = useDialog()
  const refresh = () => Promise.all([qc.invalidateQueries({ queryKey: keys.project(project.id) }), qc.invalidateQueries({ queryKey: keys.projects })])
  return (
    <Groups>
      <Group>
        {admin ? <NameRow name={project.name} maxLength={80} onSave={(name) => api.updateProject(project.id, { name }).then(refresh)} /> : <Row title="Name" value={project.name} />}
        {admin ? (
          <LogoPicker
            logo={project.logo}
            upload={(png) => api.setProjectLogo(project.id, png).then(refresh)}
            remove={() => api.deleteProjectLogo(project.id).then(refresh)}
          />
        ) : (
          project.logo && (
            <Row title="Icon">
              <ProjectLogo logo={project.logo} size="lg" />
            </Row>
          )
        )}
        {elsewhere.length > 0 && <Row title="Workspace" value={here?.name} onPress={moving.show} />}
        {admin && <ActionRow onPress={saving.show}>Save as Template…</ActionRow>}
      </Group>
      {children}
      {/* Whole or not at all: nothing in it moves when the count arrives. */}
      {!deleted.isPending && (here?.role === 'owner' || gone > 0 || recent.open) && (
        <Group>
          {(gone > 0 || recent.open) && <Row title="Recently Deleted" value={gone} onPress={recent.show} />}
          {here?.role === 'owner' && (
            <ActionRow danger onPress={deleting.show}>
              Delete Project…
            </ActionRow>
          )}
        </Group>
      )}
      <MoveProjectDialog key={`move-${moving.key}`} project={project} from={here?.name} to={elsewhere} open={moving.open} onClose={moving.close} />
      <SaveTemplateDialog key={`save-${saving.key}`} project={project} open={saving.open} onClose={saving.close} />
      <DeleteProjectDialog key={`delete-${deleting.key}`} project={project} open={deleting.open} onClose={deleting.close} />
      <RecentlyDeletedDialog project={project.id} open={recent.open} onOpenChange={(o) => !o && recent.close()} />
    </Groups>
  )
}
