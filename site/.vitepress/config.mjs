import { readFileSync, readdirSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vitepress'

const here = dirname(fileURLToPath(import.meta.url))
const content = join(here, '..', 'content')
const title = (rel) => readFileSync(join(content, rel), 'utf8').match(/^# (.+)$/m)?.[1] ?? rel

// The guides in the order someone meets them; every guide is in exactly one group.
const groups = [
  ['Getting started', ['installation', 'your-own-computer', 'hetzner', 'new-project', 'languages', 'import-from-railway', 'compose', 'local-development']],
  ['Deploying', ['builds', 'functions', 'variables', 'changes', 'config-as-code', 'cron-jobs', 'domains', 'tcp-proxy', 'previews', 'health-checks', 'github', 'git-servers', 'images']],
  ['Data', ['databases', 'database-passwords', 'volumes', 'buckets', 'backups', 'high-availability', 'disaster-recovery']],
  ['Operating', ['logs', 'http-logs', 'observability', 'alerts', 'multi-node', 'disks', 'upgrading']],
  ['Accounts and teams', ['workspaces', 'sign-in', 'account-security', 'api-tokens']],
  ['CLI and AI agents', ['cli', 'mcp', 'agents']],
]
const grouped = new Set(groups.flatMap(([, g]) => g))
const others = readdirSync(join(content, 'guides')).map((f) => f.replace(/\.md$/, '')).filter((g) => !grouped.has(g)).sort()
if (others.length) groups.push(['More guides', others])

const guides = groups.map(([text, items]) => ({
  text,
  collapsed: false,
  items: items.map((g) => ({ text: title(`guides/${g}.md`), link: `/guides/${g}` })),
}))
const adrs = readdirSync(join(content, 'adr'))
  .filter((f) => /^\d{4}-.*\.md$/.test(f))
  .sort()
  .map((f) => ({ text: title(`adr/${f}`).replace(/^\d{4}\.\s*/, (m) => m), link: `/adr/${f.replace(/\.md$/, '')}` }))

export default defineConfig({
  title: 'Servera',
  description: 'Deploy apps, databases and domains on servers you control: guides for installing and running Servera.',
  srcDir: 'content',
  // public/ holds the guides' plain Markdown for agents: files to serve, not pages to build.
  srcExclude: ['public/**'],
  cleanUrls: true,
  lastUpdated: false,
  sitemap: { hostname: 'https://docs.servera.build' },
  appearance: 'dark',
  head: [
    ['link', { rel: 'icon', type: 'image/svg+xml', href: '/favicon.svg' }],
    ['meta', { property: 'og:site_name', content: 'Servera' }],
    ['meta', { property: 'og:image', content: 'https://servera.build/og.png' }],
    ['meta', { name: 'twitter:card', content: 'summary_large_image' }],
    // Visits, counted without cookies by the project's own Umami (servera.build/privacy).
    ['script', { defer: '', src: 'https://stats.servera.build/script.js', 'data-website-id': '553f1964-76bf-4c2d-be7e-5a5cd93bd6d1', 'data-domains': 'docs.servera.build', 'data-do-not-track': 'true' }],
  ],
  markdown: {
    // Inline code holds ${{Service.VAR}} references: Vue must not read them as interpolations.
    config(md) {
      const inline = md.renderer.rules.code_inline
      md.renderer.rules.code_inline = (tokens, idx, options, env, self) => inline(tokens, idx, options, env, self).replace('<code', '<code v-pre')
    },
  },
  themeConfig: {
    logo: { light: '/mark.svg', dark: '/mark-white.svg', alt: 'Servera' },
    siteTitle: 'Servera',
    nav: [
      { text: 'Guides', link: '/guides/installation', activeMatch: '/guides/' },
      { text: 'Architecture', link: '/architecture/overview', activeMatch: '/architecture/' },
      { text: 'Decisions', link: '/adr/README', activeMatch: '/adr/' },
      { text: 'Roadmap', link: '/ROADMAP' },
      { text: 'Changelog', link: 'https://github.com/servera-build/servera/blob/main/CHANGELOG.md' },
      { text: 'servera.build', link: 'https://servera.build' },
    ],
    sidebar: {
      '/guides/': guides,
      '/architecture/': [{ text: 'Architecture', items: [
        { text: title('architecture/overview.md'), link: '/architecture/overview' },
        { text: title('architecture/security.md'), link: '/architecture/security' },
      ] }],
      '/adr/': [{ text: 'Decisions', items: [{ text: 'All decisions', link: '/adr/README' }, ...adrs] }],
    },
    search: { provider: 'local' },
    socialLinks: [{ icon: 'github', link: 'https://github.com/servera-build/servera' }],
    editLink: { pattern: 'https://github.com/servera-build/servera/edit/main/docs/:path', text: 'Edit this page on GitHub' },
    outline: { level: [2, 3] },
    footer: { message: 'Released under the Apache-2.0 license.', copyright: 'Servera' },
  },
})
