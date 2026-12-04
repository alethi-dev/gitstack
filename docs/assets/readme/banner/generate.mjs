#!/usr/bin/env node
// Draws the README banner, docs/assets/readme/banner.svg: the homepage hero
// at 1280x440. The wordmark, headline and subtitle are the Open Graph
// card's (ui/scripts/og/template.mjs); the figure is the homepage's stack
// (heroStack in ui/views/site_home.templ) with its animation.
//
//   cd ui && bun install --frozen-lockfile   # once, for satori
//   node docs/assets/readme/banner/generate.mjs
//
// satori turns the wordmark, headline and subtitle into paths. The figure
// is plain SVG with the site's classes, and its labels are <text> in the
// site's IBM Plex fonts, embedded as data: URLs from ui/static/fonts.
//
// The animation copies the hero's (site-home.css, "Hero stack figure"),
// values and all, and plays once like the site's:
//
//   0ms                 the headline fades up, the subtitle 100ms later
//   700ms               the figure fades in: four dashed "open" plates
//                       spread out over main
//   1900/2700/3500/4300 R1..R4 fill brand blue and read LGTM
//   5300ms              the plates settle onto main, 90ms apart, R1 first
//   6400ms              main edges green: "landed in order"
//
// The base styles are the final frame and keyframes supply the start
// states with fill-mode both, so a viewer who asks for reduced motion sees
// the landed stack. Keep this in step when the hero's figure or motion
// changes.

import fs from 'node:fs'
import { createRequire } from 'node:module'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const HERE = path.dirname(fileURLToPath(import.meta.url))
const ROOT = path.resolve(HERE, '..', '..', '..', '..')
const OUT = path.resolve(HERE, '..', 'banner.svg')
const OG_FONTS = path.join(ROOT, 'ui', 'ogcard', 'fonts')
const SITE_FONTS = path.join(ROOT, 'ui', 'static', 'fonts')

// satori comes from ui/node_modules. require.resolve finds its CommonJS
// build, whose import wraps the exports in a default.
const uiRequire = createRequire(path.join(ROOT, 'ui', 'package.json'))
const load = async (name) => {
  const m = await import(pathToFileURL(uiRequire.resolve(name)).href)
  const d = m.default ?? m
  return d.default ?? d
}

const W = 1280
const H = 440

// The live site's dark palette: template.mjs for the card, and the hero
// figure's --hk-* tokens in ui/styles/site-home.css.
const C = {
  paper: '#0c1118',
  ink95: 'rgba(255,255,255,0.95)',
  sub: 'rgba(255,255,255,0.555)',
  keyBlue: '#5aa0ff',
}

// --- Words, through satori ----------------------------------------------------

const h = (type, style = {}, ...children) => {
  const kids = children.flat().filter((c) => c !== null && c !== undefined && c !== false)
  return {
    type,
    props: { style: { display: 'flex', ...style }, children: kids.length === 1 ? kids[0] : kids },
  }
}

// The wordmark: a 24px mono label after the logo, from template.mjs's
// wordmark() at this size.
const WORD = { size: 24, left: 66, top: 58 }
WORD.box = WORD.size * 1.7
WORD.textX = WORD.left + WORD.box + WORD.size * 0.55

const mono = { fontFamily: 'IBM Plex Mono', fontWeight: 600 }

// Each block is its own satori render on the full card, so the headline and
// subtitle can fade in on their own.
const canvas = (child) => h('div', { width: W, height: H, position: 'relative' }, child)

const wordmarkTree = () =>
  canvas(
    h(
      'div',
      { position: 'absolute', left: WORD.textX, top: WORD.top, height: WORD.box, alignItems: 'center' },
      h('div', { ...mono, fontSize: WORD.size, letterSpacing: '0.2em', color: C.ink95 }, 'GITSTACK'),
    ),
  )

function headlineTree() {
  const size = 76
  const line = {
    fontFamily: 'Inter Tight',
    fontWeight: 700,
    fontSize: size,
    letterSpacing: '-0.045em',
    lineHeight: 0.973,
    color: C.ink95,
  }
  return canvas(
    h(
      'div',
      { position: 'absolute', left: 60, top: 140, flexDirection: 'column' },
      h('div', line, h('div', {}, 'Source control')),
      h('div', line, h('div', {}, 'built for'), h('div', { color: C.keyBlue, marginLeft: size * 0.2 }, 'agents.')),
    ),
  )
}

const subtitleTree = () =>
  canvas(
    h(
      'div',
      { position: 'absolute', left: 64, top: 316, ...mono, fontSize: 19, color: C.sub },
      'Land code as fast as your agents write it.',
    ),
  )

async function words() {
  const satori = await load('satori')
  const fonts = [
    { name: 'Inter Tight', weight: 700, style: 'normal', data: fs.readFileSync(path.join(OG_FONTS, 'inter-tight-700.ttf')) },
    { name: 'IBM Plex Mono', weight: 600, style: 'normal', data: fs.readFileSync(path.join(OG_FONTS, 'ibm-plex-mono-600.ttf')) },
  ]
  // Keep what is inside each <svg> element, with satori's mask ids made
  // unique per render.
  const render = async (name, tree) =>
    (await satori(tree, { width: W, height: H, fonts }))
      .replace(/^<svg[^>]*>/, '')
      .replace(/<\/svg>\s*$/, '')
      .replaceAll('satori_', `satori_${name}_`)
  return {
    wordmark: await render('wm', wordmarkTree()),
    headline: await render('hl', headlineTree()),
    subtitle: await render('st', subtitleTree()),
  }
}

// --- Card -------------------------------------------------------------------

// The plates' top-face gradient, shared by the logo and the figure.
const TOP_GRADIENT =
  '<linearGradient id="hk-top" x1="0" y1="0" x2="0.6" y2="1"><stop offset="0%" stop-color="#7dd3fc"/><stop offset="100%" stop-color="#3b82f6"/></linearGradient>'

// background is the paper, the faint 60px grid and the soft blue glow
// behind the figure.
function background() {
  let lines = ''
  for (let x = 60; x < W; x += 60) lines += `M${x} 0V${H}`
  for (let y = 60; y < H; y += 60) lines += `M0 ${y}H${W}`
  return `<rect width="${W}" height="${H}" fill="${C.paper}"/>
<path d="${lines}" stroke="#ffffff" stroke-opacity="0.035" stroke-width="1" fill="none"/>
<rect width="${W}" height="${H}" fill="url(#gs-glow)"/>`
}

// logo is components/StackLogo.tsx in its 64x64 box, scaled to the
// wordmark's box.
function logo() {
  const s = WORD.box / 64
  const plates = [39, 28, 17]
    .map(
      (cy) =>
        `<path d="M15 ${cy} L32 ${cy + 8.5} L32 ${cy + 13.5} L15 ${cy + 5} Z" fill="#1e3a8a"/>` +
        `<path d="M32 ${cy + 8.5} L49 ${cy} L49 ${cy + 5} L32 ${cy + 13.5} Z" fill="#1e40af"/>` +
        `<path d="M32 ${cy - 8.5} L49 ${cy} L32 ${cy + 8.5} L15 ${cy} Z" fill="url(#hk-top)"/>`,
    )
    .join('')
  return `<g transform="translate(${WORD.left} ${WORD.top}) scale(${s})">
<g fill="#34c56f" stroke="#34c56f" stroke-width="2" stroke-linejoin="round">
<path d="M9 44 L32 55.5 L32 58.5 L9 47 Z" fill-opacity="0.16"/>
<path d="M32 55.5 L55 44 L55 47 L32 58.5 Z" fill-opacity="0.24"/>
<path d="M32 32.5 L55 44 L32 55.5 L9 44 Z" fill-opacity="0.10"/></g>${plates}</g>`
}

// --- The hero's figure ------------------------------------------------------

// heroDesktop in ui/views/site_home.go: the 580x480 figure, drawn here at
// FIG_SCALE with its top-left corner at (FIG_X, FIG_Y). That keeps main's
// left corner clear of the subtitle and R4's spread-out plate inside the
// card.
const G = { cx: 182, w: 130, t: 16, s: 32, mainY: 372, lead: 12, idGap: 24, stateGap: 38 }
const FIG_SCALE = 0.9
const FIG_X = 752
const FIG_Y = 4

// The homepage's four reviews (homeReviews in ui/server/site_home.go), by
// subject, R1 first.
const REVIEWS = [
  ['R1', 'subscription model'],
  ['R2', 'persistence layer'],
  ['R3', 'POST /api/billing'],
  ['R4', 'webhook handler'],
]

const num = (v) => String(Math.round(v * 100) / 100)
const mainW = Math.round((G.w * 23) / 17)
const mainT = G.t * 0.6

function faces(cx, cy, w, t) {
  const y = cy - w / 2
  const p = (...pts) => {
    let d = ''
    for (let i = 0; i < pts.length; i += 2) d += `${i === 0 ? 'M' : ' L'}${num(pts[i])} ${num(pts[i + 1])}`
    return `${d} Z`
  }
  return {
    top: p(cx, y, cx + w, y + w / 2, cx, y + w, cx - w, y + w / 2),
    left: p(cx - w, y + w / 2, cx, y + w, cx, y + w + t, cx - w, y + w / 2 + t),
    right: p(cx, y + w, cx + w, y + w / 2, cx + w, y + w / 2 + t, cx, y + w + t),
  }
}

const plateY = (k) => G.mainY - G.t - G.s * (k - 1)
const labelY = (cy, t) => cy + t / 2 + 4
const mainLabelY = () => labelY(plateY(1), G.t) + G.s
const mainEdgeX = (y) => G.cx + mainW - 2 * (y - G.mainY - mainT)
const plateLeadX = (y) => Math.max(G.cx + G.w, G.cx + mainW - 2 * (G.mainY - y))
const idX = G.cx + mainW + 12 + G.lead
const stateX = idX + G.idGap
const titleX = stateX + G.stateGap
const leader = (x, y) =>
  `<line class="hk-lead" x1="${num(x + 6)}" y1="${num(y - 4)}" x2="${num(G.cx + mainW + 6 + G.lead)}" y2="${num(y - 4)}"/>`

// lgtmAt is when review k gets its LGTM, in ms (heroLGTMAt).
const lgtmAt = (k) => 1900 + (k - 1) * 800

function figure() {
  const b = faces(G.cx, G.mainY, mainW, mainT)
  const by = mainLabelY()
  let body = `<g>
<path class="hk-base-side" d="${b.left}"/>
<path class="hk-base-side hk-r" d="${b.right}"/>
<path class="hk-base-top" d="${b.top}"/>
<path class="hk-glow" d="${b.top}"/>
${leader(mainEdgeX(by - 4), by)}
<text class="hk-id hk-main" x="${num(idX)}" y="${num(by)}">main</text>
<text class="hk-state hk-was-base" x="${num(idX + 40)}" y="${num(by)}">base</text>
<text class="hk-title hk-landed" x="${num(idX + 40)}" y="${num(by)}">landed in order</text>
</g>`
  REVIEWS.forEach(([id, title], i) => {
    const k = i + 1
    const p = faces(G.cx, plateY(k), G.w, G.t)
    const ly = labelY(plateY(k), G.t)
    body += `
<g class="hk-plate hk-plate-${k}">
<path class="hk-side" d="${p.left}"/>
<path class="hk-side hk-r" d="${p.right}"/>
<path class="hk-top" d="${p.top}"/>
<g class="hk-ok"><path d="${p.left}" fill="#1e3a8a"/><path d="${p.right}" fill="#1e40af"/><path d="${p.top}" fill="url(#hk-top)"/></g>
${leader(plateLeadX(ly - 4), ly)}
<text class="hk-id" x="${num(idX)}" y="${num(ly)}">${id}</text>
<text class="hk-state hk-open" x="${num(stateX)}" y="${num(ly)}">open</text>
<text class="hk-state hk-lgtm" x="${num(stateX)}" y="${num(ly)}">LGTM</text>
<text class="hk-title" x="${num(titleX)}" y="${num(ly)}">${title}</text>
</g>`
  })
  // The outer group places the figure; the inner one carries the hero's
  // fade-up, which a transform attribute on the same element would lose.
  return `<g transform="translate(${FIG_X} ${FIG_Y}) scale(${FIG_SCALE})"><g class="hk-fig">${body}</g></g>`
}

// fontFace embeds one of the site's woff2 files.
function fontFace(family, weight, file) {
  const data = fs.readFileSync(path.join(SITE_FONTS, file)).toString('base64')
  return `@font-face{font-family:"${family}";font-weight:${weight};src:url(data:font/woff2;base64,${data}) format("woff2")}`
}

// style is site-home.css's hero rules with the dark theme's tokens filled
// in. The motion block's var(--k) and var(--g) are expanded per plate.
function style() {
  const perPlate = REVIEWS.map((_, i) => {
    const k = i + 1
    const g = lgtmAt(k)
    return `@keyframes hkSettle${k}{from{transform:translateY(${k * -30}px)}}
.hk-plate-${k}{animation:hkSettle${k} 900ms cubic-bezier(0.5,0,0.2,1) ${5300 + k * 90}ms both}
.hk-plate-${k} .hk-ok{animation:hkIn 520ms ease ${g}ms both}
.hk-plate-${k}>.hk-side,.hk-plate-${k}>.hk-top{animation:hkOut 1ms linear ${g + 520}ms both}
.hk-plate-${k} .hk-open{animation:hkOut 200ms ease ${g}ms both}
.hk-plate-${k} .hk-lgtm{animation:hkIn 300ms ease ${g + 160}ms both}`
  }).join('\n')
  return `<style>
${fontFace('IBM Plex Mono', 400, 'IBMPlexMono-Regular.woff2')}
${fontFace('IBM Plex Mono', 500, 'IBMPlexMono-Medium.woff2')}
${fontFace('IBM Plex Mono', 600, 'IBMPlexMono-SemiBold.woff2')}
${fontFace('IBM Plex Sans', 400, 'IBMPlexSans-Regular.woff2')}
.hk-base-side{fill:#0b1017;stroke:rgba(255,255,255,0.14);stroke-width:1}
.hk-base-side.hk-r{fill:#0e141c}
.hk-base-top{fill:#121922;stroke:rgba(255,255,255,0.2);stroke-width:1.25}
.hk-glow{fill:rgba(106,210,141,0.08);stroke:#6ad28d;stroke-width:1.5;opacity:0.55}
.hk-side{fill:#0b1017;stroke:#3a4050;stroke-width:1}
.hk-side.hk-r{fill:#0e141c}
.hk-top{fill:#0f151d;stroke:#5a606e;stroke-width:1.25;stroke-dasharray:5 4}
.hk-lead{stroke:rgba(255,255,255,0.2);stroke-width:1}
text{font-family:"IBM Plex Mono",monospace}
.hk-id{font-size:12px;font-weight:600;fill:#9ba1ac}
.hk-main{font-weight:500;fill:#c8ccd2}
.hk-state{font-size:10.5px;font-weight:400;fill:#7a8090}
.hk-lgtm{font-weight:600;fill:#6ad28d}
.hk-title{font-family:"IBM Plex Sans",sans-serif;font-size:13px;font-weight:400;fill:#c8ccd2}
.hk-landed{fill:#6ad28d}
.hk-open,.hk-was-base{opacity:0}
.hk-plate>.hk-side,.hk-plate>.hk-top{opacity:0}
@media (prefers-reduced-motion:no-preference){
.hs-in-0{animation:hsIn 700ms cubic-bezier(0.25,0.6,0.3,1) 0ms both}
.hs-in-1{animation:hsIn 700ms cubic-bezier(0.25,0.6,0.3,1) 100ms both}
.hk-fig{animation:hkUp 700ms cubic-bezier(0.25,0.6,0.3,1) 700ms both}
${perPlate}
.hk-was-base{animation:hkOut 200ms ease 6400ms both}
.hk-landed{animation:hkIn 400ms ease 6550ms both}
.hk-glow{animation:hkGlow 1200ms ease 6400ms both}
}
@keyframes hsIn{from{opacity:0;transform:translateY(6px)}}
@keyframes hkUp{from{opacity:0;transform:translateY(8px)}}
@keyframes hkIn{from{opacity:0}}
@keyframes hkOut{from{opacity:1}to{opacity:0}}
@keyframes hkGlow{0%{opacity:0}35%{opacity:1}}
</style>`
}

async function main() {
  const w = await words()
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${W}" height="${H}" viewBox="0 0 ${W} ${H}" role="img" aria-label="GitStack: source control built for agents.">
<title>GitStack: source control built for agents.</title>
<defs>${TOP_GRADIENT}
<radialGradient id="gs-glow" cx="0.78" cy="0.72" r="0.55"><stop offset="0" stop-color="#3b82f6" stop-opacity="0.10"/><stop offset="1" stop-color="#3b82f6" stop-opacity="0"/></radialGradient>
<clipPath id="gs-card"><rect width="${W}" height="${H}" rx="20"/></clipPath></defs>
${style()}
<g clip-path="url(#gs-card)">
${background()}
${logo()}
<g>${w.wordmark}</g>
<g class="hs-in-0">${w.headline}</g>
<g class="hs-in-1">${w.subtitle}</g>
${figure()}
</g>
</svg>
`
  fs.writeFileSync(OUT, svg)
  console.log(`[banner] wrote ${path.relative(ROOT, OUT)} (${svg.length} bytes)`)
}

main().catch((err) => {
  console.error(`[banner] ${err?.stack ?? err}`)
  process.exit(1)
})
