// What was deleted and can still be put back (ADR 0100): the list, the way back, and the message
// after a delete that offers it.
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'
import { toast } from 'sonner'
import { api } from './api'
import { pluralize } from './format'
import { keys } from './queries'
import type { Deleted } from './types'

export const useDeleted = () => useQuery({ queryKey: keys.deleted, queryFn: api.deleted, staleTime: 30_000 })

/** What a delete dialog says about coming back, and the name it asks for when nothing does. */
export function useWayBack(name: string | undefined): { says: string; confirmText?: string } {
  const list = useDeleted()
  const hours = list.data?.keepHours
  if (hours === 0) return { says: 'It cannot be put back.', confirmText: name }
  if (hours === undefined) return { says: 'You can put it back later.' }
  return { says: `You can put it back for ${span(hours)}.` }
}

const span = (hours: number) => (hours === 168 ? 'a week' : hours % 24 === 0 ? pluralize(hours / 24, 'day') : pluralize(hours, 'hour'))

/** Ids this page deleted or put back itself: it has said so already. */
const own = new Set<string>()

/** Something is about to be deleted here, or was not after all: the news of it may be here before the answer. */
export const expectDeleted = (id: string, now = true) => void (now ? own.add(id) : own.delete(id))

const DAY = 86_400_000

/** The days something can still be put back, at a moment: 7 right after a week began (whatever this clock says), 1 on the last. */
export const daysLeft = (d: Pick<Deleted, 'deletedAt' | 'keptUntil'>, now: number) => Math.ceil((Date.parse(d.keptUntil) - Math.max(now, Date.parse(d.deletedAt))) / DAY)

/** " by Ayşe", or " with Ayşe's token" when a script or an agent did it in that person's name. */
export const deletedBy = (d: Deleted) => (d.deletedBy ? (d.byToken ? ` with ${d.deletedBy}'s token` : ` by ${d.deletedBy}`) : '')

async function putBack(qc: QueryClient, d: Pick<Deleted, 'id' | 'name'>) {
  own.add(d.id)
  const back = await api.putBack(d.id)
  await qc.invalidateQueries()
  // What ran starts again, and that takes a while: its page and its card say when it is online.
  const say = back.starting > 0 ? toast : toast.success
  say(`${d.name} is ${back.starting > 0 ? 'coming back' : 'back'}`, { description: back.notes.join(' ') || undefined, duration: back.notes.length ? 12_000 : undefined })
  return back
}

export function usePutBack() {
  const qc = useQueryClient()
  return useMutation({ mutationFn: (d: Pick<Deleted, 'id' | 'name'>) => putBack(qc, d) })
}

/** Says that something is gone, with the way back beside it. */
export function sayDeleted(qc: QueryClient, d: Pick<Deleted, 'id' | 'name'>, message = `${d.name} deleted`) {
  own.add(d.id)
  void qc.invalidateQueries({ queryKey: keys.deleted })
  const kept = qc.getQueryData<{ keepHours: number }>(keys.deleted)?.keepHours !== 0
  toast(message, {
    id: `deleted-${d.id}`,
    duration: 10_000,
    action: kept
      ? {
          label: 'Put Back',
          onClick: () => void toast.promise(putBack(qc, d), { loading: `Putting ${d.name} back…`, error: (e: unknown) => (e instanceof Error ? e.message : `${d.name} could not be put back`) }),
        }
      : undefined,
  })
}

/** What was deleted after everything seen so far: what lay in something that came back is listed again, but is old. */
export const deletedSince = (items: Deleted[], seen: number) => items.filter((d) => Date.parse(d.deletedAt) > seen)

/** Where the news of something is worth a message: on the list of projects, and in its own. */
export const concerns = (d: Pick<Deleted, 'projectId'>, path: string) => path === '/' || path.split('/')[2] === d.projectId

/** Says when someone else, or an agent holding a token, deletes something while this page is open. */
export function useDeletedNews(path: string) {
  const items = useDeleted().data?.items
  const putBack = usePutBack()
  const seen = useRef<number | null>(null)
  useEffect(() => {
    if (!items) return
    const before = seen.current
    seen.current = Math.max(before ?? 0, ...items.map((d) => Date.parse(d.deletedAt)))
    if (before === null) return // what was there when the page opened is not news
    for (const d of deletedSince(items, before)) {
      if (own.has(d.id) || !concerns(d, path)) continue
      const what = d.kind === 'project' ? d.name : `${d.name} in ${d.project}`
      toast(`${what} was deleted${deletedBy(d)}`, { id: `deleted-${d.id}`, duration: 10_000, action: { label: 'Put Back', onClick: () => putBack.mutate(d) } })
    }
  }, [items, putBack, path])
}
