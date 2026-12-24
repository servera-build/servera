import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { api, errorMessage } from '@/lib/api'
import { relativeTime } from '@/lib/format'
import { keys } from '@/lib/queries'
import { nextWindow } from '@/lib/updateWindow'
import { SettingRow } from './fields'
import { DATA_CHECK, useImageUpdate } from './useImageUpdate'
import { useSettings } from './useSettings'

/** "sha256:bed062421302": a digest as people read it. */
function short(d: string) {
  const [algo, hex = ''] = d.split(':')
  return hex.length > 12 ? `${algo}:${hex.slice(0, 12)}` : d
}

/**
 * The tag has a newer image: Update deploys it. A database restarts on it after the checks of ADR
 * 0027, so it asks first.
 */
export function NewerImageRow() {
  const { ctx, config, canEdit } = useSettings()
  const { service } = ctx.node
  const envId = ctx.environment.id
  const qc = useQueryClient()
  const [asking, setAsking] = useState(false)
  const { update } = useImageUpdate(ctx)
  const isDatabase = service.kind === 'database'
  const apply = useMutation({
    mutationFn: () => api.applyImageUpdate(service.id, envId),
    meta: { silent: true },
    onSuccess: () => {
      setAsking(false)
      toast(`Deploying the newest image of ${service.name}`)
      void qc.invalidateQueries({ queryKey: keys.imageUpdates(ctx.projectId, envId) })
      void qc.invalidateQueries({ queryKey: keys.projectCanvases(ctx.projectId) })
    },
  })
  if (!update) return null
  const change =
    update.currentVersion && update.latestVersion && update.currentVersion !== update.latestVersion
      ? `${update.currentVersion} → ${update.latestVersion}`
      : update.latestVersion || short(update.latestDigest)
  const auto = config.source.autoUpdate && nextWindow(config.source.autoUpdate)
  const problem = apply.error ? errorMessage(apply.error) : undefined
  return (
    <>
      <SettingRow
        id="update"
        title="Newer image"
        hint={`Found ${relativeTime(update.foundAt)}.${auto ? ` It is deployed by itself ${auto === 'now' ? 'within minutes' : `on ${auto}`}.` : ''}`}
        problem={asking ? undefined : problem}
        value={change}
      >
        {canEdit && (
          <Button size="sm" loading={apply.isPending && !asking} onClick={() => (isDatabase ? setAsking(true) : apply.mutate())}>
            Update
          </Button>
        )}
      </SettingRow>
      <ConfirmDialog
        open={asking}
        onOpenChange={(o) => {
          setAsking(o)
          if (!o) apply.reset()
        }}
        title={`Update ${service.name}?`}
        description={`It restarts on the newest ${update.image} (${change}), usually within seconds. ${DATA_CHECK}`}
        confirmLabel="Update"
        loading={apply.isPending}
        onConfirm={() => apply.mutate()}
      >
        {problem && (
          <p role="alert" className="text-caption break-words text-danger">
            {problem}
          </p>
        )}
      </ConfirmDialog>
    </>
  )
}
