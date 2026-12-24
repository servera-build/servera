import { useQuery } from '@tanstack/react-query'
import { api } from '@/lib/api'
import { keys } from '@/lib/queries'
import type { ServiceContext } from '../ServicePage'

/** A newer image of the tag a service runs, once the server has found one (ADR 0029). */
export function useImageUpdate({ projectId, environment, node }: ServiceContext) {
  const { data } = useQuery({ queryKey: keys.imageUpdates(projectId, environment.id), queryFn: () => api.imageUpdates(projectId, environment.id) })
  const update = data?.find((u) => u.serviceId === node.service.id)
  // A deployment from before digests were recorded: what its server said it runs.
  const running = node.deployment?.status === 'active' ? (node.deployment.source.digest ?? update?.currentDigest) : undefined
  return { update, running }
}

/** What a deployment does before a database gets another image (ADR 0027). */
export const DATA_CHECK = 'The data is checked first: an image that cannot open it is refused, and the database keeps running.'
