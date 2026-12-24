import { Copy, Pencil } from 'lucide-react'
import { useState } from 'react'
import { Group, Groups } from '@/components/Pane'
import { DialogContent, DialogRoot } from '@/components/ui/Dialog'
import { MenuItem } from '@/components/ui/Menu'
import { copyText } from '@/lib/clipboard'
import { useIsProjectAdmin } from '@/lib/workspace'
import { ExtensionsRow } from '../../database/ExtensionsRow'
import { AvailabilityRows, PrimaryLost } from '../../database/HighAvailability'
import { Joints } from '../../database/Joints'
import { PoolingRows } from '../../database/PoolingRows'
import { VersionRows } from '../../database/VersionRows'
import { Alerts } from './Alerts'
import { AutoUpdateRows } from './AutoUpdate'
import { isSet, withValue } from './config'
import { ImageForm } from './ConnectSource'
import { Advanced, Anchor, SettingRow, TextRow } from './fields'
import { DeleteGroup, NameRow } from './General'
import { NewerImageRow } from './ImageUpdate'
import { PrivateAddress } from './Networking'
import { PasswordRow } from './Password'
import { PublicAccess } from './PublicAccess'
import { RestartRows } from './Restart'
import { LimitRows } from './Scale'
import { ServerRow } from './Server'
import { VolumeRow } from './Storage'
import { DATA_CHECK, useImageUpdate } from './useImageUpdate'
import { useSave, useSettings, useWaiting } from './useSettings'

/**
 * A database's settings, on one page (experience.md, "Settings"): how it is reached, what it runs, what
 * stands in for it, and where. What hardly anyone touches is behind one row at the end.
 */
export function DatabasePane({ onDeleted }: { onDeleted: () => void }) {
  const { ctx, config } = useSettings()
  const { service, volumes } = ctx.node
  const admin = useIsProjectAdmin(ctx.projectId)
  const postgres = service.database?.engine === 'postgres'
  // A standby is a copy (ADR 0032): its version, its password and the rest are its database's.
  const own = !service.standbyOf
  const imageWaits = !!useWaiting(['source.image'])
  return (
    <Groups>
      {own && postgres && <PrimaryLost ctx={ctx} />}
      <Group>
        <NameRow />
        <PublicAccess />
        {own && <PasswordRow />}
        {own && postgres && <PoolingRows ctx={ctx} />}
      </Group>
      {own && (
        <Group>
          <VersionRows ctx={ctx} />
          {postgres && <ExtensionsRow ctx={ctx} />}
          <NewerImageRow />
          <AutoUpdateRows />
        </Group>
      )}
      {postgres && (
        <Group>
          <AvailabilityRows ctx={ctx} />
        </Group>
      )}
      <Group>
        <ServerRow />
        <LimitRows />
        {volumes.map((v) => (
          <VolumeRow key={v.id} v={v} id="volume" />
        ))}
      </Group>
      <Anchor id="alerts" className="rounded-card">
        <Alerts />
      </Anchor>
      <Group>
        {own ? (
          <Advanced
            rows={[
              { id: 'private', set: false, row: <PrivateAddress /> },
              { id: 'source.image', set: imageWaits, row: <ImageRow /> },
              // A database is made to start again whenever it stops: Always is its default.
              { id: 'deploy.restartPolicy', brings: ['deploy.maxRestarts'], set: (config.deploy.restartPolicy || 'always') !== 'always' || isSet(config, 'deploy.maxRestarts'), row: <RestartRows /> },
              // Servera writes this one, so it always has a value; it is an administrator's to change.
              { id: 'deploy.startCommand', set: false, row: <TextRow path="deploy.startCommand" placeholder="Automatic" mono long locked={!admin} /> },
            ]}
          />
        ) : (
          <PrivateAddress />
        )}
      </Group>
      <DeleteGroup onDeleted={onDeleted} />
    </Groups>
  )
}

function ImageRow() {
  const { ctx, config } = useSettings()
  const { running } = useImageUpdate(ctx)
  const admin = useIsProjectAdmin(ctx.projectId)
  const [changing, setChanging] = useState(false)
  // The version goes to the next line in one piece.
  const [, name = '', tag] = (config.source.image ?? '').match(/^(.*?)([:@][^/]*)?$/) ?? []
  return (
    <>
      <SettingRow
        id="source.image"
        title="Image"
        waiting={useWaiting(['source.image'])}
        value={
          <span className="font-mono text-caption [overflow-wrap:anywhere]">
            <Joints text={name} at={/(?<=\/)/} />
            <span className="inline-block">{tag}</span>
          </span>
        }
        menuLabel="More about the image"
        menu={
          (running || admin) && (
            <>
              {running && (
                <MenuItem icon={<Copy />} onSelect={() => void copyText(running, 'Digest')}>
                  Copy Digest
                </MenuItem>
              )}
              {admin && (
                <MenuItem icon={<Pencil />} onSelect={() => setChanging(true)}>
                  Use Another Image…
                </MenuItem>
              )}
            </>
          )
        }
      />
      <AnotherImage open={changing} onClose={() => setChanging(false)} />
    </>
  )
}

/** An image of someone's own: with other extensions, say. The next deploy sees whether it can open the data. */
function AnotherImage({ open, onClose }: { open: boolean; onClose: () => void }) {
  const { ctx, config } = useSettings()
  const save = useSave()
  const engine = ctx.node.service.database?.engine
  return (
    <DialogRoot open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent
        title="Use Another Image"
        description={`${engine === 'postgres' ? 'It has to be built on the official PostgreSQL image. ' : ''}${DATA_CHECK}`}
      >
        <ImageForm now={config.source.image} submit="Use Image" onSave={(image) => save.mutateAsync((c) => withValue(c, 'source.image', image))} onDone={onClose} />
      </DialogContent>
    </DialogRoot>
  )
}
