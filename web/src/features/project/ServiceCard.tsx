import { Handle, Position, type Node, type NodeProps } from '@xyflow/react'
import { HardDrive, Link2 } from 'lucide-react'
import { memo, useContext, useEffect, useState, type MouseEvent, type PointerEvent } from 'react'
import { ServiceIcon } from '@/components/ServiceIcon'
import { DrawnCheck } from '@/components/ui/DoneButton'
import { useAway } from '@/lib/answers'
import { cn } from '@/lib/cn'
import { stopwatch } from '@/lib/format'
import { serves, serviceWord, toneBg } from '@/lib/status'
import type { CanvasService } from '@/lib/types'
import { isOwn } from '@/lib/volumes'
import { NODE_WIDTH } from './canvasLayout'
import { cardLine, liveLine, type CardLine } from './cardLine'
import { useDeployMoment } from './deployMoment'
import { DeployRing } from './DeployRing'
import { MapContext } from './mapContext'
import { ServicePulse } from './ServicePulse'

export type ServiceNodeType = Node<{ item: CanvasService }, 'service'>

const tones: Record<CardLine['tone'], string> = {
  work: 'text-warning',
  done: 'text-fg',
  danger: 'text-danger',
  warning: 'text-warning',
  change: 'text-change',
  quiet: 'text-fg-muted',
}

/** What does not fit on the card, and from afar what it does not say at all, is said when the pointer rests on it. */
function sayWhole(e: PointerEvent<HTMLElement>) {
  const words = [...e.currentTarget.querySelectorAll<HTMLElement>('.map-name, .is-open .map-line')]
  const gone = words.filter((el) => !el.parentElement?.clientHeight)
  e.currentTarget.title = gone.map((el) => el.textContent).join(' · ')
  for (const el of words) el.title = el.scrollWidth > el.clientWidth || el.scrollHeight > el.clientHeight + 1 ? (el.textContent ?? '') : ''
}

/**
 * A service on the map (experience.md, "The map"): what it is, the one thing to know about it now, and
 * a dot. The rest is inside, one press closer. The disk it keeps hangs under its card.
 */
export const ServiceCard = memo(function ServiceCard({ data: { item } }: NodeProps<ServiceNodeType>) {
  const map = useContext(MapContext)
  const moment = useDeployMoment(item)
  const { service, config, volumes } = item
  const word = serviceWord(item.state)
  const line = moment?.phase === 'live' ? liveLine(item.deployment) : cardLine(item)
  // The line folds away with its words still on it.
  const [shown, setShown] = useState(line)
  if (line && (line.text !== shown?.text || line.tone !== shown.tone || line.since !== shown.since)) setShown(line)
  const trouble = line?.tone === 'danger' || line?.tone === 'warning' ? line.tone : undefined
  const off = !word.busy && (!item.state || item.state.is === 'none' || item.state.is === 'stopped')
  // One that is shared hangs under every service that uses it, beside the first one of its own.
  const strips = volumes.filter((v, i) => i === 0 || v.users)
  return (
    <div className="map-card group/card" style={{ width: NODE_WIDTH }}>
      {/* Connections are drawn between the cards' sides (ConnectionEdge); React Flow only needs a
          handle of each kind to accept them. */}
      <Handle type="target" position={Position.Top} isConnectable={false} className="!pointer-events-none !opacity-0" />
      <Handle type="source" position={Position.Bottom} isConnectable={false} className="!pointer-events-none !opacity-0" />
      <a
        href={map.href(service.id)}
        draggable={false}
        data-approach={`service:${service.id}`}
        data-card={service.id}
        data-trouble={trouble}
        data-waits={line?.tone === 'change' || undefined}
        aria-label={[service.name, word.label, line && line.text !== word.label && line.text].filter(Boolean).join(', ')}
        onPointerEnter={sayWhole}
        onClick={(e: MouseEvent) => {
          if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
          e.preventDefault()
          map.open(service.id)
        }}
        className={cn('map-face', off && 'is-off')}
      >
        <ServiceIcon service={service} source={config.source} className="map-logo" />
        <span className="map-words">
          <span className={cn('map-name', trouble && 'is-short')}>
            {service.name}
          </span>
          <span className={cn('map-fold', line && 'is-open')}>
            <span className="min-h-0 overflow-hidden">
              {shown && (
                <span key={shown.text} className={cn('map-line animate-label-in', trouble && 'is-long', tones[shown.tone])}>
                  {shown.text}
                  {shown.since && <Clock since={shown.since} />}
                </span>
              )}
            </span>
          </span>
        </span>
        <span title={word.label} className="map-state" data-phase={moment?.phase}>
          <span className={cn('map-dot is-now', word.busy ? 'bg-work' : toneBg[word.tone], word.tone === 'success' && 'is-well')} />
          {(moment?.phase === 'live' || moment?.phase === 'gone') && <DrawnCheck className="map-check" />}
        </span>
        {serves(item.state) && <ServicePulse id={service.id} />}
        {moment && <DeployRing phase={moment.phase} />}
      </a>
      {strips.length > 0 && (
        <div className="map-volumes">
          {strips.map((volume) => (
            <button
              key={volume.id}
              type="button"
              // Its page grows out of its owner's card, whichever strip was pressed.
              data-approach={isOwn(item, volume) ? `volume:${volume.id}` : undefined}
              onClick={() => map.openVolume(volume.id)}
              aria-label={`${volume.users ? 'Shared volume' : 'Volume'} ${volume.name}`}
              title={volume.users ? `Shared · ${volume.mountPath}` : volume.mountPath}
              className="map-volume"
            >
              <HardDrive className="size-3.5 shrink-0" />
              <span className="truncate">{volume.name}</span>
              {volume.users && <Link2 className="ml-auto size-3.5 shrink-0" />}
            </button>
          ))}
        </div>
      )}
    </div>
  )
})

/** The time since a moment, counted on the second. */
function Clock({ since }: { since: string }) {
  const start = Date.parse(since)
  const [now, setNow] = useState(() => Date.now())
  const away = useAway()
  useEffect(() => {
    if (away) return
    const t = setTimeout(() => setNow(Date.now()), 1000 - (Math.max(0, Date.now() - start) % 1000) + 8)
    return () => clearTimeout(t)
  }, [now, start, away])
  return <span className="tabular-nums"> · {stopwatch(now - start)}</span>
}
