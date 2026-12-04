# marketing

Content and static files for GitStack's public site: the homepage, the docs,
the blog, the changelog and the legal pages. This directory is a Go package
with no build step of its own; the server embeds it at compile time.

## What lives here

- `content/docs/*.md` and `content/blog/*.md`: one markdown file per doc or
  post. `content.go` indexes them (slugs, titles, ordering, drafts, prev/next)
  for the pages, the sitemap, the RSS feed and the search index. Its doc
  comment lists every frontmatter key.
- `public/`: files served as-is at the site root by `static.go`:
  `/install.sh` (as `text/plain`), `/favicon.svg`, `/og-default.png`, the
  per-page share cards under `/og/`, and the brand marks under
  `/assets/brand/`.

## Where the rest of the site lives

The pages are templ, on the same stack as the app:

- Views: `ui/views/site_*.templ` (`site_layout.templ` is the page head,
  `site_chrome.templ` the nav and footer).
- Handlers and routes: `ui/server/site*.go` (`registerSiteRoutes` in
  `site.go`).
- Styles: `ui/styles/site.css` (with `site-docs.css` and `site-home.css`),
  built by `cd ui && bun run build:css`.
- Scripts: `ui/static/site.js`, `site-docs.js`, `home.js`, `changelog.js`,
  plus the Solid islands in `ui/widgets/site-search`, `site-minimap` and
  `home-review`.
- Markdown rendering: `internal/server/render/markdown/site.go`.
- The changelog: `changelog/` at the repo root.

`mage design kit` exports the site's components to the claude.ai/design kit
(`ui/designkit`, `ui/.design-sync`).

## Adding a doc or a blog post

1. Add `content/docs/NN-<slug>.md` (the `NN-` prefix orders it in its section)
   or `content/blog/YYYY-MM-DD-<slug>.md`, with a frontmatter block at the top:

   ```markdown
   ---
   title: Reviews
   description: One line for search results and share previews.
   ---
   ```

2. Generate its share card and commit the PNG (see below).
3. Run `go test ./marketing/...`. It fails until the page has a card and an
   entry in `testdata/heading-ids.json`; the failure prints the entry to add.
   The page is live on the next server deploy.

Heading ids (`#anchors`) come from the heading text, and deep links, search
hits and outside links point at them. `testdata/heading-ids.json` pins every
page's ids, so renaming a heading fails the test until you decide to break
its links.

## Share cards

The per-page Open Graph cards are PNGs rendered by satori from
`ui/scripts/og/template.mjs`. Run the generator by hand when a title changes
(or the card design does), then commit the PNGs:

```sh
cd ui && bun run og           # only cards older than their source
cd ui && bun run og --force   # every card
```

It writes `public/og-default.png` and `public/og/<docs|blog>/<slug>.png`. The
build never generates cards.

Repo and profile pages get cards the server draws on request
(`/og/repo/<ns>/<name>.png`, `/og/ns/<handle>.png`), from the same design
redrawn in Go in `ui/ogcard`. A change to `template.mjs` that the shared
layout uses (background, wordmark, stack, title placement) needs the same
change there; `TestMatchesCommittedDocsCard` compares the two.
