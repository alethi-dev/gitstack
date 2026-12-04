# Public site: one look with the app

Status: approved design, being built (2026-10-04).
Mocks: the "GitStack site unification mocks" design canvas.
Boards used: "A · One
bar everywhere", "Docs menu open", "Docs B · repo-page panels", "Search open",
"Blog index · Docs B layout", "Blog post · Contents", "Blog post · Map",
"Changelog · Docs B layout", "Homepage".

## Problem

The public site (home, docs, blog, changelog, legal) drifted from the app:

- Its own palette: navy `#0c1118`, `#3b82f6` blue and white-alpha inks
  (`--mk-*` in `ui/styles/site.css`). The app is neutral `#0e1116` /
  `#161a21` with `#5aa0ff` and the console ink ramp.
- The bar's content is capped at 1280px and centered while the docs rails run
  full bleed, so the logo does not line up with anything.
- The homepage puts Docs / Blog / Changelog on the right, every other page puts
  them after the logo, so the bar reshuffles between pages. Search and Focus
  move between docs, blog and changelog; a hidden Focus button leaves a gap.
- `GITSTACK` in tracked caps, a blue rule under the bar, a filled Sign in. The
  app uses `gitstack`, a neutral hairline and a bordered secondary Sign in.
- Docs, blog and changelog each have their own width and page-head style.

## Decisions

1. **Palette.** Site pages use the console tokens (`--color-console-*`,
   `ui/styles/theme.css`, light values in `base.css`). The `--mk-*` variables
   stay as aliases of console tokens so existing rules keep working, in both
   themes. Inter Tight stays only for homepage display headlines; every other
   title is IBM Plex Sans semibold, as in the app.
2. **One bar on every site page**, the console bar's shape (48px, full bleed,
   16px gutter, `bg-console-bg-1`, `border-console-line-strong` bottom, no
   blue rule):
   - Left: StackLogo, `gitstack` (14px semibold), outlined BETA badge, a
     divider, then section links in a fixed order: **Docs**, **Blog**,
     **Pricing**. The active section is drawn like the app's namespace chip
     (`bg-2` + border). Changelog is not a bar link.
   - **Docs** is a split control like the app's namespace switcher: the name
     links to `/docs`, a separate chevron button opens a menu (a native
     `<details>` disclosure, closed on outside click and Escape). The menu:
     GUIDES (Getting started), REFERENCE (a few key pages + "All docs"), a
     divider, then **Changelog** with the latest gs version beside it.
   - Center: the search trigger styled like the console's global search
     (480px max, 34px, rounded 9px, `bg-0`, "Search docs, blog, and
     changelog", `⌘K` kbd that never stretches). Present on every site page,
     the homepage included.
   - Right: Focus (reader pages only, a bordered secondary button, like the
     review page's), the theme toggle, then **Sign in** as a bordered
     secondary button (or **Console** for a signed-in viewer). No filled
     button in the bar.
   - Phones (< 820px): sections collapse into the menu button; the search
     becomes an icon button.
   - The changelog page highlights **Docs**: the changelog lives under Docs.
3. **Reader pages use the repo-page layout** ("Docs B"): a wide container
   (max 1600px, 32px gutters), a crumb header (`docs / guides / Getting
   started`, 22px, ink-50 parents, ink-95 semibold leaf) with page actions on
   the right, then a 3-column grid `232px | 1fr | 232px`, 20px gap, made of
   app panels (border `line-strong`, radius 6px, `bg-1` header row 40px with a
   14px semibold title and a mono count on the right).
   - **Docs:** left "Docs" card (count of pages; mono caps sub-headings
     GUIDES / REFERENCE / UPDATES; rows 13px, current row `blue-bg` + blue
     text; UPDATES holds Changelog). Center: the article in a card whose
     header is a file icon + the source file name in mono, the section chip
     and date on the right; body on `bg-0`, padded 32px 48px. Right: "On
     this page" card (numbered rows, current row ink-95) and a "Next" card.
     Prev / next under the article. Crumb actions: "Copy as markdown".
   - **Blog post:** left "Posts" card (grouped by year, current post
     highlighted, "All posts" link at the foot). Center: the post in a card
     headed by its file name with tag chips. Right: one card whose header has
     **Contents | Map** tabs; the minimap draws inside that card. Newer /
     Older cards under the post. Crumb: `blog / <title>`, RSS on the right.
   - **Blog index:** left "Tags" card (All posts + each tag with a count,
     filters the list), center "Posts" card listing posts
     (date column, title, description, tag chips), right "About" card (the
     blog's one-line description). Crumb `blog`, RSS on the right.
   - **Changelog:** crumb `docs / changelog`, the All / Web app / gs CLI
     filter and RSS on the right. Left: the Docs card with Changelog
     selected. Center: one card per day (mono date, release chip, count),
     entries inside. Right: "On this page" card listing days with their
     release or a Web chip.
   - Focus mode keeps working on docs and blog posts: it folds the side
     columns away.
4. **Search** opens in place over the bar trigger like the console search
   (no centered modal, no dimmed page): a 34px input with the blue focus
   ring and `esc`, then a 12px-radius `bg-2` panel: filter chips All / Docs /
   Blog / Changelog, results grouped DOCS / BLOG / CHANGELOG (docs rows show
   `Page › Section` with the matched words in blue and a one-line snippet),
   and the console's key hints row (`↑↓ move`, `↵ open`, `⌘↵ new tab`,
   `tab next`, `⇧tab type`).
5. **Homepage:** same copy and sections, on the console palette and the
   shared bar. Figures, the stack index, pricing cards and the footer are
   drawn as app panels (square chips `rounded-[3px]`, bordered secondary
   buttons, one filled primary per section). Footer on `bg-1`.

House rules: no em dashes in any user-facing copy, pills are
`rounded-[3px]` never `rounded-full`, no eyebrow labels above headings, no
inline scripts in fragments (CSP).

## Build

Three stacks, built in parallel from main, each landing on its own:

| Stack | Owns |
| --- | --- |
| `site-chrome` | palette tokens, the bar (`SiteNav`, reader tools, search trigger), footer, homepage, legal pages, `site.css`, `site-home.css`, `site.js`, `home.js`, kit cards for those |
| `site-reader` | docs, blog index, blog post, changelog page layouts, the minimap, `site-docs.css` (except the search rules), `site-docs.js`, `changelog.js`, their handlers and kit cards |
| `site-search` | the `site-search` island and its `.ss-*` rules |
