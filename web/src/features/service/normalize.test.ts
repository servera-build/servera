import { expect, test } from 'vitest'
import type { ServiceConfig } from '@/lib/types'
import { normalize } from './normalize'

test('preserves database extensions and private network aliases when saving settings', () => {
  const config: ServiceConfig = {
    source: { type: 'image', image: 'postgres:18', autoDeploy: false },
    build: {},
    deploy: { resources: {} },
    networking: { port: 5432, aliases: ['railway-postgres'] },
    backup: {},
    database: { extensions: ['pg_cron', 'vector'] },
  }

  expect(normalize(config)).toMatchObject({
    database: { extensions: ['pg_cron', 'vector'] },
    networking: { aliases: ['railway-postgres'] },
  })
})
