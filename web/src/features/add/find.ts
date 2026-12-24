import { fold, oneSlip } from '@/lib/fold'
import { repoName, repoSource } from '@/lib/github'
import type { FunctionRuntime, GitHubRepo, Stack, Template } from '@/lib/types'
import { CHOICES, choiceName, type Choice } from './choices'
import { readSchedule } from './schedule'
import { isImage, understand, type Meaning } from './understand'

/** Everything there is to add by name. */
export interface Catalogue {
  databases: Template[]
  templates: Stack[]
  repos: GitHubRepo[]
  runtimes: FunctionRuntime[]
}

type RepoMeaning = Extract<Meaning, { is: 'repo' }>
export type FoundRepo = RepoMeaning & { known?: GitHubRepo }
export type Found =
  | FoundRepo
  | Exclude<Meaning, RepoMeaning>
  | { is: 'choice'; choice: Choice }
  | { is: 'database'; database: Template; version?: string }
  | { is: 'template'; template: Stack }
  | { is: 'function'; runtime: FunctionRuntime }
  | { is: 'prompt' }

// How well a word fits: the name itself, then how it begins, then a word inside it, then what else it
// is called, then what is said of it, then what a product of its kind is called elsewhere.
const NAME = 900
const STARTS = 800
const WORD = 700
const CALLED = 600
const ABOUT = 500
const KIN = 420
const INSIDE = 400
/** A sentence is work for an agent, unless something here answers most of it. */
const SENTENCE = 350

/** Words that say nothing about what is wanted. */
const SAYS_NOTHING = new Set(
  (
    'a add alternative an and any app application at best build can create deploy each every for free from get good have host hosted hosting i in install into is it launch lets like make ' +
    'me my need new of on open or our place put run self server service set simple site software some something source start system that the this to tool up us use want we where which with your'
  ).split(' '),
)

/** The products people know, and how the catalogue speaks of their kind. */
const KIND: Record<string, string> = {
  '1password': 'password manager',
  airtable: 'no code database',
  algolia: 'search engine',
  asana: 'project management',
  auth: 'single sign on',
  auth0: 'single sign on',
  authentication: 'single sign on',
  bitly: 'url shortener',
  chatgpt: 'chat with',
  commerce: 'sales',
  clerk: 'single sign on',
  cms: 'publishing',
  confluence: 'wiki',
  datadog: 'monitoring',
  discord: 'team chat',
  docusign: 'sign documents',
  dropbox: 'files calendars',
  ecommerce: 'sales',
  elasticsearch: 'search engine',
  erp: 'sales',
  evernote: 'notes',
  excel: 'spreadsheet',
  feedly: 'feed',
  gpt: 'chat with',
  helpdesk: 'shared inbox',
  heroku: 'github',
  ifttt: 'automation',
  intercom: 'shared inbox',
  jira: 'issue tracking',
  lastpass: 'password manager',
  launchdarkly: 'feature flags',
  linear: 'project management',
  links: 'url shortener',
  login: 'single sign on',
  looker: 'business intelligence',
  mailchimp: 'newsletters',
  medium: 'blogs',
  miro: 'whiteboard',
  mixpanel: 'web analytics',
  notion: 'wiki',
  okta: 'single sign on',
  pinecone: 'vector database',
  pingdom: 'uptime',
  plausible: 'web analytics',
  pocket: 'read it later',
  posthog: 'web analytics',
  quickbooks: 'invoicing',
  scraper: 'crawler',
  scraping: 'crawler',
  shop: 'sales',
  shopify: 'sales',
  slack: 'team chat',
  spotify: 'music',
  sso: 'single sign on',
  statuspage: 'status pages',
  store: 'sales',
  substack: 'newsletters',
  supabase: 'postgres',
  support: 'shared inbox',
  tableau: 'business intelligence',
  teams: 'team chat',
  todo: 'tasks',
  todoist: 'tasks',
  trello: 'kanban',
  vercel: 'github',
  weaviate: 'vector database',
  zapier: 'automation',
  zendesk: 'shared inbox',
}

/** What else each database is called, and what it is. */
const DATABASES: Record<string, { names: string; words: string }> = {
  postgres: { names: 'postgres pg psql', words: 'sql pgvector postgis timescaledb' },
  valkey: { names: 'redis valkey', words: 'cache queue key value' },
  redis: { names: 'redis', words: 'cache queue key value' },
  mysql: { names: 'mysql', words: 'sql' },
  mariadb: { names: 'mariadb', words: 'sql mysql' },
  mongo: { names: 'mongo mongodb', words: 'nosql document' },
}
const LANGUAGES: Record<string, string> = {
  bun: 'typescript javascript ts js',
  node: 'nodejs typescript javascript ts js',
  python: 'py',
  deno: 'typescript javascript ts js',
  go: 'golang',
}
/** What is said beside a language when a function in it is meant: "python webhook". */
const FUNCTION_WORDS = 'function serverless lambda webhook endpoint api cron script handler code'

/** Images people run by one word; without a tag it has to be one that has a "latest". */
const KNOWN_IMAGES =
  'nginx caddy httpd traefik haproxy rabbitmq memcached nats eclipse-mosquitto influxdb neo4j couchdb cassandra clickhouse adminer phpmyadmin drupal joomla mediawiki tomcat registry sonarqube busybox alpine ubuntu debian'.split(' ')

interface Entry {
  /** What it is called, any of them. */
  names: string[]
  /** What else it is called, or the kind of thing it is. */
  words?: string
  /** What is said of it. */
  about?: string
}

/** Where a word begins in a text; a word of one or two letters only counts whole ("go" is not "goals"). */
const at = (text: string | undefined, word: string) => (text ? ` ${text} `.indexOf(word.length > 2 ? ` ${word}` : ` ${word.trim()} `) : -1)
const has = (text: string | undefined, word: string) => at(text, word) >= 0

/** "blogs" finds "blog", "invoice" finds "invoicing". */
const forms = (word: string) => [word, ...['s', 'e', 'es', 'ing'].filter((end) => word.endsWith(end) && word.length - end.length > 3).map((end) => word.slice(0, -end.length))]

function fitWord(word: string, { names, words, about }: Entry): number {
  if (names.includes(word)) return NAME
  if (names.some((n) => n.startsWith(word))) return STARTS
  if (names.some((n) => has(n, word))) return WORD
  const all = forms(word)
  // "docker" is a container image before it is the beginning of "dockerfile".
  if (all.some((w) => has(words, w))) return CALLED + (has(words, `${word} `) ? 3 : 0)
  const inside = word.length > 2 && names.some((n) => n.replaceAll(' ', '').includes(word))
  // What stands first in a description is what the thing is for.
  const said = Math.min(...all.map((w) => at(about, w)).filter((i) => i >= 0))
  if (said < Infinity) return ABOUT - Math.min(60, said / 2) + (inside ? 40 : 0)
  const kind = KIND[word]
  if (kind && (has(words, kind) || has(about, kind))) return KIN - Math.min(10, Math.max(0, at(about, kind)) / 10)
  return inside ? INSIDE : 0
}

/** The words that say what is wanted; all of them, when none does. */
function wanted(text: string): string[] {
  const words = fold(text).split(' ').filter((w, _, all) => w && (w.length > 1 || all.length === 1))
  const telling = words.filter((w) => !SAYS_NOTHING.has(w))
  return telling.length ? telling : words
}

interface Scored<T> {
  found: T
  score: number
  /** It answers only some of what was typed. */
  partly?: boolean
}

/** How well an entry answers what was typed; with `partly`, also when it answers half of a sentence. */
function fit<T>(found: T, text: string, words: string[], e: Entry, partly = false): Scored<T> {
  const whole = fold(text)
  if (e.names.includes(whole)) return { found, score: NAME }
  const fits = words.map((w) => fitWord(w, e))
  const missed = fits.filter((f) => f === 0).length
  if (!words.length || missed > (partly ? words.length / 2 : 0)) return { found, score: 0 }
  // Of two that answer as much, the one whose name begins so.
  return { found, score: fits.reduce((a, b) => a + b, 0) / words.length + (e.names.some((n) => n.startsWith(whole)) ? 1 : 0), partly: missed > 0 }
}

/** The best first; what answers everything leaves no room for what answers half of it. */
function best<T>(list: Array<Scored<T>>): T[] {
  const some = list.filter((x) => x.score > 0)
  const complete = some.some((x) => !x.partly)
  return some
    .filter((x) => !complete || !x.partly)
    .sort((a, b) => b.score - a.score)
    .map((x) => x.found)
}

/** Its first sentence without where it keeps its data: "blog" finds Ghost, "mysql" does not. */
const purpose = (description: string) =>
  description
    .split(/;|\. /)[0]
    .replace(/,? (?:on|over|with its data in) (?:\w+(?: with \w+)?(?:, | and ))*(?:Postgres|MySQL|MariaDB|MongoDB|SQLite|Redis|Valkey)\b[^,]*$/, '')

// What was folded is kept: the same few hundred descriptions are read with every letter typed.
const entries = new WeakMap<object, Entry>()
function entry<T extends object>(of: T, make: (of: T) => Entry): Entry {
  let e = entries.get(of)
  if (!e) entries.set(of, (e = make(of)))
  return e
}
/** The key of a saved template is an ID, which nobody types. */
const namesOf = (t: Stack) => (t.saved ? [t.name] : [t.name, t.key])
const templateEntry = (t: Stack) => entry(t, () => ({ names: namesOf(t).map(fold), words: fold(t.category), about: fold(purpose(t.description)) }))
const databaseEntry = (t: Template) => entry(t, () => ({ names: [fold(t.name), t.key, ...(DATABASES[t.key]?.names.split(' ') ?? [])], words: DATABASES[t.key]?.words }))
const repoEntry = (r: GitHubRepo) =>
  entry(r, () => {
    const [owner, ...name] = r.fullName.split('/')
    return { names: [fold(name.join('/')), fold(r.fullName)], words: fold(`${owner} ${r.connection ?? ''}`) }
  })

export type FoundDatabase = Extract<Found, { is: 'database' }>

/** The version a database runs: the one asked for, or the one its image has where there is no choice. */
export const versionOf = ({ database, version }: Omit<FoundDatabase, 'is'>) => version ?? /:(\d[\d.]*)/.exec(database.image)?.[1]
const choicesOf = ({ versions }: Template): Array<string | undefined> => (versions?.length ? versions : [undefined])

/** What is named, without its version: "postgres:16-alpine", "16 postgres". */
const unversioned = (text: string) => fold(text.replace(/^\s*v?\d[\d.]*\s+/i, '').replace(/[\s:@]+v?\d.*$/i, ''))

const versionIn = (text: string) => /(?:^|[\s:@v])(\d+(?:\.\d+)*)/i.exec(text)?.[1]
/** The versions of a database that a text asks for: "16", "v8", "9.7.4". */
function versionsNamed(database: Template, text: string) {
  const typed = versionIn(text)
  const fits = (v = '') => v === typed || v.startsWith(`${typed}.`) || !!typed?.startsWith(`${v}.`)
  return typed ? choicesOf(database).filter((version) => fits(versionOf({ database, version }))) : []
}

/** The databases a text names, each in the versions it can have; the newest of each when nothing is typed. */
export function findDatabases(databases: Template[], text: string): FoundDatabase[] {
  const inVersions = (database: Template, versions: Array<string | undefined>) => versions.map((version) => ({ is: 'database' as const, database, version }))
  const newest = (list: Template[]) => list.flatMap((d) => inVersions(d, choicesOf(d).slice(0, 1)))
  if (!text.trim()) return newest(databases)
  // "16" is a version of whatever has it.
  if (/^\s*v?\d[\d.]*\s*$/i.test(text)) return databases.flatMap((d) => inVersions(d, versionsNamed(d, text)))
  const name = unversioned(text)
  if (!name) return []
  const scored = databases.map((d) => fit(d, name, name.split(' '), databaseEntry(d)))
  // "mysql" is MySQL; MariaDB, which only speaks like it, is for "sql". Which version is asked of the one named.
  const named = scored.filter((d) => d.score >= STARTS)
  if (!named.length) return newest(best(scored))
  // Redis and Valkey share a name: the one that has the very version is meant.
  const exact = (d: FoundDatabase) => Number(versionOf(d) === versionIn(text))
  const asked = best(named).flatMap((d) => inVersions(d, versionsNamed(d, text))).sort((a, b) => exact(b) - exact(a))
  return asked.length ? asked : best(named).flatMap((d) => inVersions(d, choicesOf(d)))
}

const byPush = (repos: GitHubRepo[]) => [...repos].sort((a, b) => b.pushedAt.localeCompare(a.pushedAt))

/** The repositories whose name, or owner and name, has all that was typed; of equals the one pushed to last. */
export function findRepos(repos: GitHubRepo[], text: string): GitHubRepo[] {
  if (!text.trim()) return byPush(repos)
  const words = fold(text).split(' ').filter(Boolean)
  return best(byPush(repos).map((r) => fit(r, text, words, repoEntry(r))))
}

/** The templates that answer a name or a need; all of them when nothing is typed. */
export function findTemplates(templates: Stack[], text: string): Stack[] {
  if (!text.trim()) return templates
  const words = wanted(text)
  return best(templates.map((t) => fit(t, text, words, templateEntry(t), true)))
}

const bare = (repo: string) => repoName(repo).replace(/\.git$/, '').toLowerCase()
/** The repository of a connected account that an address or owner/name means. */
export const knownRepo = (repos: GitHubRepo[], repo: string) => repos.find((r) => bare(repoSource(r)) === bare(repo))

const asRepo = (r: GitHubRepo): FoundRepo => ({ is: 'repo', repo: repoSource(r), known: r })

/** Every reading of a repository, an image or a file whose shape was recognised. */
function byShape(meant: Meaning[], text: string, all: Catalogue): Found[] {
  const first = meant[0]
  // "postgres:16" is the database, with its backups, before it is an image like any other.
  const database = first.is === 'image' && !first.image.includes('/') ? findDatabases(all.databases, text) : []
  // "acme/sh" may be on its way to acme/shop.
  const typed = text.trim().toLowerCase()
  const onTheWay = first.is === 'repo' && !typed.includes(':') ? byPush(all.repos).filter((r) => r.fullName.toLowerCase().startsWith(typed) && r.fullName.toLowerCase() !== typed) : []
  const read = meant.map((m): Found => (m.is === 'repo' ? { ...m, known: knownRepo(all.repos, m.repo) } : m))
  const known = read[0].is === 'repo' && read[0].known
  return known ? [read[0], ...onTheWay.map(asRepo)] : [...database, ...onTheWay.map(asRepo), ...read]
}

/**
 * What a text may mean, the likeliest first: what its shape says, then what has that name, then what
 * answers the need. The first is what Enter does.
 */
export function find(text: string, all: Catalogue, home: boolean): Found[] {
  if (!text.trim()) return []
  const meant = understand(text)
  if (meant.length) return byShape(meant, text, all)

  // Signs and pictures name nothing.
  if (!fold(text)) return [{ is: 'prompt' }]
  const databases = findDatabases(all.databases, text)
  // A database and nothing else: "postgres", "redis 8".
  if (databases.length && databaseEntry(databases[0].database).names.includes(unversioned(text))) return databases
  // "every ni", "weekdays at 8", "30 2 * * *": what is said is when.
  if (/^\s*every(?:\s+\S*){1,3}$/i.test(text) || (/\s/.test(text.trim()) && readSchedule(text))) return [{ is: 'choice', choice: 'cron' }]

  const typed = fold(text).split(' ')
  const image = text.trim().toLowerCase()
  // "home-assistant" is one name: all of it counts, and what answers half of it is not meant.
  const oneName = /^[a-z0-9][a-z0-9._-]*$/.test(image)
  const words = oneName ? typed : wanted(text)
  const scored: Array<Scored<Found>> = [
    ...CHOICES.map((c) => lift(fit({ is: 'choice' as const, choice: c.key }, text, words, { names: [fold(choiceName(c.key, home))], words: c.words }), 2)),
    ...all.templates.map((template) => lift(fit({ is: 'template' as const, template }, text, words, templateEntry(template), !oneName), 1)),
    ...databases.map((found) => ({ found, score: CALLED + 1 })),
    ...all.runtimes.map((runtime) => ({ found: { is: 'function' as const, runtime }, score: functionScore(runtime, words) })),
    ...byPush(all.repos).map((r) => fit(asRepo(r), text, typed, repoEntry(r))),
  ]
  const results = best(scored)
  if (!results.length) results.push(...guesses(words, all))
  // A sentence, or a wish that nothing answers whole, is work for an agent: before what answers half of it.
  if (!oneName && (typed.length > 3 || (words.length > 1 && !scored.some((x) => x.score > 0 && !x.partly)))) {
    const half = words.length > 2 && scored.every((x) => x.score < SENTENCE)
    results.splice(half ? 0 : results.length, 0, { is: 'prompt' })
  }
  if (results.length) return results
  // One word nothing here is called: an image, before it is a wish.
  if (!oneName) return [{ is: 'prompt' }]
  return KNOWN_IMAGES.includes(image) ? [{ is: 'image', image }] : [{ is: 'image', image }, { is: 'prompt' }]
}

/**
 * Whether the first answer stays the first, whatever repositories there are: what a text is by its
 * shape or its name does, what only answers to it does not.
 */
export function isCertain(text: string, first: Found | undefined): boolean {
  if (!first) return false
  const typed = fold(text)
  if (first.is === 'template') return namesOf(first.template).some((n) => fold(n).startsWith(typed))
  if (first.is === 'choice') return CHOICES.some((c) => c.key === first.choice && fold(c.name).startsWith(typed)) || !!readSchedule(text)
  // A word that is only thought to be an image may turn out to be a repository.
  if (first.is === 'image') return isImage(first.image) || KNOWN_IMAGES.includes(first.image)
  return first.is !== 'prompt' || typed.split(' ').length > 3
}

const lift = <T,>(s: Scored<T>, by: number): Scored<T> => (s.score > 0 ? { ...s, score: s.score + by } : s)

/** A function needs its language said; words like "api" beside it only make it surer. */
function functionScore(r: FunctionRuntime, words: string[]): number {
  const names = [r.key, ...(LANGUAGES[r.key] ?? '').split(' ').filter(Boolean)]
  const language = words.find((w) => names.includes(w) || (w.length > 3 && names.some((n) => n.startsWith(w))))
  if (!language || words.some((w) => w !== language && !names.includes(w) && !has(FUNCTION_WORDS, w))) return 0
  return r.key === language ? NAME : CALLED
}

/** For words that found nothing: what is spelled almost so. */
function guesses(words: string[], all: Catalogue): Found[] {
  const near = (names: string[]) =>
    words.every((w) => w.length > 3 && names.some((n) => [w.length - 1, w.length, w.length + 1].some((l) => l <= n.length && oneSlip(w, n.slice(0, l)))))
  return [
    ...all.databases.filter((d) => near(databaseEntry(d).names)).map((database) => ({ is: 'database' as const, database, version: choicesOf(database)[0] })),
    ...all.templates.filter((t) => near(templateEntry(t).names)).map((template) => ({ is: 'template' as const, template })),
    ...CHOICES.filter((c) => near(fold(c.name).split(' '))).map((c) => ({ is: 'choice' as const, choice: c.key })),
  ]
}

/** As much as fits beside a name on one line. */
const SHORT = 56

/** A template's description in the few words that stand beside its name; its category, when there are none. */
export function inShort({ description, category }: Pick<Stack, 'description' | 'category'>): string {
  const [first, ...rest] = purpose(description)
    .replace(/ \([^)]*\)/g, '')
    .split(':')[0]
    .replace(/\.$/, '')
    .replace(/^(?:An?|The) (.)/, (_, c: string) => c.toUpperCase())
    .split(', ')
  // The first clause with the whole of its list: "Scan, OCR, tag and search …", but not "…, with a form builder".
  const more = rest.findIndex((part) => /^(?:a|an|and|as|behind|edited|for|in|on|over|signing|so|synced|that|the|to|where|with)\b/.test(part))
  const clause = [first, ...rest.slice(0, more < 0 ? undefined : more)].join(', ').replace(/ (?:on|over) (?:Postgres|MySQL)$/, '')
  if (clause.length <= SHORT) return clause
  const cuts = [...clause.matchAll(/ (?:across|as|by|for|in|on|over|that|with) /g)].map((m) => m.index).filter((i) => i <= SHORT)
  return cuts.length ? clause.slice(0, cuts.at(-1)) : category
}
