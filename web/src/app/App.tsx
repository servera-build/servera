import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { useEffect } from 'react'
import { Toaster } from 'sonner'
import { TooltipProvider } from '@/components/ui/Tooltip'
import { api, isApiError, onUnauthorized } from '@/lib/api'
import { endSession, hasSessionEnded, isPageOpen } from '@/lib/session'
import { keepToastTime } from '@/lib/toastTimer'
import { forgetMe, queryClient } from './queryClient'
import { router } from './router'

/** The pages that let someone in ask who is signed in, and say themselves what a 401 means there (ADR 0043). */
const DOOR = /^\/(login|setup|invite)(\/|$)/
const atDoor = () => DOOR.test(router.state.location.pathname)

let asking: Promise<boolean> | undefined
/** Whether nobody is signed in any more: a 401 may be about one request alone, and signing in again would not help it. */
const isOver = () =>
  (asking ??= api
    .me()
    .then(
      () => false,
      (err: unknown) => isApiError(err) && err.status === 401,
    )
    .finally(() => (asking = undefined)))

// A 401 anywhere else means the session ended. An open page stays, and the sign-in comes over it; with none
// open yet, it is the sign-in page.
onUnauthorized(async ({ who }) => {
  if (isPageOpen() && !atDoor()) {
    if (!who && !hasSessionEnded() && !(await isOver())) return false
    // Whoever signed out meanwhile is on the way to the door.
    if (isPageOpen() && !atDoor()) return endSession()
  }
  forgetMe()
  const { href } = router.state.location
  if (!atDoor()) void router.navigate({ to: '/login', search: { redirect: href === '/' ? undefined : href } })
  return false
})

export function App() {
  useEffect(keepToastTime, [])
  return (
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
        <Toaster
          position="bottom-right"
          offset={{ bottom: 'var(--toasts)' }}
          mobileOffset={{ bottom: 'var(--toasts)' }}
          theme="system"
          toastOptions={{
            classNames: {
              // Over an open dialog too, a message can be pressed.
              toast: 'pointer-events-auto !bg-surface !border-0 !text-fg !shadow-float !rounded-card !text-body',
              actionButton: '!h-8 !rounded-full !px-3.5 !text-caption !font-medium !bg-surface-3 !text-fg',
              description: '!text-fg-muted',
              error: '!text-danger',
            },
          }}
        />
      </TooltipProvider>
    </QueryClientProvider>
  )
}
