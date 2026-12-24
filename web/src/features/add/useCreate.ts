import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { useMemo } from 'react'
import { flushSync } from 'react-dom'
import { toast } from 'sonner'
import { freePlaces } from '@/features/project/canvasLayout'
import { api, errorMessage, isApiError } from '@/lib/api'
import type { ServiceTab } from '@/lib/places'
import { canvasQuery, keys, projectQuery } from '@/lib/queries'
import type { CreateServiceInput, FunctionRuntime, ProjectTemplate, Service, Stack, Template, UUID } from '@/lib/types'
import { arrive } from './arrive'
import { codeName, freeName, hostName, imageName, randomName } from './names'
import type { Code, Job } from './steps'

/** The project and environment something is added to. */
export interface Place {
  projectId: UUID
  environmentId: UUID
  /** The environment as the address names it: none, when it is the one a project opens with. */
  env?: string
}

export type Starter = NonNullable<FunctionRuntime['starters']>[number]['key']
type New = CreateServiceInput & { name: string }
interface Made {
  services: Service[]
  /** Where it opens, when it is one thing. */
  at?: { tab?: ServiceTab; deployment?: UUID }
  /** What went wrong after there was something to open. */
  trouble?: string
}

/**
 * Makes what was chosen, deploys it and opens it: in the open project, or in a new one named after it.
 * Each resolves when its page is open, and fails with what the server says when nothing was made.
 * Whoever did not wait for it stays where they are, and is told.
 */
export function useCreate({ place, workspaceId, still, done }: { place?: Place; workspaceId?: UUID; still: () => () => boolean; done?: () => void }) {
  const qc = useQueryClient()
  const navigate = useNavigate()

  return useMemo(() => {
    const put = async (projectName: string, fill: (at: Place) => Promise<Made>, name = projectName) => {
      const here = still()
      let to = place
      let made: Made
      try {
        if (!to) {
          const { project, environment } = await api.createProject({ name: projectName, workspaceId })
          to = { projectId: project.id, environmentId: environment.id }
        }
        made = await fill(to)
      } catch (err) {
        // A project made for it is there and empty: it opens, and the same choice can be made in it.
        if (to && !place) made = { services: [], trouble: `The project was created, but adding to it failed: ${errorMessage(err)}` }
        else if (here()) throw err
        else return void toast.error(`${name} could not be created: ${errorMessage(err)}`)
      }
      const { projectId, environmentId, env } = to
      const { services, at, trouble } = made
      void qc.invalidateQueries({ queryKey: keys.projects })
      void qc.invalidateQueries({ queryKey: keys.projectCanvases(projectId), refetchType: 'none' })
      // The map has the new service before it is shown, so its page opens at once.
      await Promise.allSettled([qc.fetchQuery({ ...canvasQuery(projectId, environmentId), staleTime: 0 }), qc.ensureQueryData(projectQuery(projectId))])
      const service = services.length === 1 ? services[0] : undefined
      const open = () => {
        // Before the page: a dialog that is still open takes the focus back from it.
        if (done) flushSync(done)
        return navigate({ to: '/projects/$projectId', params: { projectId }, search: { env, service: service?.id, ...(service && at) } })
      }
      await arrive(here(), service?.name ?? name, open, trouble)
    }

    const add = async ({ projectId, environmentId }: Place, things: New[]): Promise<Made> => {
      const there = place ? ((await qc.ensureQueryData(canvasQuery(projectId, environmentId))).services ?? []) : []
      const names = there.map((s) => s.service.name)
      const places = freePlaces(there, things.length)
      const services: Service[] = []
      // Nobody typed these names, so one that is taken where the map does not show it (in another
      // environment, or since a moment ago) is no reason to stop: the next one is tried.
      const create = async (thing: New, at: { x: number; y: number }): Promise<Service> => {
        for (let tries = 1; ; tries++) {
          const name = freeName(thing.name, names)
          names.push(name)
          try {
            return await api.createService(projectId, { ...thing, name, canvasX: at.x, canvasY: at.y })
          } catch (err) {
            if (!isApiError(err) || err.status !== 409 || tries === 5) throw err
          }
        }
      }
      for (const [i, thing] of things.entries()) {
        try {
          services.push(await create(thing, places[i]))
        } catch (err) {
          // What is there already is deployed and shown; nothing is made twice by trying again.
          if (!services.length) throw err
          return { services, trouble: `Only ${services.length} of ${things.length} services were created: ${errorMessage(err)}` }
        }
      }
      return { services }
    }

    /** Makes them and deploys them; a deployment that cannot begin is said, and the service opens. */
    const run = (projectName: string, things: New[], tab: ServiceTab = 'deployments') =>
      put(
        projectName,
        async (at) => {
          const { services, trouble } = await add(at, things)
          const begun = await Promise.allSettled(services.map((s) => api.deploy(s.id, at.environmentId)))
          const failed = begun.find((b) => b.status === 'rejected')
          const first = begun[0]
          return {
            services,
            at: { tab, deployment: tab === 'deployments' && first.status === 'fulfilled' ? first.value.id : undefined },
            trouble: trouble ?? (failed && `${services.length === 1 ? services[0].name : 'Everything'} was created, but could not be deployed: ${errorMessage(failed.reason)}`),
          }
        },
        things.length === 1 ? things[0].name : projectName,
      )

    /** What the server deploys by itself; one service alone opens on that deployment. */
    const deploying = async ({ environmentId }: Place, services: Service[]): Promise<Made> => {
      const [first] = services.length === 1 ? await api.deployments(services[0].id, environmentId, 1).catch(() => []) : []
      return { services, at: { tab: 'deployments', deployment: first?.id } }
    }

    const fromRepo = (code: Code, cronSchedule?: string): New => ({ name: codeName(code), source: { type: 'repo', ...code, autoDeploy: true }, cronSchedule })
    const fromImage = (image: string, cronSchedule?: string, startCommand?: string): New => ({ name: imageName(image), source: { type: 'image', image, autoDeploy: false }, startCommand, cronSchedule })
    const fromStarter = ({ key }: FunctionRuntime, starter: Starter, cronSchedule?: string): New => ({
      name: { http: 'function', webhook: 'webhook', cron: 'cron' }[starter],
      source: { type: 'code', runtime: key, autoDeploy: false },
      starter,
      cronSchedule,
    })

    return {
      repo: (code: Code) => run(codeName({ repo: code.repo }), [fromRepo(code)]),
      /** Every app of one repository, each from its own folder. */
      apps: (code: Code, folders: string[]) => run(codeName({ repo: code.repo }), folders.map((rootDir) => fromRepo({ ...code, rootDir: rootDir || undefined }))),
      image: (image: string) => run(imageName(image), [fromImage(image)]),
      job: (job: Job, schedule: string) => {
        if (job.is === 'function') return run(randomName(), [fromStarter(job.runtime, 'cron', schedule)], 'code')
        if (job.is === 'request') {
          const { url, method } = job
          return run(randomName(), [{ name: hostName(url), source: { type: 'http', request: { url, method }, autoDeploy: false }, cronSchedule: schedule }], 'settings')
        }
        const thing = job.is === 'repo' ? fromRepo(job.code, schedule) : fromImage(job.image, schedule, job.command)
        return run(thing.name, [thing])
      },
      /** From a starter it opens on its code, which is what there is to do next. */
      function: (runtime: FunctionRuntime, starter: Starter) => run(randomName(), [fromStarter(runtime, starter)], 'code'),
      functionOf: (runtime: FunctionRuntime, code: Code) => run(codeName({ repo: code.repo }), [{ name: codeName(code), source: { type: 'code', runtime: runtime.key, ...code, autoDeploy: true } }]),
      // Databases, buckets and templates deploy themselves.
      database: ({ key, name }: Template, version?: string) => put(name, (at) => add(at, [{ name, template: key, version }])),
      bucket: () => put('storage', (at) => add(at, [{ name: 'Bucket', template: 'bucket' }]), 'Bucket'),
      template: ({ key, name }: Stack) => put(name, async (at) => deploying(at, await api.createStack(at.projectId, key))),
      saved: ({ id, name }: ProjectTemplate, answers: Record<string, string>) => put(name, async (at) => deploying(at, await api.useTemplate(at.projectId, id, answers))),
      compose: (projectName: string, content: string, values: Record<string, string>) => put(projectName, async (at) => deploying(at, await api.importCompose(at.projectId, { content, values }))),
      emptyService: () => put('service', (at) => add(at, [{ name: 'service' }])),
      emptyProject: (name: string) => put(name, async () => ({ services: [] })),
    }
  }, [qc, navigate, place, workspaceId, still, done])
}

export type Create = ReturnType<typeof useCreate>
