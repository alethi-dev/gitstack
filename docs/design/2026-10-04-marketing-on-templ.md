# Marketing, docs and blog on templ

Status: done (2026-10-04)

## Why

The public site (`/`, `/docs`, `/blog`, `/changelog`, the legal pages) is a
separate React + Vite + react-router app under `marketing/`, prerendered by
bun scripts and embedded into the server as a static bundle. The app itself
is server-rendered templ + htmx with Solid islands. Two front-end stacks
means nothing is shared: the homepage hand-copies the review page and code
browser in React, the changelog is parsed three times (Go, TS, a prerender
script), the console has to turn hx-boost off for every link into `/docs`,
and `marketing/static.go` splices meta tags and CSP nonces into prebuilt
HTML by string replacement.

Moving the site onto the app stack gives:

- One page shell: the same head, theme cookie handling, analytics wiring,
  asset URLs and `gs-page-version` reload as the console.
- Server-rendered docs bodies. Today a docs page is an empty `#root` until
  the bundle runs, so crawlers and no-JS readers get nothing.
- Code highlighted at render time by the existing chroma / tree-sitter
  highlighters instead of client-side shiki.
- One changelog parser (`changelog/changelog.go`).
- hx-boost navigation between the console and the site.
- A smaller build: no marketing bun build, no prerender scripts, no
  `marketing-deps` Docker stage.

## Shape

### Where things live

- `marketing/` stays a Go package, but holds content and static files only:
  - `marketing/content/docs/*.md`, `marketing/content/blog/*.md` (moved from
    `marketing/src/content`, unchanged frontmatter and bodies).
  - `marketing/public/` for files served as-is: `install.sh`, `favicon.svg`,
    brand assets, `og-default.png`, and the committed OG cards under `og/`.
  - A Go content index: frontmatter parsing, ordering, drafts, prev/next,
    and the lists the sitemap, RSS and search index read. It replaces
    `dist/docs/manifest.json` and `dist/blog/manifest.json`.
- Markdown for site content is a separate goldmark instance from the
  comment renderer in `internal/server/render/markdown`. Site content is
  ours, so it is not run through the comment sanitizer (which strips images).
  It reuses the same chroma / tree-sitter highlighting and class names.
- Templ views and handlers follow the app's layering
  (`ui/components` <- `ui/views` <- `ui/server`, enforced by
  `ui/server/architecture_test.go`).
- Page script is external static JS under `ui/static/` with document-level
  delegated listeners. CSP forbids inline scripts in swapped content, and
  the site pages must survive hx-boost swaps like any console page.
- Stateful widgets are Solid islands under `ui/widgets/`.

### Routing

Every site path stays registered explicitly, ahead of the ui tree's
`/{ns}` and `/{ns}/{name}` patterns, and every top-level segment stays in
the reserved-name list in `internal/server/repos/registry`. The precedence
tests in `internal/server/httpapi/root_marketing_test.go` keep pinning this.
`/` keeps its split: signed-in users go to their dashboard, everyone else
gets the homepage.

### URL and anchor parity

Every existing URL keeps working: `/docs/<slug>`, `/blog/<slug>`,
`/changelog` with its `#<slug>` anchors, `/blog/rss.xml`, `/changelog.xml`,
`/terms`, `/terms/changelog`, `/privacy`, `/dmca`, `/install.sh`, `/og/*`.
Heading ids must match the current React slug rules exactly
(`marketing/src/docs/components/Markdown.tsx`: lowercase, strip
non-`[a-z0-9\s-]`, collapse whitespace to `-`, `-2`, `-3` for duplicates),
because deep links, search hits and external links point at them. The
alethi.dev site links to blog slugs, so those never change.

### Page head and SEO

The site uses the app's page head with SEO parameters added: title,
description, canonical, Open Graph and Twitter tags, article tags, JSON-LD
(`TechArticle` / `BlogPosting` with `Organization` and `BreadcrumbList`, as
the prerender scripts emit today) and the RSS `<link>`. The signed-in handle
and the signup posture are rendered directly, so the `gs-authed-handle` and
`gs-signups-open` meta tags and the nonce string replacement go away.

### Styling

- Tokens come from `ui/styles/theme.css`. The homepage's `--c-*` console
  palette is already a copy of `--color-console-*` and maps onto it.
- The site's hand-written CSS (`hm-*`, `sp-*` and friends) moves largely as
  is into a site stylesheet built by the same Tailwind v4 CLI as `app.css`.
  It is not rewritten into utilities.
- Theme is stamped on `<html data-theme>` by the server, as in the console.
  The toggle logic moves out of `shell.js` into a small shared script so the
  site does not load the console's 3,000 lines.
- Inter Tight is self-hosted next to the existing IBM Plex files, so the
  Google Fonts hosts can leave the CSP.

### Interactivity

Small DOM behavior is vanilla JS: copy buttons, heading anchors, focus mode,
active-heading tracking, menus and disclosures, sticky-nav frosting, scroll
reveal, the typewriter terminals, blog rail tabs.

Solid islands:

- Docs and blog search (the `/` and Cmd-K modal). The index is built in Go
  and served as JSON; the browser no longer fetches every page to build it.
- The blog minimap.
- The homepage review demo (`ReviewPane`).

The homepage's scripted web-UI walkthrough (`TourPane`, 1,300 lines of React
replicating the review page and code browser) is not ported. It is replaced
by the live `/demo` with its guided tour, so the homepage can no longer
drift from the real product.

### OG cards

The satori card generator stays a bun script run by hand when a title
changes. Its output is committed under `marketing/public/og/`, so the build
does not generate images.

## Rollout

Each stack lands on its own and leaves the site working:

1. Shared site shell, stylesheet, fonts and theme script; `/changelog`
   (from `changelog.All()`, with RSS) and the legal pages on templ.
2. Docs and blog: content index, markdown pipeline, pages, search, minimap,
   RSS, sitemap, committed OG cards.
3. Homepage, with the review-demo island and the live demo replacing the
   tour.
4. Remove the React app, its build steps (Dockerfile, mage, CI) and the
   hx-boost opt-outs that existed only because the site was a separate SPA.
5. A design-kit export: static previews of the real templ components plus
   the compiled stylesheets, for syncing to the design project in
   place of the old React kit.

## What shipped

1. R1386-R1393: the site shell (`SiteLayout`, nav, footer, `site.css`,
   self-hosted Inter Tight, `theme.js`, `site.js`), `/changelog` with its
   RSS feed, and the legal pages on templ.
2. R1394-R1404: the content index in `marketing/content.go`, the site
   markdown renderer, docs and blog pages, search and minimap islands, RSS,
   sitemap and committed OG cards.
3. R1405-R1421: the homepage with the review-demo island; the scripted tour
   gave way to the live demo, autoplayed on the homepage (R1417-R1420).
4. R1422-R1427: the React app, its bun build, the Dockerfile stage, the
   mage and CI steps and the Google Fonts CSP hosts are gone; `marketing/`
   holds content and `public/` only, and the OG card generator moved to
   `ui/scripts/og` (`cd ui && bun run og`).
5. R1414-R1416: `mage design kit` exports the templ components to
   `ui/designkit` and `ui/.design-sync`, replacing the React kit.
