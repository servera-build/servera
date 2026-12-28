import { useMutation, useMutationState, useQueryClient } from '@tanstack/react-query'
import { createContext, use, useEffect, useMemo, useRef } from 'react'
import { toast } from 'sonner'
import { api, errorMessage } from '@/lib/api'
import { settingValues } from '@/lib/changes'
import { keys } from '@/lib/queries'
import { saving } from '@/lib/saving'
import type { Canvas, CanvasService, ServiceConfig } from '@/lib/types'
import { volumeWaits } from '@/lib/volumes'
import { normalize } from '../normalize'
import type { ServiceContext } from '../ServicePage'
import { anyWaiting, deployedConfig, isWaiting, putBack, valueAt, type Edit, type SettingPath } from './config'

export interface Settings {
  ctx: ServiceContext
  /** The settings as saved, with what is being saved now already in them. */
  config: ServiceConfig
  /** Those of the running deployment, or of the one on its way. */
  deployed: ServiceConfig | undefined
  /** Whether this person may change settings; who may not sees what they are. */
  canEdit: boolean
  /** The row the address names, until it has been shown. */
  target: string | undefined
  onShown: () => void
}

export const SettingsContext = createContext<Settings | null>(null)

/** The settings a pane shows. */
export function useSettings(): Settings {
  const settings = use(SettingsContext)
  if (!settings) throw new Error('a setting outside of SettingsTab')
  return settings
}

/** What the service is set to: the canvas knows it, so nothing here waits. */
export function useShownConfig({ node, environment }: ServiceContext): ServiceConfig {
  const mutationKey = keys.config(node.service.id, environment.id)
  const edits = useMutationState({ filters: { mutationKey, status: 'pending' }, select: (m) => m.state.variables as Edit })
  return useMemo(() => edits.reduce((config, edit) => edit(config), node.config), [edits, node.config])
}

/** The canvas's copy of a service once its settings are saved: the pill and the card follow at once. */
function withConfig(node: CanvasService, config: ServiceConfig): CanvasService {
  const deployed = deployedConfig(node)
  if (!deployed) return { ...node, config }
  // A database's extensions can wait too, for reasons only the server knows, and so can a new volume.
  const others = node.settingsChanged && (JSON.stringify(config.database) !== JSON.stringify(deployed.database) || node.volumes.some((v) => volumeWaits(node, v)))
  return { ...node, config, settingsChanged: others || anyWaiting(config, deployed) }
}

/**
 * What waits for a deploy is what differs from the running one, which the server says. A service that
 * does not run has nothing to differ from: the pill is told of an edit, once there is something to deploy.
 */
export function tellPill({ node, markPending }: ServiceContext, config: ServiceConfig) {
  const canRun = !!config.source.type || !!node.deployment?.source.upload
  if (canRun && !deployedConfig(node)) markPending()
}

/**
 * Saves one edit. The settings are stored whole, so edits are saved one after another, each on what
 * the server has then, also when somebody else saves another one at that moment. What failed is said
 * by the field; when its pane is gone already, in a toast.
 */
export function useSave() {
  const { ctx } = useSettings()
  const qc = useQueryClient()
  const { id, name } = ctx.node.service
  const env = ctx.environment.id
  const here = useRef(false)
  useEffect(() => {
    here.current = true
    return () => {
      here.current = false
    }
  }, [])
  const save = useMutation({
    mutationKey: keys.config(id, env),
    scope: { id: `settings/${id}/${env}` },
    meta: { silent: true },
    mutationFn: (edit: Edit) => api.changeConfig(id, env, (now) => putBack(normalize(edit(now)), deployedConfig(ctx.node))),
    onSuccess: async (saved) => {
      const canvas = keys.canvas(ctx.projectId, env)
      // A poll that left before the save would show the old settings again for a moment.
      await qc.cancelQueries({ queryKey: canvas })
      qc.setQueryData<Canvas>(canvas, (c) => c && { ...c, services: c.services.map((n) => (n.service.id === id ? withConfig(n, saved) : n)) })
      qc.setQueryData(keys.config(id, env), saved)
      void qc.invalidateQueries({ queryKey: canvas })
      void qc.invalidateQueries({ queryKey: keys.changes(id, env) })
      tellPill(ctx, saved)
    },
    onError: (err) => {
      if (!here.current) toast.error(`${name}: ${errorMessage(err)}`)
    },
  })
  // A deploy waits for it from here on, also while it only stands in line behind another one.
  type Then = Parameters<typeof save.mutateAsync>[1]
  const mutateAsync = (edit: Edit, then?: Then) => saving(save.mutateAsync(edit, then))
  return { ...save, mutateAsync, mutate: (edit: Edit, then?: Then) => void mutateAsync(edit, then).catch(() => {}) }
}

/** For a setting that is saved and not deployed yet, what the mark beside it says. */
export function useWaiting(paths: SettingPath[]): string | undefined {
  const { config, deployed } = useSettings()
  const waiting = paths.filter((p) => isWaiting(config, deployed, p))
  if (!deployed || waiting.length === 0) return undefined
  const [path] = waiting
  return notDeployed(waiting.length === 1 ? settingValues(path, valueAt(deployed, path), valueAt(config, path))[0] : null)
}

/** What the mark of a change says, with what runs now where that is one value. */
export const notDeployed = (runs?: string | null): string => (runs ? `Not deployed yet · now ${runs}` : 'Not deployed yet')
