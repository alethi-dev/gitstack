// Generates the animated figure for "The AI labs are rebuilding source
// control. What about the rest of us?": the same fix low in a five-change
// stack, once with a branch per pull request and once with the stack kept on
// the server.
//
//   node marketing/content/blog/diagrams/the-rest-of-us/rebase-animation.mjs
//
// Writes marketing/public/assets/blog/the-rest-of-us/rebase.<hash>-dark.svg,
// -light.svg, -dark-narrow.svg and -light-narrow.svg (the blog's
// #themed-narrow set: a wide layout, and a narrow one for phones) and prints
// the markdown src. The animation is CSS keyframes inside the SVG, so it
// runs as a plain <img>; under prefers-reduced-motion each image shows the
// end state, still.

import { createHash } from "node:crypto";
import { mkdirSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const outDir = join(here, "../../../../public/assets/blog/the-rest-of-us");

// Site palette (ui/styles/theme.css for dark, base.css for light).
const themes = {
  dark: {
    bg: "#0e1116", panel: "#161a21", raised: "#1d222b",
    ink: "#e8eaed", muted: "#9ba1ac", faint: "#5a606e",
    line: "rgba(255,255,255,0.14)", blue: "#5aa0ff",
    green: "#6ad28d", red: "#ef6f6c", amber: "#f5b95a",
  },
  light: {
    bg: "#ffffff", panel: "#f4f6f9", raised: "#e9edf2",
    ink: "#1c2128", muted: "#47505a", faint: "#78828d",
    line: "rgba(20,24,31,0.2)", blue: "#0868d1",
    green: "#1a7f37", red: "#cf222e", amber: "#9a6700",
  },
};

const T = 14; // loop length, seconds
const HOLD_END = 12.6; // overlays fade out here, then the loop restarts

// A layout places the same pieces: five boxes per panel, the other agent's
// copy beside box 4, the reviewer's badge by box 2, and a tally and a token
// meter at the foot of each panel.
const wide = (() => {
  const W = 920, BOX_W = 148, BOX_H = 66, GAP = 30, X0 = 32, PANEL_H = 280;
  const bx = (i) => X0 + i * (BOX_W + GAP);
  return {
    W, H: 610, BOX_W, BOX_H, X0, PANEL_H, panelTop: [0, 318], titleSize: 19,
    box: (i, top) => ({ x: bx(i), y: top + 96 }),
    copy: (top) => ({ x: bx(3), y: top + 96 + BOX_H + 30, w: BOX_W }),
    badge: (top, server) => ({ x: bx(1) + BOX_W / 2, y: top + 96 - (server ? 30 : 16) }),
    arrow: (i, top) => {
      const y = top + 96 + BOX_H / 2;
      return { x1: bx(i) + BOX_W, y1: y, x2: bx(i + 1), y2: y };
    },
    container: (top) => ({ x: X0 - 12, y: top + 82, w: W - 2 * (X0 - 12), h: BOX_H + 28 }),
    containerLabel: (top) => ({ x: W - X0 - 4, y: top + 74, anchor: "end" }),
    tally: (top) => ({ x: X0, y: top + 268 }),
    meter: (top) => ({ x: 540, y: top + 270, w: W - 32 - 540 }),
    notch: 1,
  };
})();

const narrow = (() => {
  const W = 400, BOX_W = 196, BOX_H = 52, GAP = 16, X0 = 28, PANEL_H = 482;
  const by = (i, top) => top + 74 + i * (BOX_H + GAP);
  return {
    W, H: 2 * PANEL_H + 46, BOX_W, BOX_H, X0, PANEL_H, panelTop: [0, PANEL_H + 22], titleSize: 19,
    box: (i, top) => ({ x: X0, y: by(i, top) }),
    copy: (top) => ({ x: X0 + BOX_W + 16, y: by(3, top) + 6, w: W - 28 - (X0 + BOX_W + 16) }),
    badge: (top) => ({ x: X0 + BOX_W + 16 + (W - 28 - (X0 + BOX_W + 16)) / 2, y: by(1, top) + BOX_H / 2 + 4 }),
    arrow: (i, top) => {
      const x = X0 + BOX_W / 2;
      return { x1: x, y1: by(i, top) + BOX_H, x2: x, y2: by(i + 1, top) };
    },
    container: (top) => ({ x: X0 - 12, y: by(0, top) - 12, w: BOX_W + 24, h: 5 * BOX_H + 4 * GAP + 24 }),
    containerLabel: (top) => ({ x: X0 + BOX_W + 16, y: by(0, top) + 18, anchor: "start" }),
    tally: (top) => ({ x: X0, y: by(4, top) + BOX_H + 38 }),
    meter: (top) => ({ x: X0, y: by(4, top) + BOX_H + 68, w: W - 2 * X0 }),
    notch: (W - 2 * X0) / (920 - 32 - 540),
  };
})();

function build(c, L) {
  const els = []; // { svg, at, until }
  const statik = [];
  const show = (svg, at, until = HOLD_END) => els.push({ svg, at, until });

  const text = (x, y, s, { size = 16, fill = c.ink, weight = 500, anchor = "start" } = {}) =>
    `<text x="${x}" y="${y}" font-size="${size}" font-weight="${weight}" fill="${fill}" text-anchor="${anchor}">${s}</text>`;
  const rect = (x, y, w, h, { fill = c.raised, stroke = c.line, dash = "", r = 8, sw = 1.5 } = {}) =>
    `<rect x="${x}" y="${y}" width="${w}" height="${h}" rx="${r}" fill="${fill}" stroke="${stroke}" stroke-width="${sw}"${dash ? ` stroke-dasharray="${dash}"` : ""}/>`;
  const tint = (color) => `color-mix(in srgb, ${color} 22%, ${c.raised})`;
  const mid = L.BOX_H / 2;
  const boxText = (p, label, sub, subFill, subWeight) =>
    text(p.x + L.BOX_W / 2, p.y + mid - 4, label, { anchor: "middle", weight: 600 }) +
    text(p.x + L.BOX_W / 2, p.y + mid + 15, sub, { size: 13, fill: subFill, anchor: "middle", weight: subWeight });
  // A box's state: a tinted overlay with a status line under its label.
  const state = (i, top, color, label, sub, at, until) => {
    const p = L.box(i, top);
    show(rect(p.x, p.y, L.BOX_W, L.BOX_H, { fill: tint(color), stroke: color, sw: 2 }) +
      boxText(p, label, sub, color, 600), at, until);
  };
  const badge = (p, color, s, at, until) => {
    const w = s.length * 7.6 + 20;
    show(rect(p.x - w / 2, p.y - 15, w, 24, { fill: c.bg, stroke: color, r: 12, sw: 1.5 }) +
      text(p.x, p.y + 2, s, { size: 13, fill: color, anchor: "middle", weight: 600 }), at, until);
  };
  const arrow = ({ x1, y1, x2, y2 }) => {
    const horiz = y1 === y2;
    const head = horiz
      ? `M${x2 - 7},${y2 - 5} L${x2},${y2} L${x2 - 7},${y2 + 5} Z`
      : `M${x2 - 5},${y2 - 7} L${x2},${y2} L${x2 + 5},${y2 - 7} Z`;
    return `<line x1="${x1}" y1="${y1}" x2="${horiz ? x2 - 6 : x2}" y2="${horiz ? y2 : y2 - 6}" stroke="${c.faint}" stroke-width="1.5"/>` +
      `<path d="${head}" fill="${c.faint}"/>`;
  };
  const copyBox = (top, fill, stroke, s, sFill, weight) => {
    const p = L.copy(top);
    return rect(p.x, p.y, p.w, 40, { fill, stroke, dash: "5 4" }) +
      text(p.x + p.w / 2, p.y + 25, s, { size: 13, fill: sFill, anchor: "middle", weight });
  };
  const panel = (top, title) => {
    statik.push(rect(12, top + 12, L.W - 24, L.PANEL_H, { fill: c.panel, stroke: c.line, r: 12 }));
    statik.push(text(L.X0, top + 46, title, { size: L.titleSize, weight: 650 }));
  };

  const [ay, by] = L.panelTop;

  // ---- Panel A: a branch per pull request ----
  panel(ay, "A branch per pull request");
  for (let i = 0; i < 5; i++) {
    const p = L.box(i, ay);
    statik.push(rect(p.x, p.y, L.BOX_W, L.BOX_H) + boxText(p, `branch ${i + 1}`, `PR #${i + 1}`, c.muted, 500));
    if (i < 4) statik.push(arrow(L.arrow(i, ay)));
  }
  statik.push(copyBox(ay, c.panel, c.faint, "agent B's copy", c.muted, 500));
  show(copyBox(ay, tint(c.red), c.red, "agent B: stale copy", c.red, 600), 4.8);

  // ---- Panel B: one stack, kept on the server ----
  panel(by, "One stack, kept on the server");
  const box = L.container(by);
  statik.push(rect(box.x, box.y, box.w, box.h, { fill: "none", stroke: c.blue, dash: "6 5", r: 12 }));
  const cl = L.containerLabel(by);
  statik.push(text(cl.x, cl.y, "one branch", { size: 13, fill: c.blue, anchor: cl.anchor, weight: 600 }));
  for (let i = 0; i < 5; i++) {
    const p = L.box(i, by);
    statik.push(rect(p.x, p.y, L.BOX_W, L.BOX_H) + boxText(p, `review ${i + 1}`, "on the stack", c.muted, 500));
    if (i < 4) statik.push(arrow(L.arrow(i, by)));
  }
  statik.push(copyBox(by, c.panel, c.faint, "agent B's copy", c.muted, 500));
  show(copyBox(by, tint(c.green), c.green, "agent B: one sync", c.green, 600), 3.0);

  // ---- The timeline, both panels at once ----
  // 1.0s: a reviewer asks for a fix in change 2.
  badge(L.badge(ay, false), c.amber, "reviewer: fix this", 1.0, 1.9);
  badge(L.badge(by, true), c.amber, "reviewer: fix this", 1.0, 1.9);
  // 1.8s: the agent fixes it and pushes.
  state(1, ay, c.amber, "branch 2", "fixed, pushed", 1.8);
  state(1, by, c.amber, "review 2", "fixed, one push", 1.8);

  // Panel A: each branch above is rebased and force-pushed in turn.
  state(2, ay, c.blue, "branch 3", "rebasing", 2.6, 3.4);
  state(2, ay, c.green, "branch 3", "force-pushed", 3.4);
  state(3, ay, c.blue, "branch 4", "rebasing", 3.8, 4.0);
  state(3, ay, c.red, "branch 4", "conflict", 4.0, 4.9);
  state(3, ay, c.green, "branch 4", "force-pushed", 4.9);
  state(4, ay, c.blue, "branch 5", "rebasing", 5.6, 6.4);
  state(4, ay, c.green, "branch 5", "force-pushed", 6.4);

  // Panel B: the server rebuilds everything above the fix together.
  for (let i = 2; i < 5; i++) state(i, by, c.green, `review ${i + 1}`, "rebuilt", 2.3);

  // Tallies along the foot of each panel.
  const ta = L.tally(ay);
  const tb = L.tally(by);
  const tallies = [
    [1.8, 3.4, "1 force push"], [3.4, 4.9, "2 force pushes"], [4.9, 6.4, "3 force pushes, 1 conflict, 1 stale copy"],
    [6.4, HOLD_END, "4 force pushes, 1 conflict, 1 stale copy"],
  ];
  for (const [at, until, s] of tallies) show(text(ta.x, ta.y, s, { size: 15, fill: c.muted, weight: 600 }), at, until);
  show(text(tb.x, tb.y, "1 push, nothing stale", { size: 15, fill: c.muted, weight: 600 }), 2.3);

  // A unitless meter per panel: each step the agent runs adds a notch, so
  // the bar shows relative effort without claiming a token count.
  const meter = (m, steps) => {
    statik.push(text(m.x, m.y - 10, "tokens spent on git", { size: 13, fill: c.muted, weight: 600 }));
    statik.push(rect(m.x, m.y, m.w, 12, { fill: c.raised, stroke: c.line, r: 6, sw: 1 }));
    let x = m.x;
    for (const [at, n, color] of steps) {
      const w = n * L.notch;
      show(`<rect x="${x + 1}" y="${m.y + 1}" width="${w - 2}" height="10" rx="5" fill="${color}"/>`, at);
      x += w;
    }
  };
  meter(L.meter(ay), [
    [1.8, 44, c.amber], // push the fix
    [3.4, 56, c.amber], // rebase and force-push branch 3
    [4.0, 96, c.red], // resolve the conflict on branch 4
    [4.9, 44, c.amber], // force-push branch 4
    [6.4, 56, c.amber], // rebase and force-push branch 5
  ]);
  meter(L.meter(by), [[1.8, 44, c.amber]]);

  // ---- Assemble ----
  const pct = (s) => ((s / T) * 100).toFixed(3);
  const FADE = 0.25;
  let css = "";
  let body = "";
  els.forEach((e, i) => {
    const a = pct(e.at);
    const a1 = pct(e.at + FADE);
    const u = pct(e.until);
    const u1 = pct(Math.min(e.until + FADE, T));
    const still = e.until >= HOLD_END ? 1 : 0; // the reduced-motion frame
    css += `.e${i}{opacity:0;animation:k${i} ${T}s linear infinite}` +
      `@keyframes k${i}{0%,${a}%{opacity:0}${a1}%,${u}%{opacity:1}${u1}%,100%{opacity:0}}` +
      `@media (prefers-reduced-motion:reduce){.e${i}{animation:none;opacity:${still}}}`;
    body += `<g class="e${i}">${e.svg}</g>`;
  });
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${L.W} ${L.H}" width="${L.W}" height="${L.H}" ` +
    `font-family="IBM Plex Sans, Inter, system-ui, -apple-system, sans-serif">` +
    `<style>${css}</style>` +
    `<rect width="${L.W}" height="${L.H}" fill="${c.bg}"/>` +
    statik.join("") + body + `</svg>\n`;
}

const out = {};
for (const theme of ["dark", "light"]) {
  out[`${theme}`] = build(themes[theme], wide);
  out[`${theme}-narrow`] = build(themes[theme], narrow);
}
const hash = createHash("sha256");
for (const k of Object.keys(out).sort()) hash.update(out[k]);
const h = hash.digest("hex").slice(0, 8);
mkdirSync(outDir, { recursive: true });
for (const f of readdirSync(outDir)) if (f.startsWith("rebase.")) rmSync(join(outDir, f));
for (const [k, svg] of Object.entries(out)) writeFileSync(join(outDir, `rebase.${h}-${k}.svg`), svg);
console.log(`/assets/blog/the-rest-of-us/rebase.${h}.svg#themed-narrow`);
