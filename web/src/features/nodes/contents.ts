import type { LinkProps } from '@tanstack/react-router'
import { bytes, cores, listed, pluralize } from '@/lib/format'
import type { ClusterNode, NodeContents, NodeService, NodeVolume } from '@/lib/types'
import { diskUsed, type Measure } from './node'

/** One thing on a server and how much of the measure it takes. */
export interface Taker {
  key: string
  name: string
  /** What it belongs to, in grey: its project, and its environment where that is not production. */
  of?: string
  /** What its icon is made of, where it is a service or belongs to one. */
  service?: Pick<NodeService, 'serviceKind' | 'serviceTemplate' | 'serviceIcon' | 'sourceType' | 'repo' | 'image'>
  /** What it is where it is not a service. */
  other?: 'volume' | 'container' | 'kept' | 'rest'
  /** How much, for the order; undefined when it is not known. */
  amount: number | undefined
  figure: string
  /** How much of the whole server that is, in percent. */
  share?: number
  /** Said only when it is not simply online. */
  trouble?: { text: string; tone: 'danger' | 'warning' | 'neutral' }
  to?: LinkProps
}

export const belongs = (x: { projectName: string; environmentName: string }) => (x.environmentName === 'production' ? x.projectName : `${x.projectName} · ${x.environmentName}`)

function wellness(s: NodeService): Taker['trouble'] {
  const again = s.restarts > 0 ? `, restarted ${s.restarts === 1 ? 'once' : `${s.restarts} times`}` : ''
  if (s.state === 'failed') return { text: `Down${again}`, tone: 'danger' }
  if (s.state === 'exited') return { text: 'Stopped', tone: 'neutral' }
  if (s.state === 'starting') return { text: `Starting${again}`, tone: 'warning' }
  if (s.healthy < s.containers) return { text: `${s.healthy} of ${s.containers} online${again}`, tone: 'warning' }
  // Its figure is what they take together.
  return s.containers > 1 ? { text: pluralize(s.containers, 'container'), tone: 'neutral' } : undefined
}

/** What runs beside the services; an older agent tells only of builds and jobs. */
const containers = (c: NodeContents) => c.containers ?? c.others

/** What takes a server's memory or CPU, the largest first, and at the end what runs in no container. */
function services(n: ClusterNode, c: NodeContents, measure: 'cpu' | 'memory'): Taker[] {
  const amount = (x: { cpuPercent: number; memoryBytes: number }) => (measure === 'cpu' ? x.cpuPercent / 100 : x.memoryBytes)
  const figure = (v: number) => (!n.online ? '' : measure === 'cpu' ? cores(v) : bytes(v))
  const list: Taker[] = c.services.map((s) => ({
    key: `${s.serviceId}${s.environmentId}`,
    name: s.serviceName,
    of: belongs(s),
    service: s,
    amount: amount(s),
    figure: s.state === 'exited' ? '' : figure(amount(s)),
    trouble: n.online ? wellness(s) : undefined,
    to: { to: '/projects/$projectId', params: { projectId: s.projectId }, search: { env: s.environmentId, service: s.serviceId } },
  }))
  if (!n.online) return list.sort((a, b) => a.name.localeCompare(b.name))
  for (const o of containers(c)) list.push({ key: o.name, other: 'container', name: o.name, amount: amount(o), figure: figure(amount(o)) })
  list.sort(largest)
  const cap = n.capacity
  const used = measure === 'memory' ? cap?.memoryUsed : cap?.cpuPercent != null && cap.cpus ? (cap.cpuPercent / 100) * cap.cpus : undefined
  // Without the containers that are no service (an older agent) the rest would be theirs.
  if (used != null && c.containers) {
    const rest = Math.max(0, used - sum(list))
    list.push({ key: 'rest', other: 'rest', name: 'Outside containers', amount: rest, figure: figure(rest) })
  }
  return shared(list, measure === 'memory' ? cap?.memoryBytes : cap?.cpus)
}

const largest = (a: Taker, b: Taker) => (b.amount ?? 0) - (a.amount ?? 0) || a.name.localeCompare(b.name)
const sum = (list: Taker[]) => list.reduce((s, t) => s + (t.amount ?? 0), 0)
const shared = (list: Taker[], of: number | undefined) => (of ? list.map((t) => ({ ...t, share: ((t.amount ?? 0) / of) * 100 })) : list)

/** What a container wrote is listed from here on: nearly every one writes a few kilobytes. */
const WORTH_A_ROW = 1024 * 1024

/** What takes its disk: volumes, what containers wrote beside them, images and the build cache, then everything that has no name of its own. */
function volumes(n: ClusterNode, c: NodeContents): Taker[] {
  const several = (v: NodeVolume) => !!v.serviceId && c.volumes.filter((o) => o.serviceId === v.serviceId && o.environmentId === v.environmentId).length > 1
  const list: Taker[] = c.volumes
    .map((v) => ({
      key: v.id,
      other: 'volume' as const,
      name: v.serviceName || v.name,
      of: [belongs(v), several(v) && v.mountPath].filter(Boolean).join(' · '),
      service: v.serviceId ? v : undefined,
      amount: v.usedBytes,
      figure: bytes(v.usedBytes),
      trouble: v.serviceId ? undefined : ({ text: 'No service uses it', tone: 'neutral' } as const),
      to: v.serviceId ? ({ to: '/projects/$projectId', params: { projectId: v.projectId }, search: { env: v.environmentId, volume: v.id } } satisfies LinkProps) : undefined,
    }))
  const wrote = (key: string, name: string, amount: number, more: Partial<Taker>) => amount >= WORTH_A_ROW && list.push({ key: `wrote${key}`, name, amount, figure: bytes(amount), ...more })
  for (const s of c.services)
    wrote(`${s.serviceId}${s.environmentId}`, s.serviceName, s.diskBytes, {
      of: `${belongs(s)} · outside volumes`,
      service: s,
      to: { to: '/projects/$projectId', params: { projectId: s.projectId }, search: { env: s.environmentId, service: s.serviceId } },
    })
  for (const o of containers(c)) wrote(o.name, o.name, o.diskBytes, { other: 'container', of: 'outside volumes' })
  const kept = (key: string, name: string, amount: number) => amount > 0 && list.push({ key, other: 'kept', name, amount, figure: bytes(amount) })
  if (c.disk) {
    kept('images', 'Images', c.disk.images)
    kept('cache', 'Build cache', c.disk.buildCache)
    kept('system', 'Servera’s own data', c.disk.system)
    kept('volumes', 'Volumes of other software', c.disk.otherVolumes)
  }
  list.sort(largest)
  const used = diskUsed(n)
  if (used != null) {
    const rest = Math.max(0, used - sum(list))
    list.push({ key: 'rest', other: 'rest', name: 'Everything else', amount: rest, figure: bytes(rest) })
  }
  return shared(list, n.capacity?.diskBytes)
}

export const FEW = 10

/** The largest of them, and always the one with this key: its button must not have to be looked for. */
export const largestFew = (list: Taker[], always?: string) => (list.length <= FEW + 1 ? list : list.filter((t, i) => i < FEW || t.key === always))

/** What goes for good when a server that nothing uses any more is removed; nothing when nothing does. */
export function lostWith({ deleted, onlyBackups }: Pick<NodeContents, 'deleted' | 'onlyBackups'>): string {
  const backups = onlyBackups > 0 && `${pluralize(onlyBackups, 'backup')} without a copy elsewhere ${onlyBackups === 1 ? 'goes' : 'go'} with it`
  const names = deleted.length > 3 ? `${deleted.length} deleted things` : listed(deleted)
  const back = names && `${names} can no longer be put back`
  const said = [backups, back].filter(Boolean).join(', and ')
  return said && `${said}.`
}

/**
 * What stops deploying when this build server is one no longer, as it is the last: the services that are
 * set to use one, without their names while they are not known.
 */
export function buildsLost(n: ClusterNode, servers: ClusterNode[], c: Pick<NodeContents, 'buildsFor'> | undefined): string {
  if (!n.buildServer || servers.some((s) => s.buildServer && s.id !== n.id)) return ''
  if (!c) return 'What is built on it cannot be deployed until there is another build server.'
  const names = c.buildsFor
  if (!names.length) return ''
  const who = listed(names.length > 4 ? [...names.slice(0, 3), `${names.length - 3} others`] : names)
  return names.length === 1 ? `${who} is built on it. It cannot be deployed until there is another build server.` : `${who} are built on it. They cannot be deployed until there is another build server.`
}

export const takers = (n: ClusterNode, c: NodeContents, measure: Measure): Taker[] => (measure === 'disk' ? volumes(n, c) : services(n, c, measure))
