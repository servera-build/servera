import type { TemplateDraftValue } from '@/lib/types'

export type Use = TemplateDraftValue['suggested']

const USES: Array<[Use, string]> = [
  ['keep', 'Keep'],
  ['generate', 'Generate New'],
  ['ask', 'Ask Each Time'],
]

export const idOf = ({ places: [first] }: TemplateDraftValue) => `${first.service}.${first.key}`

/** What can become of a value: a secret is never kept, and nothing else is made anew. */
export const usesOf = ({ secret }: TemplateDraftValue) => USES.filter(([use]) => use !== (secret ? 'keep' : 'generate'))

/** What was chosen for a value. In another environment it may be a secret, or no longer one. */
export function chosenFor(v: TemplateDraftValue, uses: Record<string, Use>): Use {
  return usesOf(v).find(([use]) => use === uses[idOf(v)])?.[0] ?? v.suggested
}

/** How long a template's name may be (templateNameMax in internal/server/projecttemplates.go). */
export const LONGEST = 60

/** The project's name, as much of it as a template's can hold. */
export const nameFrom = (project: string) => [...project].slice(0, LONGEST).join('').trim()
