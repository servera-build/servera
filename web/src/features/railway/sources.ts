import { api } from '@/lib/api'
import type { ImportPlan, ImportRequest, ImportResult, RailwayProject } from '@/lib/types'

/** What reads the account a project moves from; Dokploy runs at an address of its own. */
export interface Login {
  token: string
  url: string
}

export type Wanted = Pick<ImportRequest, 'environmentIds' | 'withoutServices' | 'withoutDomains' | 'workspaceId' | 'deploy' | 'copyData'>

export interface Source {
  name: string
  path: '/import/railway' | '/import/dokploy'
  projects: (login: Login) => Promise<RailwayProject[]>
  plan: (login: Login, projectId: string) => Promise<ImportPlan>
  run: (login: Login, projectId: string, wanted: Wanted) => Promise<ImportResult>
}

/** Where a project can move from (ADR 0121): the questions are the same, how each is asked is not. */
export const SOURCES: Record<ImportPlan['source'], Source> = {
  railway: {
    name: 'Railway',
    path: '/import/railway',
    projects: ({ token }) => api.railwayProjects(token),
    plan: ({ token }, projectId) => api.railwayPlan({ token, projectId }),
    run: ({ token }, projectId, wanted) => api.railwayImport({ token, projectId, ...wanted }),
  },
  dokploy: {
    name: 'Dokploy',
    path: '/import/dokploy',
    projects: ({ url, token }) => api.dokployProjects({ url, key: token }),
    plan: ({ url, token }, projectId) => api.dokployPlan({ url, key: token, projectId }),
    // It has no data to copy yet, and the server takes no field it does not know.
    run: ({ url, token }, projectId, { copyData: _, ...wanted }) => api.dokployImport({ url, key: token, projectId, ...wanted }),
  },
}
