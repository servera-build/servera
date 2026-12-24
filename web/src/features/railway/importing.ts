import { errorMessage } from '@/lib/api'
import type { ImportPlan, ImportResult, RailwayProject } from '@/lib/types'
import type { Wanted } from './sources'

/** One project to import, and what of it was asked for. */
export interface Import {
  project: RailwayProject
  plan: ImportPlan
  wanted: Wanted
}

/** One after the other: what fails is said, and what was made before it stays and is told of at once. */
export async function importEach(each: Import[], run: (i: Import) => Promise<ImportResult>, onMade: (projectId: string) => void): Promise<ImportResult[]> {
  const results: ImportResult[] = []
  for (const i of each) {
    try {
      results.push(await run(i))
    } catch (err) {
      throw new Error(`${i.project.name} was not imported: ${errorMessage(err)}`, { cause: err })
    }
    onMade(i.project.id)
  }
  return results
}

/** What stays ticked when the projects are read again; one alone needs no choice. */
export const stillPicked = (projects: RailwayProject[], was: ReadonlySet<string>): Set<string> => new Set(projects.map((p) => p.id).filter((id) => projects.length === 1 || was.has(id)))

/** Ticks all that are shown, or none of them once one is; those that are not shown stay as they are. */
export function allOrNone(shown: string[], picked: ReadonlySet<string>): Set<string> {
  const next = new Set(picked)
  const some = shown.some((id) => picked.has(id))
  shown.forEach((id) => (some ? next.delete(id) : next.add(id)))
  return next
}

/** Of what Dokploy refuses, only this is about the key; the rest is about its address. */
export const isAboutKey = (failure: string) => failure.includes('does not accept this API key')
