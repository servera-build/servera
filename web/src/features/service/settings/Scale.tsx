import { Group } from '@/components/Pane'
import { bytes, cores } from '@/lib/format'
import { useNodes } from '@/lib/queries'
import { checkCPU, checkMemory, cpuText, memoryText, parseCPU, parseMemory, type Check } from './checks'
import { isSet, onlySends } from './config'
import { NumberRow, SettingRow } from './fields'
import { ScaleToZeroRows } from './ScaleToZero'
import { ServerRow } from './Server'
import { VolumeRows } from './Storage'
import { useSettings } from './useSettings'

/** Where an app runs, how many of it, how much of the server each may take, and where it keeps files. */
export function Scale() {
  const { ctx, config } = useSettings()
  const { volumes } = ctx.node
  const cron = !!config.deploy.cronSchedule
  const answers = config.source.type === 'code' && config.source.mode !== 'worker' && !cron
  // A schedule runs one at a time, and a function that scales by itself needs no number.
  // A request (ADR 0118) keeps no files and takes next to nothing; what a file has set for it stays in sight.
  const sends = onlySends(config, ctx.node)
  const limits = !sends || isSet(config, 'deploy.resources.memoryMB') || isSet(config, 'deploy.resources.cpus')
  const replicas = (!cron || isSet(config, 'deploy.replicas')) && !(answers && config.deploy.scale)
  return (
    <Group>
      <ServerRow />
      {answers && <ScaleToZeroRows />}
      {replicas &&
        (volumes.length > 0 ? (
          <SettingRow id="deploy.replicas" title="Replicas" hint="A service with a volume runs one replica at a time." value="1, because of its volume" />
        ) : (
          <NumberRow path="deploy.replicas" placeholder="1" min={1} max={50} step={{ min: 1, max: 50 }} />
        ))}
      {limits && <LimitRows />}
      {(!sends || volumes.length > 0) && <VolumeRows />}
    </Group>
  )
}

const MEMORY = ['256 MB', '512 MB', '1 GB', '2 GB', '4 GB', '8 GB', '16 GB', '32 GB']
const CPUS = ['0.25 vCPU', '0.5 vCPU', '1 vCPU', '2 vCPU', '4 vCPU', '8 vCPU', '16 vCPU']

/** The most a replica may take of its server. What it takes now, and what there is, stands under the choices. */
export function LimitRows() {
  const { ctx } = useSettings()
  const { deployment, next, replicas } = ctx.node
  const nodes = useNodes(30_000)
  const server = nodes.data?.find((n) => n.id === (next ?? deployment)?.nodeId)
  // Only an administrator of the installation is told what a server has.
  const has = server && 'capacity' in server ? server.capacity : undefined
  const who = replicas.length > 1 ? 'A replica uses up to' : 'It uses'
  const memory = {
    now: Math.max(0, ...replicas.map((r) => r.memoryBytes)),
    most: has?.memoryBytes ? has.memoryBytes / 2 ** 20 : Infinity,
    all: has?.memoryBytes ? `${server!.name} has ${bytes(has.memoryBytes)}.` : '',
  }
  const cpu = {
    now: Math.max(0, ...replicas.map((r) => r.cpuPercent)) / 100,
    most: has?.cpus ?? Infinity,
    all: has?.cpus ? `${server!.name} has ${has.cpus} vCPU.` : '',
  }
  const upTo =
    (check: Check, read: (text: string) => number | undefined, most: number, why: string): Check =>
    (text) =>
      check(text) ?? ((read(text) ?? 0) > most ? why : undefined)
  const facts = (now: string | false, all: string) => [now && `${who} ${now} now.`, all].filter(Boolean).join(' ') || undefined
  return (
    <>
      <NumberRow
        path="deploy.resources.memoryMB"
        hint="For each replica. Without a limit it may use what the server has."
        placeholder="No limit"
        inputMode="text"
        read={parseMemory}
        write={memoryText}
        check={upTo(checkMemory, parseMemory, memory.most, memory.all)}
        suggest={{ items: MEMORY.filter((m) => parseMemory(m)! <= memory.most), label: 'Memory limits', footer: facts(memory.now > 0 && bytes(memory.now), memory.all) }}
      />
      <NumberRow
        path="deploy.resources.cpus"
        hint="For each replica. Without a limit it may use what the server has."
        placeholder="No limit"
        inputMode="text"
        read={parseCPU}
        write={cpuText}
        check={upTo(checkCPU, parseCPU, cpu.most, cpu.all)}
        suggest={{ items: CPUS.filter((c) => parseCPU(c)! <= cpu.most), label: 'CPU limits', footer: facts(replicas.length > 0 && cores(cpu.now), cpu.all) }}
      />
    </>
  )
}
