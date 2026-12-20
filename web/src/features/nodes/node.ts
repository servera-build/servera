import { relativeTime } from '@/lib/format'
import type { ClusterNode, StorageHealth } from '@/lib/types'

export type Tone = 'success' | 'warning' | 'danger' | 'neutral' | 'change'

export const dotClass: Record<Tone, string> = {
  success: 'bg-success',
  warning: 'bg-warning',
  danger: 'bg-danger',
  neutral: 'bg-fg-subtle',
  change: 'bg-change',
}

/** Problems first (offline, waiting to join, a disk problem, not taking services), then by name. */
export function rank(n: ClusterNode) {
  const s = nodeState(n)
  const order: Record<string, number> = {
    offline: 0,
    pending: 1,
    disk: 2,
    mesh: 3,
    cordoned: 4,
    online: 5,
  }
  return order[s.id] ?? 6
}

/** Where a server stands, in words, with the tone of its dot. */
export function nodeState(n: ClusterNode): {
  id: 'pending' | 'offline' | 'disk' | 'mesh' | 'cordoned' | 'online'
  label: string
  tone: Tone
  detail?: string
} {
  if (n.status === 'pending')
    return {
      id: 'pending',
      label: 'Waiting to join',
      tone: 'neutral',
      detail: 'Run its join command on the machine.',
    }
  if (!n.online)
    return {
      id: 'offline',
      label: 'Offline',
      tone: 'danger',
      detail: n.lastSeenAt ? `Last seen ${relativeTime(n.lastSeenAt)}` : 'Never connected',
    }
  const disks = storageSummary(n.capacity?.storage)
  if (disks?.problem)
    return {
      id: 'disk',
      label: 'Disk problem',
      tone: 'warning',
      detail: disks.text,
    }
  // No handshake with these servers for minutes (ADR 0085): blocked UDP, or a machine behind a
  // router that joined as a public server.
  if (n.meshUnreachable?.length)
    return {
      id: 'mesh',
      label: 'No private network',
      tone: 'warning',
      detail: `Cannot reach ${n.meshUnreachable.join(', ')}. Check that UDP can leave this machine, and that a machine behind a router joined with --no-public-address.`,
    }
  if (!n.schedulable)
    return {
      id: 'cordoned',
      label: 'Not taking new services',
      tone: 'warning',
    }
  return { id: 'online', label: 'Online', tone: 'success' }
}

export function usage(n: ClusterNode) {
  const c = n.capacity ?? {}
  const diskUsed = c.diskBytes != null && c.diskFree != null ? c.diskBytes - c.diskFree : undefined
  return {
    cpuPct: c.cpuPercent,
    memPct: c.memoryUsed != null && c.memoryBytes ? (c.memoryUsed / c.memoryBytes) * 100 : undefined,
    diskPct: diskUsed != null && c.diskBytes ? (diskUsed / c.diskBytes) * 100 : undefined,
    diskUsed,
  }
}

/** A machine behind a router (ADR 0085): nothing on the internet reaches it. */
export const behindRouter = (n: Pick<ClusterNode, 'public'>) => n.public === false

/** The address a server is reached at from outside: its own, else the mesh endpoint's host. */
export function publicAddress(n: ClusterNode): string {
  if (behindRouter(n) || n.tunnel) return ''
  if (n.address) return n.address
  return n.meshEndpoint ? n.meshEndpoint.replace(/:\d+$/, '') : ''
}

export const meshAddress = (n: ClusterNode) => (n.meshIndex != null ? `10.127.0.${n.meshIndex}` : '')

/** The disks in a few words: problems first, otherwise what is healthy. Null without data. */
export function storageSummary(h: StorageHealth | undefined): { text: string; problem: boolean } | null {
  if (!h) return null
  const arrays = h.arrays ?? []
  const disks = h.disks ?? []
  const degraded = arrays.filter((a) => a.active < a.devices)
  const failing = disks.filter((d) => !d.passed || d.problem)
  if (degraded.length || failing.length) {
    const parts = [
      ...degraded.map((a) => `${a.name} degraded (${a.active} of ${a.devices} disks${a.sync ? `, ${a.sync}` : ''})`),
      ...failing.map((d) => `${d.device}: ${d.problem || 'failing'}`),
    ]
    return { text: parts.join(' · '), problem: true }
  }
  const raid = arrays.filter((a) => a.level.startsWith('raid') && a.level !== 'raid0')
  const parts = []
  if (raid.length) parts.push(`${raid[0].level.toUpperCase().replace('RAID', 'RAID ')} healthy`)
  if (disks.length) {
    const wear = Math.max(...disks.map((d) => d.wearPercent ?? 0))
    parts.push(`${disks.length} ${disks.length === 1 ? 'disk' : 'disks'} OK${wear ? `, ${wear}% worn` : ''}`)
  }
  return parts.length ? { text: parts.join(' · '), problem: false } : null
}

/** Where a server is, in a few words: its public address, or that it is behind a router. */
export const whereText = (n: ClusterNode) =>
  n.tunnel ? 'Cloudflare Tunnel' : behindRouter(n) ? 'Behind a router' : publicAddress(n) || meshAddress(n)
