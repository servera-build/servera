import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/Button'
import { DialogCancel, DialogContent, DialogFooter, DialogRoot } from '@/components/ui/Dialog'
import { ErrorState } from '@/components/ui/EmptyState'
import { Form } from '@/components/ui/Form'
import { Field, Input, Select } from '@/components/ui/Input'
import { Skeleton } from '@/components/ui/Skeleton'
import { api, errorMessage } from '@/lib/api'
import { keys, useProject } from '@/lib/queries'
import type { Project, TemplateDraftValue } from '@/lib/types'
import { chosenFor, idOf, LONGEST, nameFrom, usesOf, type Use } from './templateDraft'

/** Which variables hold a value, as one line: "api, worker · JWT_SECRET". */
function placeOf({ places }: TemplateDraftValue) {
  const services = [...new Set(places.map((p) => p.service || 'shared'))].join(', ')
  return { services, name: [...new Set(places.map((p) => p.key))].join(', ') }
}

/** An environment saved as a template of the workspace (ADR 0124): its name, and what becomes of each value. */
export function SaveTemplateDialog({ project, open, onClose }: { project: Project; open: boolean; onClose: () => void }) {
  return (
    <DialogRoot open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent size="lg" title="Save as Template" description="Everyone in the workspace can create these services again, from the templates in Add. Data and custom domains are left out.">
        <SaveTemplate project={project} onClose={onClose} />
      </DialogContent>
    </DialogRoot>
  )
}

function SaveTemplate({ project, onClose }: { project: Project; onClose: () => void }) {
  const qc = useQueryClient()
  const environments = (useProject(project.id).data?.environments ?? []).filter((e) => !e.preview)
  const [name, setName] = useState(() => nameFrom(project.name))
  const [description, setDescription] = useState('')
  const [picked, setPicked] = useState<string>()
  const environment = environments.find((e) => e.id === picked) ?? environments[0]
  const draft = useQuery({
    queryKey: keys.templateDraft(project.id, environment?.id ?? ''),
    queryFn: () => api.templateDraft(project.id, environment.id),
    enabled: !!environment,
    // What is decided about is what is there now.
    staleTime: 0,
    gcTime: 0,
  })
  const [uses, setUses] = useState<Record<string, Use>>({})
  const values = draft.data?.values ?? []
  const save = useMutation({
    mutationFn: () =>
      api.saveTemplate(project.id, {
        environmentId: environment.id,
        name: name.trim(),
        description: description.trim() || undefined,
        values: values.flatMap((v) => v.places.map((p) => ({ ...p, use: chosenFor(v, uses) }))),
      }),
    meta: { silent: true },
    onSuccess: async (saved) => {
      await qc.invalidateQueries({ queryKey: keys.projectTemplates(project.workspaceId) })
      toast.success(`${saved.name} is a template now`)
      onClose()
    },
    // A variable may have been added meanwhile: the list is read again.
    onError: () => void draft.refetch(),
  })
  const groups = [
    { title: 'Secrets', hint: 'Never saved. Each project gets a new one, or it is asked for.', list: values.filter((v) => v.secret) },
    { title: 'Other Values', hint: 'Saved as they are, unless you choose otherwise.', list: values.filter((v) => !v.secret) },
  ].filter((g) => g.list.length)

  return (
    <Form className="flex flex-col gap-5" onSend={() => draft.data && !save.isPending && save.mutate()}>
      <Field label="Name" htmlFor="template-name" wants={!name.trim() && 'Enter a name'}>
        <Input id="template-name" maxLength={LONGEST} value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Description" htmlFor="template-description">
        <Input id="template-description" maxLength={200} placeholder="Optional" value={description} onChange={(e) => setDescription(e.target.value)} />
      </Field>
      {environments.length > 1 && (
        <Field label="Environment" htmlFor="template-environment">
          <Select id="template-environment" value={environment.id} onChange={(e) => setPicked(e.target.value)}>
            {environments.map((e) => (
              <option key={e.id} value={e.id}>
                {e.name}
              </option>
            ))}
          </Select>
        </Field>
      )}
      {/* What a template cannot carry, such as who shares a volume, is said before it is saved. */}
      {draft.data?.notes?.map((note) => (
        <p key={note} className="text-body text-pretty text-fg-muted">
          {note}
        </p>
      ))}
      {draft.isError ? (
        <ErrorState message={errorMessage(draft.error)} onRetry={() => void draft.refetch()} />
      ) : !draft.data ? (
        <Skeleton className="h-40" />
      ) : (
        groups.map(({ title, hint, list }) => (
          <section key={title} aria-label={title}>
            <h3 className="text-lead font-semibold">{title}</h3>
            <p className="text-caption text-fg-subtle">{hint}</p>
            <ul className="mt-1.5 divide-y divide-border">
              {list.map((v) => {
                const { services, name: key } = placeOf(v)
                return (
                  <li key={idOf(v)} className="flex items-center gap-4 py-2.5 max-sm:flex-wrap">
                    <div className="min-w-0 flex-1 max-sm:basis-full">
                      <p className="text-body font-medium break-all">{key}</p>
                      <p className="truncate text-caption text-fg-muted" title={v.value}>
                        {services}
                        {v.value && ` · ${v.value}`}
                      </p>
                    </div>
                    <div className="w-44 shrink-0 max-sm:w-full">
                      <Select aria-label={`${key} of ${services}`} value={chosenFor(v, uses)} onChange={(e) => setUses((was) => ({ ...was, [idOf(v)]: e.target.value as Use }))}>
                        {usesOf(v).map(([use, label]) => (
                          <option key={use} value={use}>
                            {label}
                          </option>
                        ))}
                      </Select>
                    </div>
                  </li>
                )
              })}
            </ul>
          </section>
        ))
      )}
      {save.error && <ErrorState message={errorMessage(save.error)} />}
      <DialogFooter>
        <DialogCancel onClick={onClose} />
        <Button type="submit" variant="primary" loading={save.isPending} disabled={!draft.data}>
          Save
        </Button>
      </DialogFooter>
    </Form>
  )
}
