import { lazy, Suspense } from 'react'
import { MarkLoader } from '@/app/Logo'
import { Page } from '@/components/Page'
import { openPlace, volumePlaces, type ServiceTab } from '@/lib/places'
import type { CanvasService, Environment, Volume } from '@/lib/types'
import { userNames } from '@/lib/volumes'
import { useRuns } from '../backups/useProtection'
import { VolumeSettings } from './VolumeSettings'
import { VolumeUsage } from './VolumeUsage'

const Backups = lazy(() => import('../backups/Backups').then((m) => ({ default: m.Backups })))

/** A volume, up close, opened from the strip under its service's card. A shared one has one page, its owner's. */
export function VolumePage({ projectId, environment, services, node, volume, tab, onClose, onOpenService }: { projectId: string; environment: Environment; services: CanvasService[]; /** The service it belongs to. */ node: CanvasService; volume: Volume; tab: ServiceTab | undefined; onClose: () => void; onOpenService: (id: string) => void }) {
  const { service, config } = node
  const runs = useRuns(node)
  const at = { projectId, envId: environment.id, node, volume }
  // A database's volume is backed up as the database, in its own Backups.
  const place = openPlace(volumePlaces(service.kind === 'database'), tab)
  if (place === 'backups') {
    return (
      <Suspense fallback={<MarkLoader className="animate-appear" />}>
        <Backups subject={{ projectId, envId: environment.id, service, config, name: volume.name, isVolume: true, volumeId: volume.id, users: userNames(services, volume), ...runs, markPending: () => {} }} />
      </Suspense>
    )
  }
  return <Page>{place === 'settings' ? <VolumeSettings {...at} services={services} onDeleted={onClose} onOpenService={onOpenService} /> : <VolumeUsage {...at} />}</Page>
}
