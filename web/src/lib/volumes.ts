// A volume belongs to one service, its owner, and other apps of the environment may mount it beside it
// (ADR 0138). The map lists it for each of them, with the path it has there.
import { listed } from './format'
import type { CanvasService, UUID, Volume } from './types'

/** Whether a volume belongs to a service, rather than being shared with it. */
export const isOwn = ({ service }: CanvasService, v: Volume) => v.serviceId === service.id

/** A volume as its owner has it, whichever service led to it. */
export function findVolume(services: readonly CanvasService[], id: UUID | undefined): { node: CanvasService; volume: Volume } | undefined {
  for (const node of services) {
    const volume = node.volumes.find((v) => v.id === id && isOwn(node, v))
    if (volume) return { node, volume }
  }
}

/** The services that mount a volume, its owner first, with the path it has in each. */
export function usersOf(services: readonly CanvasService[], v: Volume): Array<{ node: CanvasService; mountPath: string }> {
  const users = v.users ?? [{ serviceId: v.serviceId, mountPath: v.mountPath }]
  return users.flatMap(({ serviceId, mountPath }) => {
    const node = services.find((s) => s.service.id === serviceId)
    return node ? [{ node, mountPath }] : []
  })
}

export const userNames = (services: readonly CanvasService[], v: Volume): string[] => usersOf(services, v).map(({ node }) => node.service.name)

/** Whether a service gets a volume only with its next deployment: one it was given since the last one, or a new one that is on no server yet. */
export function volumeWaits(node: CanvasService, v: Volume): boolean {
  const running = node.next ?? node.deployment
  if (!running || running.status === 'removed') return false
  if (isOwn(node, v)) return !v.nodeId
  const since = v.users?.find((u) => u.serviceId === node.service.id)?.since
  return !!since && Date.parse(since) > Date.parse(running.createdAt)
}

/** Whether a service runs with a volume, so that it has to be stopped before the volume is taken away. */
export const runsWith = (node: CanvasService, v: Volume) => (node.deployment?.status === 'active' || node.deployment?.status === 'moving') && !volumeWaits(node, v)

/** Only an app that stays up shares: the server refuses the others, each with its reason (sharedvolumes.go). */
const mayShare = ({ service, config }: CanvasService) => service.kind === 'app' && config.source.type !== 'code' && !config.deploy.cronSchedule

/** A volume another service can use too, and the name of the one it belongs to. */
export interface ShareableVolume {
  volume: Volume
  owner: string
}

/** The volumes of other services that this one can use too: none it has already, and none on another server than its own. */
export function volumesToShare(services: readonly CanvasService[], node: CanvasService): ShareableVolume[] {
  if (!mayShare(node)) return []
  const server = node.volumes.find((v) => v.nodeId)?.nodeId
  return services
    .filter((s) => s.service.id !== node.service.id && mayShare(s))
    .flatMap((s) => s.volumes.filter((v) => isOwn(s, v)).map((volume) => ({ volume, owner: s.service.name })))
    .filter(({ volume }) => !node.volumes.some((v) => v.id === volume.id) && (!server || !volume.nodeId || volume.nodeId === server))
}

/** Why a service with a shared volume cannot go to another server, and how it can; undefined where nothing is shared. */
export function whyItStays(services: readonly CanvasService[], node: CanvasService): string | undefined {
  const shared = node.volumes.find((v) => v.users)
  if (!shared) return undefined
  const names = userNames(services, shared)
  const [owner, ...others] = names
  return `${shared.name} is used by ${listed(names)}; a shared volume cannot move to another server yet. Remove it from ${listed(others)}, move ${owner}, and add it again.`
}

/** Whether a service mounts a volume, as a server lists it. */
export const mounts = (serviceId: UUID, v: { serviceId: UUID | null; users?: Array<{ serviceId: UUID }> }): boolean => v.serviceId === serviceId || !!v.users?.some((u) => u.serviceId === serviceId)
