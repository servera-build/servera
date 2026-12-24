import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { Button } from '@/components/ui/Button'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { Form } from '@/components/ui/Form'
import { Field, Input } from '@/components/ui/Input'
import { errorMessage } from '@/lib/api'
import { randomName } from './names'

/** What an empty project is called: nothing in it says, so a name is offered and can be changed. */
export function NameProjectDialog({ create, open, onClose }: { create: (name: string) => Promise<unknown>; open: boolean; onClose: () => void }) {
  const [name, setName] = useState(randomName)
  // The dialog shows a failure itself.
  const make = useMutation({ mutationFn: create, meta: { silent: true } })
  return (
    <DialogRoot open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title="New Empty Project">
        <Form onSend={() => make.isPending || make.mutate(name.trim())}>
          <Field label="Name" htmlFor="project-name" wants={!name.trim() && 'Enter a name'} error={make.error && errorMessage(make.error)}>
            <Input
              id="project-name"
              maxLength={80}
              autoComplete="off"
              spellCheck={false}
              aria-invalid={make.isError || undefined}
              readOnly={make.isPending}
              value={name}
              onFocus={(e) => e.target.select()}
              // The Enter that opened the dialog may still be held down: it must not send it too.
              onKeyDown={(e) => {
                if (e.key === 'Enter' && e.repeat) e.preventDefault()
              }}
              onChange={(e) => {
                setName(e.target.value)
                make.reset()
              }}
            />
          </Field>
          <DialogFooter>
            <DialogCancel onClick={onClose} />
            <Button type="submit" variant="primary" loading={make.isPending}>
              Create
            </Button>
          </DialogFooter>
        </Form>
      </DialogContent>
    </DialogRoot>
  )
}
