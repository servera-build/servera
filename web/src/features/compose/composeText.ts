import { listed } from '@/lib/format'
import type { ComposeService, SourceConfig } from '@/lib/types'

/** Where a file dropped on a project's map waits for the import page. */
export const COMPOSE_HANDOFF = 'servera.compose'

const DATABASES: Record<string, string> = {
  postgres: 'PostgreSQL',
  mysql: 'MySQL',
  mariadb: 'MariaDB',
  redis: 'Redis',
  valkey: 'Redis (Valkey)',
  mongo: 'MongoDB',
}

/** The name on its card, also when the project already has a service called so: "db" is then "db-2". */
export function nameOf(s: ComposeService): string {
  if (s.title) return s.title
  if (s.managed && s.database === 'bucket') return 'Bucket'
  const n = /-(\d+)$/.exec(s.slug)?.[1]
  return n && !new RegExp(`[^a-z0-9]${n}$`, 'i').test(s.name) ? s.slug : s.name
}

/** The kind, template and icon a planned service's card shows, and what it runs. */
export function plannedKind(s: ComposeService): { service: { kind: string; template: string; icon: string }; source: SourceConfig } {
  const source = { type: s.build ? 'repo' : s.image ? 'image' : '', image: s.image, autoDeploy: false } as SourceConfig
  if (s.managed && s.database === 'bucket') return { service: { kind: 'bucket', template: 'bucket', icon: 'bucket' }, source }
  if (s.managed) return { service: { kind: 'database', template: s.database ?? '', icon: s.database ?? '' }, source }
  return { service: { kind: 'app', template: '', icon: '' }, source }
}

/** What a planned service becomes: "PostgreSQL 17", "Bucket", or the image it runs. */
export function becomes(s: ComposeService): string {
  if (s.managed && s.database === 'bucket') return 'Bucket'
  if (s.managed && s.database) return [DATABASES[s.database] ?? s.database, s.version].filter(Boolean).join(' ')
  return s.image
}

type PlannedVolume = NonNullable<ComposeService['volumes']>[number]

/** The other services that will use the same volume, the one it belongs to first; none for a volume of its own. */
export function sharedBy(services: readonly ComposeService[], s: ComposeService, v: PlannedVolume): string[] {
  const owner = v.sharedWith || s.name
  return services
    .filter((o) => o.name !== s.name && o.volumes?.some((x) => x.source === v.source && (x.sharedWith || o.name) === owner))
    .sort((a, b) => Number(b.name === owner) - Number(a.name === owner))
    .map(nameOf)
}

type Note = NonNullable<ComposeService['notCarried']>[number]

/**
 * Whether what does not come over is missed: a file, a second port, a volume that was shared. The
 * rest (a container's name, a network) has its answer on Servera.
 */
export const isMissed = (n: Note) =>
  /^(env_file|extends: |pre_start|port \d|file |directory |command: |the Docker socket|privileged|cap_add|devices|secrets and configs|network_mode: host|volumes_from|volume \S+ shared|user: |working_dir: |the image's entrypoint|x-servera\.|\w+=)/.test(n.what) ||
  // A directory that gets no volume in its place, or one of settings, which does not fill by itself.
  (n.what.startsWith('host directory ') && (!isVolume(n) || / \/(etc|usr|docker-entrypoint)/.test(n.why)))

/** The host's directory is said with the volume that takes its place. */
export const isVolume = (n: Note) => n.what.startsWith('host directory ') && n.why.endsWith(' gets a volume instead')

/** That a shared volume was read-only in the file is said with the volume. */
export const isReadOnly = (n: Note) => n.what.startsWith('read-only volume ')

/** What a planned volume's row says beside its path: what stays behind, or who shares it and that all can write to it. */
export function volumeNote(services: readonly ComposeService[], s: ComposeService, v: PlannedVolume): string | undefined {
  if (v.bind) return `Starts empty: ${v.source} stays behind`
  const others = sharedBy(services, s, v)
  if (others.length === 0) return undefined
  const readOnly = s.notCarried?.some((n) => n.what === `read-only volume ${v.source}`)
  return `${v.source}, shared with ${listed(others)}${readOnly ? '. The file has it read-only; here the service can write to it too' : ''}`
}

/** One thing that is missed, short enough for a card. */
function missing({ what }: Note): string {
  const shared = /^volume (\S+) shared /.exec(what)?.[1]
  if (shared) return `${shared} is not shared`
  const key = /^(\w+)=/.exec(what)?.[1]
  if (key) return `${key} needs a new value`
  if (what.startsWith('extends: ')) return `What it takes from ${what.slice(9)} stays behind`
  if (what.startsWith('command: ')) return 'Its command stays behind'
  if (what === "the image's entrypoint") return 'Check its start command'
  // A file is called what it is called; everything else starts the sentence.
  const file = /^(?:file|host directory|directory) .*?([^/]+)\/?$/.exec(what)?.[1]
  const name = file ?? capital(what.replace(/^cap_add: /, '').replace(/^(user|working_dir): .*/, '$1'))
  return `${name} ${/^(Devices|Secrets)/.test(name) ? 'stay' : 'stays'} behind`
}

/** Starts a sentence; a key of the file stays as it is written there. */
export const capital = (t: string) => (/^(\w*_\w*\b|x-servera\.)/.test(t) ? t : t[0].toUpperCase() + t.slice(1))

/** What its registry said about an image it did not hand over. */
export const missingImage = (s: ComposeService) => s.notCarried?.find((n) => n.what.startsWith('image '))

/** The one line under a planned service's name: what a person has to see to, else what it becomes. */
export function cardLine(s: ComposeService): { text: string; warn?: boolean } {
  if (missingImage(s)) return { text: 'Image not found', warn: true }
  if (s.build) return { text: 'Needs its repository', warn: true }
  const left = (s.notCarried ?? []).filter(isMissed)
  if (left.length === 1) return { text: missing(left[0]), warn: true }
  if (left.length > 1) return { text: `${left.length} things stay behind`, warn: true }
  return { text: becomes(s) }
}
