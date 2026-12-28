import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { Button } from '@/components/ui/Button'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { ErrorState } from '@/components/ui/EmptyState'
import { Form } from '@/components/ui/Form'
import { Field, Input } from '@/components/ui/Input'
import { errorMessage } from '@/lib/api'
import type { ProjectTemplate } from '@/lib/types'
import { oneLine, pasted, typed } from './askedValue'

interface Props {
  template?: ProjectTemplate
  create: (template: ProjectTemplate, answers: Record<string, string>) => Promise<unknown>
  onClose: () => void
}

/** The values a saved template was saved without (ADR 0124), asked for before it is created, and what it could not carry. */
export function AskedValuesDialog({ template, ...rest }: Props) {
  return (
    <DialogRoot open={!!template} onOpenChange={(o) => !o && rest.onClose()}>
      {template && (
        <DialogContent title={template.name} description={template.asks.length > 0 ? 'It was saved without these values. One left empty can be set later.' : undefined}>
          <Values key={template.id} template={template} {...rest} />
        </DialogContent>
      )}
    </DialogRoot>
  )
}

function Values({ template, create, onClose }: Props & { template: ProjectTemplate }) {
  const [answers, setAnswers] = useState(() => Object.fromEntries(template.asks.map((a) => [a.id, ''])))
  const send = useMutation({ mutationFn: () => create(template, answers), meta: { silent: true } })
  return (
    <Form
      className="flex flex-col gap-5"
      onSend={() => !send.isPending && send.mutate()}
      // The Enter that opened the dialog may still be held down: it must not send it too.
      onKeyDown={(e) => {
        if (e.key === 'Enter' && e.repeat) e.preventDefault()
      }}
    >
      {template.notes?.map((note) => (
        <p key={note} className="text-body text-pretty text-fg-muted">
          {note}
        </p>
      ))}
      {template.asks.map((a) => (
        <Field key={a.id} label={a.key} htmlFor={`ask-${a.id}`} hint={a.for.length ? `For ${a.for.join(', ')}` : 'For every service'}>
          <Input
            id={`ask-${a.id}`}
            type={a.secret ? 'password' : 'text'}
            // Not a password of this site: the browser neither fills it in nor offers to keep it.
            autoComplete={a.secret ? 'new-password' : 'off'}
            spellCheck={false}
            value={oneLine(answers[a.id])}
            onChange={(e) => setAnswers((was) => ({ ...was, [a.id]: typed(was[a.id], e.target.value) }))}
            onPaste={(e) => {
              const given = e.clipboardData.getData('text')
              if (!given.trim().includes('\n')) return
              e.preventDefault()
              const { selectionStart, selectionEnd } = e.currentTarget
              setAnswers((was) => ({ ...was, [a.id]: pasted(was[a.id], given, selectionStart, selectionEnd) }))
            }}
          />
        </Field>
      ))}
      {send.error && <ErrorState message={errorMessage(send.error)} />}
      <DialogFooter>
        <DialogCancel onClick={onClose} />
        <Button type="submit" variant="primary" loading={send.isPending}>
          Create
        </Button>
      </DialogFooter>
    </Form>
  )
}
