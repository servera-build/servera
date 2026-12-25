import type { LinkProps } from '@tanstack/react-router'
import type { ReactNode } from 'react'
import { SettingsFrame } from '@/components/Pane'
import { UpdateMark } from '@/components/UpdateMark'
import { updatesIn } from '@/lib/needs'
import { SETTINGS_NAMES, type SettingsPane } from '@/lib/places'
import { useNeeds } from '@/lib/queries'
import { UNDER, useVisiblePanes } from './panes'

/** Settings with the words of its panes, around one of them or a page under it. */
export function InstallationSettings({ pane, page = pane, children }: { /** The pane that is open, or that the page is under. */ pane: SettingsPane; /** What names the page, when it is not the pane itself. */ page?: string; children: ReactNode }) {
  const visible = useVisiblePanes()
  const updates = updatesIn(useNeeds().data)
  const current = UNDER[pane] ?? pane
  const items = visible
    .filter((p) => !UNDER[p])
    .map((p) => ({ id: p, label: <UpdateMark on={updates.includes(p)}>{SETTINGS_NAMES[p]}</UpdateMark>, to: { to: '/settings/$pane', params: { pane: p } } as LinkProps, current: p === current }))
  return (
    <SettingsFrame label="Settings" items={items} pane={page}>
      {children}
    </SettingsFrame>
  )
}
