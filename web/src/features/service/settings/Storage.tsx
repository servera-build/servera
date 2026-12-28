import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Plus } from 'lucide-react'
import { useState } from 'react'
import { ActionRow } from '@/components/Pane'
import { Button } from '@/components/ui/Button'
import { DialogContent, DialogRoot } from '@/components/ui/Dialog'
import { Field, Select } from '@/components/ui/Input'
import { RemoveDialog, RemoveItem } from '@/features/volume/RemoveVolume'
import { api } from '@/lib/api'
import { bytes, listed } from '@/lib/format'
import { keys } from '@/lib/queries'
import type { Volume } from '@/lib/types'
import { isOwn, userNames, volumesToShare, volumeWaits, type ShareableVolume } from '@/lib/volumes'
import { useIsProjectAdmin } from '@/lib/workspace'
import { checkMountPath } from './checks'
import { DialogForm, TextField } from './DialogForm'
import { SettingRow } from './fields'
import { notDeployed, tellPill, useSettings } from './useSettings'

/** The volume an app keeps its files on, or the way to one. How full it is, its server and its removal are on its own page. */
export function VolumeRows() {
  const { ctx, config, canEdit } = useSettings()
  const { volumes } = ctx.node
  const [adding, setAdding] = useState(false)
  const replicas = config.deploy.replicas || 1
  const others = canEdit ? volumesToShare(ctx.allServices, ctx.node) : []
  const none = volumes.length === 0
  // A service has one volume of its own, beside any it uses of others.
  const fresh = !volumes.some((v) => isOwn(ctx.node, v))
  const title = fresh ? 'Add Volume' : 'Use the Volume of Another Service'
  return (
    <>
      {volumes.map((v, i) => (
        <VolumeRow key={v.id} v={v} id={i ? v.id : undefined} />
      ))}
      {!none && canEdit && (fresh || others.length > 0) && (
        <ActionRow icon={<Plus />} onPress={() => setAdding(true)}>
          {title}…
        </ActionRow>
      )}
      {none && (
        <SettingRow id="volume" title="Volume" hint="A folder that outlives deployments. Files written anywhere else are lost with each." value={canEdit ? undefined : 'None'}>
          {canEdit && (
            <Button size="sm" onClick={() => setAdding(true)}>
              Add…
            </Button>
          )}
        </SettingRow>
      )}
      <DialogRoot open={adding} onOpenChange={setAdding}>
        <DialogContent
          title={title}
          description={fresh ? `A folder that outlives deployments.${none && replicas > 1 ? ` The service then runs as 1 replica, not ${replicas}.` : ''}` : undefined}
        >
          <VolumeForm others={others} fresh={fresh} onDone={() => setAdding(false)} />
        </DialogContent>
      </DialogRoot>
    </>
  )
}

export function VolumeRow({ v, id = 'volume' }: { v: Volume; id?: string }) {
  const { ctx } = useSettings()
  const { node, projectId, environment, allServices } = ctx
  const admin = useIsProjectAdmin(projectId)
  const [removing, setRemoving] = useState(false)
  const own = isOwn(node, v)
  const [owner, ...others] = userNames(allServices, v)
  return (
    <>
      <SettingRow
        id={id}
        title="Volume"
        note={!own ? `Belongs to ${owner} and is backed up there` : others.length > 0 && `Shared with ${listed(others)}`}
        waiting={volumeWaits(node, v) ? notDeployed() : undefined}
        value={
          <>
            <span className="font-mono text-caption">{v.mountPath}</span>
            {v.usedBytes > 0 && ` · ${bytes(v.usedBytes)}`}
          </>
        }
        to={{ to: '.', search: (prev: Record<string, unknown>) => ({ ...prev, volume: v.id, service: undefined, tab: undefined, section: undefined, target: undefined }) }}
        menu={!own && admin && <RemoveItem node={node} volume={v} onSelect={() => setRemoving(true)} />}
        menuLabel={`More for ${v.name}`}
      />
      {!own && <RemoveDialog asked={removing ? node : undefined} onClose={() => setRemoving(false)} projectId={projectId} envId={environment.id} volume={v} path={v.mountPath} owner={owner} />}
    </>
  )
}

/** A new volume, where there is none yet, or one that another service has already. */
function VolumeForm({ others, fresh, onDone }: { others: ShareableVolume[]; fresh: boolean; onDone: () => void }) {
  const { ctx, config } = useSettings()
  const { service } = ctx.node
  const env = ctx.environment.id
  const qc = useQueryClient()
  const [from, setFrom] = useState(fresh ? '' : others[0].volume.id)
  const pathOf = (id: string) => others.find((o) => o.volume.id === id)?.volume.mountPath ?? ''
  const [path, setPath] = useState(() => pathOf(from))
  const owner = others.find((o) => o.volume.id === from)?.owner
  const add = useMutation({
    mutationFn: () => api.createVolume(service.id, env, path.trim(), from || undefined),
    meta: { silent: true },
    onSuccess: async () => {
      tellPill(ctx, config)
      await qc.invalidateQueries({ queryKey: keys.canvas(ctx.projectId, env) })
    },
  })
  return (
    <DialogForm submit="Add" onDone={onDone} onSubmit={() => add.mutateAsync()}>
      {others.length > 0 && (
        <Field label="Volume" htmlFor="volume-from" hint={owner && `Both use the same files. The volume stays ${owner}’s, with its backups.`}>
          <Select
            id="volume-from"
            value={from}
            onChange={(e) => {
              setFrom(e.target.value)
              setPath(pathOf(e.target.value))
            }}
          >
            {fresh && <option value="">New volume</option>}
            <optgroup label="Use the volume of another service">
              {others.map(({ volume, owner }) => (
                <option key={volume.id} value={volume.id}>
                  {owner} · {volume.name}
                </option>
              ))}
            </optgroup>
          </Select>
        </Field>
      )}
      <TextField label="Mount path" mono placeholder="/data" value={path} onChange={setPath} check={checkMountPath} wants="Enter a folder, like /data" />
    </DialogForm>
  )
}
