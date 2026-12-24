/** What an input shows of a value: browsers leave line breaks out of it, so a key of several lines is kept beside it. */
export const oneLine = (value: string) => value.replace(/\n/g, '')

/** Puts text in the place of what stands from one position to another in the input. */
function put(value: string, text: string, from: number, to: number): string {
  const at = [...value.matchAll(/[^\n]/g)].map((m) => m.index)
  if (from === 0 && to === at.length) return text
  const begin = at[from] ?? value.length
  return value.slice(0, begin) + text + value.slice(to > from ? at[to - 1] + 1 : begin)
}

/** The value after a paste, with the line breaks of what was pasted. */
export function pasted(value: string, text: string, from: number | null, to: number | null): string {
  const end = oneLine(value).length
  return put(value, text.replace(/\r\n?/g, '\n'), from ?? end, to ?? end)
}

/** The value once the input shows something else: the line breaks around the change stay. */
export function typed(value: string, shown: string): string {
  const was = oneLine(value)
  if (was === value || !shown) return shown
  const room = Math.min(was.length, shown.length)
  let from = 0
  while (from < room && was[from] === shown[from]) from++
  let same = 0
  while (same < room - from && was[was.length - 1 - same] === shown[shown.length - 1 - same]) same++
  return put(value, shown.slice(from, shown.length - same), from, was.length - same)
}
