import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Button } from '@/components/ui/Button'
import { CodeBlock } from '@/components/ui/CopyField'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { names } from '@/features/railway/whatComes'
import { api } from '@/lib/api'
import { keys } from '@/lib/queries'
import type { MigrationEnv, UUID } from '@/lib/types'
import { useNow } from '@/lib/useNow'
import { commandOut, type Copying } from './migration'

/**
 * Copies from Dokploy (ADR 0123): its databases are not open to the internet, so a person runs a command
 * on its server, which sends them here. How far it is stands in the steps of the move.
 */
export function CommandDialog({ open, onOpenChange, projectId, env, data }: { open: boolean; onOpenChange: (open: boolean) => void; projectId: UUID; env: MigrationEnv; data: Copying[] }) {
  const qc = useQueryClient()
  // Kept as it was asked for: what is copied meanwhile changes neither the list nor the command.
  const make = useMutation({
    mutationFn: async (list: Copying[]) => ({
      ...(await api.migrationCommand(projectId, env.environmentId, { serviceIds: [...new Set(list.map((d) => d.serviceId))] })),
      list,
    }),
    // The steps wait for it from now on.
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.migration(projectId) }),
  })
  const change = (next: boolean) => {
    if (!next) make.reset()
    onOpenChange(next)
  }
  const made = make.data
  const now = useNow(made ? 10_000 : null)
  const old = !!made && now > Date.parse(made.expiresAt) && !commandOut(env, now)
  const list = names((made?.list ?? data).map((d) => d.name), 5)
  return (
    <DialogRoot open={open} onOpenChange={change}>
      <DialogContent
        size="lg"
        title={made ? 'Run This on Dokploy’s Server' : 'Copy the Data from Dokploy?'}
        description={
          old
            ? 'This command is too old by now.'
            : made
              ? `It sends ${list} here. It works once, within the hour.`
              : `Replaces what is in ${list} here. A backup is taken first. Nothing changes on Dokploy, and what is written there after the copy stays there.${commandOut(env) ? ' The command made earlier stops working.' : ''}`
        }
      >
        {made && !old && <CodeBlock title="Command" code={made.command} wrap />}
        <DialogFooter>
          {made && !old ? (
            <Button variant="primary" onClick={() => change(false)}>
              Done
            </Button>
          ) : (
            <>
              <DialogCancel />
              <Button variant="primary" loading={make.isPending} onClick={() => make.mutate(made?.list ?? data)}>
                {old ? 'Make a New Command' : 'Make the Command'}
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </DialogRoot>
  )
}
