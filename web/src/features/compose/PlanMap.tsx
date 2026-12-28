import { Background, BackgroundVariant, Handle, Position, ReactFlow, ReactFlowProvider, useReactFlow, type EdgeTypes, type Node, type NodeProps, type NodeTypes } from '@xyflow/react'
import { EthernetPort, Globe, HardDrive, Link2 } from 'lucide-react'
import { memo, useCallback, useEffect, useMemo, useRef, useState, type RefObject } from 'react'
import { ServiceIcon } from '@/components/ServiceIcon'
import { GRID, NODE_WIDTH } from '@/features/project/canvasLayout'
import { ConnectionEdge, type ConnectionEdgeType } from '@/features/project/ConnectionEdge'
import { Distance } from '@/features/project/MapControls'
import { cardTowards, isArrow, readingOrder } from '@/features/project/mapKeys'
import { distanceOf, glide } from '@/features/project/mapView'
import { cn } from '@/lib/cn'
import type { ComposePreview, ComposeService } from '@/lib/types'
import { cardLine, nameOf, plannedKind, sharedBy } from './composeText'

type PlannedNodeType = Node<{ service: ComposeService; /** The name of the first volume it shares, which the other cards have too. */ shared?: string }, 'planned'>

/** Clear of the pill at its foot, and on a phone of the places under it and of what switches to it above. */
const fit = () =>
  window.matchMedia('(max-width: 47.99rem)').matches
    ? ({ maxZoom: 1, padding: { top: '72px', bottom: '136px', x: '16px' } } as const)
    : ({ maxZoom: 1, padding: { top: '40px', bottom: '96px', x: '6%' } } as const)

const REACHED = {
  domain: { icon: Globe, label: 'Gets a domain' },
  tcp: { icon: EthernetPort, label: 'Gets a TCP proxy' },
} as const

/** A service that is not there yet, as its card will look on the project's map (ServiceCard). */
const PlannedCard = memo(function PlannedCard({ data: { service: s, shared } }: NodeProps<PlannedNodeType>) {
  const line = cardLine(s)
  const reached = !s.build && s.public ? REACHED[s.public] : undefined
  const volumes = s.volumes ?? []
  return (
    <div className="map-card" data-trouble={line.warn ? 'warning' : undefined} style={{ width: NODE_WIDTH }}>
      <Handle type="target" position={Position.Top} isConnectable={false} className="!pointer-events-none !opacity-0" />
      <Handle type="source" position={Position.Bottom} isConnectable={false} className="!pointer-events-none !opacity-0" />
      <button type="button" data-card={s.name} aria-label={[nameOf(s), line.text, reached?.label].filter(Boolean).join(', ')} className="map-face w-full text-left">
        <ServiceIcon {...plannedKind(s)} className="map-logo" />
        <span className="map-words">
          <span className={cn('map-name', line.warn && 'is-short')}>{nameOf(s)}</span>
          <span className="map-fold is-open">
            <span className="min-h-0 overflow-hidden">
              <span className={cn('map-line', line.warn ? 'is-long text-warning' : 'text-fg-muted')}>{line.text}</span>
            </span>
          </span>
        </span>
        {reached && (
          <span title={reached.label} className="map-state">
            <reached.icon className="is-well size-full text-fg-subtle" aria-hidden />
          </span>
        )}
      </button>
      {volumes.length > 0 && (
        <div title={volumes.map((v) => v.path).join('\n')} className="map-volume">
          <HardDrive className="size-3.5 shrink-0" aria-hidden />
          <span className="truncate">{shared ?? volumes[0].path}</span>
          {volumes.length > 1 && <span className="shrink-0">+{volumes.length - 1}</span>}
          {shared && <Link2 className="ml-auto size-3.5 shrink-0" role="img" aria-label="Shared" />}
        </div>
      )}
    </div>
  )
})

const nodeTypes: NodeTypes = { planned: PlannedCard as NodeTypes[string] }
const edgeTypes: EdgeTypes = { connection: ConnectionEdge as EdgeTypes[string] }

/** The project the file becomes: the same cards, lines, places and keys as on its map. */
export function PlanMap({ preview, onOpen }: { preview?: ComposePreview; onOpen: (service: string) => void }) {
  const map = useRef<HTMLDivElement>(null)
  // The card that is pointed at, or has the focus: its connections light up.
  const [touched, setTouched] = useState<string>()
  const services = useMemo(() => preview?.plan.services ?? [], [preview])
  const nodes = useMemo<PlannedNodeType[]>(
    () =>
      readingOrder(services.map((s) => ({ id: s.name, x: preview?.positions[s.name]?.[0] ?? 0, y: preview?.positions[s.name]?.[1] ?? 0, s }))).map(({ id, x, y, s }) => ({
        id,
        type: 'planned',
        position: { x, y },
        data: { service: s, shared: s.volumes?.find((v) => sharedBy(services, s, v).length > 0)?.source },
        width: NODE_WIDTH,
        className: 'is-new',
        domAttributes: { 'aria-roledescription': undefined },
      })),
    [services, preview],
  )
  const edges = useMemo<ConnectionEdgeType[]>(() => {
    const names = new Set(services.map((s) => s.name))
    const used = [...new Set(services.flatMap((s) => s.uses ?? []))]
    return services.flatMap((s) =>
      (s.uses ?? [])
        .filter((u) => names.has(u))
        .map((u) => {
          const active = touched === s.name || touched === u
          return {
            id: `${s.name}->${u}`,
            type: 'connection' as const,
            source: s.name,
            target: u,
            selectable: false,
            focusable: false,
            zIndex: active ? 1 : 0,
            ariaLabel: `${s.name} uses ${u}`,
            data: { keys: [], active, track: used.indexOf(u) },
          }
        }),
    )
  }, [services, touched])
  const tellDistance = useCallback((zoom: number) => {
    map.current?.style.setProperty('--zoom', `${Math.min(1, Math.round(zoom * 1000) / 1000)}`)
    map.current?.setAttribute('data-distance', distanceOf(zoom))
  }, [])
  return (
    <ReactFlowProvider>
      <div
        ref={map}
        role="group"
        aria-label="Services"
        className="map h-full w-full is-settling"
        data-distance="near"
        onFocus={(e) => setTouched(e.target.matches(':focus-visible') ? e.target.dataset.card : undefined)}
        onBlur={() => setTouched(undefined)}
        onKeyDown={(e) => {
          const on = (e.target as HTMLElement).dataset.card
          if (!on || !isArrow(e.key) || e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return
          e.preventDefault()
          const to = cardTowards(nodes.map((n) => ({ id: n.id, ...n.position })), on, e.key)
          if (to) map.current?.querySelector<HTMLElement>(`[data-card="${CSS.escape(to)}"]`)?.focus()
        }}
      >
        <ReactFlow<PlannedNodeType, ConnectionEdgeType>
          nodes={nodes}
          edges={edges}
          nodeTypes={nodeTypes}
          edgeTypes={edgeTypes}
          onNodeMouseEnter={(_e, n) => setTouched(n.id)}
          onNodeMouseLeave={() => setTouched(undefined)}
          onNodeClick={(_e, n) => onOpen(n.id)}
          nodesConnectable={false}
          nodesDraggable={false}
          elementsSelectable={false}
          // The cards are buttons, and the arrows go from one to the next.
          nodesFocusable={false}
          edgesFocusable={false}
          disableKeyboardA11y
          panActivationKeyCode={null}
          deleteKeyCode={null}
          fitView
          fitViewOptions={fit()}
          minZoom={0.1}
          maxZoom={1.75}
        >
          <Background variant={BackgroundVariant.Dots} gap={GRID} size={1.5} color="var(--canvas-dot)" />
          <Distance onChange={tellDistance} />
          <Fit map={map} names={services.map((s) => s.name).join('\n')} touched={touched} />
        </ReactFlow>
      </div>
    </ReactFlowProvider>
  )
}

/**
 * Shows everything again when other services stand on the map, when the map got another size, and when
 * a key leads to a card that was moved out of it; never for a keystroke in the file.
 */
function Fit({ map, names, touched }: { map: RefObject<HTMLElement | null>; names: string; touched?: string }) {
  const flow = useReactFlow()
  const shown = useRef('')
  useEffect(() => {
    if (!names) return void (shown.current = '')
    const first = !shown.current
    shown.current = names
    // The new cards are measured first.
    const frame = requestAnimationFrame(() => void flow.fitView({ ...fit(), duration: first ? 0 : glide(280) }))
    return () => cancelAnimationFrame(frame)
  }, [names, flow])
  useEffect(() => {
    const card = touched && map.current?.querySelector(`[data-card="${CSS.escape(touched)}"]`)
    if (!card || !map.current) return
    const [c, m] = [card.getBoundingClientRect(), map.current.getBoundingClientRect()]
    if (card.matches(':focus-visible') && (c.left < m.left || c.right > m.right || c.top < m.top || c.bottom > m.bottom)) void flow.fitView({ ...fit(), duration: glide(280) })
  }, [touched, flow, map])
  useEffect(() => {
    if (!map.current) return
    let last = 0
    let timer: ReturnType<typeof setTimeout> | undefined
    const watch = new ResizeObserver(([e]) => {
      const width = Math.round(e.contentRect.width)
      const first = !last
      if (width === last) return
      last = width
      if (first) return
      clearTimeout(timer)
      timer = setTimeout(() => void flow.fitView({ ...fit(), duration: glide(280) }), 150)
    })
    watch.observe(map.current)
    return () => {
      watch.disconnect()
      clearTimeout(timer)
    }
  }, [flow, map])
  return null
}
