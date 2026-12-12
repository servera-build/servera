import type { ServiceConfig } from '@/lib/types'

function str(v: string | undefined): string | undefined {
  return !v || v.trim() === '' ? undefined : v
}

/** Drops empty or inactive form fields and preserves the rest of the config. */
export function normalize(c: ServiceConfig): ServiceConfig {
  const isRepo = c.source.type === 'repo'
  return {
    ...c,
    source: {
      ...c.source,
      repo: isRepo ? str(c.source.repo) : undefined,
      branch: isRepo ? str(c.source.branch) : undefined,
      rootDir: isRepo ? str(c.source.rootDir) : undefined,
      watchPaths: isRepo && c.source.watchPaths?.length ? c.source.watchPaths : undefined,
      image: isRepo ? undefined : str(c.source.image),
      autoDeploy: isRepo ? c.source.autoDeploy : false,
      waitForCI: isRepo && c.source.autoDeploy && c.source.waitForCI ? true : undefined,
    },
    build: {
      ...c.build,
      builder: isRepo ? c.build.builder || undefined : undefined,
      dockerfilePath: isRepo ? str(c.build.dockerfilePath) : undefined,
      buildCommand: isRepo ? str(c.build.buildCommand) : undefined,
    },
    deploy: {
      ...c.deploy,
      startCommand: str(c.deploy.startCommand),
      preDeployCommand: str(c.deploy.preDeployCommand),
      healthcheckPath: str(c.deploy.healthcheckPath),
      healthcheckTimeout: c.deploy.healthcheckPath ? c.deploy.healthcheckTimeout || undefined : undefined,
      cronSchedule: str(c.deploy.cronSchedule),
      restartPolicy: c.deploy.restartPolicy || undefined,
      drainSeconds: c.deploy.drainSeconds ?? undefined,
      resources: {
        ...c.deploy.resources,
        cpus: c.deploy.resources.cpus || undefined,
        memoryMB: c.deploy.resources.memoryMB || undefined,
      },
    },
    networking: { ...c.networking, port: c.networking.port || undefined },
    backup: { ...c.backup, schedule: str(c.backup.schedule), retentionDays: c.backup.retentionDays || undefined },
  }
}
