import { useEffect, useEffectEvent, useRef, type RefObject } from 'react'
import type { Point } from './canvasLayout'

/** How long a finger rests until it has hold of what is under it, and how far it may tremble. */
const HOLD = 400
const STILL = 8

/**
 * Fingers on the map. One that moves takes the map along, wherever it starts, so nobody puts cards out
 * of their place by looking around. Held still it asks for the menu, as a right-click does, and going
 * on from there it takes the card along. A project's card on the list of them only has the menu.
 */
export function useHold(
  map: RefObject<HTMLElement | null>,
  on: {
    /** Held on a card, or on the ground. */
    ask: (at: Point, id?: string) => void
    /** The finger goes on: whether the card comes along. */
    lift?: (id: string) => boolean
    move?: (id: string, by: Point) => void
    drop?: (id: string) => void
  },
) {
  const finger = useRef<{ id?: string; from: Point; timer: ReturnType<typeof setTimeout>; held?: boolean; lifted?: boolean } | null>(null)

  const end = useEffectEvent((e?: TouchEvent) => {
    const f = finger.current
    finger.current = null
    if (!f) return
    clearTimeout(f.timer)
    if (f.held) e?.preventDefault() // it was no press, and the menu keeps the focus
    if (f.lifted) on.drop?.(f.id!)
  })
  const start = useEffectEvent((e: TouchEvent) => {
    end()
    const target = e.target as Element
    if (e.touches.length !== 1 || !target.closest('.react-flow__pane, .react-flow__node, .project-card')) return
    const from = { x: e.touches[0].clientX, y: e.touches[0].clientY }
    const id = target.closest<HTMLElement>('.react-flow__node')?.dataset.id
    const timer = setTimeout(() => {
      if (finger.current) finger.current.held = true
      on.ask(from, id)
    }, HOLD)
    finger.current = { id, from, timer }
  })
  const move = useEffectEvent((e: TouchEvent) => {
    const f = finger.current
    if (!f) return
    const by = { x: e.touches[0].clientX - f.from.x, y: e.touches[0].clientY - f.from.y }
    const still = Math.hypot(by.x, by.y) < STILL
    if (!f.held) return still ? undefined : end()
    // From here on the map stays where it is.
    e.preventDefault()
    e.stopPropagation()
    if (!f.id || (!f.lifted && still)) return
    f.lifted ||= on.lift?.(f.id)
    if (f.lifted) on.move?.(f.id, by)
  })

  useEffect(() => {
    const el = map.current
    if (!el) return
    // Before React Flow has them: it would move the map.
    const first = { capture: true, passive: false }
    el.addEventListener('touchstart', start, first)
    el.addEventListener('touchmove', move, first)
    el.addEventListener('touchend', end, first)
    el.addEventListener('touchcancel', end, first)
    return () => {
      end()
      el.removeEventListener('touchstart', start, first)
      el.removeEventListener('touchmove', move, first)
      el.removeEventListener('touchend', end, first)
      el.removeEventListener('touchcancel', end, first)
    }
  }, [map])
}
