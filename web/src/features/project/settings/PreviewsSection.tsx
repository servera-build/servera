import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { ArrowRight, Circle, CircleCheck, ExternalLink, GitBranch, GitPullRequest, RefreshCw, TriangleAlert } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { toast } from 'sonner'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { Select, Switch } from '@/components/ui/Input'
import { SkeletonRows } from '@/components/ui/Skeleton'
import { api } from '@/lib/api'
import { repoLabel } from '@/lib/github'
import { absoluteTime, bytes, relativeTime } from '@/lib/format'
import { githubQuery, keys, useBackups, useIsAdmin } from '@/lib/queries'
import { useIsProjectAdmin } from '@/lib/workspace'
import type { Environment, PreviewDatabase, PreviewSettings, ProjectPreviews, PullRequestPreview, SeedState } from '@/lib/types'
import { SectionHeader } from './SettingsPage'

/** How long a preview's app stays awake unasked (ADR 0066): 0 is the default, 30 minutes. */
const SLEEP = [
  { value: 15, label: '15 minutes' },
  { value: 0, label: '30 minutes' },
  { value: 60, label: '1 hour' },
  { value: 240, label: '4 hours' },
  { value: -1, label: 'Never' },
]

const LIMITS = [1, 2, 3, 5, 10, 20]

/**
 * Pull request previews (ADR 0041): an environment per open pull request (a merge request on
 * GitLab), deleted when it closes, on GitHub, GitLab, Gitea and Forgejo (ADR 0045).
 */
export function PreviewsSection({ projectId, environments }: { projectId: string; environments: Environment[] }) {
  const qc = useQueryClient()
  const key = keys.previews(projectId)
  const data = useQuery({ queryKey: key, queryFn: () => api.previews(projectId), refetchInterval: 15_000 })
  const done = (d: ProjectPreviews) => {
    qc.setQueryData(key, d)
    void qc.invalidateQueries({ queryKey: keys.project(projectId) })
  }
  const save = useMutation({
    mutationFn: (s: PreviewSettings) => api.setPreviews(projectId, s),
    onSuccess: done,
  })
  const sync = useMutation({
    mutationFn: () => api.syncPreviews(projectId),
    onSuccess: done,
  })

  const [turningOff, setTurningOff] = useState(false)
  const d = data.data
  // What was chosen shows at once; the server's answer follows.
  const settings = save.isPending && save.variables ? save.variables : (d?.settings ?? { enabled: false })
  const bases = environments.filter((e) => !e.preview)
  const change = (patch: Partial<PreviewSettings>) => save.mutate({ ...settings, ...patch })
  const live = d?.previews.filter((p) => p.state === 'active').length ?? 0
  const github = useQuery({ ...githubQuery, staleTime: 30_000 })
  const gh = github.data
  // What previews need: a way to read the repositories' Git server, and a service built from one.
  const hasRepo = (d?.repos.length ?? 0) > 0
  // Some repository's change requests can be read: on GitHub, or through a connection.
  const readable = !hasRepo || (d?.repos.length ?? 0) > (d?.unread?.length ?? 0)
  const githubReady = !!(gh?.configured || gh?.staticToken || d?.github.token) && readable
  const ready = githubReady && hasRepo
  // GitHub repositories whose account the app is not installed on: private ones cannot be built,
  // and pull requests are looked at only every five minutes.
  const githubRepos = (d?.repos ?? []).filter((r) => !r.includes('://'))
  const uninstalled = gh?.configured
    ? [...new Set(githubRepos.map((r) => r.split('/')[0]))].filter(
        (owner) => !gh.installations?.some((i) => i.account.toLowerCase() === owner.toLowerCase()),
      )
    : []

  return (
    <>
      <SectionHeader
        title="Pull Request Previews"
        info="Each open pull request gets an environment of its own, running its branch with empty databases and its own domains. It is deleted when the pull request is closed."
      />
      {!d ? (
        <SkeletonRows rows={3} />
      ) : (
        <div className="flex flex-col gap-6">
          {!ready && d && (
            <Setup projectId={projectId} data={d} githubReady={githubReady} hasRepo={hasRepo} loading={github.isPending} />
          )}
          <section className="overflow-hidden rounded-panel bg-surface-2/60">
            <div className="flex items-start gap-4 px-5 py-4">
              <div className="min-w-0 flex-1">
                <p className="text-lead font-medium">Preview every pull request</p>
                <p className="mt-0.5 text-caption leading-relaxed text-fg-subtle">
                  {ready || settings.enabled
                    ? 'A pull request from a fork runs only once a project admin approves its commit.'
                    : 'Available once the steps above are done.'}
                </p>
              </div>
              <Switch
                label="Preview every pull request"
                checked={settings.enabled}
                disabled={save.isPending || (!ready && !settings.enabled)}
                onChange={(on) => (!on && live > 0 ? setTurningOff(true) : change({ enabled: on }))}
              />
            </div>
            {settings.enabled && (
              <div className="grid grid-cols-2 gap-4 border-t border-border px-5 py-4">
                <label className="flex flex-col gap-2">
                  <span className="text-body font-medium">Copy from</span>
                  <Select
                    value={settings.baseEnvironmentId ?? d.base?.id ?? ''}
                    disabled={save.isPending}
                    onChange={(e) => change({ baseEnvironmentId: e.target.value })}
                  >
                    {bases.map((e) => (
                      <option key={e.id} value={e.id}>
                        {e.name}
                      </option>
                    ))}
                  </Select>
                  <span className="text-xs text-fg-subtle">Its settings and variables; its data only as chosen below.</span>
                </label>
                <label className="flex flex-col gap-2">
                  <span className="text-body font-medium">At most</span>
                  <Select
                    value={String(settings.limit ?? 5)}
                    disabled={save.isPending}
                    onChange={(e) => change({ limit: Number(e.target.value) })}
                  >
                    {LIMITS.map((n) => (
                      <option key={n} value={n}>
                        {n} {n === 1 ? 'preview' : 'previews'} at once
                      </option>
                    ))}
                  </Select>
                  <span className="text-xs text-fg-subtle">Each runs every service of the project.</span>
                </label>
                <label className="flex flex-col gap-2">
                  <span className="text-body font-medium">Sleep after</span>
                  <Select
                    value={String(settings.sleepMinutes ?? 0)}
                    disabled={save.isPending}
                    onChange={(e) => change({ sleepMinutes: Number(e.target.value) })}
                  >
                    {SLEEP.map((o) => (
                      <option key={o.value} value={o.value}>
                        {o.label}
                      </option>
                    ))}
                  </Select>
                  <span className="text-xs text-fg-subtle">Apps with a domain, unasked for that long. The next visit wakes them.</span>
                </label>
              </div>
            )}
            {settings.enabled && d.base && d.databases.length > 0 && (
              <Seeds
                projectId={projectId}
                baseId={d.base.id}
                baseName={d.base.name}
                databases={d.databases}
                settings={settings}
                saving={save.isPending}
                onChange={(seeds) => change({ seeds })}
              />
            )}
          </section>

          {ready && (d.unread?.length ?? 0) > 0 && (
            <p className="flex items-start gap-3 px-1 text-body leading-relaxed text-warning">
              <TriangleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
              <span>
                Servera cannot read the pull or merge requests of {d.unread.map(repoLabel).join(', ')}: connect its Git server in Settings → Git
                and give it to this workspace.
              </span>
            </p>
          )}
          {ready && uninstalled.length > 0 && gh?.installUrl && (
            <p className="flex items-start gap-3 px-1 text-body leading-relaxed text-warning">
              <TriangleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
              <span>
                The GitHub App is not installed on {uninstalled.join(', ')}: Servera cannot build its private repositories, and
                looks at pull requests only every five minutes.{' '}
                <a href={gh.installUrl} target="_blank" rel="noreferrer" className="font-medium underline underline-offset-2">
                  Install It
                </a>
              </span>
            </p>
          )}
          {settings.enabled && ready && <Watching data={d} syncing={sync.isPending} onSync={() => sync.mutate()} />}
          {settings.enabled && ready && <PullRequests projectId={projectId} previews={d.previews} baseName={d.base?.name ?? 'production'} />}
        </div>
      )}
      <ConfirmDialog
        open={turningOff}
        onOpenChange={setTurningOff}
        title="Turn Previews Off?"
        description={`${live === 1 ? 'The open preview is' : `The ${live} open previews are`} deleted with their data. Pull requests get new ones if previews are turned on again.`}
        confirmLabel="Turn Off and Delete"
        danger
        onConfirm={() => {
          setTurningOff(false)
          change({ enabled: false })
        }}
      />
    </>
  )
}

/** What previews need before they can be turned on, as steps to take in order. */
function Setup({
  projectId,
  data,
  githubReady,
  hasRepo,
  loading,
}: {
  projectId: string
  data: ProjectPreviews
  githubReady: boolean
  hasRepo: boolean
  loading: boolean
}) {
  const navigate = useNavigate()
  const owner = useIsAdmin()
  const base = data.base
  const connectable = data.apps.filter((a) => a.source !== 'repo')
  const openSource = (serviceId: string) =>
    void navigate({
      to: '/projects/$projectId',
      params: { projectId },
      search: { env: base?.id, service: serviceId, tab: 'settings', section: 'source' },
    })
  return (
    <section className="rounded-panel bg-surface-2/60 px-5 py-4" aria-label="What previews need">
      <p className="text-lead font-medium">Previews need two things</p>
      <ol className="mt-3 flex flex-col gap-4">
        <Step
          done={githubReady}
          pending={loading}
          title="A Git server connected"
          text={
            githubReady
              ? 'Servera can read pull requests and clone their branches.'
              : data.unread.length > 0
                ? `Servera cannot read the pull or merge requests of ${data.unread.map(repoLabel).join(', ')}: connect its Git server and give it to this workspace.`
                : 'GitHub, GitLab, Gitea or Forgejo, so Servera sees pull and merge requests, clones their branches and shows the preview on each one.'
          }
          action={
            !githubReady &&
            (owner ? (
              <Button size="sm" onClick={() => void navigate({ to: '/settings', hash: 'github' })}>
                Connect a Git Server
              </Button>
            ) : (
              <span className="text-caption text-fg-subtle">Ask the installation's owner (Settings → Git).</span>
            ))
          }
        />
        <Step
          done={hasRepo}
          title={`A service in ${base?.name ?? 'the base environment'} built from a repository`}
          text={
            hasRepo
              ? `Pull requests to ${data.repos.map(repoLabel).join(', ')} get previews.`
              : connectable.length > 0
                ? "A pull request's branch runs in place of the branch this service builds. Connect one to its repository:"
                : 'The project has no app yet: add one from a Git repository, then come back.'
          }
        >
          {!hasRepo && connectable.length > 0 && (
            <ul className="mt-2 flex flex-col gap-1.5">
              {connectable.map((a) => (
                <li key={a.id} className="flex items-center gap-3 text-body">
                  <span className="min-w-0 flex-1 truncate">
                    <span className="font-medium">{a.name}</span>
                    <span className="text-fg-subtle"> · {a.source === 'image' ? 'runs an image' : 'no source yet'}</span>
                  </span>
                  <Button size="sm" onClick={() => openSource(a.id)}>
                    Connect Repository
                  </Button>
                </li>
              ))}
            </ul>
          )}
          {!hasRepo && connectable.length === 0 && (
            <Button
              size="sm"
              className="mt-2"
              onClick={() => void navigate({ to: '/projects/$projectId', params: { projectId }, search: { env: base?.id } })}
            >
              Open the Project
            </Button>
          )}
        </Step>
      </ol>
    </section>
  )
}

function Step({
  done,
  pending,
  title,
  text,
  action,
  children,
}: {
  done: boolean
  pending?: boolean
  title: string
  text: string
  action?: ReactNode
  children?: ReactNode
}) {
  return (
    <li className="flex items-start gap-3">
      {done ? (
        <CircleCheck className="mt-0.5 size-[18px] shrink-0 text-success" aria-label="Done" />
      ) : (
        <Circle className={`mt-0.5 size-[18px] shrink-0 text-fg-subtle ${pending ? 'animate-pulse' : ''}`} aria-label="To do" />
      )}
      <div className="min-w-0 flex-1">
        <div className="flex items-start gap-3">
          <div className="min-w-0 flex-1">
            <p className={`text-body font-medium ${done ? 'text-fg-muted' : ''}`}>{title}</p>
            <p className="mt-0.5 text-caption leading-relaxed text-fg-subtle">{text}</p>
          </div>
          {action}
        </div>
        {children}
      </div>
    </li>
  )
}

/** Which repositories are watched, and how their Git server's news reaches Servera. */
function Watching({ data, syncing, onSync }: { data: ProjectPreviews; syncing: boolean; onSync: () => void }) {
  const onGitHub = data.repos.some((r) => !r.includes('://'))
  const how = !onGitHub
    ? 'Servera looks every minute, and at once when the Git server can tell it.'
    : data.github.webhooks && data.github.token
    ? 'GitHub tells Servera at once, and Servera looks every minute too.'
    : data.github.token
      ? 'Servera looks every minute: GitHub cannot reach this installation to tell it.'
      : data.github.app
        ? 'Servera looks every five minutes (see above).'
        : 'Servera looks every five minutes: without the GitHub App (Settings → Git), GitHub allows 60 requests an hour.'
  return (
    <div className="flex items-start gap-3 px-1">
      <GitBranch className="mt-0.5 size-4 shrink-0 text-fg-muted" aria-hidden />
      <div className="min-w-0 flex-1 text-body leading-relaxed">
        {data.repos.length === 0 ? (
          <p className="text-warning">
            No service in {data.base?.name ?? 'the base environment'} builds from a repository, so there are no pull requests
            to preview.
          </p>
        ) : (
          <p className="text-fg-muted">
            Watching pull requests to{' '}
            {data.repos.map((r, i) => (
              <span key={r}>
                {i > 0 && ', '}
                <span className="font-medium text-fg">{repoLabel(r)}</span>
              </span>
            ))}{' '}
            aimed at the branch {data.base?.name} deploys. {how}
          </p>
        )}
      </div>
      <Button size="sm" icon={<RefreshCw className={syncing ? 'size-3.5 animate-spin' : 'size-3.5'} />} disabled={syncing} onClick={onSync}>
        Check Now
      </Button>
    </div>
  )
}

const STATE: Record<PullRequestPreview['state'], { label: string; tone: 'success' | 'neutral' | 'warning' }> = {
  active: { label: 'Preview', tone: 'success' },
  waiting: { label: 'Waiting for a Slot', tone: 'warning' },
  fork: { label: 'From a Fork', tone: 'neutral' },
  approval: { label: 'New Commit', tone: 'warning' },
  dismissed: { label: 'Dismissed', tone: 'neutral' },
}

function PullRequests({ projectId, previews, baseName }: { projectId: string; previews: PullRequestPreview[]; baseName: string }) {
  const navigate = useNavigate()
  const admin = useIsProjectAdmin(projectId)
  const qc = useQueryClient()
  const [approving, setApproving] = useState<PullRequestPreview | null>(null)
  // Approves the commit shown, never "whatever the head is now" (ADR 0059).
  const approve = useMutation({
    mutationFn: (p: PullRequestPreview) => api.approvePreview(projectId, p.id, p.headSha),
    onSuccess: (out, p) => {
      qc.setQueryData(keys.previews(projectId), out)
      void qc.invalidateQueries({ queryKey: keys.project(projectId) })
      setApproving(null)
      toast.success(p.state === 'approval' ? `Deploying the new commit of #${p.number}` : `#${p.number} gets its preview`)
    },
  })
  if (previews.length === 0) {
    return (
      <p className="rounded-panel bg-surface-2/60 px-5 py-8 text-center text-body text-fg-muted">
        No open pull requests. One opened to a branch this project builds gets its preview within a minute.
      </p>
    )
  }
  return (
    <ul className="divide-y divide-border overflow-hidden rounded-panel bg-surface-2/60">
      {previews.map((p) => {
        const st = STATE[p.state]
        return (
          <li key={p.id} className="flex min-h-[64px] items-center gap-3 px-5 py-3">
            <GitPullRequest className="size-4 shrink-0 text-fg-muted" aria-hidden />
            <div className="min-w-0 flex-1">
              <p className="flex items-center gap-2 text-lead font-medium">
                <span className="text-fg-muted">#{p.number}</span>
                <span className="truncate">{p.title}</span>
              </p>
              <p className="mt-0.5 flex items-center gap-1.5 truncate text-caption text-fg-subtle">
                <span className="font-mono">{p.headRef}</span>
                <ArrowRight className="size-3" aria-hidden />
                <span className="font-mono">{p.baseRef}</span>
                <span>· {p.author} · {relativeTime(p.updatedAt)}</span>
              </p>
            </div>
            {p.seeds?.map((sd) => <SeedBadge key={sd.serviceId} seed={sd} />)}
            <Badge tone={st.tone}>{st.label}</Badge>
            {admin && (p.state === 'fork' || p.state === 'approval') && (
              <Button size="sm" onClick={() => setApproving(p)}>
                {p.state === 'fork' ? 'Run Preview…' : 'Run New Commit…'}
              </Button>
            )}
            {(p.state === 'active' || p.state === 'approval') && p.environmentId && (
              <Button
                size="sm"
                onClick={() => void navigate({ to: '/projects/$projectId', params: { projectId }, search: { env: p.environmentId } })}
              >
                Open
              </Button>
            )}
            <a
              href={p.url}
              target="_blank"
              rel="noreferrer"
              aria-label={`Open #${p.number} where it is reviewed`}
              className="inline-flex size-8 items-center justify-center rounded-control text-fg-muted transition-colors hover:bg-surface-3 hover:text-fg"
            >
              <ExternalLink className="size-4" />
            </a>
          </li>
        )
      })}
      <ConfirmDialog
        open={!!approving}
        onOpenChange={(o) => !o && setApproving(null)}
        title={approving?.state === 'approval' ? `Run the new commit of #${approving.number}?` : `Run #${approving?.number} from ${approving?.author}’s fork?`}
        description={
          approving &&
          `Commit ${approving.headSha.slice(0, 7)} runs with a copy of ${baseName}'s variables, except sealed ones. Read its changes first; later commits wait for your approval again.`
        }
        confirmLabel={approving?.state === 'approval' ? 'Run New Commit' : 'Run Preview'}
        loading={approve.isPending}
        onConfirm={() => approving && approve.mutate(approving)}
      >
        {approving && (
          <a
            href={approving.url}
            target="_blank"
            rel="noreferrer"
            className="inline-flex items-center gap-1.5 text-body font-medium text-fg hover:underline"
          >
            Read #{approving.number}’s changes
            <ExternalLink className="size-3.5 text-fg-muted" aria-hidden />
          </a>
        )}
      </ConfirmDialog>
    </ul>
  )
}

/**
 * The backup each database of the base environment starts its previews from (ADR 0085): empty by
 * default, chosen by project admins, never for pull requests from forks.
 */
function Seeds({
  projectId,
  baseId,
  baseName,
  databases,
  settings,
  saving,
  onChange,
}: {
  projectId: string
  baseId: string
  baseName: string
  databases: PreviewDatabase[]
  settings: PreviewSettings
  saving: boolean
  onChange: (seeds: NonNullable<PreviewSettings['seeds']>) => void
}) {
  const admin = useIsProjectAdmin(projectId)
  const seeds = settings.seeds ?? []
  const choose = (serviceId: string, backupId: string) =>
    onChange([...seeds.filter((s) => s.serviceId !== serviceId), ...(backupId ? [{ serviceId, backupId }] : [])])
  return (
    <div className="flex flex-col gap-3 border-t border-border px-5 py-4">
      <div>
        <p className="text-body font-medium">Start databases from a backup</p>
        <p className="mt-0.5 text-caption leading-relaxed text-fg-subtle">
          The backup&apos;s data reaches the code of every pull request that gets a preview. Prefer a backup of an anonymized
          environment. Pull requests from forks always start empty.
        </p>
      </div>
      {databases.map((db) => (
        <SeedRow
          key={db.id}
          db={db}
          baseId={baseId}
          baseName={baseName}
          value={seeds.find((s) => s.serviceId === db.id)?.backupId ?? ''}
          disabled={saving || !admin}
          onChange={(backupId) => choose(db.id, backupId)}
        />
      ))}
    </div>
  )
}

function SeedRow({
  db,
  baseId,
  baseName,
  value,
  disabled,
  onChange,
}: {
  db: PreviewDatabase
  baseId: string
  baseName: string
  value: string
  disabled: boolean
  onChange: (backupId: string) => void
}) {
  const backups = useBackups(db.id, baseId)
  const usable = (backups.data ?? []).filter((b) => b.kind === 'logical' && b.status === 'succeeded')
  const missing = db.seed?.missing
  return (
    <label className="grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)] items-center gap-4">
      <span className="truncate text-body">{db.name}</span>
      <span className="flex flex-col gap-1">
        <Select value={value} disabled={disabled} onChange={(e) => onChange(e.target.value)}>
          <option value="">Empty (default)</option>
          {missing && value && <option value={value}>The chosen backup, no longer there</option>}
          {usable.map((b) => (
            <option key={b.id} value={b.id}>
              {absoluteTime(b.createdAt, { seconds: false })} · {bytes(b.sizeBytes)}
            </option>
          ))}
        </Select>
        {missing ? (
          <span className="text-xs text-warning">The chosen backup no longer exists: previews start {db.name} empty.</span>
        ) : (
          db.seed && (
            <span className="text-xs text-fg-subtle">
              A backup of {baseName} taken {relativeTime(db.seed.createdAt)}.
            </span>
          )
        )}
      </span>
    </label>
  )
}

const SEED: Record<SeedState['state'], { label: string; tone: 'success' | 'neutral' | 'warning' }> = {
  pending: { label: 'Restoring', tone: 'neutral' },
  restoring: { label: 'Restoring', tone: 'neutral' },
  done: { label: 'From a Backup', tone: 'success' },
  failed: { label: 'Started Empty', tone: 'warning' },
}

/** What became of one database's seed in a preview. */
function SeedBadge({ seed }: { seed: SeedState }) {
  const st = SEED[seed.state]
  return (
    <span title={seed.detail ? `${seed.serviceName}: ${seed.detail}` : seed.serviceName}>
      <Badge tone={st.tone}>
        {seed.serviceName}: {st.label}
      </Badge>
    </span>
  )
}
