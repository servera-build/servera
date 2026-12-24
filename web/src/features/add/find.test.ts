import { readdirSync, readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import type { FunctionRuntime, GitHubRepo, Stack, Template } from '@/lib/types'
import { find, findDatabases, findRepos, findTemplates, inShort, isCertain, versionOf, type Catalogue, type Found } from './find'

// The real catalogue: what people type has to find what is there today.
const folder = new URL('../../../../templates/', import.meta.url)
const templates = readdirSync(folder, { withFileTypes: true })
  .filter((d) => d.isDirectory())
  .map((d) => {
    const file = readFileSync(new URL(`${d.name}/compose.yaml`, folder), 'utf8')
    const about = /^x-servera:\n((?:[ #].*\n|\n)+)/m.exec(file)![1]
    const said = (key: string) => new RegExp(`^  ${key}: *(?:"(.*)"|'(.*)'|(.*))$`, 'm').exec(about)?.slice(1).find((v) => v !== undefined) ?? ''
    return { key: d.name, name: said('name'), category: said('category'), description: said('description'), retired: said('retired') } as Stack
  })
  .filter((t) => !t.retired)

const database = (key: string, name: string, ...versions: string[]) => ({ key, name, versions }) as unknown as Template
const databases = [
  database('postgres', 'PostgreSQL', '18', '17', '16'),
  database('valkey', 'Redis (Valkey)', '9', '8'),
  database('redis', 'Redis', '8.2', '8.12'),
  database('mysql', 'MySQL', '9.7', '8.4'),
  database('mariadb', 'MariaDB', '12.3', '11.8'),
  { key: 'mongo', name: 'MongoDB', image: 'mongo:8' } as Template,
]
const repo = (fullName: string, pushedAt: string, more: Partial<GitHubRepo> = {}) => ({ fullName, pushedAt, provider: 'github', cloneUrl: `https://github.com/${fullName}.git`, ...more }) as GitHubRepo
const repos = [
  repo('acme/api', '2026-12-01T00:00:00Z'),
  repo('acme/shop', '2026-12-20T00:00:00Z'),
  repo('alexm/shop-theme', '2026-12-21T00:00:00Z'),
  repo('platform/collector', '2026-11-01T00:00:00Z', { provider: 'gitlab', cloneUrl: 'https://gitlab.com/platform/collector.git' }),
]
const runtimes = [
  { key: 'bun', name: 'Bun' },
  { key: 'node', name: 'Node' },
  { key: 'python', name: 'Python' },
  { key: 'go', name: 'Go' },
] as FunctionRuntime[]
const all: Catalogue = { databases, templates, repos, runtimes }

const said = (f: Found): string =>
  f.is === 'repo'
    ? f.repo
    : f.is === 'image'
      ? f.image
      : f.is === 'database'
        ? [f.database.key, f.version].filter(Boolean).join(' ')
        : f.is === 'template'
          ? f.template.key
          : f.is === 'function'
            ? `${f.runtime.key} function`
            : f.is === 'choice'
              ? `the choice ${f.choice}`
              : f.is
const answers = (text: string) => find(text, all, false).map(said)

it('reads the catalogue', () => expect(templates.length).toBeGreaterThan(70))

describe('the first answer is the one meant', () => {
  it.each([
    ['wordpress', 'wordpress'],
    ['Word Press', 'wordpress'],
    ['uptime kuma', 'uptime-kuma'],
    ['slack', 'mattermost'],
    ['sentry', 'glitchtip'],
    ['password manager', 'vaultwarden'],
    ['workflow automation', 'n8n'],
    ['worpress', 'wordpress'],
    ['postgres', 'postgres 18'],
    ['postgres 16', 'postgres 16'],
    ['postgres:16', 'postgres 16'],
    ['pg', 'postgres 18'],
    ['mongo', 'mongo'],
    ['redis', 'valkey 9'],
    ['mysql 8.4', 'mysql 8.4'],
    ['16', 'postgres 16'],
    ['postgres:16-alpine', 'postgres 16'],
    ['every', 'the choice cron'],
    ['every ni', 'the choice cron'],
    ['every night', 'the choice cron'],
    ['weekdays at 8', 'the choice cron'],
    ['30 2 * * *', 'the choice cron'],
    ['each of my customers gets an invoice', 'prompt'],
    ['s3', 'the choice bucket'],
    ['docker compose', 'the choice compose'],
    ['github', 'the choice git'],
    ['cron', 'the choice cron'],
    ['railway', 'the choice railway'],
    ['python function', 'python function'],
    ['golang', 'go function'],
    ['shop', 'acme/shop'],
    ['acme/sh', 'acme/shop'],
    ['collector', 'https://gitlab.com/platform/collector.git'],
    ['acme/shop', 'acme/shop'],
    ['https://github.com/acme/shop', 'acme/shop'],
    ['nginx', 'nginx'],
    ['nginx:1.27', 'nginx:1.27'],
    ['ghcr.io/acme/web', 'ghcr.io/acme/web'],
    ['an app where my team votes on lunch', 'prompt'],
    ['frobnicator', 'frobnicator'],
    ['Frobnicator', 'frobnicator'],
    ['home-assistant', 'home-assistant'],
    ['my-tool', 'my-tool'],
    ['postgres-exporter', 'postgres-exporter'],
    ['password-manager', 'vaultwarden'],
    ['node.js', 'node function'],
    ['müzik', 'prompt'],
  ])('%s', (text, first) => expect(answers(text)[0]).toBe(first))
})

it('takes a word nothing here is called for an image, until the repositories say otherwise', () => {
  expect(answers('frobnicator')).toEqual(['frobnicator', 'prompt'])
  expect(answers('my-tool')).toEqual(['my-tool', 'prompt'])
  const first = (text: string) => find(text, all, true)[0]
  expect(isCertain('frobnicator', first('frobnicator'))).toBe(false)
  for (const text of ['nginx', 'ghcr.io/acme/web']) expect(isCertain(text, first(text)), text).toBe(true)
})

it('answers a need with everything of its kind', () => {
  expect(answers('analytics').slice(0, 4).sort()).toEqual(['matomo', 'metabase', 'superset', 'umami'])
  expect(answers('a blog').slice(0, 2).sort()).toEqual(['ghost', 'wordpress'])
})

it('says nothing before anything is typed', () => expect(answers('  ')).toEqual([]))

it('finds nothing by signs and pictures', () => {
  for (const text of ['???', '🙂', '-', '…']) {
    expect(answers(text), text).toEqual(['prompt'])
    for (const found of [findRepos(repos, text), findDatabases(databases, text), findTemplates(templates, text)]) expect(found, text).toEqual([])
  }
})

it('offers the earlier majors of a database that is named, and only the one asked for', () => {
  expect(answers('postgres')).toEqual(['postgres 18', 'postgres 17', 'postgres 16'])
  expect(answers('postgres 16')).toEqual(['postgres 16'])
  expect(answers('redis 8.2')).toEqual(['redis 8.2', 'valkey 8'])
  expect(answers('redis 8')[0]).toBe('valkey 8')
  expect(answers('postgres 12')).toEqual(['postgres 18', 'postgres 17', 'postgres 16'])
  expect(findDatabases(databases, '').map(versionOf)).toEqual(['18', '9', '8.2', '9.7', '12.3', '8'])
  expect(findDatabases(databases, '8').map((d) => `${d.database.key} ${versionOf(d)}`)).toEqual(['valkey 8', 'redis 8.2', 'redis 8.12', 'mysql 8.4', 'mongo 8'])
})

it('knows a repository of a connected account by any of its addresses', () => {
  for (const text of ['acme/shop', 'https://github.com/acme/shop.git', 'git@github.com:acme/shop.git']) expect(find(text, all, false)[0]).toMatchObject({ is: 'repo', known: { fullName: 'acme/shop' } })
  expect(find('acme/unknown', all, false)[0]).toMatchObject({ is: 'repo', repo: 'acme/unknown', known: undefined })
})

it('has the repository pushed to last first', () => {
  expect(findRepos(repos, '').map((r) => r.fullName)).toEqual(['alexm/shop-theme', 'acme/shop', 'acme/api', 'platform/collector'])
  expect(findRepos(repos, 'acme').map((r) => r.fullName)).toEqual(['acme/shop', 'acme/api'])
})

it('finds a template by the product it stands in for', () => {
  for (const [product, template] of Object.entries({ notion: 'outline', airtable: 'baserow', zapier: 'activepieces', trello: 'kanboard', '1password': 'vaultwarden', mailchimp: 'listmonk', bitly: 'shlink', supabase: 'directus' })) {
    expect(findTemplates(templates, product).map((t) => t.key), product).toContain(template)
  }
})

it('does not take the ID of a saved template for a name', () => {
  const own = { key: '01942b7e-5c11-7ada-9f3e-feed0c1d2e3f', name: 'Shop', category: 'Your Templates', description: '', saved: {} } as unknown as Stack
  const found = (text: string) => find(text, { ...all, repos: [], templates: [own, ...templates] }, false)
  expect(found('shop')[0]).toEqual({ is: 'template', template: own })
  for (const text of ['01', 'ada', 'feed', own.key]) expect(found(text), text).not.toContainEqual({ is: 'template', template: own })
  expect(isCertain('sho', { is: 'template', template: own })).toBe(true)
  expect(isCertain('01', { is: 'template', template: own })).toBe(false)
})

it('says what a template is in one short line', () => {
  for (const t of templates) {
    expect(inShort(t).length, `${t.key}: ${inShort(t)}`).toBeLessThanOrEqual(56)
    expect(inShort(t), t.key).toMatch(/^[\p{Lu}\d].*[^,.:;]$/u)
  }
})
