import { useNavigate, useSearch } from '@tanstack/react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Braces,
  Archive,
  ArrowRight,
  BellRing,
  Box,
  CircleCheck,
  CircleDashed,
  Code,
  EthernetPort,
  Gauge,
  GitBranch,
  Globe,
  HardDrive,
  Pencil,
  Plus,
  Rocket,
  Search,
  Settings2,
  Sparkles,
  Trash2,
  TriangleAlert,
  Truck,
  ShieldCheck,
  Zap,
  Database as DatabaseIcon,
  LockKeyhole,
  LockKeyholeOpen,
} from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { toast } from 'sonner'
import { DeleteServiceDialog } from '@/components/DeleteServiceDialog'
import { ServiceIcon } from '@/components/ServiceIcon'
import { GitProviderMark } from '@/components/GitProviderMark'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { CopyButton } from '@/components/ui/CopyButton'
import { ErrorState } from '@/components/ui/EmptyState'
import { IconButton } from '@/components/ui/IconButton'
import { Input, Select, Switch } from '@/components/ui/Input'
import { Kbd } from '@/components/ui/Kbd'
import { Skeleton, SkeletonRows } from '@/components/ui/Skeleton'
import { api, errorMessage } from '@/lib/api'
import { githubReposQuery, useWorkspace } from '@/lib/workspace'
import { cn } from '@/lib/cn'
import { AutoUpdateSetting } from './settings/AutoUpdate'
import { ImageRegistry } from './settings/ImageRegistry'
import { ImageUpdate } from './settings/ImageUpdate'
import { BranchPicker, RepoPicker } from '@/components/RepoPicker'
import { CRON_PRESETS } from '@/lib/cron'
import { isRepoRef, repoLabel, repoName, repoProvider } from '@/lib/github'
import { bytes, relativeTime } from '@/lib/format'
import { isTypingTarget } from '@/lib/platform'
import { presetOf, SCHEDULE_PRESETS } from '@/lib/backupSchedule'
import { functionRuntimesQuery, keys, useDomains, useNodes, usePutConfig, useServiceConfig, useTCPProxies, useUpdateService, useVolumes } from '@/lib/queries'
import type { Builder, RestartPolicy, ServiceConfig } from '@/lib/types'
import { DomainRow } from './DomainRow'
import { normalize } from './normalize'
import { ConnectionSetting, ExtensionsSetting, PoolingSetting } from '../database/DatabaseSection'
import { HighAvailabilitySetting } from '../database/HighAvailability'
import { MySQLVersionSetting } from '../database/MySQLVersionSetting'
import { RedisVersionSetting } from '../database/RedisVersionSetting'
import { VersionSetting } from '../database/VersionSetting'
import { MonitorsSection } from './MonitorsSection'
import type { ServicePanelContext } from './ServicePanel'
import { SettingsFilter } from './settings/filter'
import { filterSuggestions, folderSuggestions, watchSuggestions } from './settings/pathSuggestions'
import { ChoiceList, OptionalSetting, Setting, SettingsSection, Slider, Stepper, TagList, ToggleSetting } from './settings/primitives'
import { SuggestPopover } from './settings/Suggest'
import { useSuggest } from './settings/useSuggest'

type SectionDef = { id: string; title: string; icon: ReactNode; danger?: boolean; body: ReactNode }

/**
 * A service's settings as one scrolling page of sections on a rail (Source, Networking, Build,
 * Deploy, Scale, Storage, …), with a filter and a jump bar on top. Optional settings stay folded
 * until used; edits collect in one draft that is saved together and applies on the next deploy.
 */
export function SettingsTab({ ctx, onDeleted }: { ctx: ServicePanelContext; onDeleted: () => void }) {
  const { service } = ctx.node
  const config = useServiceConfig(service.id, ctx.environment.id)
  if (service.kind === 'bucket') {
    return (
      <SettingsLayout
        sections={[
          { id: 'general', title: 'General', icon: <Settings2 />, body: <GeneralSettings ctx={ctx} /> },
          { id: 'danger', title: 'Danger Zone', icon: <TriangleAlert />, danger: true, body: <DangerSettings ctx={ctx} onDeleted={onDeleted} /> },
        ]}
      />
    )
  }
  if (config.isPending) return <div className="px-4 sm:px-7 pt-6"><SkeletonRows rows={6} /></div>
  if (config.isError) return <div className="px-4 sm:px-7 pt-6"><ErrorState message={errorMessage(config.error)} onRetry={() => void config.refetch()} /></div>
  return <ConfigEditor key={JSON.stringify(config.data)} ctx={ctx} initial={config.data} onDeleted={onDeleted} />
}

/** The time ms from now, for a lock that an event handler sets. */
function inMs(ms: number) {
  return Date.now() + ms
}

function SettingsLayout({ sections, footer }: { sections: SectionDef[]; footer?: ReactNode }) {
  const [query, setQuery] = useState('')
  const [active, setActive] = useState<string | undefined>(sections[0]?.id)
  const root = useRef<HTMLDivElement>(null)
  // Sections scroll to just under the sticky bar, whatever its height (--settings-bar).
  useEffect(() => {
    const el = root.current
    const bar = el?.querySelector<HTMLElement>('[data-settings-bar]')
    if (!el || !bar) return
    const measure = () => el.style.setProperty('--settings-bar', `${bar.offsetHeight}px`)
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(bar)
    return () => ro.disconnect()
  }, [])

  // A "needs attention" item opens Settings at its section (?section=networking): bring it into
  // view once, then drop the parameter so going back and forth does not jump again.
  const { section } = useSearch({ strict: false }) as { section?: string }
  const navigate = useNavigate()
  useEffect(() => {
    if (!section || !sections.some((s) => s.id === section)) return
    const el = document.getElementById(`settings-${section}`)
    if (!el) return
    // The jump bar follows on the scroll this causes.
    el.scrollIntoView({ block: 'start' })
    void navigate({ to: '.', search: (prev: Record<string, unknown>) => ({ ...prev, section: undefined }), replace: true })
  }, [section, sections, navigate])
  const search = useRef<HTMLInputElement>(null)
  // A chip that was clicked stays marked while the smooth scroll it started runs.
  const lockUntil = useRef(0)
  const jump = (id: string) => {
    lockUntil.current = inMs(900)
    setActive(id)
    document.getElementById(`settings-${id}`)?.scrollIntoView({ behavior: 'smooth', block: 'start' })
  }

  // The section at the top of the view is the one marked in the jump bar.
  const first = sections[0]?.id
  useEffect(() => {
    const el = root.current
    const scroller = el?.closest('[role="tabpanel"]')
    if (!el || !scroller) return
    const onScroll = () => {
      if (Date.now() < lockUntil.current) return
      const bar = el.querySelector<HTMLElement>('[data-settings-bar]')?.getBoundingClientRect().bottom ?? 0
      let current: string | undefined
      el.querySelectorAll<HTMLElement>('[data-section]').forEach((s) => {
        if (s.offsetParent && s.getBoundingClientRect().top <= bar + 24) current = s.dataset.section
      })
      if (scroller.scrollTop + scroller.clientHeight >= scroller.scrollHeight - 4) {
        const all = el.querySelectorAll<HTMLElement>('[data-section]')
        current = all[all.length - 1]?.dataset.section ?? current
      }
      setActive(current ?? first)
    }
    onScroll()
    scroller.addEventListener('scroll', onScroll, { passive: true })
    return () => scroller.removeEventListener('scroll', onScroll)
  }, [first])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== '/' || e.metaKey || e.ctrlKey || isTypingTarget(e.target) || !search.current?.offsetParent) return
      e.preventDefault()
      search.current.focus()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  return (
    <SettingsFilter.Provider value={query}>
      <div ref={root} className="@container relative">
        <div data-settings-bar className="sticky top-0 z-10 flex flex-col gap-3 border-b border-border bg-surface/90 px-8 pt-4 pb-3 backdrop-blur-xl">
          <div className="relative">
            <Search className="pointer-events-none absolute top-1/2 left-3 size-3.5 -translate-y-1/2 text-fg-subtle" aria-hidden />
            <input
              ref={search}
              aria-label="Filter settings"
              placeholder="Filter settings"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Escape' && query) {
                  e.stopPropagation()
                  setQuery('')
                }
              }}
              className="h-9 w-full rounded-control bg-[var(--field)] pr-10 pl-8.5 text-body shadow-[inset_0_0_0_1px_var(--border-strong)] outline-none placeholder:text-fg-subtle focus:shadow-[inset_0_0_0_1px_var(--fg-subtle),0_0_0_4px_var(--accent-soft)]"
            />
            {!query && <Kbd className="pointer-events-none absolute top-1/2 right-2.5 -translate-y-1/2">/</Kbd>}
          </div>
          {!query && (
            <nav aria-label="Settings sections" className="-mx-1 flex gap-1 overflow-x-auto [scrollbar-width:none] @[800px]:hidden">
              {sections.map((s) => (
                <button
                  key={s.id}
                  type="button"
                  onClick={() => jump(s.id)}
                  className={cn(
                    'h-7 shrink-0 rounded-full px-3 text-caption font-medium transition-colors',
                    active === s.id ? 'bg-surface-3 text-fg' : 'text-fg-muted hover:text-fg',
                    s.danger && active !== s.id && 'text-danger/80 hover:text-danger',
                  )}
                >
                  {s.title}
                </button>
              ))}
            </nav>
          )}
        </div>
        <div className="flex gap-12 px-8 pt-8 pb-6">
          <div className="max-w-[720px] min-w-0 flex-1">
            {sections.map((s, i) => (
              <SettingsSection key={s.id} id={s.id} title={s.title} icon={s.icon} danger={s.danger} last={i === sections.length - 1}>
                {s.body}
              </SettingsSection>
            ))}
            {query && (
              <p className="py-10 text-center text-body text-fg-muted [div:has([data-setting])>&]:hidden">No settings match “{query}”.</p>
            )}
          </div>
          {/* A wide sheet lists the sections beside them, as a table of contents that follows the scroll. */}
          {!query && (
            <nav aria-label="Settings sections" className="hidden w-40 shrink-0 @[800px]:block">
              <ul className="sticky top-[calc(var(--settings-bar,72px)+32px)] flex flex-col gap-0.5">
                {sections.map((s) => (
                  <li key={s.id}>
                    <button
                      type="button"
                      onClick={() => jump(s.id)}
                      aria-current={active === s.id ? 'location' : undefined}
                      className={cn(
                        'w-full rounded-control px-2.5 py-1.5 text-left text-body transition-colors',
                        active === s.id ? 'bg-surface-2 font-medium text-fg' : 'text-fg-muted hover:text-fg',
                        s.danger && active !== s.id && 'text-danger/80 hover:text-danger',
                      )}
                    >
                      {s.title}
                    </button>
                  </li>
                ))}
              </ul>
            </nav>
          )}
        </div>
        {footer}
      </div>
    </SettingsFilter.Provider>
  )
}

// ---- draft ----------------------------------------------------------------------------------

function num(v: string): number | undefined {
  if (v.trim() === '') return undefined
  const n = Number(v)
  return Number.isFinite(n) ? n : undefined
}

type Draft = {
  c: ServiceConfig
  set: <K extends keyof ServiceConfig>(section: K, patch: Partial<ServiceConfig[K]>) => void
  setRes: (patch: Partial<ServiceConfig['deploy']['resources']>) => void
}

function ConfigEditor({ ctx, initial, onDeleted }: { ctx: ServicePanelContext; initial: ServiceConfig; onDeleted: () => void }) {
  const { service } = ctx.node
  const isDatabase = service.kind === 'database'
  const fresh = () => ({
    ...initial,
    source: { ...initial.source },
    build: { ...initial.build },
    deploy: { ...initial.deploy, resources: { ...(initial.deploy.resources ?? {}) } },
    networking: { ...initial.networking },
    backup: { ...initial.backup },
  })
  const [c, setC] = useState<ServiceConfig>(fresh)
  const [epoch, setEpoch] = useState(0)
  const put = usePutConfig(ctx.projectId, service.id, ctx.environment.id)
  const dirty = JSON.stringify(normalize(c)) !== JSON.stringify(normalize(initial))
  // Only the update window changed: the control plane reads it as saved, no deploy needed (ADR 0053).
  const windowOnly =
    dirty &&
    JSON.stringify(normalize({ ...c, source: { ...c.source, autoUpdate: undefined } })) ===
      JSON.stringify(normalize({ ...initial, source: { ...initial.source, autoUpdate: undefined } }))
  const isRepo = c.source.type === 'repo'
  const draft: Draft = {
    c,
    set: (section, patch) => setC((prev) => ({ ...prev, [section]: { ...prev[section], ...patch } })),
    setRes: (patch) => setC((prev) => ({ ...prev, deploy: { ...prev.deploy, resources: { ...prev.deploy.resources, ...patch } } })),
  }
  const save = () =>
    put.mutate(normalize(c), {
      onSuccess: () => {
        toast.success('Settings saved')
        ctx.markPending()
      },
    })

  const engine = ctx.node.service.database?.engine
  const sections: SectionDef[] = [
    { id: 'general', title: 'General', icon: <Settings2 />, body: <GeneralSettings ctx={ctx} /> },
    ...(isDatabase ? [] : [{ id: 'source', title: 'Source', icon: <Code />, body: <SourceSettings draft={draft} ctx={ctx} /> }]),
    { id: 'networking', title: 'Networking', icon: <Globe />, body: <NetworkingSettings ctx={ctx} draft={draft} /> },
    ...(isRepo ? [{ id: 'build', title: 'Build', icon: <Box />, body: <BuildSettings draft={draft} /> }] : []),
    { id: 'deploy', title: 'Deploy', icon: <Rocket />, body: <DeploySettings draft={draft} isDatabase={isDatabase} /> },
    { id: 'scale', title: 'Scale', icon: <Gauge />, body: <ScaleSettings ctx={ctx} draft={draft} /> },
    { id: 'storage', title: 'Storage', icon: <HardDrive />, body: <VolumeSettings ctx={ctx} /> },
    ...(isDatabase
      ? [
          {
            id: 'database',
            title: 'Database',
            icon: <DatabaseIcon />,
            body: ctx.node.service.standbyOf ? (
              // A standby is the database's copy (ADR 0032): its version, extensions, password and
              // backups are the database's, changed there.
              <>
                <ConnectionSetting ctx={ctx} />
                <HighAvailabilitySetting ctx={ctx} />
              </>
            ) : (
              <>
                <ConnectionSetting ctx={ctx} />
                <PasswordSetting ctx={ctx} />
                {engine === 'postgres' && <VersionSetting ctx={ctx} />}
                {engine === 'postgres' && <HighAvailabilitySetting ctx={ctx} />}
                {engine === 'redis' && <RedisVersionSetting ctx={ctx} />}
                {engine === 'mysql' && <MySQLVersionSetting ctx={ctx} />}
                <ImageUpdate ctx={ctx} />
                <AutoUpdateSetting isDatabase value={draft.c.source.autoUpdate} onChange={(w) => draft.set('source', { autoUpdate: w })} />
                {engine === 'postgres' && <PoolingSetting ctx={ctx} />}
                {engine === 'postgres' && <ExtensionsSetting ctx={ctx} />}
              </>
            ),
          },
          ...(ctx.node.service.standbyOf ? [] : [{ id: 'backups', title: 'Backups', icon: <Archive />, body: <DatabaseSettings draft={draft} /> }]),
        ]
      : []),
    { id: 'alerts', title: 'Alerts', icon: <BellRing />, body: <MonitorsSection ctx={ctx} /> },
    { id: 'danger', title: 'Danger Zone', icon: <TriangleAlert />, danger: true, body: <DangerSettings ctx={ctx} onDeleted={onDeleted} /> },
  ]

  return (
    <SettingsLayout
      key={epoch}
      sections={sections}
      footer={
        (dirty || put.isPending) && (
          <div className="sticky bottom-4 z-10 mx-7 mb-4 flex items-center justify-between gap-3 rounded-card bg-material py-2 pr-2 pl-4 backdrop-blur-xl [box-shadow:0_0_0_0.5px_var(--border-strong),0_16px_40px_-12px_rgb(0_0_0/0.5)] animate-rise">
            <span className="flex items-center gap-2 text-body">
              <span className="size-2 rounded-full bg-change" aria-hidden />
              Unsaved changes
              <span className="text-fg-muted">· {windowOnly ? 'apply when saved' : 'apply on the next deploy'}</span>
            </span>
            <div className="flex gap-1.5">
              <Button
                size="sm"
                variant="ghost"
                disabled={put.isPending}
                onClick={() => {
                  setC(fresh())
                  setEpoch((e) => e + 1)
                }}
              >
                Discard
              </Button>
              <Button size="sm" variant="primary" loading={put.isPending} onClick={save}>
                Save Changes
              </Button>
            </div>
          </div>
        )
      }
    />
  )
}

// ---- sections -------------------------------------------------------------------------------

function GeneralSettings({ ctx }: { ctx: ServicePanelContext }) {
  const { service } = ctx.node
  const [name, setName] = useState(service.name)
  const update = useUpdateService(ctx.projectId)
  const dirty = name.trim() !== service.name && name.trim() !== ''
  return (
    <Setting title="Name" description="Shown on the canvas and in logs." keywords="rename service">
      <form
        className="flex gap-2"
        onSubmit={(e) => {
          e.preventDefault()
          if (dirty) update.mutate({ id: service.id, name: name.trim() }, { onSuccess: () => toast.success('Service renamed') })
        }}
      >
        <Input aria-label="Service name" maxLength={64} value={name} onChange={(e) => setName(e.target.value)} />
        {dirty && (
          <Button type="submit" variant="primary" loading={update.isPending}>
            Rename
          </Button>
        )}
      </form>
    </Setting>
  )
}

function SourceSettings({ draft, ctx }: { draft: Draft; ctx: ServicePanelContext }) {
  if (draft.c.source.type === 'code') return <FunctionSourceSettings draft={draft} />
  return <RepoOrImageSettings draft={draft} ctx={ctx} />
}

/** A function's source (ADR 0067): its runtime, and whether it answers requests or keeps running. */
function FunctionSourceSettings({ draft }: { draft: Draft }) {
  const { c, set } = draft
  const runtimes = useQuery(functionRuntimesQuery)
  const rt = runtimes.data?.find((r) => r.key === c.source.runtime)
  const version = (v?: string) => (v ?? '').replace(/-\d+$/, '')
  const cron = !!c.deploy.cronSchedule
  return (
    <>
      <Setting
        title="Runtime"
        keywords="function runtime bun node python version"
        description={
          c.source.repo
            ? `Its files are ${c.source.repo}${c.source.rootDir ? `/${c.source.rootDir}` : ''} on ${c.source.branch || 'the default branch'}: a push deploys them.`
            : "The function's files are in its Code tab."
        }
      >
        <div className="flex items-center gap-3.5 rounded-card bg-surface-2/60 py-3 pr-3 pl-4">
          <Braces className="size-5 shrink-0" aria-hidden />
          <span className="min-w-0 flex-1 text-lead font-medium">
            {rt?.name ?? c.source.runtime} {version(c.source.runtimeVersion)}
          </span>
          {rt && c.source.runtimeVersion && rt.version !== c.source.runtimeVersion && (
            <Button size="sm" variant="outline" className="bg-transparent" onClick={() => set('source', { runtimeVersion: rt.version })}>
              Use {version(rt.version)}
            </Button>
          )}
        </div>
      </Setting>
      <Setting
        title="Runs"
        keywords="function mode http worker requests always"
        description={cron ? 'Once per tick of its cron schedule.' : undefined}
      >
        {!cron && (
          <span className="flex w-fit rounded-control bg-surface-2 p-0.5" role="radiogroup" aria-label="Runs">
            {(
              [
                ['http', 'On requests'],
                ['worker', 'Always, as a worker'],
              ] as const
            ).map(([m, label]) => (
              <button
                key={m}
                type="button"
                role="radio"
                aria-checked={(c.source.mode || 'http') === m}
                onClick={() => set('source', { mode: m })}
                className={cn(
                  'h-7 rounded-xs px-3 text-caption font-medium',
                  (c.source.mode || 'http') === m ? 'bg-surface text-fg shadow-sm' : 'text-fg-muted hover:text-fg',
                )}
              >
                {label}
              </button>
            ))}
          </span>
        )}
      </Setting>
      {!cron && (c.source.mode || 'http') === 'http' && <ServerlessSettings draft={draft} />}
    </>
  )
}

/**
 * A serverless function's scale (ADR 0067): on, its instances follow its requests and none runs
 * while nobody calls it; off, it runs like any service.
 */
function ServerlessSettings({ draft }: { draft: Draft }) {
  const { c, set } = draft
  const sc = c.deploy.scale
  const num = (k: keyof NonNullable<typeof sc>, v: string) => set('deploy', { scale: { ...(sc ?? { minInstances: 0 }), [k]: v === '' ? undefined : Number(v) } })
  return (
    <Setting
      title="Scale to zero"
      keywords="serverless scale instances concurrency idle pause stop timeout cold start"
      description={sc ? 'Instances start with its requests and stop when nobody calls it.' : 'It runs all the time, like any service.'}
      action={<Switch label="Scale to zero" checked={!!sc} onChange={(on) => set('deploy', { scale: on ? { minInstances: 0 } : undefined })} />}
    >
      {sc && (
        <div className="grid grid-cols-2 gap-x-4 gap-y-3 sm:grid-cols-3">
          {(
            [
              ['minInstances', 'Always running', '0'],
              ['maxInstances', 'At most', '3'],
              ['concurrency', 'Requests per instance', '50'],
              ['pauseAfterSeconds', 'Pause after (s)', '60'],
              ['stopAfterSeconds', 'Stop after (s)', '900'],
              ['timeoutSeconds', 'Request timeout (s)', '60'],
            ] as const
          ).map(([k, label, placeholder]) => (
            <label key={k} className="flex flex-col gap-1.5">
              <span className="text-caption text-fg-muted">{label}</span>
              <Input
                type="number"
                inputMode="numeric"
                min={k === 'pauseAfterSeconds' ? -1 : 0}
                value={sc[k] ?? ''}
                placeholder={placeholder}
                onChange={(e) => num(k, e.target.value)}
              />
            </label>
          ))}
        </div>
      )}
    </Setting>
  )
}

function RepoOrImageSettings({ draft, ctx }: { draft: Draft; ctx: ServicePanelContext }) {
  const { c, set } = draft
  const isRepo = c.source.type === 'repo'
  const [editing, setEditing] = useState(!c.source.type)
  // What the source was when Change was pressed: Cancel puts it back.
  const [before, setBefore] = useState<ServiceConfig['source'] | null>(null)
  const [disconnect, setDisconnect] = useState(false)
  const repo = repoName(c.source.repo)
  const qc = useQueryClient()
  const { current: workspace } = useWorkspace()
  // The repository's folders, read once a root directory or watch path field is focused.
  const [wantTree, setWantTree] = useState(false)
  const branch = c.source.branch ?? ''
  const tree = useQuery({
    queryKey: keys.gitTree(repo, branch, workspace?.id ?? ''),
    queryFn: () => api.gitTree(repo, branch, workspace?.id as string),
    enabled: wantTree && isRepo && isRepoRef(repo) && !!workspace,
    staleTime: 60_000,
    retry: false,
  })
  const treeNote = tree.data?.truncated ? 'Only part of this repository was listed.' : undefined
  const startEditing = () => {
    setBefore({ ...c.source })
    setEditing(true)
    // Listing every repository takes GitHub a few seconds: start before the list is opened.
    void qc.prefetchQuery(githubReposQuery(workspace?.id))
  }
  return (
    <>
      <Setting title={isRepo ? 'Repository' : c.source.type === 'image' ? 'Image' : 'Source'} description={c.source.type ? undefined : 'Where the code or image comes from.'} keywords="source repo github image docker">
        {editing ? (
          <div className="flex flex-col gap-3 rounded-card bg-surface-2/60 p-4">
            <div className="inline-flex w-fit rounded-control bg-surface p-0.5" role="radiogroup" aria-label="Source type">
              {(
                [
                  ['repo', 'Git Repository'],
                  ['image', 'Docker Image'],
                ] as const
              ).map(([t, l]) => (
                <button
                  key={t}
                  type="button"
                  role="radio"
                  aria-checked={c.source.type === t}
                  onClick={() => set('source', { type: t })}
                  className={cn('h-7 rounded-control px-3 text-caption font-medium', c.source.type === t ? 'bg-surface-3 text-fg' : 'text-fg-muted hover:text-fg')}
                >
                  {l}
                </button>
              ))}
            </div>
            {c.source.type === 'image' ? (
              <Input aria-label="Image" spellCheck={false} placeholder="ghcr.io/owner/app:latest" className="font-mono" value={c.source.image ?? ''} onChange={(e) => set('source', { image: e.target.value })} />
            ) : (
              // A new repository builds its own default branch until another is picked.
              <RepoPicker value={repo} onChange={(r, branch) => set('source', { type: 'repo', repo: r, branch: branch ?? '' })} />
            )}
            <div className="flex gap-2">
              {c.source.type && (c.source.type === 'image' ? !!c.source.image : !!repo) && (
                <Button size="sm" variant="primary" onClick={() => setEditing(false)}>
                  Done
                </Button>
              )}
              {before?.type && (
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => {
                    set('source', before)
                    setEditing(false)
                  }}
                >
                  Cancel
                </Button>
              )}
            </div>
          </div>
        ) : (
          <div className="flex items-center gap-3.5 rounded-card bg-surface-2/60 py-3 pr-3 pl-4">
            {isRepo ? <GitProviderMark provider={repoProvider(repo)} className="size-7 shrink-0" /> : <ServiceIcon service={ctx.node.service} source={c.source} />}
            {isRepo && repo ? (
              <a
                href={repoProvider(repo) === 'github' ? `https://github.com/${repo}` : repo.replace(/\.git$/, '')}
                target="_blank"
                rel="noreferrer noopener"
                className="min-w-0 flex-1 truncate text-subtitle font-medium hover:underline"
              >
                {repoLabel(repo)}
              </a>
            ) : (
              <span className="min-w-0 flex-1 truncate font-mono text-lead">{isRepo ? 'No repository' : c.source.image || 'No image'}</span>
            )}
            <IconButton label={isRepo ? 'Change repository' : 'Change image'} onClick={startEditing}>
              <Pencil className="size-4" />
            </IconButton>
            <Button size="sm" variant="outline" className="bg-transparent" onClick={() => setDisconnect(true)}>
              Disconnect
            </Button>
          </div>
        )}
        {!editing && c.source.type === 'image' && c.source.image && <ImageRegistry image={c.source.image} />}
        {!editing && c.source.type === 'image' && <ImageUpdate ctx={ctx} />}
      </Setting>
      {!editing && c.source.type === 'image' && (
        <AutoUpdateSetting isDatabase={false} value={c.source.autoUpdate} onChange={(w) => set('source', { autoUpdate: w })} />
      )}
      <ConfirmDialog
          open={disconnect}
          onOpenChange={setDisconnect}
          title={isRepo ? `Disconnect ${repo}?` : 'Disconnect the image?'}
          description="The running deployment keeps running. Nothing new can be deployed until another source is connected."
          confirmLabel="Disconnect"
          onConfirm={() => {
            set('source', { type: '', repo: '', branch: '', image: '', autoDeploy: false })
            setDisconnect(false)
            setBefore(null)
            setEditing(true)
          }}
        />

      {isRepo && (
        <>
          <Setting title="Branch" description="Deployments build this branch." keywords="git branch auto deploy automatic github push wait for ci checks actions">
            <div className="overflow-hidden rounded-card bg-surface-2/60">
              <div className="flex items-center gap-3 py-1 pr-3 pl-4">
                <GitBranch className="size-[18px] shrink-0 text-fg-muted" aria-hidden />
                <BranchPicker repo={repo} value={c.source.branch ?? ''} onChange={(b) => set('source', { branch: b })} />
              </div>
              <div className="flex items-center gap-3 border-t border-border bg-[color-mix(in_srgb,var(--fg)_2%,transparent)] py-2.5 pr-3 pl-4">
                <Zap className={cn('size-[18px] shrink-0', c.source.autoDeploy ? 'text-fg' : 'text-fg-subtle')} aria-hidden />
                <p className={cn('min-w-0 flex-1 text-lead', !c.source.autoDeploy && 'text-fg-muted')}>
                  {c.source.autoDeploy ? `Deploys when ${c.source.branch || 'the branch'} is pushed` : 'Deploys only when you deploy it'}
                </p>
                <Button size="sm" variant="outline" className="bg-transparent" onClick={() => set('source', { autoDeploy: !c.source.autoDeploy })}>
                  {c.source.autoDeploy ? 'Disable' : 'Enable'}
                </Button>
              </div>
              {/* GitHub's checks, GitLab's pipeline jobs, Gitea's and Forgejo's statuses (ADR 0045). */}
              {c.source.autoDeploy && (
                <div className="flex items-center gap-3 border-t border-border bg-[color-mix(in_srgb,var(--fg)_2%,transparent)] py-2.5 pr-3 pl-4">
                  <ShieldCheck className={cn('size-[18px] shrink-0', c.source.waitForCI ? 'text-fg' : 'text-fg-subtle')} aria-hidden />
                  <div className="min-w-0 flex-1">
                    <p className={cn('text-lead', !c.source.waitForCI && 'text-fg-muted')}>
                      {c.source.waitForCI ? 'Waits for CI to pass' : 'Deploys without waiting for CI'}
                    </p>
                    {c.source.waitForCI && <p className="mt-0.5 text-caption text-fg-muted">A push whose checks fail is skipped.</p>}
                  </div>
                  <Button size="sm" variant="outline" className="bg-transparent" onClick={() => set('source', { waitForCI: !c.source.waitForCI })}>
                    {c.source.waitForCI ? 'Stop Waiting' : 'Wait for CI'}
                  </Button>
                </div>
              )}
            </div>
          </Setting>
          <OptionalSetting
            title="Root directory"
            description="For monorepos: build from this folder."
            keywords="monorepo folder path"
            addLabel="Root Directory"
            hasValue={!!c.source.rootDir}
            onClear={() => set('source', { rootDir: '' })}
          >
            <RootDirField
              value={c.source.rootDir ?? ''}
              onChange={(v) => set('source', { rootDir: v })}
              suggestions={tree.data ? folderSuggestions(tree.data.folders, c.source.rootDir) : undefined}
              note={treeNote}
              onFocus={() => setWantTree(true)}
            />
          </OptionalSetting>
          <OptionalSetting
            title="Watch paths"
            description={
              rootScope(c.source.rootDir)
                ? `Deploy only when files matching these patterns change. Without any, pushes that change ${rootScope(c.source.rootDir)} deploy.`
                : 'Deploy only when files matching these patterns change.'
            }
            keywords="gitignore glob patterns trigger"
            addLabel="Watch Paths"
            hasValue={!!c.source.watchPaths?.length}
            onClear={() => set('source', { watchPaths: [] })}
          >
            <TagList
              label="Add a pattern"
              placeholder="Add a pattern, e.g. /apps/api/**"
              values={c.source.watchPaths ?? []}
              onChange={(v) => set('source', { watchPaths: v })}
              suggestions={tree.data ? watchSuggestions(tree.data.folders, c.source.rootDir) : undefined}
              suggestionsLabel="Patterns from the repository"
              suggestionsNote={treeNote}
              onFieldFocus={() => setWantTree(true)}
              autoFocus={!c.source.watchPaths?.length}
            />
          </OptionalSetting>
        </>
      )}
    </>
  )
}

function NetworkingSettings({ ctx, draft }: { ctx: ServicePanelContext; draft: Draft }) {
  const { service } = ctx.node
  const isDatabase = service.kind === 'database'
  return (
    <>
      {!isDatabase && <PublicNetworking ctx={ctx} />}
      {isDatabase && <TCPProxies ctx={ctx} />}
      <Setting title="Private network" description={`Other services in ${ctx.environment.name} reach it here, and nothing outside it.`} keywords="internal hostname dns private">
        <PrivateName slug={service.slug} aliases={draft.c.networking.aliases ?? []} ready={ctx.node.deployment?.status === 'active'} />
      </Setting>
      {!isDatabase && (
        <Setting title="Port" description="The port the app listens on. Empty: it gets a PORT variable to use." keywords="listen http">
          <Input aria-label="Port" type="number" min={1} max={65535} placeholder="Automatic" className="max-w-40" value={draft.c.networking.port ?? ''} onChange={(e) => draft.set('networking', { port: num(e.target.value) })} />
        </Setting>
      )}
    </>
  )
}

/** The service's private hostname, whether it answers yet, and the other names it answers to. */
function PrivateName({ slug, aliases, ready }: { slug: string; aliases: string[]; ready: boolean }) {
  const host = `${slug}.servera.internal`
  const others = [slug, ...aliases.filter((a) => a && a !== slug)]
  return (
    <div className="flex items-center gap-3.5 rounded-card bg-surface-2/60 py-3 pr-2 pl-4">
      {ready ? (
        <CircleCheck className="size-[18px] shrink-0 text-success" aria-label="Reachable" />
      ) : (
        <CircleDashed className="size-[18px] shrink-0 text-fg-subtle" aria-label="Reachable once it runs" />
      )}
      <div className="min-w-0 flex-1">
        <p className="truncate font-mono text-lead">{host}</p>
        <p className="mt-0.5 text-caption text-fg-muted">
          {ready ? 'Ready' : 'Reachable once it runs'} · also{' '}
          {others.map((o, i) => (
            <span key={o}>
              {i > 0 && ', '}
              <code className="rounded-xs bg-surface-3 px-1 py-px font-mono text-caption text-fg">{o}</code>
            </span>
          ))}
        </p>
      </div>
      <CopyButton value={host} label="Copy private hostname" />
    </div>
  )
}

/** A public endpoint: the address clients use, and the port it reaches inside the service. */
function EndpointRow({ address, port, onRemove }: { address: string; port: number; onRemove: () => void }) {
  return (
    <div className="group flex items-center gap-3.5 py-3 pr-2 pl-4">
      <EthernetPort className="size-[18px] shrink-0 text-fg-muted" aria-hidden />
      <p className="flex min-w-0 flex-1 items-center gap-2 font-mono text-lead">
        <span className="truncate">{address}</span>
        <ArrowRight className="size-3.5 shrink-0 text-fg-subtle" aria-label="to" />
        <span className="shrink-0 text-fg-muted">:{port}</span>
      </p>
      <span className="flex items-center">
        <CopyButton value={address} label={`Copy ${address}`} />
        <IconButton size="sm" label={`Remove ${address}`} onClick={onRemove}>
          <Trash2 className="size-3.5" />
        </IconButton>
      </span>
    </div>
  )
}

function PublicNetworking({ ctx }: { ctx: ServicePanelContext }) {
  const { service } = ctx.node
  const envId = ctx.environment.id
  const domains = useDomains(service.id, envId)
  const proxies = useTCPProxies(service.id, envId)
  const qc = useQueryClient()
  const [form, setForm] = useState<'domain' | 'tcp' | null>(null)
  const [hostname, setHostname] = useState('')
  const [port, setPort] = useState('')
  const [toDelete, setToDelete] = useState<{ kind: 'domain' | 'tcp'; id: string; name: string } | null>(null)
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: keys.domains(service.id, envId) })
    void qc.invalidateQueries({ queryKey: keys.tcpProxies(service.id, envId) })
    void qc.invalidateQueries({ queryKey: keys.canvas(ctx.projectId, envId) })
  }
  const close = () => {
    setForm(null)
    setHostname('')
    setPort('')
  }
  const createDomain = useMutation({
    mutationFn: (input: { hostname?: string; targetPort?: number }) => api.createDomain(service.id, envId, input),
    onSuccess: (d) => {
      toast.success(`${d.hostname} added`)
      close()
      refresh()
    },
  })
  const createTCP = useMutation({
    mutationFn: (applicationPort?: number) => api.createTCPProxy(service.id, envId, applicationPort),
    onSuccess: (p) => {
      toast.success(`Listening on ${p.domain}:${p.publicPort}`)
      close()
      refresh()
    },
  })
  const del = useMutation({
    mutationFn: (t: { kind: 'domain' | 'tcp'; id: string }) => (t.kind === 'domain' ? api.deleteDomain(t.id) : api.deleteTCPProxy(t.id)),
    onSuccess: () => {
      setToDelete(null)
      toast.success('Removed')
      refresh()
    },
  })
  const hasGenerated = domains.data?.some((d) => d.kind === 'generated')
  const rows = [
    ...(proxies.data ?? []).map((p) => ({
      key: p.id,
      kind: 'tcp' as const,
      name: `${p.domain}:${p.publicPort}`,
      port: p.applicationPort,
    })),
  ]

  return (
    <Setting title="Public network" description="Reach the service from the internet over HTTPS, or raw TCP." keywords="domain custom generated tcp proxy https">
      {domains.isPending || proxies.isPending ? (
        <Skeleton className="h-14 w-full" />
      ) : domains.isError ? (
        <ErrorState message={errorMessage(domains.error)} />
      ) : (
        (rows.length > 0 || (domains.data ?? []).length > 0) && (
          <ul className="divide-y divide-border overflow-hidden rounded-card bg-surface-2/60">
            {(domains.data ?? []).map((d) => (
              <DomainRow
                key={d.id}
                d={d}
                serviceId={service.id}
                envId={envId}
                onRemove={() => setToDelete({ kind: 'domain', id: d.id, name: d.hostname })}
              />
            ))}
            {rows.map((r) => (
              <li key={r.key}>
                <EndpointRow address={r.name} port={r.port} onRemove={() => setToDelete({ kind: r.kind, id: r.key, name: r.name })} />
              </li>
            ))}
          </ul>
        )
      )}
      {form === 'domain' ? (
        <form
          className="flex items-center gap-2 rounded-card bg-surface-2/60 p-2"
          onSubmit={(e) => {
            e.preventDefault()
            createDomain.mutate({ hostname: hostname.trim(), targetPort: num(port) })
          }}
        >
          <Input aria-label="Hostname" autoFocus required spellCheck={false} placeholder="app.example.com" value={hostname} onChange={(e) => setHostname(e.target.value)} />
          <Input aria-label="Target port" type="number" min={1} max={65535} placeholder="Port" className="w-24" value={port} onChange={(e) => setPort(e.target.value)} />
          <Button variant="ghost" onClick={close}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={createDomain.isPending} disabled={!hostname.trim()}>
            Add
          </Button>
        </form>
      ) : form === 'tcp' ? (
        <form
          className="flex items-center gap-2 rounded-card bg-surface-2/60 p-2"
          onSubmit={(e) => {
            e.preventDefault()
            createTCP.mutate(num(port))
          }}
        >
          <Input aria-label="Application port" autoFocus required type="number" min={1} max={65535} placeholder="Port the service listens on" value={port} onChange={(e) => setPort(e.target.value)} />
          <Button variant="ghost" onClick={close}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={createTCP.isPending} disabled={!port}>
            Add
          </Button>
        </form>
      ) : (
        <div className="flex flex-wrap gap-2">
          <Button
            size="sm"
            variant="outline"
            icon={<Sparkles className="size-3.5" />}
            loading={createDomain.isPending}
            disabled={hasGenerated}
            title={hasGenerated ? 'It already has a generated domain' : undefined}
            onClick={() => createDomain.mutate({})}
          >
            Generate Domain
          </Button>
          <Button size="sm" variant="outline" icon={<Plus className="size-3.5" />} onClick={() => setForm('domain')}>
            Custom Domain
          </Button>
          <Button size="sm" variant="outline" icon={<Plus className="size-3.5" />} onClick={() => setForm('tcp')}>
            TCP Proxy
          </Button>
        </div>
      )}
      <ConfirmDialog
        open={toDelete !== null}
        onOpenChange={(o) => !o && setToDelete(null)}
        title={`Remove ${toDelete?.name}?`}
        description={toDelete?.kind === 'tcp' ? 'Clients using the public port lose access.' : 'The hostname stops routing to the service at once.'}
        confirmLabel="Remove"
        loading={del.isPending}
        onConfirm={() => toDelete && del.mutate(toDelete)}
      />
    </Setting>
  )
}

/** For databases: public access through a TCP proxy, one switch. */
function TCPProxies({ ctx }: { ctx: ServicePanelContext }) {
  const { service } = ctx.node
  const envId = ctx.environment.id
  const proxies = useTCPProxies(service.id, envId)
  const qc = useQueryClient()
  const [confirmOff, setConfirmOff] = useState(false)
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: keys.tcpProxies(service.id, envId) })
    void qc.invalidateQueries({ queryKey: keys.serviceScoped(service.id, envId) })
  }
  const create = useMutation({ mutationFn: () => api.createTCPProxy(service.id, envId), onSuccess: refresh })
  const del = useMutation({
    mutationFn: (id: string) => api.deleteTCPProxy(id),
    onSuccess: () => {
      setConfirmOff(false)
      refresh()
    },
  })
  const requireTLS = useMutation({
    mutationFn: (v: { id: string; on: boolean }) => api.updateTCPProxy(v.id, { requireTls: v.on }),
    onSuccess: refresh,
  })
  const proxy = proxies.data?.[0]
  return (
    <>
      <Setting
        title="Public network"
        description="Connect from outside Servera over TCP, through a proxied address and port. Adds a *_PUBLIC_URL variable."
        keywords="tcp proxy external connect public url access"
      >
        {proxies.isPending ? (
          <Skeleton className="h-12 w-full" />
        ) : proxy ? (
          <div className="overflow-hidden rounded-card bg-surface-2/60">
            <EndpointRow address={`${proxy.domain}:${proxy.publicPort}`} port={proxy.applicationPort} onRemove={() => setConfirmOff(true)} />
            {proxy.protocol && (
              <div className="flex items-center gap-3.5 border-t border-border py-3 pr-4 pl-4">
                {proxy.requireTls ? (
                  <LockKeyhole className="size-[18px] shrink-0 text-fg-muted" aria-hidden />
                ) : (
                  <LockKeyholeOpen className="size-[18px] shrink-0 text-warning" aria-hidden />
                )}
                <div className="min-w-0 flex-1">
                  <p id="require-tls-label" className="text-lead">
                    Require TLS
                  </p>
                  <p className="text-xs text-fg-muted">
                    {proxy.requireTls
                      ? `Every connection is encrypted, with a certificate for ${proxy.domain} that clients can verify.`
                      : 'Unencrypted connections are let in too: their password and data cross the internet in plain text.'}
                  </p>
                </div>
                <Switch
                  label="Require TLS"
                  checked={proxy.requireTls}
                  disabled={requireTLS.isPending}
                  onChange={(on) => requireTLS.mutate({ id: proxy.id, on })}
                />
              </div>
            )}
          </div>
        ) : (
          <div>
            <Button size="sm" variant="outline" icon={<Plus className="size-3.5" />} loading={create.isPending} onClick={() => create.mutate()}>
              TCP Proxy
            </Button>
          </div>
        )}
      </Setting>
      <ConfirmDialog
        open={confirmOff}
        onOpenChange={setConfirmOff}
        title="Remove the TCP proxy?"
        description="Clients outside Servera lose access. Services using the public URL keep the old value until they are redeployed."
        confirmLabel="Remove"
        loading={del.isPending}
        onConfirm={() => proxy && del.mutate(proxy.id)}
      />
    </>
  )
}

const BUILDERS: Array<{ value: Builder | ''; label: string; description: string }> = [
  { value: '', label: 'Automatic', description: 'The Dockerfile if the repository has one, otherwise Railpack.' },
  { value: 'railpack', label: 'Railpack', description: 'Detects the language and builds without a Dockerfile.' },
  { value: 'dockerfile', label: 'Dockerfile', description: 'Builds the Dockerfile with BuildKit.' },
  { value: 'static', label: 'Static', description: 'Serves a folder of HTML, CSS and JS as it is, with no build step.' },
]

function BuildSettings({ draft }: { draft: Draft }) {
  const { c, set } = draft
  return (
    <>
      <Setting title="Builder" keywords="railpack dockerfile buildkit nixpacks">
        <ChoiceList label="Builder" value={(c.build.builder ?? '') as Builder | ''} onChange={(v) => set('build', { builder: v })} options={BUILDERS} />
      </Setting>
      {c.build.builder === 'static' ? (
        <>
          <Setting title="Directory to serve" description="Relative to the root directory." keywords="static public dist root folder">
            <Input aria-label="Directory to serve" spellCheck={false} placeholder="public" className="font-mono" value={c.build.staticDir ?? ''} onChange={(e) => set('build', { staticDir: e.target.value })} />
          </Setting>
          <Setting
            title="Single-page app"
            description="Paths with no file get index.html, so client-side routes load on refresh."
            keywords="spa fallback index.html router"
            action={<Switch label="Single-page app" checked={!!c.build.spaFallback} onChange={(on) => set('build', { spaFallback: on })} />}
          />
        </>
      ) : c.build.builder === 'dockerfile' ? (
        <Setting title="Dockerfile path" description="Relative to the root directory." keywords="dockerfile">
          <Input aria-label="Dockerfile path" spellCheck={false} placeholder="Dockerfile" className="font-mono" value={c.build.dockerfilePath ?? ''} onChange={(e) => set('build', { dockerfilePath: e.target.value })} />
        </Setting>
      ) : (
        <OptionalSetting
          title="Build command"
          description="Replaces the command Railpack detects."
          keywords="npm run build compile"
          addLabel="Build Command"
          hasValue={!!c.build.buildCommand}
          onClear={() => set('build', { buildCommand: '' })}
        >
          <Input aria-label="Build command" autoFocus={!c.build.buildCommand} spellCheck={false} placeholder="npm run build" className="font-mono" value={c.build.buildCommand ?? ''} onChange={(e) => set('build', { buildCommand: e.target.value })} />
        </OptionalSetting>
      )}
    </>
  )
}

const RESTART: Array<{ value: RestartPolicy; label: string; description: string }> = [
  { value: 'on-failure', label: 'On failure', description: 'Restart when it exits with an error.' },
  { value: 'always', label: 'Always', description: 'Restart whenever it stops.' },
  { value: 'never', label: 'Never', description: 'Leave it stopped.' },
]

function DeploySettings({ draft, isDatabase }: { draft: Draft; isDatabase: boolean }) {
  const { c, set } = draft
  const policy = (c.deploy.restartPolicy || 'on-failure') as RestartPolicy
  return (
    <>
      <OptionalSetting
        title="Start command"
        description="Replaces the image's own command."
        keywords="run cmd entrypoint"
        addLabel="Start Command"
        hasValue={!!c.deploy.startCommand}
        onClear={() => set('deploy', { startCommand: '' })}
      >
        <Input aria-label="Start command" autoFocus={!c.deploy.startCommand} spellCheck={false} placeholder="node server.js" className="font-mono" value={c.deploy.startCommand ?? ''} onChange={(e) => set('deploy', { startCommand: e.target.value })} />
      </OptionalSetting>
      {!isDatabase && (
        <OptionalSetting
          title="User"
          description="Replaces the image's own user: a name or UID, with an optional :group."
          keywords="uid gid run as user group"
          addLabel="User"
          hasValue={!!c.deploy.user}
          onClear={() => set('deploy', { user: '' })}
        >
          <Input aria-label="User" autoFocus={!c.deploy.user} spellCheck={false} placeholder="1000:1000" className="font-mono" value={c.deploy.user ?? ''} onChange={(e) => set('deploy', { user: e.target.value })} />
        </OptionalSetting>
      )}
      {!isDatabase && (
        <OptionalSetting
          title="Working directory"
          description="Replaces the image's own directory the command starts in."
          keywords="workdir cwd working_dir directory"
          addLabel="Working Directory"
          hasValue={!!c.deploy.workingDir}
          onClear={() => set('deploy', { workingDir: '' })}
        >
          <Input aria-label="Working directory" autoFocus={!c.deploy.workingDir} spellCheck={false} placeholder="/app" className="font-mono" value={c.deploy.workingDir ?? ''} onChange={(e) => set('deploy', { workingDir: e.target.value })} />
        </OptionalSetting>
      )}
      {!isDatabase && (
        <OptionalSetting
          title="Shared memory"
          description="The size of /dev/shm, for browsers and others that share memory between processes. Default 64 MB."
          keywords="shm_size shm dev/shm chrome chromium playwright puppeteer"
          addLabel="Shared Memory"
          hasValue={!!c.deploy.shmSizeMB}
          onClear={() => set('deploy', { shmSizeMB: undefined })}
        >
          <span className="flex items-center gap-2 text-body text-fg-muted">
            <span className="w-24">
              <Input aria-label="Shared memory in MB" autoFocus={!c.deploy.shmSizeMB} type="number" min={1} max={16384} placeholder="1024" value={c.deploy.shmSizeMB ?? ''} onChange={(e) => set('deploy', { shmSizeMB: num(e.target.value) })} />
            </span>
            MB
          </span>
        </OptionalSetting>
      )}
      {!isDatabase && (
        <OptionalSetting
          title="Pre-deploy command"
          description="Runs once before the new version starts, e.g. migrations."
          keywords="migrate migration release"
          addLabel="Pre-deploy Command"
          hasValue={!!c.deploy.preDeployCommand}
          onClear={() => set('deploy', { preDeployCommand: '' })}
        >
          <Input aria-label="Pre-deploy command" autoFocus={!c.deploy.preDeployCommand} spellCheck={false} placeholder="npm run migrate" className="font-mono" value={c.deploy.preDeployCommand ?? ''} onChange={(e) => set('deploy', { preDeployCommand: e.target.value })} />
        </OptionalSetting>
      )}
      {!isDatabase && <HealthcheckSetting draft={draft} />}
      {!isDatabase && (
        <OptionalSetting
          title="Cron schedule"
          description="Run on a schedule instead of staying up."
          keywords="cron job schedule periodic"
          addLabel="Schedule"
          hasValue={!!c.deploy.cronSchedule}
          onClear={() => set('deploy', { cronSchedule: '' })}
        >
          <div className="flex flex-col gap-2">
            <Input aria-label="Cron schedule" autoFocus={!c.deploy.cronSchedule} spellCheck={false} placeholder="*/15 * * * *" className="font-mono" value={c.deploy.cronSchedule ?? ''} onChange={(e) => set('deploy', { cronSchedule: e.target.value })} />
            <div className="flex flex-wrap gap-1.5">
              {CRON_PRESETS.map(([label, expr]) => (
                <button
                  key={expr}
                  type="button"
                  onClick={() => set('deploy', { cronSchedule: expr })}
                  className={cn(
                    'h-7 rounded-full px-3 text-caption font-medium transition-colors',
                    c.deploy.cronSchedule === expr ? 'bg-accent text-accent-fg' : 'bg-surface-2 text-fg-muted hover:text-fg',
                  )}
                >
                  {label}
                </button>
              ))}
            </div>
          </div>
        </OptionalSetting>
      )}
      <Setting title="Restart policy" description="What happens when the process exits, or stops answering with Keep Checking on." keywords="crash restart">
        <ChoiceList label="Restart policy" value={policy} onChange={(v) => set('deploy', { restartPolicy: v })} options={RESTART} />
        {policy === 'on-failure' && (
          <label className="flex items-center justify-between gap-3 px-1 text-body text-fg-muted">
            Give up after
            <span className="flex items-center gap-2">
              <Input type="number" min={0} placeholder="10" className="w-20" value={c.deploy.maxRestarts ?? ''} onChange={(e) => set('deploy', { maxRestarts: num(e.target.value) })} />
              restarts
            </span>
          </label>
        )}
      </Setting>
      {!isDatabase && (
        <Setting title="Overlap" description="Seconds the previous deployment keeps running once the new one is live and has the traffic." keywords="teardown overlap zero downtime">
          <span className="flex items-center gap-2 text-body text-fg-muted">
            <span className="w-24">
              <Input aria-label="Overlap in seconds" type="number" min={0} max={3600} placeholder={String(c.deploy.drainSeconds ?? 10)} value={c.deploy.overlapSeconds ?? ''} onChange={(e) => set('deploy', { overlapSeconds: num(e.target.value) })} />
            </span>
            seconds
          </span>
        </Setting>
      )}
      {!isDatabase && (
        <Setting title="Draining" description="Seconds a stopping replica has to finish its work, between SIGTERM and SIGKILL." keywords="teardown drain draining sigterm graceful shutdown">
          <span className="flex items-center gap-2 text-body text-fg-muted">
            <span className="w-24">
              <Input aria-label="Draining in seconds" type="number" min={10} max={3600} placeholder="10" value={c.deploy.drainSeconds ?? ''} onChange={(e) => set('deploy', { drainSeconds: num(e.target.value) })} />
            </span>
            seconds
          </span>
        </Setting>
      )}
    </>
  )
}

function ScaleSettings({ ctx, draft }: { ctx: ServicePanelContext; draft: Draft }) {
  const { c, set, setRes } = draft
  const nodes = useNodes(30_000)
  const node = nodes.data?.find((n) => n.id === ctx.node.deployment?.nodeId)
  const capacity = node && 'capacity' in node ? node.capacity : undefined
  const maxCpu = Math.max(1, capacity?.cpus ?? 8)
  const maxMem = Math.max(512, Math.floor((capacity?.memoryBytes ?? 16 * 2 ** 30) / 2 ** 20 / 128) * 128)
  const limited = !!(c.deploy.resources.cpus || c.deploy.resources.memoryMB)
  const isDatabase = ctx.node.service.kind === 'database'
  const hasVolume = ctx.node.volumes.length > 0
  return (
    <>
      <NodeSetting ctx={ctx} />
      {/* A serverless function's instances follow its requests (Source → Scale to zero). */}
      {!isDatabase && !(c.source.type === 'code' && c.deploy.scale) && (
        <Setting
          title="Replicas"
          description={
            hasVolume
              ? 'One replica: a volume is mounted by one container at a time.'
              : 'Copies running side by side, sharing the traffic.'
          }
          keywords="instances horizontal scale"
        >
          <div className={cn(hasVolume && 'pointer-events-none opacity-50')} aria-disabled={hasVolume || undefined}>
            <Stepper label="Replicas" value={hasVolume ? 1 : (c.deploy.replicas ?? 1)} min={1} max={50} onChange={(v) => set('deploy', { replicas: v })} unit={(n) => (n === 1 ? 'replica' : 'replicas')} />
          </div>
        </Setting>
      )}
      <ToggleSetting
        title="Resource limits"
        description="Cap CPU and memory per replica. Off: it may use what the server has."
        keywords="cpu memory ram vcpu limit"
        checked={limited}
        onChange={(on) => setRes(on ? { cpus: Math.min(1, maxCpu), memoryMB: Math.min(1024, maxMem) } : { cpus: undefined, memoryMB: undefined })}
      >
        <div className="flex flex-col gap-5">
          <Slider label="CPU" value={c.deploy.resources.cpus ?? 1} min={0.25} max={maxCpu} step={0.25} onChange={(v) => setRes({ cpus: v })} format={(v) => `${v} vCPU`} />
          <Slider
            label="Memory"
            value={c.deploy.resources.memoryMB ?? 1024}
            min={128}
            max={maxMem}
            step={128}
            onChange={(v) => setRes({ memoryMB: v })}
            format={(v) => (v >= 1024 ? `${+(v / 1024).toFixed(2)} GB` : `${v} MB`)}
          />
        </div>
      </ToggleSetting>
    </>
  )
}

function NodeSetting({ ctx }: { ctx: ServicePanelContext }) {
  const { service, deployment, volumes } = ctx.node
  const nodes = useNodes(10_000)
  const qc = useQueryClient()
  const [target, setTarget] = useState('')
  const [confirm, setConfirm] = useState(false)
  const move = useMutation({
    mutationFn: (nodeId: string) => api.moveService(service.id, ctx.environment.id, nodeId),
    onSuccess: (res) => {
      setConfirm(false)
      setTarget('')
      toast.success(`Moving ${service.name} to ${res.node}`, { description: 'A new deployment starts there.' })
      void qc.invalidateQueries({ queryKey: keys.canvas(ctx.projectId, ctx.environment.id) })
      void qc.invalidateQueries({ queryKey: keys.serviceScoped(service.id, ctx.environment.id) })
      void qc.invalidateQueries({ queryKey: keys.nodes })
    },
    onError: () => setConfirm(false),
  })
  const list = nodes.data ?? []
  const current = list.find((n) => n.id === deployment?.nodeId)
  const candidates = list.filter((n) => n.id !== current?.id && n.online && n.schedulable)
  const hasVolume = volumes.length > 0
  const targetNode = list.find((n) => n.id === target)
  if (nodes.isPending) return <Skeleton className="h-14 w-full" />
  return (
    <Setting title="Server" description={candidates.length ? 'Move it to another server; traffic switches once it is healthy.' : undefined} keywords="node move host machine">
      <div className="flex items-center gap-3 rounded-card bg-surface-2/60 py-2 pr-2 pl-4">
        <span className={cn('size-2 shrink-0 rounded-full', current?.online ? 'bg-success' : 'bg-fg-subtle')} />
        <span className="min-w-0 flex-1 truncate text-lead">
          {current ? current.name : 'Not running'}
          {current && 'meshIndex' in current && current.meshIndex != null && <span className="ml-2 font-mono text-caption text-fg-muted">10.127.0.{current.meshIndex}</span>}
        </span>
        {candidates.length > 0 && (
          <div className="flex items-center gap-1.5">
            <Select aria-label="Move to" value={target} className="h-8 w-44" disabled={move.isPending} onChange={(e) => setTarget(e.target.value)}>
              <option value="">Move to…</option>
              {candidates.map((n) => (
                <option key={n.id} value={n.id}>
                  {n.public === false ? `${n.name} (behind a router)` : n.name}
                </option>
              ))}
            </Select>
            <Button size="sm" icon={<Truck className="size-3.5" />} disabled={!target} loading={move.isPending} onClick={() => setConfirm(true)}>
              Move
            </Button>
          </div>
        )}
      </div>
      <ConfirmDialog
        open={confirm}
        onOpenChange={(o) => !move.isPending && setConfirm(o)}
        title={`Move ${service.name} to ${targetNode?.name ?? 'another server'}?`}
        description={
          (hasVolume
            ? `It stops while its volume is copied${service.kind === 'database' ? ' (after a backup)' : ''} and verified, then starts on ${targetNode?.name}. The old copy stays on ${current?.name ?? 'the previous server'}.`
            : `It is redeployed on ${targetNode?.name}.`) +
          // A machine behind a router (ADR 0085): what runs there waits for it instead of moving.
          (targetNode?.public === false ? ` ${targetNode.name} is behind a router: while it is off, ${service.name} is down, and it does not move on its own.` : '')
        }
        confirmLabel="Move Service"
        loading={move.isPending}
        onConfirm={() => target && move.mutate(target)}
      />
    </Setting>
  )
}

function VolumeSettings({ ctx }: { ctx: ServicePanelContext }) {
  const { service } = ctx.node
  const envId = ctx.environment.id
  const volumes = useVolumes(service.id, envId)
  const qc = useQueryClient()
  const [mountPath, setMountPath] = useState('')
  const [adding, setAdding] = useState(false)
  const create = useMutation({
    mutationFn: () => api.createVolume(service.id, envId, mountPath.trim()),
    onSuccess: () => {
      toast.success('Volume added')
      setAdding(false)
      void qc.invalidateQueries({ queryKey: keys.volumes(service.id, envId) })
      void qc.invalidateQueries({ queryKey: keys.canvas(ctx.projectId, envId) })
      ctx.markPending()
    },
  })
  const volume = volumes.data?.[0]
  const navigate = useNavigate()
  return (
    <Setting title="Volume" description="Storage that survives deploys and restarts." keywords="disk persistent data mount">
      {volumes.isPending ? (
        <Skeleton className="h-14 w-full" />
      ) : volume ? (
        // Its usage over time, its server and its removal are in the volume's own sheet.
        <button
          type="button"
          onClick={() => void navigate({ to: '.', search: (prev: Record<string, unknown>) => ({ ...prev, volume: volume.id, service: undefined, tab: undefined }) })}
          className="group flex w-full items-center gap-3.5 rounded-card bg-surface-2/60 px-4 py-3 text-left transition-colors hover:bg-surface-2"
        >
          <HardDrive className="size-[18px] shrink-0 text-fg-muted" />
          <div className="min-w-0 flex-1">
            <p className="font-mono text-lead">{volume.mountPath}</p>
            <p className="mt-0.5 text-caption text-fg-muted">
              {volume.name} · {volume.usedBytes ? `${bytes(volume.usedBytes)} used` : 'size not measured yet'} · created {relativeTime(volume.createdAt)}
            </p>
          </div>
          <span className="flex items-center gap-1 text-caption text-fg-muted group-hover:text-fg">
            Open <ArrowRight className="size-3.5" />
          </span>
        </button>
      ) : adding ? (
        <form
          className="flex items-center gap-2 rounded-card bg-surface-2/60 p-2"
          onSubmit={(e) => {
            e.preventDefault()
            create.mutate()
          }}
        >
          <Input aria-label="Mount path" autoFocus required spellCheck={false} placeholder="/data" className="font-mono" value={mountPath} onChange={(e) => setMountPath(e.target.value)} />
          <Button variant="ghost" onClick={() => setAdding(false)}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={create.isPending} disabled={!mountPath.startsWith('/')}>
            Add
          </Button>
        </form>
      ) : (
        <div>
          <Button size="sm" variant="outline" icon={<Plus className="size-3.5" />} onClick={() => setAdding(true)}>
            Volume
          </Button>
        </div>
      )}
    </Setting>
  )
}

function DatabaseSettings({ draft }: { draft: Draft }) {
  const { c, set } = draft
  const preset = presetOf(c.backup.schedule)
  const [custom, setCustom] = useState(preset === 'custom')
  return (
    <>
      <Setting
        title="Schedule"
        description="How often backups are taken (UTC). More often means less to lose; frequent backups are thinned after two days to one a day."
        keywords="backup cron schedule hourly daily"
      >
        <div className="grid grid-cols-[1fr_9rem] gap-3">
          <div className="flex flex-col gap-2">
            <Select
              aria-label="Backup frequency"
              value={custom ? 'custom' : preset}
              onChange={(e) => {
                const v = e.target.value
                if (v === 'custom') {
                  setCustom(true)
                  return
                }
                setCustom(false)
                set('backup', { schedule: SCHEDULE_PRESETS.find((p) => p.id === v)?.cron ?? '' })
              }}
            >
              {SCHEDULE_PRESETS.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.label}
                </option>
              ))}
              <option value="custom">Custom (cron)</option>
            </Select>
            {custom && (
              <Input aria-label="Backup schedule" spellCheck={false} placeholder="17 3 * * *" className="font-mono" value={c.backup.schedule ?? ''} onChange={(e) => set('backup', { schedule: e.target.value })} />
            )}
          </div>
          <label className="relative self-start">
            <Input aria-label="Retention in days" type="number" min={1} placeholder="14" className="pr-12" value={c.backup.retentionDays ?? ''} onChange={(e) => set('backup', { retentionDays: num(e.target.value) })} />
            <span className="pointer-events-none absolute top-1/2 right-3 -translate-y-1/2 text-caption text-fg-subtle">days</span>
          </label>
        </div>
      </Setting>
    </>
  )
}

function PasswordSetting({ ctx }: { ctx: ServicePanelContext }) {
  const { service } = ctx.node
  const envId = ctx.environment.id
  const qc = useQueryClient()
  const [open, setOpen] = useState(false)
  const key = keys.passwordRotation(service.id, envId)
  const rotation = useQuery({
    queryKey: key,
    queryFn: () => api.passwordRotation(service.id, envId).catch(() => null),
    refetchInterval: (q) => (q.state.data?.status === 'running' ? 1500 : false),
  })
  const reset = useMutation({
    mutationFn: () => api.resetDatabasePassword(service.id, envId),
    onSuccess: () => {
      setOpen(false)
      void qc.invalidateQueries({ queryKey: key })
    },
  })
  const r = rotation.data
  return (
    <Setting
      title="Password"
      description="A new password, applied in the database and in every service that uses it."
      keywords="rotate credentials reset"
      action={
        <Button size="sm" variant="outline" onClick={() => setOpen(true)} disabled={r?.status === 'running' || ctx.node.deployment?.status !== 'active'}>
          Reset Password
        </Button>
      }
    >
      {r && (
        <div className="rounded-card bg-surface-2/60 px-4 py-3 text-body">
          <p className="flex items-center gap-2">
            <span className={cn('size-2 rounded-full', r.status === 'failed' ? 'bg-danger' : r.status === 'running' ? 'bg-warning animate-pulse-dot' : 'bg-success')} />
            Last rotation {r.status === 'running' ? 'running' : r.status} · {relativeTime(r.startedAt)}
          </p>
          {!!r.steps?.length && <p className="mt-1 text-caption text-fg-muted">{r.steps.join(' · ')}</p>}
          {r.error && <p className="mt-1 text-caption text-danger">{r.error}</p>}
        </div>
      )}
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={`Reset the password of ${service.name}?`}
        description="Open connections keep working. Services that use it are redeployed with the new password; until then, their new connections fail (usually under a minute)."
        confirmLabel="Reset Password"
        loading={reset.isPending}
        onConfirm={() => reset.mutate()}
      />
    </Setting>
  )
}

function DangerSettings({ ctx, onDeleted }: { ctx: ServicePanelContext; onDeleted: () => void }) {
  const { service } = ctx.node
  const isDatabase = service.kind === 'database'
  const [open, setOpen] = useState(false)
  return (
    <Setting
      title="Delete service"
      description={
        isDatabase
          ? 'Stops it in every environment after a final backup, and removes it.'
          : 'Stops it in every environment and removes it with its deployments and variables.'
      }
      keywords="remove destroy"
      action={
        <Button variant="destructive" size="sm" className="shrink-0" onClick={() => setOpen(true)}>
          Delete Service
        </Button>
      }
    >
      <DeleteServiceDialog service={service} projectId={ctx.projectId} open={open} onOpenChange={setOpen} onDeleted={onDeleted} />
    </Setting>
  )
}

/**
 * The health check: an HTTP path or a command decides when a new deployment takes traffic, and,
 * with Keep Checking on, keeps being asked afterwards; a replica that stops answering is restarted
 * as the restart policy allows (ADR 0052).
 */
function HealthcheckSetting({ draft }: { draft: Draft }) {
  const { c, set } = draft
  const hasPath = !!c.deploy.healthcheckPath
  const hasCommand = !!c.deploy.healthcheckCommand
  const on = hasPath || hasCommand
  // Open while a command is being typed, before it has a character: the saved setting alone would
  // close it.
  const [enabled, setEnabled] = useState(on)
  // Which kind the form shows; the setting saved decides it until the other is picked.
  const [kind, setKind] = useState<'path' | 'command'>(hasCommand ? 'command' : 'path')
  const pick = (k: 'path' | 'command') => {
    setKind(k)
    set('deploy', k === 'path' ? { healthcheckPath: c.deploy.healthcheckPath || '/health', healthcheckCommand: '' } : { healthcheckPath: '', healthcheckCommand: c.deploy.healthcheckCommand || '' })
  }
  const policy = c.deploy.restartPolicy ?? 'on-failure'
  return (
    <ToggleSetting
      title="Healthcheck"
      description={kind === 'command' && on ? 'Take traffic only when this command exits 0.' : 'Take traffic only when this path answers 2xx.'}
      keywords="health ready liveness zero downtime timeout command keep checking unresponsive"
      checked={enabled}
      onChange={(v) => {
        setEnabled(v)
        set(
          'deploy',
          v
            ? kind === 'command'
              ? { healthcheckPath: '' }
              : { healthcheckPath: '/health', healthcheckCommand: '' }
            : { healthcheckPath: '', healthcheckCommand: '', healthcheckTimeout: undefined, liveness: false },
        )
      }}
    >
      <div className="flex flex-col gap-4">
        <div className="inline-flex w-fit rounded-control bg-surface p-0.5" role="radiogroup" aria-label="Check with">
          {(
            [
              ['path', 'HTTP Path'],
              ['command', 'Command'],
            ] as const
          ).map(([k, label]) => (
            <button
              key={k}
              type="button"
              role="radio"
              aria-checked={kind === k}
              onClick={() => pick(k)}
              className={cn('h-7 rounded-control px-3 text-caption font-medium', kind === k ? 'bg-surface-3 text-fg' : 'text-fg-muted hover:text-fg')}
            >
              {label}
            </button>
          ))}
        </div>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-[1fr_9rem]">
          {kind === 'path' ? (
            <label className="flex flex-col gap-1.5 text-caption text-fg-muted">
              Path
              <Input spellCheck={false} className="font-mono" value={c.deploy.healthcheckPath ?? ''} onChange={(e) => set('deploy', { healthcheckPath: e.target.value || '/' })} />
            </label>
          ) : (
            <label className="flex flex-col gap-1.5 text-caption text-fg-muted">
              Command, run in the container
              <Input
                spellCheck={false}
                className="font-mono"
                placeholder="curl -fsS localhost:3000/health"
                value={c.deploy.healthcheckCommand ?? ''}
                onChange={(e) => set('deploy', { healthcheckCommand: e.target.value })}
              />
            </label>
          )}
          <label className="flex flex-col gap-1.5 text-caption text-fg-muted">
            Timeout (seconds)
            <Input type="number" min={1} placeholder="300" value={c.deploy.healthcheckTimeout ?? ''} onChange={(e) => set('deploy', { healthcheckTimeout: num(e.target.value) })} />
          </label>
        </div>
        <div className="flex items-start gap-4 border-t border-border pt-3.5">
          <div className="min-w-0 flex-1">
            <p className="text-body font-medium">Keep checking</p>
            <p className="text-xs text-fg-muted">
              {!c.deploy.liveness
                ? 'Only while a deployment starts.'
                : policy === 'never'
                  ? 'Every 20 seconds after deploy; a replica that fails 3 times in a row is marked unresponsive and you are alerted.'
                  : 'Every 20 seconds after deploy; a replica that fails 3 times in a row is restarted, up to the restart policy’s limit.'}
            </p>
          </div>
          <Switch label="Keep checking" checked={!!c.deploy.liveness} onChange={(v) => set('deploy', { liveness: v })} />
        </div>
      </div>
    </ToggleSetting>
  )
}

/** The folder a push must change when a service has a root directory and no watch paths (ADR 0078). */
function rootScope(rootDir?: string): string | undefined {
  const root = (rootDir ?? '').trim().replace(/^\.\//, '').replace(/^\/+|\/+$/g, '')
  return root && root !== '.' ? `/${root}` : undefined
}

/** The root directory, with the repository's folders offered as it is typed. */
function RootDirField({
  value,
  onChange,
  suggestions,
  note,
  onFocus,
}: {
  value: string
  onChange: (v: string) => void
  suggestions?: string[]
  note?: string
  onFocus: () => void
}) {
  const matches = useMemo(() => filterSuggestions(suggestions ?? [], value).filter((s) => s !== '/' + value.replace(/^\/+/, '')), [suggestions, value])
  const suggest = useSuggest(matches, onChange)
  return (
    <SuggestPopover open={suggest.open} items={matches} active={suggest.active} onHover={suggest.setActive} onPick={suggest.pick} label="Folders in the repository" footer={note}>
      <Input
        aria-label="Root directory"
        autoFocus={!value}
        spellCheck={false}
        placeholder="/apps/api"
        className="font-mono"
        value={value}
        role={suggestions ? 'combobox' : undefined}
        aria-expanded={suggestions ? suggest.open : undefined}
        aria-autocomplete={suggestions ? 'list' : undefined}
        onFocus={() => {
          suggest.fieldProps.onFocus()
          onFocus()
        }}
        onBlur={suggest.fieldProps.onBlur}
        onChange={(e) => {
          onChange(e.target.value)
          suggest.reset()
        }}
        onKeyDown={(e) => {
          suggest.onKeyDown(e)
        }}
      />
    </SuggestPopover>
  )
}
