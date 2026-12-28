import { Link, useNavigate, useRouterState } from '@tanstack/react-router'
import { ChevronLeft } from 'lucide-react'
import { useEffect, useEffectEvent } from 'react'
import { cn } from '@/lib/cn'
import { openPlace, PROJECT_PANE_NAMES, projectPane, servicePlaces, volumePlaces } from '@/lib/places'
import { isTypingTarget, overlayOpen } from '@/lib/platform'
import { environmentAt, openingEnvironment, useCanvas, useProject } from '@/lib/queries'
import { findVolume } from '@/lib/volumes'
import { useCanDeploy } from '@/lib/workspace'
import type { ProjectSearch } from './router'
import { Bar, PathStep } from './Bar'
import { backLink, givesWay, keeps, pathLink, placeLink } from './barStyles'
import { EnvironmentPicker, ProjectPicker, ServicePicker } from './ProjectPickers'
import { usePageTitle } from './usePageTitle'
import { useShown } from './useShown'

const PLACES = { map: 'Services', logs: 'Logs', health: 'Health', settings: 'Settings' } as const
type ProjectPlace = keyof typeof PLACES

const placeOf = (path: string): ProjectPlace => {
  const rest = path.split('/')[3]
  return rest === 'health' || rest === 'logs' || rest === 'settings' ? rest : 'map'
}

/** The bar inside a project: its places, or those of the service or volume that is open in it. */
export function ProjectBar({ projectId }: { projectId: string }) {
  const navigate = useNavigate()
  const shown = useShown()
  const search = shown.search as ProjectSearch
  const going = useRouterState({ select: (s) => s.location.pathname })
  const project = useProject(projectId)
  const environments = project.data?.environments ?? []
  const env = environmentAt(environments, search.env)
  const canvas = useCanvas(projectId, env?.id)
  const services = canvas.data?.services ?? []
  const name = project.data?.project.name ?? ''
  const place = placeOf(shown.pathname)

  const held = place === 'map' ? findVolume(services, search.volume) : undefined
  const node = place !== 'map' ? undefined : search.volume ? held?.node : services.find((s) => s.service.id === search.service)
  // The address names a service before it is known which: its places are not the project's.
  const coming = !node && place === 'map' && !!(search.service || search.volume) && !canvas.data && !canvas.isError
  const inside = !!node || coming
  const volume = held?.volume
  const open = volume?.name ?? node?.service.name
  const deploys = useCanDeploy(projectId)
  const places = volume ? volumePlaces(node!.service.kind === 'database') : node ? servicePlaces(node.service, node.config.source.type === 'code', deploys) : []
  // An address may ask for one that is not offered: the page says why, and no other one is marked.
  const all = node && !volume ? servicePlaces(node.service, node.config.source.type === 'code') : places
  const current = node ? openPlace(all, search.tab) : undefined

  // The first place of a thing is the thing itself.
  const where = () => {
    if (!node) return place === 'map' ? undefined : place === 'settings' ? PROJECT_PANE_NAMES[projectPane(shown.pathname.split('/')[4])] : PLACES[place]
    if (search.terminal) return 'Terminal'
    if (search.deployment) return 'Deployment'
    return current === places[0].id ? undefined : all.find((p) => p.id === current)?.label
  }
  usePageTitle(...(name ? [where(), open ?? (place === 'settings' ? PLACES.settings : undefined), name] : project.isError ? ['Project'] : []))

  // Escape steps back, wherever in the project: from a service to its map, from there to all projects.
  const onKey = useEffectEvent((e: KeyboardEvent) => {
    if (e.key !== 'Escape' || e.repeat || e.defaultPrevented || isTypingTarget(e.target) || overlayOpen()) return
    // Also from one that is gone.
    if (inside || search.service || search.volume) void navigate({ to: '/projects/$projectId', params: { projectId }, search: { env: search.env } })
    else void navigate({ to: '/' })
  })
  useEffect(() => {
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  // The environment is part of the address only when it is not the one a project opens on, and never once it is gone.
  const to = { params: { projectId }, search: { env: project.data && !env ? undefined : search.env } }
  const several = environments.length > 1
  // The words answer the press, before the page behind them is there.
  const pressed = !inside && going.startsWith(`/projects/${projectId}`) ? placeOf(going) : place
  return (
    <Bar
      label={open ?? name}
      projectId={projectId}
      roomy={inside ? 'lg' : 'md'}
      back={
        inside ? (
          <Link to="/projects/$projectId" {...to} aria-label={`Back to ${name}`} className={cn(backLink, 'lg:hidden')}>
            <ChevronLeft />
          </Link>
        ) : (
          <Link to="/" aria-label="Back to Projects" className={cn(backLink, 'md:hidden')}>
            <ChevronLeft />
          </Link>
        )
      }
      path={
        name && (
          <>
            {inside ? (
              <Link to="/projects/$projectId" {...to} style={keeps(name, '5rem')} className={cn(pathLink, env?.preview ? givesWay.next : givesWay.first)}>
                <span className="truncate">{name}</span>
              </Link>
            ) : (
              <ProjectPicker projectId={projectId} name={name} environments={environments} environment={env} />
            )}
            {/* One environment needs no name: it is the project. On a phone it is in the project's menu. The title of a
                pull request gives way before the names around it, but not its number; where the environment is what is
                open, it is last. */}
            {env && several && (
              <span className={cn('hidden items-center', inside ? 'xl:flex' : 'sm:flex', env.preview ? cn('max-xl:shrink-0 xl:min-w-34', givesWay.first) : inside ? cn('min-w-20', givesWay.next) : 'min-w-0')}>
                <PathStep />
                <EnvironmentPicker projectId={projectId} environments={environments} current={env} quiet={!!node} />
              </span>
            )}
            {node && (
              <>
                <span className="hidden lg:inline">
                  <PathStep />
                </span>
                <ServicePicker
                  projectId={projectId}
                  env={search.env}
                  services={services}
                  current={node}
                  volume={volume}
                  // One that is not the usual one is named also where the path has no room.
                  environment={env?.id === openingEnvironment(environments)?.id ? undefined : env}
                />
              </>
            )}
          </>
        )
      }
      places={
        // The one place there is needs no word.
        coming || (node && places.length < 2) ? undefined : node ? (
          places.map((p) => (
            <Link
              key={p.id}
              to="/projects/$projectId"
              params={{ projectId }}
              search={{ env: search.env, service: search.service, volume: search.volume, tab: p.id === places[0].id ? undefined : p.id }}
              {...placeLink(p.id === current)}
            >
              {p.label}
            </Link>
          ))
        ) : (
          <>
            <Link to="/projects/$projectId" {...to} {...placeLink(pressed === 'map')}>
              {PLACES.map}
            </Link>
            <Link to="/projects/$projectId/logs" {...to} {...placeLink(pressed === 'logs')}>
              {PLACES.logs}
            </Link>
            <Link to="/projects/$projectId/health" {...to} {...placeLink(pressed === 'health')}>
              {PLACES.health}
            </Link>
            <Link to="/projects/$projectId/settings/$pane" params={{ projectId, pane: 'general' }} search={to.search} {...placeLink(pressed === 'settings')}>
              {PLACES.settings}
            </Link>
          </>
        )
      }
    />
  )
}
