import { describe, expect, it } from 'vitest'
import type { ImportDomain, ImportPlan, ImportServicePlan, RailwayProject } from '@/lib/types'
import { chosen, names, nothingLeftOut, toggled, whatComes, type LeftOut } from './whatComes'

const svc = (sourceId: string, name: string, o: Partial<ImportServicePlan> = {}) =>
  ({ sourceId, name, kind: 'app', variables: [], customDomains: [], generateDomain: false, dataCopy: false, warnings: [], ...o }) as unknown as ImportServicePlan
const dom = (hostname: string, service: string, environment: string, o: Partial<ImportDomain> = {}) =>
  ({ hostname, service, environment, state: 'elsewhere', provider: 'Railway', cloudflare: false, taken: false, ...o }) as ImportDomain
const env = (sourceId: string, name: string, services: ImportServicePlan[]) => ({ sourceId, name, services, sharedVariables: [], checklist: [] })

const plan: ImportPlan = {
  source: 'railway',
  projectName: 'shop',
  checklist: [],
  environments: [
    env('prod', 'production', [
      svc('web', 'web', { uses: ['api'], warnings: ['Runs in one place, not in several regions'] }),
      svc('api', 'Api', { uses: ['db'], volumeMount: '/data' }),
      svc('db', 'Postgres', { kind: 'database', volumeMount: '/data', dataCopy: true }),
    ]),
    env('dev', 'development', [svc('web', 'web', { uses: ['db'], warnings: ['Runs in one place, not in several regions'] }), svc('mail', 'mail')]),
  ],
  domains: [dom('shop.example.com', 'web', 'production'), dom('api.example.com', 'Api', 'production'), dom('dev.example.com', 'web', 'development', { taken: true })],
}
const left = (o: Partial<Record<keyof LeftOut, string[]>> = {}): LeftOut => ({
  environments: new Set(o.environments),
  services: new Set(o.services),
  domains: new Set(o.domains),
})
const list = (l: LeftOut) => {
  const w = whatComes(plan, l)
  return [...w.services, ...w.databases].map((s) => `${s.name}${s.comes ? '' : ' stays'}${s.only.length ? ` (${s.only.join()})` : ''}`)
}

describe('whatComes', () => {
  it('has each service once, by name, with the environment it is only in', () => {
    expect(list(left())).toEqual(['Api (production)', 'mail (development)', 'web', 'Postgres (production)'])
  })

  it('follows the environments that come', () => {
    expect(list(left({ environments: ['dev'] }))).toEqual(['Api', 'web', 'Postgres'])
    expect(whatComes(plan, left({ environments: ['prod'] })).domains.map((d) => d.hostname)).toEqual(['dev.example.com'])
  })

  it('says each remark once, and that files on a volume stay', () => {
    const { services, databases } = whatComes(plan, left())
    expect(services.map((s) => s.remarks)).toEqual([['The files in /data stay on Railway'], [], ['Runs in one place, not in several regions']])
    expect(databases[0].remarks).toEqual([])
  })

  it('says who uses what stays, but not a service that stays too', () => {
    expect(whatComes(plan, left({ services: ['db'] })).databases[0]).toMatchObject({ comes: false, usedBy: ['web', 'Api'] })
    expect(whatComes(plan, left({ services: ['db', 'api'] })).databases[0].usedBy).toEqual(['web'])
  })

  it('keeps a domain with its service, and one that is taken', () => {
    const at = (l: LeftOut) => whatComes(plan, l).domains.map((d) => `${d.hostname} ${d.comes ? 'comes' : 'stays'}${d.fixed ? ' for good' : ''}`)
    expect(at(left({ services: ['web'], domains: ['api.example.com'] }))).toEqual([
      'api.example.com stays',
      'dev.example.com stays for good',
      'shop.example.com stays for good',
    ])
  })
})

describe('chosen', () => {
  it('names the environments, and what of them stays', () => {
    expect(chosen(plan, left({ environments: ['dev'], services: ['mail', 'db'], domains: ['shop.example.com'] }))).toEqual({
      environmentIds: ['prod'],
      withoutServices: ['db'],
      withoutDomains: ['shop.example.com'],
    })
  })
})

describe('nothingLeftOut', () => {
  const project = (...names: string[]) => ({ id: 'p', name: 'shop', services: 1, environments: names.map((name) => ({ id: name, name })) }) as RailwayProject
  it('leaves out the environments of pull requests, unless there is nothing else', () => {
    expect([...nothingLeftOut(project('production', 'shop-pr-42', 'pr-7', 'sprint')).environments]).toEqual(['shop-pr-42', 'pr-7'])
    expect(nothingLeftOut(project('shop-pr-42')).environments.size).toBe(0)
  })
})

it('turns one thing on and off', () => {
  expect([...toggled(new Set(['a']), 'b')]).toEqual(['a', 'b'])
  expect([...toggled(new Set(['a', 'b']), 'a')]).toEqual(['b'])
})

it('writes names as a sentence does', () => {
  expect([[], ['a'], ['a', 'b'], ['a', 'b', 'c'], ['a', 'b', 'c', 'd', 'e']].map((l) => names(l))).toEqual(['', 'a', 'a and b', 'a, b and c', 'a, b and 3 more'])
})
