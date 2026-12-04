// Shared Open Graph card design (1200x630) for generate.mjs. One message per card: the wordmark, one big line of type,
// and the landed stack from the homepage hero. Nothing smaller than the
// wordmark, so cards stay legible at feed size.
//
// satori lays the card out and turns text into paths; resvg rasterizes it.
// The fonts are committed TTFs in ui/ogcard/fonts (satori cannot read the
// site's woff2 files), so generating cards never touches the network. The
// server draws the repo and profile cards with the same fonts and layout in
// Go (ui/ogcard): keep the two in step when this design changes.

import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __filename = fileURLToPath(import.meta.url)
const FONT_DIR = path.join(path.dirname(__filename), '..', '..', 'ogcard', 'fonts')

// generate.mjs compares against this so a design change regenerates every card.
export const TEMPLATE_MTIME = fs.statSync(__filename).mtimeMs

// Live site palette: the dark --mk-* tokens in ui/styles/site.css and the
// homepage's hero rules in ui/styles/site-home.css. Keep in sync when those change.
const C = {
  paper: '#0c1118',
  ink95: 'rgba(255,255,255,0.95)',
  ink70: 'rgba(255,255,255,0.70)',
  ink38: 'rgba(255,255,255,0.38)',
  keyBlue: '#5aa0ff',
  green: '#6ad28d',
}

// --- Fonts ------------------------------------------------------------------

// Sources, if they ever need refreshing:
//   inter-tight-700.ttf    https://cdn.jsdelivr.net/fontsource/fonts/inter-tight@5.3.0/latin-700-normal.ttf
//   ibm-plex-mono-600.ttf  https://github.com/IBM/plex/raw/v6.4.0/IBM-Plex-Mono/fonts/complete/ttf/IBMPlexMono-SemiBold.ttf
const FONTS = [
  { name: 'Inter Tight', weight: 700, file: 'inter-tight-700.ttf' },
  { name: 'IBM Plex Mono', weight: 600, file: 'ibm-plex-mono-600.ttf' },
]

function loadFonts() {
  return FONTS.map((f) => ({
    name: f.name,
    weight: f.weight,
    style: 'normal',
    data: fs.readFileSync(path.join(FONT_DIR, f.file)),
  }))
}

// createRenderer loads satori, resvg and the fonts once and returns a
// function that turns a card tree into PNG bytes. Imports are lazy so a
// broken native resvg install only hurts when there is work to do.
export async function createRenderer() {
  const { default: satori } = await import('satori')
  const { Resvg } = await import('@resvg/resvg-js')
  const fonts = loadFonts()
  return async (tree) => {
    const svg = await satori(tree, { width: 1200, height: 630, fonts })
    return new Resvg(svg, { fitTo: { mode: 'width', value: 1200 } }).render().asPng()
  }
}

// --- Building blocks (satori takes plain JSX-shaped objects) ---------------

const h = (type, style = {}, ...children) => {
  const kids = children.flat().filter((c) => c !== null && c !== undefined && c !== false)
  return {
    type,
    props: { style: { display: 'flex', ...style }, children: kids.length === 1 ? kids[0] : kids },
  }
}
const img = (src, style) => ({ type: 'img', props: { src, style, width: style.width, height: style.height } })
const svgURI = (s) => `data:image/svg+xml;base64,${Buffer.from(s).toString('base64')}`

// The top-face gradient shared by the logo and the stack figure.
const TOP_GRADIENT =
  '<linearGradient id="t" x1="0" y1="0" x2="0.6" y2="1"><stop offset="0" stop-color="#7dd3fc"/><stop offset="1" stop-color="#3b82f6"/></linearGradient>'

// The page's faint 60px grid with a soft blue glow behind the stack.
function background() {
  const W = 1200
  const H = 630
  let lines = ''
  for (let x = 60; x < W; x += 60) lines += `<path d="M${x} 0V${H}"/>`
  for (let y = 60; y < H; y += 60) lines += `<path d="M0 ${y}H${W}"/>`
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${W}" height="${H}" viewBox="0 0 ${W} ${H}">
<defs><radialGradient id="g" cx="0.78" cy="0.72" r="0.55"><stop offset="0" stop-color="#3b82f6" stop-opacity="0.10"/><stop offset="1" stop-color="#3b82f6" stop-opacity="0"/></radialGradient></defs>
<rect width="${W}" height="${H}" fill="${C.paper}"/>
<g stroke="#ffffff" stroke-opacity="0.035" stroke-width="1">${lines}</g>
<rect width="${W}" height="${H}" fill="url(#g)"/>
</svg>`
  return img(svgURI(svg), { position: 'absolute', top: 0, left: 0, width: W, height: H })
}

// The hero's stack figure in its final frame (heroStack in
// ui/views/site_home.templ): approved plates standing flush on main, a
// wider, thinner platform in the logo's proportions, edged green. Geometry
// matches its desktop figure (heroDesktop in ui/views/site_home.go).
const FIG = { CX: 180, W: 130, T: 16, S: 32, MAIN_Y: 372 }
const MAIN_W = Math.round((FIG.W * 23) / 17)
const MAIN_T = FIG.T * 0.6

// Faces of a plate of half-width w and thickness t whose top face is
// centered at (CX, cy).
function faces(cy, w, t) {
  const { CX } = FIG
  const y = cy - w / 2
  return {
    top: `M${CX} ${y} L${CX + w} ${y + w / 2} L${CX} ${y + w} L${CX - w} ${y + w / 2} Z`,
    left: `M${CX - w} ${y + w / 2} L${CX} ${y + w} L${CX} ${y + w + t} L${CX - w} ${y + w / 2 + t} Z`,
    right: `M${CX} ${y + w} L${CX + w} ${y + w / 2} L${CX + w} ${y + w / 2 + t} L${CX} ${y + w + t} Z`,
  }
}

function stackFigure({ x, y, scale, plates }) {
  const b = faces(FIG.MAIN_Y, MAIN_W, MAIN_T)
  let body = `<path d="${b.left}" fill="#0b1017" stroke="rgba(255,255,255,0.14)"/>
<path d="${b.right}" fill="#0e141c" stroke="rgba(255,255,255,0.14)"/>
<path d="${b.top}" fill="#121922" stroke="rgba(255,255,255,0.2)" stroke-width="1.25"/>
<path d="${b.top}" fill="rgba(106,210,141,0.08)" stroke="${C.green}" stroke-width="1.5" stroke-opacity="0.55"/>`
  for (let k = 1; k <= plates; k++) {
    const p = faces(FIG.MAIN_Y - FIG.T - FIG.S * (k - 1), FIG.W, FIG.T)
    body += `<path d="${p.left}" fill="#1e3a8a"/><path d="${p.right}" fill="#1e40af"/><path d="${p.top}" fill="url(#t)"/>`
  }
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="360" height="480" viewBox="0 0 360 480"><defs>${TOP_GRADIENT}</defs>${body}</svg>`
  return img(svgURI(svg), { position: 'absolute', left: x, top: y, width: 360 * scale, height: 480 * scale })
}

// components/StackLogo.tsx: three plates standing on the green landed base,
// in a 64x64 box.
const LOGO = svgURI(
  `<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64" viewBox="0 0 64 64"><defs>${TOP_GRADIENT}</defs>` +
    '<g fill="#34c56f" stroke="#34c56f" stroke-width="2" stroke-linejoin="round">' +
    '<path d="M9 44 L32 55.5 L32 58.5 L9 47 Z" fill-opacity="0.16"/>' +
    '<path d="M32 55.5 L55 44 L55 47 L32 58.5 Z" fill-opacity="0.24"/>' +
    '<path d="M32 32.5 L55 44 L32 55.5 L9 44 Z" fill-opacity="0.10"/></g>' +
    [39, 28, 17]
      .map(
        (cy) =>
          `<path d="M15 ${cy} L32 ${cy + 8.5} L32 ${cy + 13.5} L15 ${cy + 5} Z" fill="#1e3a8a"/>` +
          `<path d="M32 ${cy + 8.5} L49 ${cy} L49 ${cy + 5} L32 ${cy + 13.5} Z" fill="#1e40af"/>` +
          `<path d="M32 ${cy - 8.5} L49 ${cy} L32 ${cy + 8.5} L15 ${cy} Z" fill="url(#t)"/>`,
      )
      .join('') +
    '</svg>',
)

// GITSTACK wordmark with the logo, optionally followed by "/ DOCS" etc.
function wordmark(section) {
  const size = 28
  return h(
    'div',
    {
      position: 'absolute',
      left: 72,
      top: 64,
      alignItems: 'center',
      fontFamily: 'IBM Plex Mono',
      fontWeight: 600,
      fontSize: size,
      letterSpacing: '0.2em',
    },
    img(LOGO, { width: size * 1.7, height: size * 1.7, marginRight: size * 0.55 }),
    h('div', { color: C.ink95 }, 'GITSTACK'),
    section ? h('div', { color: C.ink38, marginLeft: size * 0.6, marginRight: size * 0.6 }, '/') : null,
    section ? h('div', { color: C.ink70 }, section) : null,
  )
}

const card = (...children) =>
  h('div', { width: 1200, height: 630, position: 'relative', background: C.paper }, background(), ...children)

// --- Cards --------------------------------------------------------------------

// og-default.png: the homepage headline (homeHeadline in
// ui/views/site_home.templ) with its key-word colors, and the four-plate
// landed stack.
export function homeCard() {
  const size = 116
  const line = {
    fontFamily: 'Inter Tight',
    fontWeight: 700,
    fontSize: size,
    letterSpacing: '-0.045em',
    lineHeight: 0.96,
    color: C.ink95,
  }
  const gap = size * 0.2
  return card(
    wordmark(),
    h(
      'div',
      { position: 'absolute', left: 66, top: 178, flexDirection: 'column' },
      h('div', line, h('div', {}, 'Source control')),
      h('div', line, h('div', {}, 'built for'), h('div', { color: C.keyBlue, marginLeft: gap }, 'agents.')),
    ),
    stackFigure({ x: 818, y: 118, scale: 1.0, plates: 4 }),
  )
}

// Docs and blog cards: section wordmark, the page title top-left, and a
// three-plate stack bottom-right. The title column stops short of the
// stack so three-line titles still clear it.
export function articleCard({ section, title }) {
  return card(
    wordmark(section),
    h(
      'div',
      { position: 'absolute', left: 68, top: 158, width: 740 },
      h(
        'div',
        {
          fontFamily: 'Inter Tight',
          fontWeight: 700,
          fontSize: title.length > 30 ? 84 : 104,
          letterSpacing: '-0.045em',
          lineHeight: 0.98,
          color: C.ink95,
        },
        title,
      ),
    ),
    stackFigure({ x: 768, y: 70, scale: 1.1, plates: 3 }),
  )
}
