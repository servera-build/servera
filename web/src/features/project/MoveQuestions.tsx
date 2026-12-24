import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { TokenField } from '@/features/railway/TokenField'
import { SOURCES } from '@/features/railway/sources'
import { names } from '@/features/railway/whatComes'
import { api } from '@/lib/api'
import type { Migration, MigrationEnv, UUID } from '@/lib/types'
import { canMoveBack, copies } from './migration'
import { useCopyData, useMoveChange, useTyped } from './useMove'

/* What the moving panel asks before it does something that is not a switch. */

interface Props {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** It was done, not cancelled. */
  onDone: () => void
  projectId: UUID
  m: Migration
  env: MigrationEnv
}

const NOT_KEPT = 'Used for this, and not kept'

export function CopyQuestion({ open, onOpenChange, onDone, projectId, m, env }: Props) {
  const [token, setToken] = useTyped(open)
  const all = copies(env)
  const again = all.some((d) => d.state !== 'none')
  const copy = useCopyData(projectId, env, onDone)
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title={again ? 'Copy the Data Again?' : 'Copy the Data?'}
      description={`Replaces what is in ${names(
        all.map((d) => d.name),
        5,
      )} here. A backup is taken first.`}
      confirmLabel="Copy"
      loading={copy.isPending}
      onConfirm={() => copy.mutate({ token: token.trim() || undefined })}
    >
      {!m.hasToken && <TokenField value={token} onChange={setToken} note={NOT_KEPT} />}
    </ConfirmDialog>
  )
}

export function MoveBackQuestion({ open, onOpenChange, onDone, projectId, m, env }: Props) {
  const [token, setToken] = useTyped(open)
  const co = env.cutover
  const paused = !!co && co.stopped.length > 0
  const needsToken = paused && !m.hasToken
  const back = useMoveChange(projectId, () => api.moveBack(projectId, env.environmentId, token.trim() || undefined), onDone)
  const hosts = (is: (d: NonNullable<typeof co>['domains'][number]) => boolean) => co?.domains.filter(is).map((d) => d.hostname) ?? []
  const domains = hosts((d) => d.switched)
  const byHand = hosts((d) => d.mode === 'manual')
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title="Move Back to Railway?"
      description={[
        domains.length === 0 ? 'Starts the apps on Railway again.' : `Points ${names(domains)} back to Railway${paused ? ' and starts the apps there again' : ''}.`,
        'What was written here since the switch stays here.',
        byHand.length > 0 && `The ${byHand.length > 1 ? 'records' : 'record'} of ${names(byHand)} ${byHand.length > 1 ? 'are' : 'is'} yours to change back.`,
      ]
        .filter(Boolean)
        .join(' ')}
      confirmLabel="Move Back"
      loading={back.isPending}
      onConfirm={() => back.mutate(undefined)}
    >
      {needsToken && <TokenField value={token} onChange={setToken} note={NOT_KEPT} />}
    </ConfirmDialog>
  )
}

/** `elsewhere`: the domains whose visitors still go where it comes from. */
export function FinishQuestion({ open, onOpenChange, onDone, projectId, m, env, elsewhere }: Props & { elsewhere: string[] }) {
  const from = SOURCES[m.source].name
  const finish = useMoveChange(
    projectId,
    () => api.finishMigration(projectId),
    () => {
      onDone()
      toast.success(`The move from ${from} is finished`)
    },
  )
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title="Finish the Move?"
      description={[
        elsewhere.length > 0 && `Visitors of ${names(elsewhere)} still go to ${from}.`,
        `These steps${canMoveBack(env.cutover) ? ' and Move Back' : ''} go away${m.source === 'railway' ? ', and Servera forgets the Railway token' : ''}.`,
        `${m.sourceProjectName} stays on ${from} until you remove it.`,
      ]
        .filter(Boolean)
        .join(' ')}
      confirmLabel="Finish"
      loading={finish.isPending}
      onConfirm={() => finish.mutate(undefined)}
    />
  )
}
