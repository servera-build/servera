import { useNavigate } from '@tanstack/react-router'
import { useEffect, useRef } from 'react'
import { toast } from 'sonner'
import type { DataLoss } from '@/lib/types'
import type { ServiceContext } from '../service/ServicePage'
import { backIn } from './losses'

/**
 * What was watched to its end on the database's page is said once: the row changes, or leaves without a
 * word. The copy's own page shows it by itself. A copy that has done its work is offered for deletion
 * with `onDone`, for as long as this page is there to ask.
 */
export function useLossNews({ projectId, environment, node }: ServiceContext, all: readonly DataLoss[] | undefined, onDone: ((copy: string) => void) | undefined) {
  const navigate = useNavigate()
  const before = useRef<readonly DataLoss[]>([])
  const offered = useRef<string | number>(undefined)
  const id = node.service.id
  useEffect(() => {
    for (const l of all ?? []) {
      if (l.serviceId !== id) continue
      const was = before.current.find((x) => x.id === l.id)
      const copy = l.copy?.serviceId
      if (was?.copy?.state === 'preparing' && l.copy?.state === 'ready' && copy) {
        toast.success(l.title.startsWith('The ') ? 'It is open again in a copy' : 'The tables are open again in a copy', { action: { label: 'Open the Copy', onClick: () => void navigate({ to: '/projects/$projectId', params: { projectId }, search: { env: environment.id, service: copy } }) } })
      }
      if (was?.bringBack?.state === 'running' && l.bringBack?.state === 'done') {
        offered.current = toast.success(backIn(l), { description: l.bringBack.detail || undefined, duration: 10_000, action: copy && onDone ? { label: 'Delete the Copy…', onClick: () => onDone(copy) } : undefined })
      }
    }
    if (all) before.current = all
  }, [all, navigate, projectId, environment.id, id, onDone])
  useEffect(() => () => void (offered.current && toast.dismiss(offered.current)), [])
}
