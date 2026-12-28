import { useNavigate } from '@tanstack/react-router'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { MarkLoader } from '@/app/Logo'
import { projectRoute, type ProjectSearch } from '@/app/router'
import { useWindowActions } from '@/app/windowActions'
import { PageError } from '@/components/ui/EmptyState'
import { stageStyle } from '@/lib/stage'
import { setCurrentWorkspace } from '@/lib/workspace'
import type { ServiceTab } from '@/lib/places'
import { environmentAt, useCanvas, useProject } from '@/lib/queries'
import { findVolume } from '@/lib/volumes'
import { ServicePage } from '../service/ServicePage'
import { VolumePage } from '../volume/VolumePage'
import { Approach } from './Approach'
import { Gone } from './Gone'
import { MigrationPanel } from './MigrationPanel'
import { ProjectCanvas } from './ProjectCanvas'
import { useInstead } from './useInstead'
import { WaitingChanges } from './WaitingChanges'

/** The map lies under the bar too; what is said instead of it stands where any other page says it. */
const underBar = 'absolute inset-x-0 top-14 bottom-0'

export function ProjectPage() {
  const { projectId } = projectRoute.useParams()
  const search = projectRoute.useSearch()
  const navigate = useNavigate({ from: projectRoute.fullPath })
  const project = useProject(projectId)
  // Opening a project follows it into its workspace, so going back lists it with its neighbours.
  const workspaceId = project.data?.project.workspaceId
  useEffect(() => {
    if (workspaceId) setCurrentWorkspace(workspaceId)
  }, [workspaceId])
  const { add } = useWindowActions()

  const environments = useMemo(() => project.data?.environments ?? [], [project.data])
  const env = environmentAt(environments, search.env)
  const canvas = useCanvas(projectId, env?.id)
  // It is asked for every few seconds, and asking forgets what went wrong: that stays until it answers.
  const [failed, setFailed] = useState<{ env?: string; error: Error }>()
  if (canvas.error && canvas.error !== failed?.error) setFailed({ env: env?.id, error: canvas.error })
  const problem = !canvas.data && failed?.env === env?.id ? failed?.error : undefined
  const services = useMemo(() => canvas.data?.services ?? [], [canvas.data])
  const selected = services.find((s) => s.service.id === search.service)
  const { node: volumeOwner, volume } = findVolume(services, search.volume) ?? {}
  // Something the address names and the map does not have. It may have been made a moment ago, so only a second answer proves it gone.
  const wanted = search.volume ?? search.service
  const missing = wanted && canvas.data && !(search.volume ? volume : selected) ? wanted : undefined
  const [first, setFirst] = useState<{ missing: string; at: number }>()
  if (first?.missing !== missing) setFirst(missing ? { missing, at: canvas.dataUpdatedAt } : undefined)
  const gone = !!missing && first?.missing === missing && canvas.dataUpdatedAt > first.at
  const { refetch: askAgain } = canvas
  useEffect(() => {
    if (missing) void askAgain()
  }, [missing, askAgain])

  const envParam = search.env
  // Coming closer and going to another place are steps in the browser's history: Back returns to the page before.
  const go = useCallback(
    (to: Partial<ProjectSearch>) => void navigate({ search: { env: envParam, ...to } }),
    [navigate, envParam],
  )
  const set = useCallback(
    (patch: Partial<ProjectSearch>, replace = false) => void navigate({ search: (prev) => ({ ...prev, ...patch }), replace }),
    [navigate],
  )
  const back = useCallback(() => go({}), [go])
  const openService = useCallback((id: string, tab?: ServiceTab) => go({ service: id, tab }), [go])
  const openVolume = useCallback((id: string) => go({ volume: id }), [go])
  // A service that does not run has nothing to compare with, so its changes are known only from here:
  // the service that was edited, until it is deployed.
  const idle = selected && !selected.next && (!selected.deployment || selected.deployment.status === 'removed') ? selected.service.id : undefined
  const [edited, setEdited] = useState<string>()
  // One that was left without a source has nothing to deploy again.
  const sourced = !!selected && (!!selected.config.source.type || !!selected.deployment?.source.upload)
  if (edited && selected?.service.id === edited && (!idle || !sourced)) setEdited(undefined)
  const stage = useRef<HTMLDivElement>(null)
  const openKey = volume ? `volume:${volume.id}` : selected ? `service:${selected.service.id}` : undefined

  const instead = useInstead(projectId, search.env)
  if (instead) return <div className={underBar}>{instead}</div>

  return (
    <div className="absolute inset-0 overflow-hidden">
      {/* Behind a page it has no picture of its own: a view transition would show it over the page. */}
      <div ref={stage} className="absolute inset-0" style={stageStyle(!openKey)} inert={!!openKey}>
        {env && !missing && (
          <div className="pointer-events-none absolute top-16 right-3 left-3 z-20 flex flex-col items-stretch sm:right-auto sm:left-4 sm:items-start">
            <MigrationPanel projectId={projectId} environment={env} services={services} onSelect={openService} />
          </div>
        )}
        {problem ? (
          <div className={underBar}>
            <PageError page error={problem} onRetry={() => canvas.refetch()} />
          </div>
        ) : gone ? (
          <div className={underBar}>
            <Gone what={search.volume ? 'volume' : 'service'} action="Open the Map" onAction={() => void navigate({ search: { env: envParam }, replace: true })} />
          </div>
        ) : !canvas.data || !env || missing ? (
          <MarkLoader label="Loading canvas" />
        ) : (
          <ProjectCanvas
            projectId={projectId}
            environmentId={env.id}
            services={services}
            connections={canvas.data.connections}
            openId={selected?.service.id ?? volumeOwner?.service.id}
            onOpen={openService}
            onOpenVolume={openVolume}
            onCreate={add}
          />
        )}
      </div>

      <Approach openKey={openKey} stage={stage}>
        {volume && volumeOwner && env ? (
          <VolumePage
            key={volume.id}
            projectId={projectId}
            environment={env}
            services={services}
            node={volumeOwner}
            volume={volume}
            tab={search.tab}
            onClose={back}
            onOpenService={openService}
          />
        ) : selected && env ? (
          <ServicePage
            key={`${selected.service.id}:${env.id}`}
            projectId={projectId}
            environment={env}
            node={selected}
            allServices={services}
            tab={search.tab}
            onTabChange={(tab) => set({ tab, deployment: undefined })}
            terminal={!!search.terminal}
            onTerminalChange={(terminal) => set({ terminal: terminal || undefined }, !terminal)}
            deploymentId={search.deployment}
            onDeploymentChange={(id) => set({ deployment: id }, !id)}
            onClose={back}
            onEdited={() => setEdited(idle)}
            onSelectService={openService}
          />
        ) : null}
      </Approach>

      {env && (
        <WaitingChanges
          projectId={projectId}
          environmentId={env.id}
          services={services}
          service={selected}
          edited={!!idle && edited === idle}
          hidden={!!missing || !!volume || (!!selected && (!!search.terminal || !!search.deployment))}
          onDeployed={selected && (selected.service.kind === 'bucket' ? undefined : () => set({ tab: 'deployments' }))}
        />
      )}
    </div>
  )
}
