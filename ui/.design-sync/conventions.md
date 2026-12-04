# GitStack: how to build with this design system

GitStack's UI is server-rendered HTML, not a React library: there are no
components to import (`window.GitStackUI` is empty). What ships is the real
compiled stylesheet of the app and the public site (`styles.css` imports
`_ds_bundle.css` and `fonts/fonts.css`). Build with plain JSX elements and
the class names and tokens below; they resolve to the exact CSS the product
serves. A class not named here or present in `_ds_bundle.css` does not exist:
it is a Tailwind v4 build holding only utilities the app uses, so an invented
utility (`bg-sky-400`, `pt-[13px]`) renders unstyled. Style your own layout
glue with `style={{ ... }}` and the CSS variables.

## Wrap every screen

Pick the surface and theme on one wrapper. All rules are scoped under these
classes and `[data-theme]` works on any ancestor.

```jsx
<div data-theme="dark" className="page-console"
     style={{ minHeight: '100vh', background: 'var(--color-console-bg-0)',
              color: 'var(--color-console-ink-80)', fontFamily: 'var(--font-sans)', fontSize: 13 }}>
  ...
</div>
```

- `page-console`: the app (dashboard, repos, reviews, settings). Dense,
  IBM Plex Sans 13px, IBM Plex Mono (`font-console-mono`) for ids, counts,
  labels. Add `page-review` for review screens (`c__rv-*`, `rv-*` rules).
- `site-page`: docs, blog, changelog, homepage. Background
  `var(--mk-paper)`, headlines `var(--mk-display)` (Inter Tight), body
  `var(--mk-sans)`, mono `var(--mk-mono)`. Never mix `--mk-*` into console
  screens or console tokens into site screens.
- `data-theme="dark"` (default) or `"light"`; every token flips. Use
  variables, never hex.

## Console tokens and utilities

| Role | Variable | Utility |
|---|---|---|
| Surfaces, page to raised | `--color-console-bg-0` .. `-bg-3` | `bg-console-bg-0` .. `bg-console-bg-3` |
| Ink, headings to faint | `--color-console-ink-95`, `-80`, `-65`, `-50`, `-38` | `text-console-ink-95` .. `text-console-ink-38` |
| Lines | `--color-console-line`, `-line-strong` | `border-console-line`, `border-console-line-strong` |
| The one accent | `--color-console-blue`, `-blue-bg` | `text-console-blue`, `bg-console-blue-bg` |
| Success / approved | `--color-console-add`, `-add-bg` | `text-console-add`, `bg-console-add-bg` |
| Failing / danger | `--color-console-del`, `-del-bg` | `text-console-del`, `bg-console-del-bg` |
| Pending / open | `--color-console-amber` | `text-console-amber` |

Layout utilities that exist: `flex`, `grid`, `items-center`, `gap-1` .. `gap-6`,
`px-4`, `py-4`, `rounded`, `border`, `overflow-hidden`, `font-medium`,
`uppercase`, `whitespace-nowrap`, `min-w-0`.

## Console components (class recipes)

- Buttons: `gs-btn` + one of `gs-btn-primary` (the one main action),
  `gs-btn-land` (land, approve), `gs-btn-secondary` (everything else),
  `gs-btn-secondary-danger`, `gs-btn-danger` (final destructive confirm),
  `gs-btn-ghost`; add `gs-btn-sm` in dense rows.
- Status pill (square 2px corners, never fully rounded):
  `<span className="px-1.5 py-[2px] rounded-[2px] font-console-mono text-[9px] tracking-[0.14em] uppercase bg-console-add-bg text-console-add">passing</span>`;
  swap the pair for `bg-console-bg-2 text-console-ink-65` (open),
  `bg-console-blue-bg text-console-blue` (landed),
  `bg-console-del-bg text-console-del` (abandoned).
- Panel / list: `overflow-hidden rounded border border-console-line-strong bg-console-bg-1`,
  rows separated by `border-t border-console-line`.
- Empty state: `rounded border border-dashed border-console-line-strong bg-console-bg-1 px-4 py-4 text-console-ink-65 text-sm`.

## Site components

`site-prose` wraps all long-form content; inside it use `site-callout` +
`site-callout-tip` / `-warn` / `-error` (children `site-callout-head`,
`site-callout-icon`, `site-callout-title`, `site-callout-body`),
`site-code`, `site-table`. Buttons are the console's (`gs-btn` plus
`gs-btn-primary` or `gs-btn-secondary`, in `font-sans`; `siteButtonClass`).
The docs, blog and changelog pages are app panels in the reader frame
(`rd-*`, `site_reader.templ`); the top bar is `SiteNav`, the same on every
site page.

## Voice

Terse and technical, sentence case, numbers and ids in mono
("R12", "Patch 2 of 3", "+84 -12"). One blue accent, used sparingly; status
color only where it carries meaning. No em dashes in copy.

The `reference/` folder holds every real component rendered by the app
(both themes): open those pages to copy exact markup.
