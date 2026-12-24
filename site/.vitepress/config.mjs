import { existsSync, readFileSync, readdirSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { createCssVariablesTheme } from 'shiki'
import { defineConfig } from 'vitepress'

const here = dirname(fileURLToPath(import.meta.url))
const content = join(here, '..', 'content')
const github = 'https://github.com/servera-build/servera'
const page = (rel) => ({ name: readFileSync(join(content, `${rel}.md`), 'utf8').match(/^# (.+)$/m)?.[1] ?? rel, link: `/${rel}` })

// Every guide, in the order someone meets them; its name is its first line. One that is named here
// and not written yet is left out, and one that is written and not named here lands in "More".
const groups = [
  ['Start', ['installation', 'new-project', 'template-sign-in', 'drop-a-folder', 'compose', 'import-from-railway', 'import-from-dokploy', 'your-own-computer', 'hetzner']],
  ['Apps', ['deployments', 'first-visitor', 'changes', 'variables', 'builds', 'languages', 'images', 'github', 'git-servers', 'previews', 'health-checks', 'cron-jobs', 'functions']],
  ['Domains', ['domains', 'tcp-proxy', 'moving-domains']],
  ['Data', ['databases', 'backups', 'deleted', 'volumes', 'buckets', 'database-passwords', 'high-availability', 'disaster-recovery']],
  ['Servers', ['servers', 'disks', 'upgrading']],
  ['Health', ['needs', 'observability', 'logs', 'http-logs', 'alerts']],
  ['People', ['workspaces', 'account-security', 'sign-in', 'api-tokens']],
  ['Tools', ['search', 'phones', 'cli', 'agents', 'ask-first', 'mcp', 'config-as-code']],
]
// Written for contributors, or only pointing at another guide.
const elsewhere = ['local-development', 'multi-node']

const written = readdirSync(join(content, 'guides')).map((f) => f.replace(/\.md$/, ''))
const named = new Set([...groups.flatMap(([, g]) => g), ...elsewhere])
const more = written.filter((g) => !named.has(g)).sort()
if (more.length) groups.push(['More', more])

const guides = groups.map(([name, items]) => ({ name, items: items.filter((g) => existsSync(join(content, 'guides', `${g}.md`))).map((g) => page(`guides/${g}`)) }))
const about = {
  name: 'About Servera',
  items: [
    { name: 'Architecture', link: '/architecture/overview' },
    { name: 'Security', link: '/architecture/security' },
    { name: 'Decisions', link: '/adr/README', holds: '/adr/' },
    page('guides/local-development'),
    { name: 'Roadmap', link: '/ROADMAP' },
    { name: 'Changelog', link: `${github}/blob/main/CHANGELOG.md` },
  ],
}

export default defineConfig({
  title: 'Servera Docs',
  titleTemplate: ':title · Servera Docs',
  description: 'How to install and use Servera, the open-source platform for your apps, databases and domains on servers you control.',
  srcDir: 'content',
  srcExclude: ['public/**'],
  cleanUrls: true,
  lastUpdated: false,
  sitemap: { hostname: 'https://docs.servera.build' },
  // The pages follow the reader's own light or dark, in CSS alone.
  appearance: false,
  // A heading reached by a link stops below the bar.
  scrollOffset: 72,
  head: [
    ['link', { rel: 'icon', type: 'image/svg+xml', href: '/favicon.svg' }],
    ['meta', { name: 'theme-color', media: '(prefers-color-scheme: light)', content: '#ffffff' }],
    ['meta', { name: 'theme-color', media: '(prefers-color-scheme: dark)', content: '#000000' }],
    ['meta', { property: 'og:site_name', content: 'Servera' }],
    ['meta', { property: 'og:image', content: 'https://servera.build/og.png' }],
    ['meta', { name: 'twitter:card', content: 'summary_large_image' }],
    // Visits, counted without cookies by the project's own Umami (servera.build/privacy).
    ['script', { defer: '', src: 'https://stats.servera.build/script.js', 'data-website-id': '553f1964-76bf-4c2d-be7e-5a5cd93bd6d1', 'data-domains': 'docs.servera.build', 'data-do-not-track': 'true' }],
  ],
  markdown: {
    theme: createCssVariablesTheme({ name: 'servera', variablePrefix: '--code-', fontStyle: false }),
    codeCopyButtonTitle: 'Copy',
    headers: { level: [2, 2] },
    // Inline code holds ${{Service.VAR}} references: Vue must not read them as interpolations.
    config(md) {
      const inline = md.renderer.rules.code_inline
      md.renderer.rules.code_inline = (tokens, idx, options, env, self) => inline(tokens, idx, options, env, self).replace('<code', '<code v-pre')
    },
  },
  themeConfig: { github, guides, about, search: { provider: 'local' } },
})
