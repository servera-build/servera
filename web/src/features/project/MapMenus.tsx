import { LayoutDashboard, Maximize, Plus } from 'lucide-react'
import { Fragment, useRef, type ReactNode } from 'react'
import { MenuContent, MenuItem, MenuRoot, MenuSeparator, MenuTrigger } from '@/components/ui/Menu'
import { useServiceActions } from '@/features/service/serviceActions'
import type { CanvasService } from '@/lib/types'

/** Where a menu was asked for: the pointer's place, and the card under it, or none for the ground. */
export interface Asked {
  id?: string
  x: number
  y: number
  /** Counts the asks: each is a menu of its own, so asking elsewhere opens it there. */
  n: number
  /** A finger asked: it has no use for the ring that shows where the keyboard is. */
  finger?: boolean
}

export interface MenuAt {
  asked: Asked
  open: boolean
  onClose: () => void
}

export function MenuAtPointer({ asked, open, onClose, children }: MenuAt & { children: (does: (run: () => void) => () => void) => ReactNode }) {
  const acted = useRef(false)
  const focusCard = () => document.querySelector<HTMLElement>(`[data-card="${asked.id}"], [data-project="${asked.id}"]`)?.focus({ preventScroll: true, focusVisible: asked.finger ? false : undefined })
  return (
    <MenuRoot key={asked.n} modal={false} open={open} onOpenChange={(o) => !o && onClose()}>
      <MenuTrigger asChild>
        <span aria-hidden className="fixed size-0" style={{ left: asked.x, top: asked.y }} />
      </MenuTrigger>
      <MenuContent
        align="start"
        onCloseAutoFocus={(e) => {
          e.preventDefault()
          // Back to the card, unless something was chosen or pressed that has the word now.
          if (!acted.current && document.activeElement === document.body) focusCard()
          acted.current = false
        }}
      >
        {children((run) => () => {
          acted.current = true
          focusCard() // where a dialog it opens gives the focus back to
          run()
        })}
      </MenuContent>
    </MenuRoot>
  )
}

/** A right-click on a card: what can be done to its service now, as its page's ⋯ has it. */
export function CardMenu({ projectId, environmentId, node, ...at }: MenuAt & { projectId: string; environmentId: string; node: CanvasService }) {
  const { actions, dialogs } = useServiceActions(projectId, environmentId, node)
  const danger = actions.findIndex((a) => a.danger)
  return (
    <>
      {actions.length > 0 && (
        <MenuAtPointer {...at}>
          {(does) =>
            actions.map((a, i) => (
              <Fragment key={a.id}>
                {i === danger && i > 0 && <MenuSeparator />}
                <MenuItem icon={a.icon} danger={a.danger} disabled={a.pending} onSelect={does(a.run)}>
                  {a.label}
                </MenuItem>
              </Fragment>
            ))
          }
        </MenuAtPointer>
      )}
      {dialogs}
    </>
  )
}

/** A right-click on the ground: what can be done to the map. */
export function GroundMenu({ onAdd, onArrange, onShowAll, ...at }: MenuAt & { onAdd?: () => void; onArrange?: () => void; onShowAll?: () => void }) {
  return (
    <MenuAtPointer {...at}>
      {(does) => (
        <>
          {onAdd && (
            <MenuItem icon={<Plus />} onSelect={does(onAdd)}>
              Add…
            </MenuItem>
          )}
          {onArrange && (
            <MenuItem icon={<LayoutDashboard />} onSelect={does(onArrange)}>
              Arrange
            </MenuItem>
          )}
          {onShowAll && (
            <MenuItem icon={<Maximize />} onSelect={does(onShowAll)}>
              Show Everything
            </MenuItem>
          )}
        </>
      )}
    </MenuAtPointer>
  )
}
