import { SOURCES } from './sources'
import type { ImportDomain, ImportPlan, ImportRequest, ImportServicePlan, RailwayProject } from '@/lib/types'

/** What of a project comes over: everything, but for what a person left out. */
export interface LeftOut {
  /** Environments and services by their ID there, domains by their hostname. */
  environments: ReadonlySet<string>
  services: ReadonlySet<string>
  domains: ReadonlySet<string>
}

/** One service, whichever environments it is in; its settings are those of the first. */
export interface Coming {
  id: string
  name: string
  plan: ImportServicePlan
  /** The environments it is in, when that is not all of them. */
  only: string[]
  /** What a person has to see to, each thing once. */
  remarks: string[]
  comes: boolean
  /** The services that come and use it, by name. */
  usedBy: string[]
}

export interface ComingDomain extends ImportDomain {
  comes: boolean
  /** It cannot come: its service stays, or a service here has it already. */
  fixed: boolean
}

/** Railway makes an environment for a pull request and takes it away again. */
const isPreview = (name: string) => /(^|-)pr-\d+$/i.test(name)

/** Everything comes, except the environments of pull requests. */
export function nothingLeftOut(project: RailwayProject | undefined): LeftOut {
  const previews = project?.environments.filter((e) => isPreview(e.name)) ?? []
  return {
    environments: new Set(previews.length === project?.environments.length ? [] : previews.map((e) => e.id)),
    services: new Set(),
    domains: new Set(),
  }
}

export function toggled(set: ReadonlySet<string>, key: string): Set<string> {
  const next = new Set(set)
  if (!next.delete(key)) next.add(key)
  return next
}

const byName = (a: { name: string }, b: { name: string }) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' })

/** An import brings no files; those on Dokploy are copied afterwards (ADR 0123). */
const filesOf = (source: ImportPlan['source'], paths: string) =>
  source === 'dokploy' ? `The files in ${paths} come with Copy the data, on the project’s map once it is here` : `The files in ${paths} stay on ${SOURCES[source].name}`

export function whatComes(plan: ImportPlan, left: LeftOut): { services: Coming[]; databases: Coming[]; domains: ComingDomain[] } {
  const envs = plan.environments.filter((e) => !left.environments.has(e.sourceId))
  const seen = new Map<string, { plan: ImportServicePlan; in: string[]; remarks: Set<string>; uses: Set<string> }>()
  for (const e of envs) {
    for (const s of e.services) {
      const at = seen.get(s.sourceId) ?? { plan: s, in: [], remarks: new Set(), uses: new Set() }
      at.in.push(e.name)
      s.warnings.forEach((w) => at.remarks.add(w))
      s.uses?.forEach((id) => at.uses.add(id))
      seen.set(s.sourceId, at)
    }
  }
  const comes = (id: string) => seen.has(id) && !left.services.has(id)
  const all = [...seen].map(([id, s]): Coming => ({
    id,
    name: s.plan.name,
    plan: s.plan,
    only: s.in.length < envs.length ? s.in : [],
    remarks: [...s.remarks, ...(s.plan.kind === 'app' && s.plan.volumeMount ? [filesOf(plan.source, names([s.plan.volumeMount, ...(s.plan.moreVolumes ?? [])]))] : [])],
    comes: comes(id),
    usedBy: [...seen].filter(([other, o]) => other !== id && comes(other) && o.uses.has(id)).map(([, o]) => o.plan.name),
  }))
  all.sort(byName)

  const domains = (plan.domains ?? []).flatMap((d): ComingDomain[] => {
    const service = envs.find((e) => e.name === d.environment)?.services.find((s) => s.name === d.service)
    if (!service) return []
    const fixed = d.taken || !comes(service.sourceId)
    return [{ ...d, fixed, comes: !fixed && !left.domains.has(d.hostname) }]
  })
  domains.sort((a, b) => a.hostname.localeCompare(b.hostname))

  return { services: all.filter((s) => s.plan.kind !== 'database'), databases: all.filter((s) => s.plan.kind === 'database'), domains }
}

/** What is asked of the server: the environments that come, and what of them stays. */
export function chosen(plan: ImportPlan, left: LeftOut): Pick<ImportRequest, 'environmentIds' | 'withoutServices' | 'withoutDomains'> {
  const { services, databases, domains } = whatComes(plan, left)
  return {
    environmentIds: plan.environments.filter((e) => !left.environments.has(e.sourceId)).map((e) => e.sourceId),
    withoutServices: [...services, ...databases].filter((s) => !s.comes).map((s) => s.id),
    withoutDomains: domains.filter((d) => !d.comes).map((d) => d.hostname),
  }
}

/** "api", "api and web", "api, web and 3 more". */
export function names(list: string[], max = 3): string {
  if (list.length > max) return `${list.slice(0, max - 1).join(', ')} and ${list.length - max + 1} more`
  return list.length < 2 ? (list[0] ?? '') : `${list.slice(0, -1).join(', ')} and ${list[list.length - 1]}`
}
