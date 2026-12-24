import { useNavigate, useRouter } from '@tanstack/react-router'
import { ArrowRight, ExternalLink, Settings, Star, Trash2 } from 'lucide-react'
import { MenuItem } from '@/components/ui/Menu'
import { MenuAtPointer, type MenuAt } from '@/features/project/MapMenus'
import { DeleteProjectDialog } from '@/features/project/settings/DeleteProjectDialog'
import { useDialog } from '@/lib/dialog'
import { useToggleFavorite } from '@/lib/favorites'
import type { ProjectListItem } from '@/lib/types'
import { useWorkspace } from '@/lib/workspace'

/** A right-click on a project's card: where it leads, and what can be done to the project. */
export function ProjectMenu({ project: p, listed, ...at }: MenuAt & { project: ProjectListItem; listed: boolean }) {
  const navigate = useNavigate()
  const router = useRouter()
  const toggle = useToggleFavorite()
  const deleting = useDialog()
  const owner = useWorkspace().workspaces.find((w) => w.id === p.workspaceId)?.role === 'owner'
  const here = { to: '/projects/$projectId', params: { projectId: p.id }, search: {} } as const
  return (
    <>
      <MenuAtPointer {...at}>
        {(does) => (
          <>
            <MenuItem icon={<ArrowRight />} onSelect={does(() => void navigate(here))}>
              Open
            </MenuItem>
            {/* The browser's own menu had it, and this one stands in its place. */}
            <MenuItem icon={<ExternalLink />} onSelect={does(() => window.open(router.buildLocation(here).href, '_blank', 'noopener'))}>
              Open in New Tab
            </MenuItem>
            <MenuItem icon={<Star />} onSelect={does(() => toggle(p))}>
              {p.favorite ? 'Remove from Favorites' : 'Add to Favorites'}
            </MenuItem>
            <MenuItem icon={<Settings />} onSelect={does(() => void navigate({ to: '/projects/$projectId/settings/$pane', params: { projectId: p.id, pane: 'general' }, search: {} }))}>
              Settings
            </MenuItem>
            {owner && (
              <MenuItem icon={<Trash2 />} danger onSelect={does(deleting.show)}>
                Delete Project…
              </MenuItem>
            )}
          </>
        )}
      </MenuAtPointer>
      <DeleteProjectDialog key={deleting.key} project={p} open={deleting.open && listed} onClose={deleting.close} />
    </>
  )
}
