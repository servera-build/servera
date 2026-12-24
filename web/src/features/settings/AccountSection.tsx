import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect } from 'react'
import { toast } from 'sonner'
import { Group, Groups, Initials, Row } from '@/components/Pane'
import { Button } from '@/components/ui/Button'
import { Done } from '@/components/ui/DoneButton'
import { Switch } from '@/components/ui/Input'
import { SkeletonRows } from '@/components/ui/Skeleton'
import { api } from '@/lib/api'
import { useDialog } from '@/lib/dialog'
import { useFlash } from '@/lib/motion'
import { keys, meQuery } from '@/lib/queries'
import { useRowsLastTime } from '@/lib/rowsLastTime'
import { signInStartURL } from '@/lib/signIn'
import { useFailure } from '@/lib/useFailure'
import { NamePictureDialog } from './NamePictureDialog'
import { EmailDialog } from './you/EmailDialog'
import { PasskeyRows } from './you/PasskeyRows'
import { PasswordDialog } from './you/PasswordDialog'
import { SignedInGroup } from './you/SignedInGroup'
import { TwoStepDialog, type TwoStepAsk } from './you/TwoStepDialog'
import { usePasskeys } from './you/usePasskeys'

/** Fewer recovery codes than this, and it is time to make new ones. */
const FEW_CODES = 3

/** Settings → You (ADR 0034): who you are, how you sign in, and where you are signed in. */
export function AccountSection() {
  return (
    <Groups>
      <SignInRows />
      <SignedInGroup />
    </Groups>
  )
}

function SignInRows() {
  const qc = useQueryClient()
  const me = useQuery(meQuery)
  const security = useQuery({ queryKey: keys.accountSecurity, queryFn: api.accountSecurity })
  // The list below says that it could not be read, and has the way on.
  const failure = useFailure(security)
  const passkeys = usePasskeys()
  const asking = useDialog<'name' | 'email' | 'password' | TwoStepAsk>()
  const [changed, flashChanged] = useFlash(2400)
  const [moved, flashMoved] = useFlash(2400)
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: keys.accountSecurity })
    void qc.invalidateQueries({ queryKey: keys.me })
    void qc.invalidateQueries({ queryKey: keys.needs })
  }
  useProviderRefusal()

  const user = me.data?.user
  // An account that an identity provider made has none: its second step is the provider's too.
  const password = security.data?.password !== false
  const providers = security.data?.providers ?? []
  const lastTime = useRowsLastTime('you', security.data && passkeys.data && user && 3 + Number(passkeys.shown) + (password ? 2 + Number(user.twoStep) : 0) + providers.length)
  // The passkeys and the providers come with the answers: rows that arrive later would push the ones below them.
  if (!user || (!security.data && !failure) || (!passkeys.data && !passkeys.failure)) return <SkeletonRows rows={lastTime} />
  const left = security.data?.recoveryCodesLeft
  const few = left !== undefined && left <= FEW_CODES
  const { item: asked } = asking
  return (
    <Group>
      <Row
        lead={<Initials name={user.name || user.email} src={user.avatar} className="size-8" />}
        title={user.name || user.email}
        onPress={() => asking.show('name')}
      />
      {/* Without a password there is nothing to confirm another one with. */}
      <Row title="Email" value={moved ? <Done>Changed</Done> : user.email} onPress={password ? () => asking.show('email') : undefined} />
      {password && (
        <>
          <Row title="Password" value={changed ? <Done>Changed</Done> : undefined} onPress={() => asking.show('password')} />
          <Row title="Two-step sign-in">
            <Switch label="Two-step sign-in" checked={user.twoStep} onChange={(on) => asking.show(on ? 'on' : 'off')} />
          </Row>
        </>
      )}
      {password && user.twoStep && (
        <Row title="Recovery codes" value={few ? <span className="text-warning">{left === 0 ? 'None left' : `${left} left`}</span> : undefined} onPress={() => asking.show('codes')} />
      )}
      <PasskeyRows />
      {providers.map((p) => (
        <Row key={p.id} title={`Sign In with ${p.name}`} value={p.connected ? 'Connected' : undefined}>
          {!p.connected && (
            <Button size="sm" aria-label={`Connect ${p.name}`} onClick={() => window.location.assign(signInStartURL(p.id, '/settings/you'))}>
              Connect
            </Button>
          )}
        </Row>
      ))}
      <Row title="Agents and Tokens" to={{ to: '/settings/$pane', params: { pane: 'agents' } }} />

      <NameDialog open={asking.open && asked === 'name'} onClose={asking.close} />
      <EmailDialog
        key={`email-${asking.key}`}
        open={asking.open && asked === 'email'}
        fixed={security.data?.emailFixed}
        onClose={asking.close}
        onChanged={() => {
          flashMoved()
          refresh()
          // The people and the log of every workspace show it too.
          void qc.invalidateQueries({ queryKey: keys.everyWorkspace })
        }}
      />
      <PasswordDialog
        open={asking.open && asked === 'password'}
        onOpenChange={(o) => !o && asking.close()}
        onChanged={() => {
          flashChanged()
          refresh()
        }}
      />
      {asked && asked !== 'name' && asked !== 'email' && asked !== 'password' && <TwoStepDialog key={asking.key} open={asking.open} ask={asked} onClose={asking.close} onChanged={refresh} />}
    </Group>
  )
}

function NameDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const qc = useQueryClient()
  const user = useQuery(meQuery).data?.user
  const save = useMutation({
    mutationFn: async ({ name, picture }: { name?: string; picture?: Blob | null }) => {
      if (picture) await api.setAvatar(picture)
      if (picture === null) await api.deleteAvatar()
      if (name) await api.updateMe({ name })
    },
    // The dialog shows a failure itself.
    meta: { silent: true },
    // The account, and every workspace's people and log, where the name and the picture show too.
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: keys.me }), qc.invalidateQueries({ queryKey: keys.everyWorkspace })]),
  })
  if (!user) return null
  return <NamePictureDialog open={open} onOpenChange={(o) => !o && onClose()} title="Name and Picture" person name={user.name} picture={user.avatar} maxLength={80} save={save.mutateAsync} />
}

/** Connecting a provider that failed comes back here with why: said once, then dropped from the address. */
function useProviderRefusal() {
  useEffect(() => {
    const u = new URL(window.location.href)
    const why = u.searchParams.get('sso_error')
    if (!why) return
    toast.error(why)
    u.searchParams.delete('sso_error')
    window.history.replaceState(window.history.state, '', u.pathname + u.search + u.hash)
  }, [])
}
