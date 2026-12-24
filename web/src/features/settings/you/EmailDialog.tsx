import { useMutation, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { Button } from '@/components/ui/Button'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { DialogStep } from '@/components/ui/DialogStep'
import { Form } from '@/components/ui/Form'
import { FormError } from '@/components/ui/FormError'
import { Field, Input } from '@/components/ui/Input'
import { api, errorMessage } from '@/lib/api'
import { noIdentity } from '@/lib/identity'
import { meQuery } from '@/lib/queries'
import { Identity } from '../Identity'
import { aboutNewEmail } from './newEmail'

/**
 * Another address to sign in with, for the password. With an email server it changes once the code
 * mailed to it is entered; `fixed` says why it cannot change at all.
 */
export function EmailDialog({ open, fixed, onClose, onChanged }: { open: boolean; fixed?: string; onClose: () => void; onChanged: () => void }) {
  const [email, setEmail] = useState('')
  const [sentTo, setSentTo] = useState('')
  const changed = () => {
    onClose()
    onChanged()
  }
  return (
    <DialogRoot open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent
        title={sentTo ? 'Confirm Your Email' : 'Change Email'}
        description={fixed || (sentTo ? <>Enter the code sent to <span className="break-words">{sentTo}</span>.</> : 'You sign in with the new address. Your other browsers are signed out.')}
      >
        {fixed ? (
          <DialogFooter>
            <DialogCancel onClick={onClose}>Close</DialogCancel>
          </DialogFooter>
        ) : (
          <DialogStep step={sentTo ? 'code' : 'email'}>
            {sentTo ? (
              <CodeForm onBack={() => setSentTo('')} onChanged={changed} />
            ) : (
              <EmailForm email={email} onEmail={setEmail} onClose={onClose} onSent={setSentTo} onChanged={changed} />
            )}
          </DialogStep>
        )}
      </DialogContent>
    </DialogRoot>
  )
}

function EmailForm({
  email,
  onEmail,
  onClose,
  onSent,
  onChanged,
}: {
  email: string
  onEmail: (email: string) => void
  onClose: () => void
  onSent: (email: string) => void
  onChanged: () => void
}) {
  const now = useQuery(meQuery).data?.user.email
  const [identity, setIdentity] = useState(noIdentity)
  const next = email.trim()
  const change = useMutation({
    mutationFn: () => api.changeEmail({ email: next, ...identity }),
    // The form shows a failure itself.
    meta: { silent: true },
    onSuccess: (r) => (r.codeSent ? onSent(next) : onChanged()),
    // The code may be spent, and none works twice.
    onError: () => setIdentity((v) => ({ ...v, code: '' })),
  })
  const why = change.error ? errorMessage(change.error) : ''
  const about = aboutNewEmail(why)
  return (
    <Form className="flex flex-col gap-5" onSend={() => change.mutate()}>
      <Field label="New email" htmlFor="email-next" error={about && why} wants={(!next && 'Enter the new address') || (next === now && 'This is the address you have')}>
        <Input
          id="email-next"
          type="email"
          autoComplete="email"
          aria-invalid={about || undefined}
          value={email}
          onChange={(e) => {
            onEmail(e.target.value)
            if (change.isError) change.reset()
          }}
        />
      </Field>
      <Identity
        value={identity}
        onChange={(v) => {
          setIdentity(v)
          if (!about) change.reset()
        }}
      />
      <FormError error={!about && change.error} />
      <DialogFooter>
        <DialogCancel onClick={onClose} />
        <Button type="submit" variant="primary" loading={change.isPending}>
          Change
        </Button>
      </DialogFooter>
    </Form>
  )
}

function CodeForm({ onBack, onChanged }: { onBack: () => void; onChanged: () => void }) {
  const [code, setCode] = useState('')
  const confirm = useMutation({
    mutationFn: () => api.confirmEmail({ code }),
    // The form shows a failure itself.
    meta: { silent: true },
    onSuccess: onChanged,
  })
  return (
    <Form className="flex flex-col gap-5" onSend={() => confirm.mutate()}>
      <Field label="Code" htmlFor="email-code" hint="It works for 15 minutes" error={confirm.error && errorMessage(confirm.error)} wants={!code.trim() && 'Enter the code from the email'}>
        <Input
          id="email-code"
          autoComplete="one-time-code"
          spellCheck={false}
          className="font-mono"
          aria-invalid={confirm.isError || undefined}
          value={code}
          onChange={(e) => {
            setCode(e.target.value)
            if (confirm.isError) confirm.reset()
          }}
        />
      </Field>
      <DialogFooter>
        <Button onClick={onBack}>Back</Button>
        <Button type="submit" variant="primary" loading={confirm.isPending}>
          Change
        </Button>
      </DialogFooter>
    </Form>
  )
}
