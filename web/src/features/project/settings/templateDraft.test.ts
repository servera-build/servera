import { expect, it } from 'vitest'
import type { TemplateDraftValue } from '@/lib/types'
import { chosenFor, nameFrom, usesOf } from './templateDraft'

const value = (secret: boolean, suggested: TemplateDraftValue['suggested']): TemplateDraftValue => ({ places: [{ service: 'api', key: 'NOTE' }], value: '', secret, suggested })

it('sends only what the list offers, also after a change of environment', () => {
  const [secret, plain] = [value(true, 'ask'), value(false, 'keep')]
  expect(chosenFor(secret, {})).toBe('ask')
  expect(chosenFor(secret, { 'api.NOTE': 'generate' })).toBe('generate')
  expect(chosenFor(plain, { 'api.NOTE': 'generate' })).toBe('keep')
  expect(chosenFor(plain, { 'api.NOTE': 'ask' })).toBe('ask')
  expect(chosenFor(secret, { 'api.NOTE': 'keep' })).toBe('ask')
  expect(usesOf(secret).map(([use]) => use)).toEqual(['generate', 'ask'])
  expect(usesOf(plain).map(([use]) => use)).toEqual(['keep', 'ask'])
})

it('offers a name the server takes', () => {
  expect(nameFrom('Shop')).toBe('Shop')
  expect(nameFrom('a'.repeat(80))).toBe('a'.repeat(60))
  expect(nameFrom(`${'a'.repeat(59)} shop`)).toBe('a'.repeat(59))
  expect(nameFrom('🛒'.repeat(70))).toBe('🛒'.repeat(60))
})
