import { useQuery } from '@tanstack/react-query'
import { Link, useRouterState } from '@tanstack/react-router'
import { api } from '@/lib/api'
import { SETTINGS_NAMES, settingsPane } from '@/lib/places'
import { keys, useIsAdmin } from '@/lib/queries'
import { Bar } from './Bar'
import { placeLink } from './barStyles'
import { usePageTitle } from './usePageTitle'
import { useShown } from './useShown'
import { WorkspaceSwitcher } from './WorkspaceSwitcher'

/** Pages that are reached from a place and are not in the bar. */
const PAGES: Record<string, string> = { '/new': 'New Project', '/import/compose': 'Compose File', '/import/railway': 'Move from Railway', '/import/dokploy': 'Move from Dokploy' }

// Adding a project belongs to Projects, whatever its address.
const placeOf = (path: string) => (path.startsWith('/servers') ? 'servers' : path.startsWith('/settings') ? 'settings' : 'projects')

/** The bar outside a project: everything you have, the servers it runs on, and Settings. */
export function HomeBar() {
  const isAdmin = useIsAdmin()
  const shown = useShown().pathname
  const going = useRouterState({ select: (s) => s.location.pathname })
  // The words answer the press; on the way into a project they stay.
  const place = placeOf(going.startsWith('/projects/') ? shown : going)
  const [, area, rest] = shown.split('/')
  const server = useQuery({ queryKey: keys.nodes, queryFn: api.nodes, enabled: area === 'servers' && !!rest }).data?.find((n) => n.id === rest)
  usePageTitle(...(area === 'servers' ? [server?.name, 'Servers'] : area === 'settings' ? [SETTINGS_NAMES[settingsPane(rest)], 'Settings'] : [PAGES[shown] ?? 'Projects']))
  return (
    <Bar
      label="Servera"
      path={<WorkspaceSwitcher />}
      places={
        <>
          <Link to="/" {...placeLink(place === 'projects')}>
            Projects
          </Link>
          {/* Servers are the installation's: its administrator's place (ADR 0042). */}
          {isAdmin && (
            <Link to="/servers" {...placeLink(place === 'servers')}>
              Servers
            </Link>
          )}
          <Link to="/settings/$pane" params={{ pane: 'you' }} {...placeLink(place === 'settings')}>
            Settings
          </Link>
        </>
      }
    />
  )
}
