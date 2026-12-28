import { useId, useState, type ReactNode } from 'react'
import { toast } from 'sonner'
import { Group, Row } from '@/components/Pane'
import { ScheduleField } from '@/components/ScheduleField'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { DrawnCheck } from '@/components/ui/DoneButton'
import { Form } from '@/components/ui/Form'
import { Select } from '@/components/ui/Input'
import { presetOf, SCHEDULE_PRESETS, scheduleWords } from '@/lib/backupSchedule'
import { cn } from '@/lib/cn'
import { bytes, listed, pluralize } from '@/lib/format'
import { useBackupTarget, useDatabaseAction, useIsAdmin } from '@/lib/queries'
import type { RecoveryInfo } from '@/lib/types'
import { describeTarget } from '../settings/backups/providers'
import type { Saving, Subject } from './useProtection'

const days = (n: number) => pluralize(n, 'day')
/** The choices of a setting in days, with the one it has though it is none of them. */
const daysWith = (choices: number[], current: number) =>
  [...new Set([...choices, current])].filter((n) => n > 0).sort((a, b) => a - b).map((n) => [String(n), days(n)] as const)

/** How it is backed up: each of it one line, saved as it changes. */
export function Keeping({ subject, saving, recovery, recoveryError, member }: { subject: Subject; saving: Saving; recovery: RecoveryInfo | undefined; recoveryError: string | null; member: boolean }) {
  const { service, isVolume, users = [service.name] } = subject
  const { backup, save, saved } = saving
  const [writing, setWriting] = useState(false)
  const preset = presetOf(backup.schedule)
  const keep = backup.retentionDays ?? 14
  const test = backup.drillIntervalDays || 7
  const locked = !member
  return (
    <Group>
      <Setting
        title="Back up"
        value={preset}
        options={[...SCHEDULE_PRESETS.filter((p) => p.id !== 'off').map((p) => [p.id, scheduleWords(p.cron)] as const), ...(preset === 'custom' ? [['custom', scheduleWords(backup.schedule)] as const] : []), ['write', 'Custom…'], ['off', 'Never']]}
        onChange={(id) => {
          if (id === 'write') return setWriting(true)
          const next = SCHEDULE_PRESETS.find((p) => p.id === id)
          if (next) save('schedule', { schedule: next.cron || undefined })
        }}
        saved={saved('schedule')}
        locked={locked}
      />
      <Setting title="Keep for" value={String(keep)} options={daysWith([3, 7, 14, 30, 90], keep)} onChange={(v) => save('retentionDays', { retentionDays: Number(v) })} saved={saved('retentionDays')} locked={locked} />
      {isVolume && (
        <Setting
          title="While copying"
          value={backup.pause ? 'pause' : 'run'}
          options={[
            ['run', `${listed(users)} ${users.length > 1 ? 'keep' : 'keeps'} running`],
            ['pause', `Pause ${listed(users)}`],
          ]}
          onChange={(v) => save('pause', { pause: v === 'pause' || undefined })}
          saved={saved('pause')}
          locked={locked}
        />
      )}
      {service.database?.pointInTimeRecovery && <PointInTime subject={subject} recovery={recovery} error={recoveryError} backup={backup} save={save} saved={saved('pitr') || saved('pitrDays')} locked={locked} />}
      {/* Only what is backed up by itself is tested by itself. */}
      {!isVolume && backup.schedule && (
        <Setting
          title="Test a restore"
          value={test < 0 ? 'off' : String(test)}
          options={[...daysWith([1, 7, 30], test).map(([id, label]) => [id, id === '1' ? 'Every day' : `Every ${label}`] as const), ['off', 'Never'] as const]}
          onChange={(v) => save('drillIntervalDays', { drillIntervalDays: v === 'off' ? -1 : Number(v) })}
          saved={saved('drillIntervalDays')}
          locked={locked}
        />
      )}
      <Elsewhere recovery={recovery} />
      <ScheduleDialog
        open={writing}
        current={backup.schedule ?? ''}
        onClose={() => setWriting(false)}
        onSave={(schedule) => {
          save('schedule', { schedule })
          setWriting(false)
        }}
      />
    </Group>
  )
}

/** How far back any second can be chosen. On or off waits for a deploy of Postgres; how far does not. */
function PointInTime({ subject, recovery, error, backup, save, saved, locked }: { subject: Subject; recovery: RecoveryInfo | undefined; error: string | null; backup: Subject['config']['backup']; save: Saving['save']; saved: boolean; locked: boolean }) {
  const { service, envId, name, markPending } = subject
  const [off, setOff] = useState(false)
  const enable = useDatabaseAction(service.id, envId, (r) => {
    markPending()
    toast.success(r.message)
  })
  const title = 'Point-in-time recovery'

  if (service.database?.engine === 'mysql') {
    // The binary log is always on in MySQL, and comes with a deploy in MariaDB. Its reach is what is kept.
    const on = recovery?.pitr
    const staged = !on && /--log-bin/.test(subject.config.deploy.startCommand ?? '')
    return (
      <Row
        title={title}
        note={error ?? (staged ? 'Turns on with the next deploy' : undefined)}
        tone={error ? 'danger' : 'change'}
        value={error || !recovery || (!on && !staged && service.template === 'mariadb' && !locked) ? undefined : on || staged ? 'As far as backups are kept' : 'Off'}
      >
        {!error && recovery && !on && !staged && service.template === 'mariadb' && !locked && (
          <Button size="sm" loading={enable.isPending} onClick={() => enable.mutate({ action: 'enable-binlog' })}>
            Turn On
          </Button>
        )}
      </Row>
    )
  }

  // A start command of one's own is left as it is, and so is one from before Servera kept the log.
  if (recovery?.pitrSetting && !recovery.pitr) {
    return <Row title={title} note="It does not archive its log. A new PostgreSQL does: import this data there." value="Not available" />
  }

  const on = backup.pitr !== false
  const reach = backup.pitrDays || 7
  const waits = recovery?.archiving !== undefined && recovery.archiving !== on
  const turn = (d: string) => {
    if (d === 'off') return setOff(true)
    const wasOff = !on
    save('pitrDays', { pitr: undefined, pitrDays: d === '7' ? undefined : Number(d) }, wasOff ? markPending : undefined)
  }
  return (
    <>
      <Setting
        title={title}
        value={on ? String(reach) : 'off'}
        options={[...daysWith([1, 3, 7, 14, 30], reach).map(([id, label]) => [id, id === '1' ? 'The last day' : `The last ${label}`] as const), ['off', 'Off'] as const]}
        onChange={turn}
        saved={saved}
        locked={locked}
        note={error ?? (waits ? `Turns ${on ? 'on' : 'off'} with the next deploy` : undefined)}
        tone={error ? 'danger' : 'change'}
      />
      <ConfirmDialog
        open={off}
        onOpenChange={setOff}
        title="Turn Off Point-in-Time Recovery?"
        description={`${name} can then only go back to its backups. With the next deploy it restarts, and its log${recovery?.walShipping?.archiveBytes ? ` (${bytes(recovery.walShipping.archiveBytes)})` : ''} is deleted.`}
        confirmLabel="Turn Off"
        danger
        onConfirm={() => {
          setOff(false)
          save('pitr', { pitr: false }, markPending)
        }}
      />
    </>
  )
}

/** Where a copy of every backup goes: one place for the whole installation, set by its admins. */
function Elsewhere({ recovery }: { recovery: RecoveryInfo | undefined }) {
  const admin = useIsAdmin()
  return admin ? <ElsewhereForAdmins recovery={recovery} /> : <Row title="Copies elsewhere" value={!recovery ? '' : recovery.offsite ? 'Every backup, encrypted' : 'None'} />
}

function ElsewhereForAdmins({ recovery }: { recovery: RecoveryInfo | undefined }) {
  const target = useBackupTarget()
  const t = target.data?.target
  return (
    <Row
      title="Copies elsewhere"
      value={
        // Whether there is one is asked where the top of the page asks it; what it is called, here.
        recovery && !recovery.offsite ? (
          'None'
        ) : target.isError ? (
          'Cannot be read'
        ) : !target.data ? (
          ''
        ) : t ? (
          <>
            {describeTarget(t).name}
            <span className="max-sm:hidden">, encrypted</span>
          </>
        ) : (
          'None'
        )
      }
      to={{ to: '/settings/$pane', params: { pane: 'backups' } }}
    />
  )
}

/** Any schedule, as cron writes it, with the next times it means. */
function ScheduleDialog({ open, current, onClose, onSave }: { open: boolean; current: string; onClose: () => void; onSave: (cron: string) => void }) {
  return (
    <DialogRoot open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title="Custom Schedule">
        <ScheduleForm current={current} onSave={onSave} onClose={onClose} />
      </DialogContent>
    </DialogRoot>
  )
}

function ScheduleForm({ current, onSave, onClose }: { current: string; onSave: (cron: string) => void; onClose: () => void }) {
  const [cron, setCron] = useState(current)
  return (
    <Form onSend={() => onSave(cron.trim())}>
      <ScheduleField id="backup-cron" value={cron} onChange={setCron} />
      <DialogFooter>
        <DialogCancel onClick={onClose} />
        <Button type="submit" variant="primary">
          Save
        </Button>
      </DialogFooter>
    </Form>
  )
}

/** One setting on one line: its name, and the field it is chosen in. It is saved when it changes, and says so. */
function Setting<T extends string>({
  title,
  value,
  options,
  onChange,
  saved,
  locked,
  note,
  tone,
}: {
  title: string
  value: T
  options: ReadonlyArray<readonly [T, string]>
  onChange: (v: T) => void
  saved: boolean
  /** Not theirs to change: what it is set to is said all the same. */
  locked?: boolean
  note?: ReactNode
  tone?: 'danger' | 'warning' | 'change'
}) {
  const id = useId()
  if (locked) return <Row title={title} note={note} tone={tone} value={options.find(([v]) => v === value)?.[1] ?? value} />
  return (
    <Row title={<label htmlFor={id}>{title}</label>} note={note} tone={tone} className="py-1.5! max-sm:gap-y-1.5! max-sm:pt-2.5! max-sm:pb-3!">
      <span className="relative block w-full sm:w-80">
        <Select id={id} value={value} className={cn(saved && 'pr-14!')} onChange={(e) => onChange(e.target.value as T)}>
          {options.map(([v, word]) => (
            <option key={v} value={v}>
              {word}
            </option>
          ))}
        </Select>
        {saved && (
          <span role="status" className="pointer-events-none absolute inset-y-0 right-9 flex items-center">
            <DrawnCheck className="text-success" />
            <span className="sr-only">Saved</span>
          </span>
        )}
      </span>
    </Row>
  )
}
