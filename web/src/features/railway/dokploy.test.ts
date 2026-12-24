import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { expect, test } from 'vitest'
import type { ImportPlan } from '@/lib/types'
import { isAboutKey } from './importing'
import { AddressField } from './TokenField'
import { chosen, nothingLeftOut, whatComes } from './whatComes'

test('a plan from Dokploy says how the files come, and chooses by the IDs there', () => {
  const service = { sourceId: 'app-web', name: 'web', kind: 'app', warnings: [], volumeMount: '/uploads', moreVolumes: ['/cache'] }
  const plan = { source: 'dokploy', projectName: 'Shop', checklist: [], domains: [], environments: [{ sourceId: 'env', name: 'production', services: [service], sharedVariables: [], checklist: [] }] } as unknown as ImportPlan
  const left = nothingLeftOut(undefined)
  expect(whatComes(plan, left).services[0].remarks).toEqual(['The files in /uploads and /cache come with Copy the data, on the project’s map once it is here'])
  expect(chosen(plan, { ...left, services: new Set(['app-web']) })).toEqual({ environmentIds: ['env'], withoutServices: ['app-web'], withoutDomains: [] })
})

test('an address that is refused shows the way to HTTPS, also when it is none to a browser', () => {
  const steps = (plain: string) => renderToStaticMarkup(createElement(AddressField, { value: plain, onChange: () => {}, plain }))
  expect(steps('http://203.0.113.7:3000')).toContain('points to 203.0.113.7<')
  expect(steps('http://203.0.113.7:3000')).toContain('href="http://203.0.113.7:3000/dashboard/settings/server"')
  expect(steps('http://dok.example.com:3000')).toContain('points to the IP address of its server')
  for (const none of ['http://203.0.113.300:3000', 'http://203.0.113.7:99999', 'http://203.0.113.7.1:3000']) {
    expect(steps(none)).toContain('points to the IP address of its server')
    expect(steps(none)).not.toContain('href=')
  }
})

test('what is wrong with the address is said on it', () => {
  const field = renderToStaticMarkup(createElement(AddressField, { value: 'https://down.example.com', onChange: () => {}, error: 'Dokploy did not answer: no such host' }))
  expect(field).toContain('aria-invalid="true"')
  expect(field).toContain('Dokploy did not answer: no such host')
  expect(isAboutKey('Dokploy does not accept this API key')).toBe(true)
  for (const other of ['Dokploy did not answer: no such host', "this address does not answer like Dokploy's API", "Dokploy's address leads to another one: enter the one your browser ends up at"]) expect(isAboutKey(other)).toBe(false)
})
