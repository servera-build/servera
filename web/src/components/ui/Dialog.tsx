import { DialogOverlay } from './DialogOverlay'
import * as RD from '@radix-ui/react-dialog'
import { FocusBefore } from './FocusBefore'
import { X } from 'lucide-react'
import { createContext, useContext, useLayoutEffect, useRef, useState, type Dispatch, type ReactNode, type SetStateAction } from 'react'
import { cn } from '@/lib/cn'
import { giveFocusBack } from '@/lib/focus'
import { Button, type ButtonProps } from './Button'

export const DialogRoot = RD.Root

/** What lies behind everything that asks for an answer: the page, dimmed. */
export const overlayClass =
  'fixed inset-0 z-50 bg-overlay backdrop-blur-[6px] data-[state=closed]:animate-fade-out data-[state=open]:animate-fade-in'
/** The surface of a dialog, a question, the palette: opaque, with the deepest shadow. */
export const sheetClass =
  'over overflow-hidden rounded-dialog bg-surface shadow-sheet data-[state=closed]:animate-scale-out data-[state=open]:animate-scale-in focus:outline-none'

export function DialogContent({
  title,
  description,
  children,
  className,
  size = 'md',
}: {
  title: ReactNode
  description?: ReactNode
  children: ReactNode
  className?: string
  size?: 'md' | 'lg' | 'xl'
}) {
  const before = useRef<HTMLElement | null>(null)
  const [ways, setWays] = useState(0)
  return (
    <RD.Portal>
      <DialogOverlay className={overlayClass} />
      <RD.Content
        onOpenAutoFocus={(e) => {
          before.current = document.activeElement as HTMLElement | null
          // Focus the first form field rather than the close button in the header.
          const field = (e.currentTarget as HTMLElement | null)?.querySelector<HTMLElement>(
            'input:not([type=hidden]):not([disabled]):not([readonly]), textarea:not([disabled]), select:not([disabled])',
          )
          e.preventDefault()
          // Without a field, the dialog itself takes focus: no ring on Cancel or the close button
          // the moment it opens, and Tab still reaches them.
          ;(field ?? (e.currentTarget as HTMLElement | null))?.focus()
        }}
        // Radix gives the focus back to a trigger; most dialogs here are opened without one.
        onCloseAutoFocus={(e) => {
          if (!before.current || before.current === document.body) return
          e.preventDefault()
          // The dialog led to another page, which has the focus already.
          if (!before.current.isConnected && document.activeElement !== document.body) return
          giveFocusBack(before.current)
        }}
        tabIndex={-1}
        // Radix asks for a description or for word that there is none.
        {...(description ? {} : { 'aria-describedby': undefined })}
        className={cn(
          // One dialog for the whole app: its title, what it asks for, and its actions at the end.
          // On a phone it sits near the top and takes the screen's width, so the keyboard never covers
          // the field being typed in (ADR 0049).
          'fixed top-3 left-1/2 z-50 flex max-h-[calc(100dvh-1.5rem)] w-[calc(100vw-1.5rem)] -translate-x-1/2 flex-col sm:top-[12vh] sm:max-h-[80dvh] sm:w-[calc(100vw-2rem)]',
          { md: 'max-w-[480px]', lg: 'max-w-[600px]', xl: 'max-w-[720px]' }[size],
          sheetClass,
          className,
        )}
        // What takes Escape for itself, such as a field that it empties, says so.
        onEscapeKeyDown={(e) => {
          if ((e.target as Element | null)?.closest?.('[data-escape]')) e.preventDefault()
        }}
      >
        <FocusBefore note={(el) => (before.current = el)} />
        <div className="flex items-start justify-between gap-4 px-5 pt-5 pb-4 sm:px-6 sm:pt-6 sm:pb-5">
          <div className="min-w-0">
            <RD.Title className="text-title leading-snug font-semibold tracking-[-0.015em] wrap-anywhere text-fg">{title}</RD.Title>
            {description && <RD.Description className="mt-1.5 text-body leading-relaxed text-pretty text-fg-muted">{description}</RD.Description>}
          </div>
          {ways === 0 && (
            <RD.Close
              aria-label="Close"
              className="touch -mt-1.5 -mr-2 inline-flex size-9 shrink-0 items-center justify-center rounded-full text-fg-muted transition-colors hover:bg-surface-2 hover:text-fg"
            >
              <X className="size-5 stroke-[1.75]" />
            </RD.Close>
          )}
        </div>
        {/* What gets the focus is scrolled clear of the foot that lies over it. */}
        <div className="scrolls-on min-h-0 flex-1 scroll-py-24 overflow-y-auto px-5 pb-5 sm:px-6 sm:pb-6">
          <Ways value={setWays}>{children}</Ways>
        </div>
      </RD.Content>
    </RD.Portal>
  )
}

/** How many buttons of a dialog leave it: with one, its corner has none. */
const Ways = createContext<Dispatch<SetStateAction<number>> | undefined>(undefined)

/**
 * The button that leaves a dialog without doing anything: Cancel, or what it is called there. A dialog
 * that has it draws no cross, since two ways out side by side only ask which one is meant.
 */
export function DialogCancel({ onClick, children = 'Cancel', ...rest }: ButtonProps) {
  const ways = useContext(Ways)
  useLayoutEffect(() => {
    ways?.((n) => n + 1)
    return () => ways?.((n) => n - 1)
  }, [ways])
  const button = (
    <Button onClick={onClick} {...rest}>
      {children}
    </Button>
  )
  return onClick ? button : <RD.Close asChild>{button}</RD.Close>
}

/** The first button of a form that is a dialog in one place, where it leaves it, and a step of one in another. */
export function DialogBack({ label, onClick }: { label: 'Back' | 'Cancel'; onClick: () => void }) {
  return label === 'Cancel' ? <DialogCancel onClick={onClick} /> : <Button onClick={onClick}>{label}</Button>
}

/**
 * The dialog's actions, at its foot whatever its length: the main one on the right, as far from what is
 * over them in a form with a gap of its own as anywhere. With nothing over them they stand as close as in
 * a question.
 */
export function DialogFooter({
  over,
  aside,
  children,
}: {
  /** What goes with the actions, a line of its own over them: why one was refused. */
  over?: ReactNode
  /** What stands at the other end. Where the line is too short for all of them, it goes over the others. */
  aside?: ReactNode
  children: ReactNode
}) {
  return (
    <div className="fade-over sticky -bottom-5 z-10 -mx-5 mt-3 -mb-5 flex flex-col gap-3 bg-surface px-5 pt-4 pb-5 first:-mt-1 sm:-bottom-6 sm:-mx-6 sm:-mb-6 sm:px-6 sm:pb-6 [.gap-5>&]:-mt-2">
      {over}
      <div className="flex flex-wrap items-center justify-end gap-2">
        {aside && <div className="mr-auto">{aside}</div>}
        <div className="ml-auto flex max-w-full flex-wrap items-center justify-end gap-2">{children}</div>
      </div>
    </div>
  )
}
