import { expect, it } from 'vitest'
import { oneLine, pasted, typed } from './askedValue'

const pem = '-----BEGIN KEY-----\nabc\ndef\n-----END KEY-----\n'

it('keeps the lines of a pasted key', () => {
  expect(pasted('', pem, 0, 0)).toBe(pem)
  expect(pasted('', pem.replaceAll('\n', '\r\n'), 0, 0)).toBe(pem)
  expect(pasted('old', pem, 0, 3)).toBe(pem)
  expect(pasted(pem, pem, 0, oneLine(pem).length)).toBe(pem)
  expect(pasted('a\nbcd', 'x\ny', 1, 3)).toBe('a\nx\nyd')
  expect(oneLine(pem)).toBe('-----BEGIN KEY-----abcdef-----END KEY-----')
})

it('keeps them when something else is typed or deleted', () => {
  expect(typed('a\nb\nc', 'abxc')).toBe('a\nb\nxc')
  expect(typed('a\nb\nc', 'abcx')).toBe('a\nb\ncx')
  expect(typed('a\nb\nc', 'ab')).toBe('a\nb\n')
  expect(typed('a\nb\nc', 'xbc')).toBe('x\nb\nc')
  expect(typed('a\nb\nc', '')).toBe('')
  expect(typed('a\nb\n', 'x')).toBe('x')
  expect(typed('plain', 'plainer')).toBe('plainer')
})
