#!/usr/bin/env node
// Generate the site's Open Graph PNGs (1200x630) from the shared card design
// in template.mjs:
//
//   marketing/public/og-default.png           the homepage card, and the
//                                             fallback for any page without
//                                             its own
//   marketing/public/og/docs/<slug>.png       one per doc
//   marketing/public/og/blog/<slug>.png       one per blog post
//
// Run by hand (`cd ui && bun run og`) when a doc's or post's title changes,
// or the card design does, and commit the PNGs: the server serves them as
// committed and the build does not generate them. Skips a card whose PNG is
// newer than both its markdown source and template.mjs; force regeneration
// with `bun run og --force`. The card fonts are committed under
// ui/ogcard/fonts, so generation works offline.

import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { TEMPLATE_MTIME, articleCard, createRenderer, homeCard } from './template.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const MARKETING = path.resolve(__dirname, '..', '..', '..', 'marketing')
const CONTENT = path.join(MARKETING, 'content')
const PUBLIC = path.join(MARKETING, 'public')

const FORCE = process.argv.includes('--force')

// The docs and blog content, with the filename prefix each strips to get
// its slug (marketing/content.go).
const SECTIONS = [
  { dir: 'docs', label: 'DOCS', prefix: /^\d+-/ },
  { dir: 'blog', label: 'BLOG', prefix: /^\d{4}-\d{2}-\d{2}-/ },
]

// --- Frontmatter (subset; mirror of marketing/content.go) --------------

function parseFrontmatter(raw) {
  const match = raw.match(/^---\r?\n([\s\S]*?)\r?\n---\r?\n([\s\S]*)$/)
  if (!match) return { meta: {}, body: raw }
  const meta = {}
  for (const line of match[1].split('\n')) {
    const idx = line.indexOf(':')
    if (idx <= 0) continue
    const key = line.slice(0, idx).trim()
    let value = line.slice(idx + 1).trim()
    if (value.startsWith('[') && value.endsWith(']')) {
      const inner = value.slice(1, -1).trim()
      meta[key] =
        inner.length === 0
          ? []
          : inner.split(',').map((part) => {
              const v = part.trim()
              if ((v.startsWith('"') && v.endsWith('"')) || (v.startsWith("'") && v.endsWith("'"))) {
                return v.slice(1, -1)
              }
              return v
            })
      continue
    }
    if ((value.startsWith('"') && value.endsWith('"')) || (value.startsWith("'") && value.endsWith("'"))) {
      value = value.slice(1, -1)
    }
    meta[key] = value
  }
  return { meta, body: match[2] }
}

// loadCards lists one section's cards: slug, title, source path and output
// path. Drafts get no card.
function loadCards({ dir, label, prefix }) {
  const srcDir = path.join(CONTENT, dir)
  if (!fs.existsSync(srcDir)) return []
  const cards = []
  for (const filename of fs.readdirSync(srcDir).filter((f) => f.endsWith('.md'))) {
    const sourcePath = path.join(srcDir, filename)
    const { meta, body } = parseFrontmatter(fs.readFileSync(sourcePath, 'utf8'))
    if (meta.draft === 'true') continue

    const slug = meta.slug ?? filename.replace(prefix, '').replace(/\.md$/, '')
    const h1Match = body.match(/^#\s+(.+)$/m)
    const title = meta.title ?? (h1Match ? h1Match[1] : slug.replace(/-/g, ' '))

    cards.push({
      out: path.join(PUBLIC, 'og', dir, `${slug}.png`),
      sourcePath,
      tree: () => articleCard({ section: label, title }),
    })
  }
  return cards
}

// --- Render --------------------------------------------------------------

function upToDate(card) {
  if (FORCE || !fs.existsSync(card.out)) return false
  const srcMtime = card.sourcePath ? fs.statSync(card.sourcePath).mtimeMs : 0
  return fs.statSync(card.out).mtimeMs > Math.max(srcMtime, TEMPLATE_MTIME)
}

async function main() {
  const cards = [{ out: path.join(PUBLIC, 'og-default.png'), tree: homeCard }, ...SECTIONS.flatMap(loadCards)]
  const pending = cards.filter((c) => !upToDate(c))
  if (pending.length === 0) {
    console.log(`[og] all ${cards.length} card(s) up to date`)
    return
  }

  const render = await createRenderer()
  for (const card of pending) {
    fs.mkdirSync(path.dirname(card.out), { recursive: true })
    fs.writeFileSync(card.out, await render(card.tree()))
    console.log(`[og] wrote ${path.relative(MARKETING, card.out)}`)
  }
  console.log(`[og] generated ${pending.length} card(s), ${cards.length - pending.length} unchanged`)
}

main().catch((err) => {
  console.error(`[og] ${err?.stack ?? err}`)
  process.exit(1)
})
