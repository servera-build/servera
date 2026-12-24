import { Bot, Check } from 'lucide-react'
import { LanguageMark } from '@/components/LanguageMark'
import { repoLabel, repoProvider } from '@/lib/github'
import { relativeTime } from '@/lib/format'
import { ADMIN_ONLY, CHOICES, choiceName, mayChoose, type Choice } from '../choices'
import { find, isCertain, versionOf, type Found } from '../find'
import { ChoiceMark, DatabaseMark, Glyph, ImageMark, RepoMark, TemplateMark } from '../marks'
import { readSchedule, type Schedule } from '../schedule'
import type { Item, View } from '../steps'
import { understand } from '../understand'
import type { World } from '../world'
import { aboutOf } from './catalogue'
import { composeItems } from './compose'

export function startView(text: string, w: World): View {
  const ask = 'Paste a link, or say what you need'
  if (!text.trim()) return { ask, items: CHOICES.filter(({ key }) => mayChoose(key, w.admin)).map(({ key }) => choiceItem(key, w)) }
  if (/^\s*https?:\/\/\S*\s*$/i.test(text) && !understand(text).length) return { ask, items: [], note: { text: 'This is not a link to a repository, an image or a Compose file' } }
  const found = w.ready ? find(text, w.all, w.home) : []
  if (!w.ready || (w.repos.pending && w.patient && !isCertain(text, found[0]))) return { ask, items: [], waiting: true }
  const items = found.slice(0, 30).flatMap((f) => foundItems(f, text, w))
  // An image or a prompt in its place would be no answer to what was asked for.
  const refused = items.length === 0 && found.some((f) => f.is === 'choice' && !mayChoose(f.choice, w.admin))
  return { ask, items, note: refused ? { text: ADMIN_ONLY } : undefined }
}

function choiceItem(key: Choice, w: World): Item {
  const start: Record<Choice, () => unknown> = {
    git: () => w.go({ at: 'git', use: { for: 'app' } }),
    folder: w.folder,
    database: () => w.go({ at: 'database' }),
    template: () => w.go({ at: 'template' }),
    image: () => w.go({ at: 'image' }),
    function: () => w.go({ at: 'language' }),
    cron: () => w.go({ at: 'cron' }),
    bucket: w.create.bucket,
    compose: () => w.go({ at: 'compose' }),
    railway: w.railway,
    dokploy: w.dokploy,
    empty: w.home ? w.nameProject : w.create.emptyService,
    prompt: () => w.go({ at: 'prompt' }),
  }
  return { id: key, mark: <ChoiceMark choice={key} />, name: choiceName(key, w.home), hint: key === 'prompt' ? 'Claude Code, Cursor, Codex…' : undefined, act: start[key] }
}

function foundItems(f: Found, text: string, w: World): Item[] {
  switch (f.is) {
    case 'choice':
      if (!mayChoose(f.choice, w.admin)) return []
      return [{ ...choiceItem(f.choice, w), ...(f.choice === 'cron' && { hint: hourOf(readSchedule(text)) }) }]
    case 'repo':
      return [
        {
          id: `repo:${f.repo}`,
          mark: <RepoMark provider={f.known?.provider ?? repoProvider(f.repo)} />,
          verb: 'Deploy',
          name: repoLabel(f.repo),
          about: [f.rootDir, f.branch].filter(Boolean).join(', ') || undefined,
          end: f.known && relativeTime(f.known.pushedAt),
          act: () => w.pick(f, { for: 'app' }),
          ahead: () => w.peek(f),
        },
      ]
    case 'image':
      return [{ id: `image:${f.image}`, mark: <ImageMark image={f.image} />, verb: 'Run', name: f.image, act: () => w.create.image(f.image) }]
    case 'compose':
      return composeItems(f, w)
    case 'database':
      return [{ id: `database:${f.database.key}:${f.version ?? ''}`, mark: <DatabaseMark database={f.database} />, verb: 'Create', name: [f.database.name, versionOf(f)].filter(Boolean).join(' '), act: () => w.create.database(f.database, f.version) }]
    case 'template':
      return [{ id: `template:${f.template.key}`, mark: <TemplateMark template={f.template} />, verb: 'Deploy', name: f.template.name, about: aboutOf(f.template), act: () => w.template(f.template) }]
    case 'function':
      return [{ id: `function:${f.runtime.key}`, mark: <LanguageMark runtime={f.runtime.key} />, verb: 'Write a', name: `${f.runtime.name} Function`, act: () => w.go({ at: 'starter', runtime: f.runtime }) }]
    case 'prompt':
      return [promptItem(text, w)]
  }
}

const hourOf = (s: Schedule | null) => (s ? `${s.name}${s.utc ? ' UTC' : ''}` : undefined)

/** The one row that hands the work over; once it was pressed it says what to do with it. */
export function promptItem(wish: string, w: World): Item {
  return w.copied
    ? { id: 'prompt', mark: <Glyph of={Check} className="text-success" />, name: 'Copied', hint: 'Paste it into your agent', act: () => w.copyPrompt(wish) }
    : { id: 'prompt', mark: <Glyph of={Bot} />, name: 'Copy a Prompt for Your Agent', act: () => w.copyPrompt(wish) }
}
