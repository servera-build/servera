import type { ReactNode } from 'react'

/** A word that leads to an update carries a small dot. It takes no room, so that nothing moves when it comes. */
export function UpdateMark({ on, children }: { on: boolean; children: ReactNode }) {
  return (
    <span className="relative">
      {children}
      {on && (
        <>
          <span aria-hidden className="absolute top-[0.2em] -right-1.5 size-1.5 rounded-full bg-change" />
          <span className="sr-only">, update available</span>
        </>
      )}
    </span>
  )
}
