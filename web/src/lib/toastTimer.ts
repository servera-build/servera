// Lets a message close by itself again. Sonner stops its time while one is held, and goes on when it hears
// the release. It does not hear one that a menu took, that became scrolling, or that came somewhere else.

const release = () =>
  document.querySelectorAll('[data-sonner-toaster]').forEach((list) => {
    list.dispatchEvent(new PointerEvent('pointerup', { bubbles: true }))
    // Heard only once the press is over, so not in the same turn. A pointer still there says so as it moves.
    setTimeout(() => list.dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: document.body })))
  })

const onUp = (e: PointerEvent) => {
  if (!(e.target instanceof Element && e.target.closest('[data-sonner-toaster]'))) release()
}

export function keepToastTime(): () => void {
  window.addEventListener('pointerup', onUp, true)
  for (const end of ['pointercancel', 'contextmenu', 'blur']) window.addEventListener(end, release)
  return () => {
    window.removeEventListener('pointerup', onUp, true)
    for (const end of ['pointercancel', 'contextmenu', 'blur']) window.removeEventListener(end, release)
  }
}
