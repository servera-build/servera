import type { RequestMethod } from '@/lib/cron'
import type { ComposePreview, GitHubRepo, GitHubStatus, Stack } from '@/lib/types'
import type { Catalogue, FoundRepo } from './find'
import type { Code, GitServer, Step, Use } from './steps'
import type { Create } from './useCreate'

/** Something that is read elsewhere: there, on its way, or why it is not. */
export interface Reading<T> {
  data?: T
  pending: boolean
  error?: string
}

export interface ComposeFile {
  content?: string
  url?: string
}

/** Everything a step may show and do. */
export interface World {
  /** Each choice starts a project of its own. */
  home: boolean
  /** The open project's name. */
  project?: string
  /** The installation's administrator, who connects accounts for everyone. */
  admin: boolean
  /** The workspace whose accounts are used. */
  workspace?: string
  workspaceId?: string
  /** What was typed first of all: a schedule in it is the one offered when one is asked for. */
  begun: string
  /** What there is to add by name; until it is there nothing typed is judged. */
  all: Catalogue
  ready: boolean
  /** Why the databases, templates and languages could not be read. */
  unread?: string
  readAll: () => Promise<unknown>
  repos: Reading<GitHubRepo[]>
  /** The first moments, when what is typed waits for the repositories instead of changing under the finger. */
  patient: boolean
  /** The installation's GitHub App, for its administrator. */
  github: Reading<GitHubStatus>
  /** The Compose file that was typed, pasted or chosen, as the server reads it. */
  compose: Reading<ComposePreview>
  /** A trip to GitHub that did not end well. */
  trip?: string
  /** The prompt was copied a moment ago. */
  copied: boolean
  /** How a URL is called, until another way is chosen beside it. */
  method: RequestMethod
  setMethod: (method: RequestMethod) => void

  create: Create
  /** Makes what a template holds; a saved one first asks for the values it was not saved with. */
  template: (template: Stack) => unknown
  /** Asks what an empty project is to be called, and makes it. */
  nameProject: () => void
  go: (step: Step) => void
  /** Finds out whether a repository can be read and what is in it, and goes on from there. */
  pick: (repo: FoundRepo, use: Use) => Promise<unknown>
  /** Reads a repository before it is picked. */
  peek: (repo: FoundRepo) => void
  /** What is done with a repository once it is known which app of it is meant. */
  begin: (code: Code, use: Use) => unknown
  /** Asks for a folder of this computer. */
  folder: () => void
  chooseFile: () => void
  importCompose: (file: ComposeFile) => Promise<unknown>
  /** The Compose file on a page of its own, where every setting can be changed first. */
  openCompose: (file?: ComposeFile) => Promise<unknown>
  railway: () => unknown
  dokploy: () => unknown
  copyPrompt: (wish: string) => unknown
  openAgents: () => unknown
  openSources: () => unknown
  connectGitHub: (organization?: string) => Promise<unknown>
  installGitHub: () => Promise<unknown>
  connectServer: (kind: GitServer, address: string, token: string) => Promise<unknown>
  readRepos: () => Promise<unknown>
  readCompose: () => Promise<unknown>
}
