# design-sync notes: GitStack design kit

The kit synced to a claude.ai/design project. It replaced the React marketing
kit that lived in `marketing/.design-sync` until the React site was removed.

## How it is built

`mage design kit` (or `mage design kit <dir>`) writes the bundle to
`dev/design-kit/` (gitignored):

- `previews/*.html`: one standalone page per card and theme
  (`console-review-bar-dark.html`, `-light.html`); Foundations cards show both
  themes side by side in one page. Line 1 of every preview is the
  `<!-- @dsCard group="..." -->` marker the pane indexes; line 2 says what the
  card is and which templ component it comes from.
- `css/app.css`, `review.css`, `site.css`: the stylesheets exactly as the
  server serves them (app.css includes the syntax-highlighting rules), with
  font URLs made relative; `css/gitstack.css` is all three concatenated (the
  converter's cssEntry). `css/kit.css` frames the cards only.
- `fonts/*.woff2`: the self-hosted IBM Plex Sans/Mono and Inter Tight.
- `conventions.md`: copied from this directory; the README header.
- `cards.json`: every preview with its group, name, theme and frame size.

The generator is `ui/designkit` (card list in `cards.go`).
`TestDesignKit` boots the UI server in process with the demo repo seeded
(`internal/server/demoseed`), the real changelog, a fixture GitHub projection
(one issue, passing checks) and the demo owner signed in, fetches each
card's page in both themes, cuts out the card's element by CSS selector, and
strips scripts. Small components without a page (logo, pills, buttons,
empty state, homepage nav, footer) render directly. Foundations cards read
the token sources in `ui/styles` and count utilities in the templ sources.
Plain `go test ./ui/designkit/` renders and checks every card without
writing; CI catches a component change that breaks a card.

## Uploading (/design-sync, tokens-only)

Claude Design's agent builds in React and imports components from
`_ds_bundle.js`. GitStack has no React components (templ + Solid islands), so
the sync runs the converter in its tokens-only mode: `_ds_bundle.js` is empty
(`window.GitStackUI`, entry `.design-sync/tokens-entry.mjs`), and what ships
is `styles.css` -> `_ds_bundle.css` (the kit's `css/gitstack.css`: app,
review and site sheets concatenated) + `fonts/`, the README with
`conventions.md` as its header (class recipes and tokens the agent writes
JSX with), and the kit's cards as `reference/*.html` (not part of the
converter's contract; added by `reference.sh`, uploaded via an extra
`reference/**` write glob).

Run from `ui/` (the config home):

1. `mage design kit ui/.design-sync/.cache/kit` (cfg.buildCmd). The kit must
   be inside `ui/`: the converter skips a cssEntry outside the package.
2. Stage the converter: the skill's step-7 `cp -r` into `.ds-sync/`, then
   `cd .ds-sync && npm i --cache "$TMPDIR/npm-cache" esbuild ts-morph @types/react react@18 react-dom@18`
   (the global ~/.npm cache is root-owned on Joel's Mac).
3. `node .ds-sync/resync.mjs --config .design-sync/config.json --node-modules .ds-sync/node_modules --entry .design-sync/tokens-entry.mjs --out ./ds-bundle [--remote .design-sync/.cache/remote-sync.json]`
4. `sh .design-sync/reference.sh` (after EVERY converter/driver run: they
   wipe `ds-bundle/`).
5. Upload per the skill's atomic path, with `reference/**` added to writes.

The concatenated sheet is safe: the three sheets define no custom property
twice (checked 2026-10-04), the site's globals are scoped to
`body.site-page`, and every console/site rule is descendant-scoped under
`.page-console`, `.page-review`, `.site-page` and `[data-theme=light]`, so
designs wrap a `div` instead of styling `<body>`.

## Known render warns (triaged)

- `[TOKENS_MISSING] --rv-shift-w, --rv-header-h, --k, --g, --x0, --y0, --gap`:
  set at runtime (review layout JS, inline styles on the homepage hero
  figure). Expected.
- `[FONT_MISSING] "Inter", "JetBrains Mono"`: fallback-only entries in
  `--mk-display`/`--mk-sans` (after Inter Tight / IBM Plex Sans) and
  `--mk-mono` (after IBM Plex Mono), and app.css's body stack after IBM
  Plex Sans. The primaries ship in `fonts/`, so nothing renders in a
  fallback.

## Re-sync risks

- The conventions header names classes and tokens by hand. Re-validate them
  against `ds-bundle/_ds_bundle.css` on every sync (escape Tailwind names:
  `.py-\[2px\]`); a renamed utility or token silently unstyles agent output.
- The compiled CSS holds only utilities the app uses today; an app refactor
  can drop a utility the header recommends.
- `reference/` cards are whatever the app renders at build time (demo seed,
  newest changelog entry); they change as the product does.
- Whether the claude.ai/design pane indexes `reference/*.html` @dsCard lines
  as cards is unverified; they are reference pages either way.

## Gotchas

- The stylesheets are embedded into the Go binary at compile time, so the
  CSS must be built before the test compiles. `mage design kit` runs
  `bun run build:css` first; a bare `go test -args -designkit.out=...` on an
  unbuilt checkout fails with "not the built stylesheet".
- `font-display: optional` (the console's Plex faces) is rewritten to `swap`
  in the bundle: a card rendered once for a screenshot would otherwise often
  fall back to system fonts.
- Previews are static. Solid islands (diff viewer, review threads, action
  panel, docs search, blog minimap) render nothing without JS, so their cards
  are left out; their server placeholders show where they sit in a card.
- The demo repo is in demo mode: its review bar shows disabled illustrative
  actions, and the top bar's "Take a tour" link is dropped from the cards.
- Widths matter. The review bar is a size container whose carets drop below
  1100px, so its card is 1180px wide. Check `cards.json` sizes when setting
  card viewports.
- Menu cards force `<details open>` or remove `hidden`; upward popovers get
  `PadTop` room in the frame.
- The changelog card shows the newest entry, so it changes as entries ship.

## Re-sync checklist

1. `mage design kit`.
2. Open a few previews from `dev/design-kit/previews/` in a browser (file://
   works) in both themes.
3. Run `/design-sync` (steps above).
