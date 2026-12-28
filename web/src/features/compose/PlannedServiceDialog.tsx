import { Link } from '@tanstack/react-router'
import { useState, type ReactNode } from 'react'
import { Group, Groups, Row, ShowMore } from '@/components/Pane'
import { Code } from '@/components/code/Code'
import { DialogContent, DialogRoot } from '@/components/ui/Dialog'
import { Switch } from '@/components/ui/Input'
import { Segmented } from '@/components/ui/Tabs'
import { Line, NameText, valueButton, valueText } from '@/features/variables/Line'
import type { VariableList } from '@/features/variables/model'
import { Dots, Value, Word } from '@/features/variables/Value'
import { settingIsCode, settingLabel, settingLang, settingValue } from '@/lib/changes'
import { cn } from '@/lib/cn'
import { splitReferences } from '@/lib/references'
import { written } from '@/lib/startCommand'
import type { ComposeChoice, ComposePublic, ComposeService, ComposeVariable, References } from '@/lib/types'
import { becomes, capital, isMissed, isReadOnly, isVolume, missingImage, nameOf, plannedKind, volumeNote } from './composeText'
import { madeHere } from './values'

const SECRET = /(password|passwd|secret|token|_key$|^key$|apikey|api_key|private)/i

/** What will be set for one service of the file, and the two things a person may decide about it. */
export function PlannedServiceDialog({
  service,
  services,
  variables,
  typed,
  onChoose,
  onClose,
}: {
  service?: ComposeService
  /** All that come, for the references between them. */
  services: ComposeService[]
  /** The file's own variables, and what was typed for them. */
  variables: ComposeVariable[]
  typed: Record<string, string>
  onChoose: (c: ComposeChoice) => void
  onClose: () => void
}) {
  // Kept while the dialog leaves, so it does not go empty first.
  const [last, setLast] = useState(service)
  if (service && service !== last) setLast(service)
  const s = service ?? last
  return (
    <DialogRoot open={!!service} onOpenChange={(o) => !o && onClose()}>
      {s && (
        <DialogContent title={nameOf(s)} size="lg">
          <Groups className="gap-8">
            <Behind s={s} />
            <Setup s={s} services={services} onChoose={onChoose} />
            <Variables key={s.name} s={s} refs={referencesOf(s, services)} file={variables} typed={typed} />
          </Groups>
          <NotNeeded s={s} />
        </DialogContent>
      )}
    </DialogRoot>
  )
}

function Setup({ s, services, onChoose }: { s: ComposeService; services: ComposeService[]; onChoose: (c: ComposeChoice) => void }) {
  const bucket = s.database === 'bucket'
  const volumes = s.volumes ?? []
  // A build has no image to run yet, and a bucket is reached through the storage's own address.
  const reached = !s.build && !(s.managed && bucket)
  const fault = missingImage(s)?.why
  // An S3 server that could not become a bucket.
  const container = s.notCarried?.find((n) => n.what === 'bucket')?.why
  // What a deployment will run with, by the names and in the words of the service's Settings.
  const settings: Array<[string, string | number | false | undefined]> = [
    ['networking.port', !s.managed && s.port],
    ['deploy.startCommand', s.startArgs?.length ? written(s.startArgs) : s.startCommand?.replace(/^exec /, '')],
    ['deploy.healthcheckPath', s.healthcheckPath],
    ['deploy.replicas', (s.replicas ?? 0) > 1 && s.replicas],
    ['deploy.resources.cpus', s.cpus],
    ['deploy.resources.memoryMB', s.memoryMB],
    ['deploy.restartPolicy', s.restart === 'never' && 'Never'],
    ['deploy.user', s.user],
    ['deploy.workingDir', s.workingDir],
    ['deploy.shmSizeMB', s.shmSizeMB],
  ]
  return (
    <Group>
      {s.database && !s.build && (
        <Row title={bucket ? 'Servera bucket' : 'Managed database'} note={s.managed ? undefined : `Runs ${s.image} as it is, without backups`} value={s.managed && !bucket ? becomes(s) : undefined}>
          <Switch
            label={bucket ? 'Servera bucket' : 'Managed database'}
            checked={s.managed}
            // A database has no domain: what was public over HTTP starts private.
            onChange={(managed) => onChoose({ managed, public: managed && s.public === 'domain' ? '' : undefined })}
          />
        </Row>
      )}
      {!s.managed && !s.build && !s.database && (
        <Fact label="Image" note={fault ? <ImageFault why={fault} /> : container && capital(container)} tone={fault ? 'warning' : undefined}>
          {s.image}
        </Fact>
      )}
      {s.build && (
        <Row
          title="Repository"
          note={`Connect it after the import${s.build.context && s.build.context !== '.' ? `, with ${s.build.context} as its root directory` : ''}`}
          tone="warning"
        />
      )}
      {reached && (
        <Row title="Address" className="max-sm:[&>:first-child]:basis-full">
          <Segmented<ComposePublic>
            label="Address"
            value={s.public}
            onChange={(v) => onChoose({ public: v })}
            options={[...(s.managed ? [] : [{ value: 'domain' as const, label: 'Domain' }]), { value: 'tcp', label: 'TCP Proxy' }, { value: '', label: 'Private' }]}
          />
        </Row>
      )}
      {settings.flatMap(([path, value]) =>
        value ? (
          <Fact key={path} label={settingLabel(path)} plain={!settingIsCode(path)}>
            <Code lang={settingLang(path) ?? 'text'}>{settingValue(path, value) ?? ''}</Code>
          </Fact>
        ) : (
          []
        ),
      )}
      {volumes.map((v) => (
        <Fact key={v.path} label="Volume" note={volumeNote(services, s, v)} tone={v.bind ? 'warning' : undefined}>
          {v.path}
        </Fact>
      ))}
    </Group>
  )
}

/** Why an image cannot be pulled, and where a private one gets its registry. */
function ImageFault({ why }: { why: string }) {
  if (!why.startsWith('its registry')) return capital(why)
  return (
    <>
      Its registry does not have it. For a private image, add the registry in{' '}
      {/* Beside this page, which holds what was typed for the file. */}
      <Link to="/settings/$pane" params={{ pane: 'sources' }} target="_blank" className="underline underline-offset-2">
        Sources
      </Link>
      .
    </>
  )
}

/** A setting that is only read here, as it is written: a long one takes lines of its own. */
function Fact({ label, note, tone, plain, children }: { label: string; note?: ReactNode; tone?: 'warning'; plain?: boolean; children: ReactNode }) {
  return (
    <div className="flex min-h-[52px] flex-col justify-center px-5 py-3">
      <div className="flex flex-wrap items-baseline justify-between gap-x-6">
        <span className="text-body font-medium">{label}</span>
        <span className={cn('max-w-full min-w-0 break-words text-fg-muted', plain ? 'text-body tabular-nums' : 'font-mono text-caption')}>{children}</span>
      </div>
      {note && <p className={cn('mt-0.5 text-caption text-pretty', tone ? 'text-warning' : 'text-fg-muted')}>{note}</p>}
    </div>
  )
}

const FIRST = 8

function Variables({ s, refs, file, typed }: { s: ComposeService; refs: References; file: ComposeVariable[]; typed: Record<string, string> }) {
  const [all, setAll] = useState(false)
  const rewritten = new Map((s.rewrites ?? []).map((r) => [r.variable, r.from]))
  const vars = Object.entries(s.variables).sort(([a], [b]) => a.localeCompare(b))
  if (vars.length === 0) return null
  // A few more than that are shown at once.
  const shown = all || vars.length <= FIRST + 4 ? vars : vars.slice(0, FIRST)
  return (
    <Group title="Variables">
      <div role="list" className="divide-y divide-border">
        {shown.map(([k, v]) => (
          <VariableRow key={k} name={k} value={v} refs={refs} was={rewritten.get(k)} open={file.find((x) => v === `\${${x.name}}` && !typed[x.name]?.trim())} />
        ))}
      </div>
      <ShowMore left={vars.length - shown.length} onPress={() => setAll(true)} />
    </Group>
  )
}

/** A variable as the service gets it, told as in its Variables. A secret is hidden until it is pressed; a changed one says what it was. */
function VariableRow({ name, value, refs, was, open }: { name: string; value: string; refs: References; was?: string; open?: ComposeVariable }) {
  const [seen, setSeen] = useState(false)
  const secret = !open && SECRET.test(name) && value !== '' && !value.includes('${')
  const written = <Value v={{ key: name, value, id: name, environmentId: '', serviceId: null, updatedAt: '' }} list={UNREAD} refs={refs} shown />
  return (
    <Line
      name={<NameText>{name}</NameText>}
      onPress={secret ? () => setSeen(!seen) : undefined}
      value={
        secret ? (
          <button type="button" data-value aria-label={seen ? `Hide ${name}` : `Show ${name}`} className={cn(valueText, valueButton)}>
            {seen ? written : <Dots />}
          </button>
        ) : (
          <div className={cn(valueText, 'select-text')} title={was !== undefined && !SECRET.test(name) ? `${was} in the file` : undefined}>
            {open ? madeHere(open) ? <Word>Generated</Word> : <span className="flex h-5 items-center font-sans text-warning">Needs a value</span> : written}
          </div>
        )
      }
    />
  )
}

/** Nobody has read these variables yet: there is only what the file says. */
const UNREAD: VariableList = { variables: [], resolved: {}, unreadable: [], provided: [], changes: {} }

/** The services the import's own references lead to. It wrote them, so each leads somewhere. */
function referencesOf(s: ComposeService, services: ComposeService[]): References {
  const used = Object.values(s.variables).flatMap((v) => splitReferences(v).flatMap((p) => p.ref ?? []))
  return {
    shared: used.map((r) => r.key),
    services: services.map((o) => {
      const { service, source } = plannedKind(o)
      return { id: o.name, name: o.slug, slug: o.slug, ...service, sourceType: source.type, own: used.map((r) => r.key), provided: [] }
    }),
  }
}

/** What of the file is missed, each with why. What has a row of its own is said there. */
const missed = (s: ComposeService) => (s.notCarried ?? []).filter((n) => isMissed(n) && !isVolume(n))

function Behind({ s }: { s: ComposeService }) {
  const lost = missed(s)
  if (lost.length === 0) return null
  return (
    <Group title="Stays behind">
      {lost.map((n) => (
        <Row key={n.what} title={capital(n.what)} note={capital(n.why)} />
      ))}
    </Group>
  )
}

/** And what is not, in one line. */
function NotNeeded({ s }: { s: ComposeService }) {
  const moot = (s.notCarried ?? []).filter((n) => !isMissed(n) && !isVolume(n) && !isReadOnly(n) && !/^(build: |image |bucket$)/.test(n.what))
  if (moot.length === 0) return null
  return (
    <p className="mt-5 px-1 text-caption text-fg-muted">
      Not needed here:{' '}
      {moot.map((n, i) => (
        <span key={n.what} title={capital(n.why)}>
          {i > 0 && ', '}
          {n.what}
        </span>
      ))}
    </p>
  )
}
