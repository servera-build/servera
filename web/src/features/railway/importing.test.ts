import { describe, expect, it, vi } from 'vitest'
import type { ImportResult, RailwayProject } from '@/lib/types'
import { allOrNone, importEach, stillPicked, type Import } from './importing'

const project = (id: string) => ({ id, name: id.toUpperCase(), services: 1, environments: [] }) as RailwayProject
const each = ['a', 'b', 'c'].map((id) => ({ project: project(id) }) as Import)

describe('several projects', () => {
  it('are made one after the other, each told of before the next begins', async () => {
    const did: string[] = []
    const run = (i: Import) => {
      did.push(`run ${i.project.id}`)
      return Promise.resolve({ project: { id: i.project.id } } as ImportResult)
    }
    const results = await importEach(each, run, (id) => did.push(`made ${id}`))
    expect(did).toEqual(['run a', 'made a', 'run b', 'made b', 'run c', 'made c'])
    expect(results.map((r) => r.project.id)).toEqual(['a', 'b', 'c'])
  })
  it('stop at the one that fails, by its name, and keep what was made', async () => {
    const made = vi.fn()
    const run = vi.fn((i: Import) => (i.project.id === 'b' ? Promise.reject(new Error('the token was revoked')) : Promise.resolve({} as ImportResult)))
    await expect(importEach(each, run, made)).rejects.toThrow('B was not imported: The token was revoked')
    expect(made.mock.calls).toEqual([['a']])
    expect(run).toHaveBeenCalledTimes(2)
  })
})

describe('what is ticked', () => {
  it('stays when the projects are read again, as far as they are still there', () => {
    expect([...stillPicked([project('a'), project('b')], new Set(['b', 'gone']))]).toEqual(['b'])
    expect([...stillPicked([project('a'), project('b')], new Set())]).toEqual([])
    expect([...stillPicked([project('a')], new Set())]).toEqual(['a'])
  })
  it('changes at once only for the projects that are shown', () => {
    expect([...allOrNone(['shop-1', 'shop-2'], new Set(['other']))]).toEqual(['other', 'shop-1', 'shop-2'])
    expect([...allOrNone(['shop-1', 'shop-2'], new Set(['other', 'shop-1']))]).toEqual(['other'])
  })
})
