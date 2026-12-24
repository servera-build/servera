import { useRouter } from '@tanstack/react-router'
import { ChevronLeft, Plus } from 'lucide-react'
import { useCallback, useEffect, useId, useImperativeHandle, useLayoutEffect, useRef, useState, type ClipboardEvent, type KeyboardEvent, type Ref } from 'react'
import { BackArrow } from '@/components/ui/BackArrow'
import { errorMessage } from '@/lib/api'
import { cn } from '@/lib/cn'
import { useDialog } from '@/lib/dialog'
import type { ProjectTemplate } from '@/lib/types'
import { useMediaQuery } from '@/lib/mediaQuery'
import { pluralize } from '@/lib/format'
import { staying } from './arrive'
import { runLine } from './dockerRun'
import { AskedValuesDialog } from './AskedValuesDialog'
import { MethodMenu } from './MethodMenu'
import { NameProjectDialog } from './NameProjectDialog'
import { OnlyLooking } from './OnlyLooking'
import { Rows } from './Rows'
import { rowId, type Item, type Step, type View } from './steps'
import { tripProblem } from './trip'
import { understand } from './understand'
import type { Place } from './useCreate'
import { useMayAdd } from './useMayAdd'
import { useTrail } from './useTrail'
import { useWorld } from './useWorld'
import { databaseView, imageView, templateView } from './views/catalogue'
import { commandView, cronView, languageView, promptView, starterView, urlView, whenView } from './views/code'
import { composeView } from './views/compose'
import { appsView, connectView, folderView, gitView, organizationView, serverView, tokenView, unreadView } from './views/git'
import { promptItem, startView } from './views/start'
import type { World } from './world'

/** Steps that begin with writing: on a touch screen the keyboard comes with them. */
const WRITTEN: Array<Step['at']> = ['organization', 'token', 'command', 'url', 'prompt']

export interface AddHandle {
  /** What Escape does here; false when there is nothing left to go back from. */
  back: () => boolean
  /** Gives the field the focus; false on a touch screen, where a keyboard would come over the list with it. */
  focus: () => boolean
}

interface Props {
  /** The project and environment to add to; none at home, where each choice starts a project. */
  place?: Place
  /** It is what the page is there for: the browser's Back goes one step back. */
  page?: boolean
  /** It is in a dialog, which lies over the bar and its arrow. */
  dialog?: boolean
  /** How a trip to GitHub went that began here. */
  trip?: string
  onDone?: () => void
  onLeave?: () => void
  /** The dialog it is in was closed, and is on its way out. */
  closed?: boolean
  /** The field takes the focus as it comes; not in a dialog, which first notes what had it. */
  autoFocus?: boolean
  className?: string
  ref?: Ref<AddHandle>
}

/**
 * Add (docs/design/experience.md): one field that takes anything, and under it the few ways to start.
 * Each choice asks one more question in the same place, until there is enough to make the thing,
 * deploy it and open it.
 */
export function Add(props: Props) {
  if (useMayAdd(props.place?.projectId)) return <Surface {...props} />
  return <OnlyLooking project={!!props.place} />
}

function Surface({ place, page = false, dialog = false, trip, onDone, onLeave, closed = false, autoFocus = true, className, ref }: Props) {
  const touch = useMediaQuery('(pointer: coarse)')
  const id = useId()
  const field = useRef<HTMLInputElement>(null)
  const chooser = useRef<HTMLInputElement>(null)

  const [busy, setBusy] = useState<string>()
  const [failed, setFailed] = useState<{ id: string; text: string }>()

  // Changes with every step and letter: what was asked before has nothing to say any more.
  const moment = useRef(0)
  const { history } = useRouter()
  const gone = useRef(closed)
  useLayoutEffect(() => {
    gone.current = closed
  })
  const still = useCallback(() => {
    const [then, here] = [moment.current, staying(history)]
    return () => then === moment.current && !gone.current && here()
  }, [history])
  const follow = useRef(false)
  /** Enter came before the answer did. */
  const early = useRef(false)
  const active = useRef<string | undefined>(undefined)

  const turn = useCallback(() => {
    moment.current++
    early.current = false
    follow.current = true
    setFailed(undefined)
    setBusy(undefined)
  }, [])

  const steps = useTrail({ trip: !!trip, page, onTurn: turn, leaving: useCallback(() => active.current, []) })
  const { trail, way, picked, pick, write } = steps
  const frame = trail[trail.length - 1]
  const said = frame.file ?? frame.text
  const go = (step: Step) => {
    steps.go(step)
    if (!touch || WRITTEN.includes(step.at)) field.current?.focus()
  }
  const back = () => {
    if (!steps.back()) return false
    if (!touch) field.current?.focus()
    return true
  }

  const [asking, ask] = useState<ProjectTemplate>()
  const naming = useDialog()
  const world = useWorld({
    step: frame.step,
    text: said,
    begun: trail[0].text,
    place,
    trip: tripProblem(trip),
    go,
    settle: steps.settle,
    still,
    chooseFile: () => chooser.current?.click(),
    ask,
    nameProject: naming.show,
    done: onDone,
  })
  const view = viewOf(frame.step, said, world)
  const items = view.items
  const card = touch ? undefined : view.card
  const at = Math.max(0, items.findIndex((i) => i.id === picked))
  const item: Item | undefined = items[at]
  useEffect(() => {
    active.current = item?.id
  })

  const choose = async (chosen: Item) => {
    if (busy) return
    setFailed(undefined)
    active.current = chosen.id
    if (chosen.href) return void window.open(chosen.href, '_blank', 'noopener')
    const work = chosen.act?.()
    if (!(work instanceof Promise)) return
    const here = still()
    setBusy(chosen.id)
    try {
      await work
    } catch (err) {
      const text = errorMessage(err)
      if (here()) setFailed({ id: chosen.id, text: text.charAt(0).toUpperCase() + text.slice(1) })
    }
    // Once it is made and opens, its row stays as it is while the list leaves.
    if (here()) setBusy(undefined)
  }

  useEffect(() => {
    if (!early.current || !item) return
    early.current = false
    void choose(item)
  })
  // What the row in view will need is read while it is looked at.
  const { ahead } = item ?? {}
  const looked = item?.id
  const readAhead = useRef(ahead)
  useEffect(() => {
    readAhead.current = ahead
  })
  useEffect(() => {
    const t = setTimeout(() => readAhead.current?.(), 250)
    return () => clearTimeout(t)
  }, [looked])

  useImperativeHandle(ref, () => ({
    back,
    focus: () => {
      if (!touch) field.current?.focus()
      return !touch
    },
  }))

  const onKeyDown = (e: KeyboardEvent) => {
    if (e.nativeEvent.isComposing) return
    const key = e.ctrlKey && !e.metaKey ? ({ n: 'ArrowDown', p: 'ArrowUp' }[e.key] ?? e.key) : e.key
    const move = (to: number) => {
      follow.current = true
      pick(items[Math.max(0, Math.min(items.length - 1, to))]?.id)
    }
    if (key === 'ArrowDown') move(e.metaKey ? items.length - 1 : (at + 1) % items.length)
    else if (key === 'ArrowUp') move(e.metaKey ? 0 : (at - 1 + items.length) % items.length)
    else if (key === 'PageDown') move(at + 9)
    else if (key === 'PageUp') move(at - 9)
    else if (key === 'Enter' && !busy) {
      // A key that is held down goes one step, not through all of them.
      if (e.repeat) return e.preventDefault()
      if (item) void choose(item)
      else early.current = !!view.waiting
    } else if (key === 'Backspace' && !said && trail.length > 1 && !e.repeat) back()
    else if (key === 'Escape') {
      // In a dialog the dialog hears it first, and has taken the step (AddDialog.tsx).
      if (!e.defaultPrevented && !back()) onLeave?.()
    } else return
    e.preventDefault()
    e.stopPropagation()
  }
  const onPaste = (e: ClipboardEvent<HTMLInputElement>) => {
    const given = e.clipboardData.getData('text').trim()
    if (!given.includes('\n')) return
    e.preventDefault()
    const [meant] = understand(given)
    if (meant?.is === 'compose' && !meant.image) return write('', given)
    const { selectionStart, selectionEnd, value } = e.currentTarget
    write(value.slice(0, selectionStart ?? undefined) + (runLine(given) ?? given.replace(/\s*\n\s*/g, ' ')) + value.slice(selectionEnd ?? undefined))
  }

  const empty = !frame.text && frame.file === undefined
  return (
    <div className={cn('relative flex flex-col', view.agent && 'ai-edge', className)}>
      <label htmlFor={`${id}-field`} className="flex h-16 shrink-0 items-center gap-3.5 px-5">
        {trail.length > 1 && !dialog ? (
          <BackArrow onBack={back} className="-m-2" />
        ) : trail.length > 1 ? (
          <button type="button" aria-label="Back" onClick={back} className="-m-2 flex size-9 shrink-0 items-center justify-center rounded-full text-fg-muted transition-colors hover:bg-surface-2 hover:text-fg">
            <ChevronLeft className="size-5" />
          </button>
        ) : (
          <Plus aria-hidden className="size-5 shrink-0 text-fg-subtle" />
        )}
        <span className="relative flex h-full min-w-0 flex-1 items-center">
          {empty && (
            <span key={view.ask} aria-hidden className="pointer-events-none absolute inset-x-0 truncate text-title text-fg-subtle animate-label-in max-sm:text-subtitle">
              {view.ask}
            </span>
          )}
          <input
            ref={field}
            id={`${id}-field`}
            data-add
            autoFocus={autoFocus && !touch}
            type={view.secret ? 'password' : 'text'}
            role="combobox"
            aria-label={view.ask}
            aria-expanded
            aria-controls={id}
            aria-autocomplete="list"
            aria-activedescendant={item && rowId(id, item.id)}
            autoComplete="off"
            autoCorrect="off"
            autoCapitalize="off"
            spellCheck={false}
            enterKeyHint="go"
            value={frame.file === undefined ? frame.text : `A Compose file of ${pluralize(frame.file.trim().split('\n').length, 'line')}`}
            onChange={(e) => write(frame.file === undefined ? e.target.value : ((e.nativeEvent as InputEvent).data ?? ''))}
            onPaste={onPaste}
            onKeyDown={onKeyDown}
            className="relative h-full w-full bg-transparent text-title outline-none max-sm:text-subtitle"
          />
        </span>
        {view.call && <MethodMenu value={world.method} onChange={world.setMethod} onClosed={() => !touch && field.current?.focus()} />}
      </label>
      <div className="h-[536px] max-h-(--room)">
        <div key={`${trail.length}-${frame.step.at}`} className={cn('flex h-full flex-col', way === 'in' && 'animate-closer', way === 'out' && 'animate-farther')}>
          {view.note && (
            <p role={view.note.bad ? 'alert' : 'status'} className={cn('shrink-0 pt-0.5 pr-5 pb-2.5 pl-[54px] text-body leading-relaxed', view.note.bad ? 'text-danger' : 'text-fg-muted')}>
              {view.note.text}
            </p>
          )}
          <div className="flex min-h-0 flex-1">
            <Rows
              id={id}
              label={view.ask}
              items={items}
              waiting={view.waiting}
              active={item?.id}
              lit={!touch || !!picked || !!said}
              busy={busy}
              failed={failed}
              followRef={follow}
              onPoint={pick}
              onChoose={(i) => void choose(i)}
              carded={!!card}
              className={cn('min-w-0 flex-1', card && 'sm:max-w-[46%]')}
            />
            {card && <div className="min-w-0 flex-1 overflow-y-auto max-sm:hidden">{item && card(item.id)}</div>}
          </div>
        </div>
      </div>
      <AskedValuesDialog
        template={asking}
        create={world.create.saved}
        onClose={() => {
          turn() // as for a name below
          ask(undefined)
        }}
      />
      <input
        ref={chooser}
        type="file"
        accept=".yml,.yaml"
        hidden
        onChange={(e) => {
          void e.target.files?.[0]?.text().then((text) => write('', text))
          e.target.value = ''
        }}
      />
      <NameProjectDialog
        key={naming.key}
        create={world.create.emptyProject}
        open={naming.open}
        onClose={() => {
          turn() // nobody waits any more for one that is being made
          naming.close()
        }}
      />
    </div>
  )
}

function viewOf(step: Step, text: string, w: World): View {
  switch (step.at) {
    case 'start':
      return startView(text, w)
    case 'git':
      return gitView(text, step, w)
    case 'apps':
      return appsView(text, step, w)
    case 'folder':
      return folderView(text, step, w)
    case 'unread':
      return unreadView(text, step, w)
    case 'connect':
      return connectView(text, w)
    case 'organization':
      return organizationView(text, w)
    case 'server':
      return serverView(text, step, w)
    case 'token':
      return tokenView(text, step, w)
    case 'database':
      return databaseView(text, w)
    case 'template':
      return templateView(text, w)
    case 'image':
      return imageView(text, w)
    case 'language':
      return languageView(text, step, w)
    case 'starter':
      return starterView(text, step, w)
    case 'cron':
      return cronView(text, w)
    case 'command':
      return commandView(text, step, w)
    case 'url':
      return urlView(text, w)
    case 'when':
      return whenView(text, step, w)
    case 'compose':
      return composeView(text, w)
    case 'prompt':
      return promptView(text, w, promptItem(text, w))
  }
}
