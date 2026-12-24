// What the version row of a database and its dialog say: support, a rebuild, and what it can move to.
import { absoluteDate, pluralize, relativeTime } from '@/lib/format'
import type { CanvasService, DBRebuild, DBVersionInfo, MongoVersionInfo, RedisVersionInfo, Support } from '@/lib/types'
import { sentence } from './format'

/** What a running database is: "PostgreSQL 17.12", "Valkey 9.0.1". */
export function versionName(info: DBVersionInfo): string {
  const name = 'targets' in info ? 'PostgreSQL' : 'flavor' in info ? { mysql: 'MySQL', mariadb: 'MariaDB' }[info.flavor] : 'modules' in info ? (info.server === 'redis' ? 'Redis' : 'Valkey') : 'MongoDB'
  return `${name} ${info.version}`
}

/** The release whose upgrade is not finished: "9.0" while the data of a MongoDB 9.0.9 is still in an older format. */
export function unfinished({ version, compatibility }: Pick<MongoVersionInfo, 'version' | 'compatibility'>): string | undefined {
  const series = version.split('.').slice(0, 2).join('.')
  return compatibility === series ? undefined : series
}

/** "30 Apr 2034" from "2034-04-30", the same day wherever it is read. */
const day = (iso: string) => absoluteDate(iso, 'UTC')

/** How long a release gets security fixes, and whether that is a reason to act: from half a year before the end. */
export function supportOf(s: Support | undefined): { text: string; ends: boolean } | undefined {
  if (!s?.eol || s.state === 'unknown') return undefined
  if (s.state === 'supported') return { text: `Security fixes until ${day(s.eol)}`, ends: false }
  return { text: s.state === 'ended' ? `No security fixes since ${day(s.eol)}` : `Security fixes end on ${day(s.eol)}`, ends: true }
}

/** Another image is chosen, and the database runs the old one until it is deployed. */
export function imageWaits({ config, deployment, next }: CanvasService): boolean {
  const runs = (next ?? deployment)?.config.source.image
  return !!runs && !!config.source.image && config.source.image !== runs
}

/** "Valkey 9" from "valkey/valkey-bundle:9-alpine". */
export function nameOfImage(image: string): string {
  const [path, tag = ''] = image.split('@')[0].split(/:(?=[^/]*$)/)
  const names: Array<[RegExp, string]> = [
    [/valkey/, 'Valkey'],
    [/redis/, 'Redis'],
    [/mariadb/, 'MariaDB'],
    [/mysql/, 'MySQL'],
    [/mongo/, 'MongoDB'],
    [/postgres/, 'PostgreSQL'],
  ]
  const name = names.find(([is]) => is.test(path))?.[1]
  const version = /^\d+(\.\d+)*/.exec(tag)?.[0]
  return name && version ? `${name} ${version}` : (name ?? path)
}

/** "0.9.1 → 0.9.2" from two builds of Servera's image ("servera-postgres:17-0.9.1"). */
export function buildChange(from: string, to: string): string {
  const build = (image: string) => /:\d+-(.+)$/.exec(image.split('@')[0])?.[1] ?? ''
  return build(from) && build(to) ? `${build(from)} → ${build(to)}` : build(to) || nameOfImage(to)
}

// Redis calls its own ReJSON, Valkey json.
const MODULES: Record<string, string> = { json: 'JSON', rejson: 'JSON', search: 'Search', bf: 'Bloom filters', timeseries: 'Time series', vectorset: 'Vector sets', ldap: 'LDAP' }

/** What was added to a Redis, in words and always in the same order: "JSON, Search, Bloom filters". */
export function modulesOf(ids: string[]): string {
  const known = Object.keys(MODULES)
  const at = (id: string) => (known.indexOf(id.toLowerCase()) + known.length + 1) % (known.length + 1)
  return [...ids].sort((a, b) => at(a) - at(b)).map((id) => MODULES[id.toLowerCase()] ?? id).join(', ')
}

/** What a Redis can move to, and what that brings: Valkey's bundle has modules an older image lacks. */
export function redisOffer(info: RedisVersionInfo): { name: string; brings?: string } | undefined {
  if (!info.updateImage) return undefined
  const bundle = /bundle/.test(info.updateImage) && !info.modules.some((m) => m !== 'ldap')
  return { name: nameOfImage(info.updateImage), brings: bundle ? 'JSON, search and Bloom filters' : undefined }
}

// ---- a rebuild (ADR 0027) ----------------------------------------------------------------------

export type RebuildState =
  | { is: 'running'; title: string; step: string; /** How many of its steps are behind. */ done: number }
  /** It runs on the new data, and the old is kept until someone says that all is well. */
  | { is: 'switched'; title: string; text: string; problem?: string }
  | { is: 'failed'; text: string; why: string; /** What it did to the database, where the reason does not say it. */ after?: string }

const STEPS: Record<DBRebuild['step'], [done: number, words: string]> = {
  '': [0, 'Starting'],
  checking: [0, 'Checking the image'],
  'read-only': [0, 'Pausing writes'],
  copying: [1, 'Copying every database. Reads work, writes wait.'],
  verifying: [2, 'Counting the rows on both sides. Reads work, writes wait.'],
  switching: [3, 'Restarting on the copy'],
  'rolling-back': [0, 'Restarting on the old data'],
}

/** A failure is told for three days; then the database has long been running as before. */
const TELL = 3 * 86_400_000

export const upgrades = ({ doc }: DBRebuild) => doc.fromMajor !== doc.toMajor

/** It copies, counts, switches or goes back: asked every two seconds until it is over. */
export const isRebuilding = (rb: DBRebuild | null | undefined): boolean => !!rb && (rb.status === 'running' || (rb.status === 'switched' && rb.step !== ''))

export function rebuildState(rb: DBRebuild | null | undefined, now: number): RebuildState | undefined {
  if (!rb) return undefined
  const { doc, status, detail } = rb
  if (isRebuilding(rb)) {
    const [done, step] = STEPS[rb.step]
    return { is: 'running', title: rb.step === 'rolling-back' ? 'Going back' : upgrades(rb) ? `Upgrading to ${doc.toMajor}` : 'Rebuilding', step, done }
  }
  if (status === 'switched') {
    return {
      is: 'switched',
      title: upgrades(rb) ? `Upgraded from ${doc.fromVersion}` : `Rebuilt ${relativeTime(rb.switchedAt, now)}`,
      text: `${doc.rows > 0 ? `All ${pluralize(doc.rows, 'row')} are there. ` : ''}The old data stays until you finish.`,
      problem: detail || undefined,
    }
  }
  if (status === 'failed' && rb.finishedAt && now - new Date(rb.finishedAt).getTime() < TELL) {
    const why = detail.replace(/\.$/, '')
    // Where it takes no writes yet, or going back failed too, it does not run as before, and the reason says so.
    const after = doc.readOnly || /runs as before|going back failed/.test(why) ? undefined : 'The database runs as before.'
    const text = `The ${upgrades(rb) ? 'upgrade' : 'rebuild'} failed ${relativeTime(rb.finishedAt, now)}: ${why}.`
    return { is: 'failed', text: after ? `${text} ${after}` : text, why: `${sentence(why)}.`, after }
  }
  return undefined
}
