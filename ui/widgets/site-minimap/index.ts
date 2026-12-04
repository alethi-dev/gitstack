// site-minimap widget: a scaled map of a blog post for the right rail's Map
// tab, in the spirit of VS Code's minimap (ported from the React site). A
// vanilla-TS island: it is all measuring and drawing, with nothing for
// Solid to render reactively.
//
//   - Landmarks (whatever the site markdown tags data-minimap: code,
//     tables, images, callouts, details) are cloned and scaled, so they read
//     as themselves.
//   - Prose is one faint stroke per rendered line; bold runs are heavier.
//   - Prose is squeezed vertically (SQUEEZE) so the map stays short, while
//     landmarks and headings keep the true scale. Article y and map y are
//     related by a piecewise-linear mapping (buildSegs / toMap / toDoc).
//   - Headings are clickable labels; a viewport box tracks the scroll
//     position and can be dragged. A map taller than the rail scrolls in
//     proportion to the page.
//
// Mounted by the shared bootstrap inside the rail card's Map tab; it maps the
// page's [data-site-article]. While the tab is hidden the map measures
// nothing; the ResizeObserver on the map remeasures when it shows.

// Matches "On this page": a heading counts as current once it reaches this
// line.
const SCROLL_OFFSET = 80;
// Vertical scale applied to prose runs, relative to the landmark scale.
const SQUEEZE = 0.45;
// Without a reader column around it (the design kit, a test page), the map
// fits the window less this much.
const FALLBACK_CHROME = 88;

export interface Seg {
  d0: number;
  d1: number;
  m0: number;
  k: number;
}

export interface Geometry {
  s: number;
  artTop: number;
  artH: number;
  segs: Seg[];
  mapH: number;
  visH: number;
  scroll: number;
}

interface Line {
  x: number;
  y: number;
  w: number;
  strong: boolean;
}

// buildSegs maps article y to map y: `full` intervals (landmarks and
// headings) at scale s, everything between them at s * SQUEEZE.
export function buildSegs(
  full: [number, number][],
  artH: number,
  s: number,
): { segs: Seg[]; mapH: number } {
  full.sort((p, q) => p[0] - q[0]);
  const merged: [number, number][] = [];
  for (const [a0, a1] of full) {
    const lo = Math.max(0, a0);
    const hi = Math.min(artH, a1);
    if (hi <= lo) continue;
    const last = merged[merged.length - 1];
    if (last && lo <= last[1]) last[1] = Math.max(last[1], hi);
    else merged.push([lo, hi]);
  }
  const segs: Seg[] = [];
  let d = 0;
  let m = 0;
  const push = (d1: number, k: number) => {
    if (d1 <= d) return;
    segs.push({ d0: d, d1, m0: m, k });
    m += (d1 - d) * k;
    d = d1;
  };
  for (const [lo, hi] of merged) {
    push(lo, s * SQUEEZE);
    push(hi, s);
  }
  push(artH, s * SQUEEZE);
  return { segs, mapH: m };
}

export function toMap(g: Geometry, d: number): number {
  if (d <= 0) return d * g.s * SQUEEZE;
  for (const seg of g.segs) if (d <= seg.d1) return seg.m0 + (d - seg.d0) * seg.k;
  return g.mapH + (d - g.artH) * g.s * SQUEEZE;
}

export function toDoc(g: Geometry, y: number): number {
  if (y <= 0) return y / (g.s * SQUEEZE);
  for (const seg of g.segs) {
    if (y <= seg.m0 + (seg.d1 - seg.d0) * seg.k) return seg.d0 + (y - seg.m0) / seg.k;
  }
  return g.artH + (y - g.mapH) / (g.s * SQUEEZE);
}

// linesOf merges a range's client rects into rendered lines, relative to
// origin.
function linesOf(el: Element, origin: DOMRect, strong: boolean): Line[] {
  const range = document.createRange();
  range.selectNodeContents(el);
  const out: { mid: number; h: number; left: number; right: number }[] = [];
  for (const q of range.getClientRects()) {
    if (q.width < 1) continue;
    const mid = q.top + q.height / 2;
    const line = out.find((l) => Math.abs(l.mid - mid) < l.h / 2);
    if (line) {
      line.left = Math.min(line.left, q.left);
      line.right = Math.max(line.right, q.right);
    } else {
      out.push({ mid, h: q.height, left: q.left, right: q.right });
    }
  }
  return out.map((l) => ({
    x: l.left - origin.left,
    y: l.mid - origin.top,
    w: l.right - l.left,
    strong,
  }));
}

function headingText(h: HTMLElement): string {
  // h2 and h3 carry a trailing "#" copy-link anchor.
  return (h.textContent ?? "").replace(/#\s*$/, "").trim();
}

function scrollToHeading(h: HTMLElement) {
  if (h.tagName === "H1") {
    history.replaceState(history.state, "", window.location.pathname + window.location.search);
    window.scrollTo({ top: 0, behavior: "smooth" });
    return;
  }
  if (h.id) history.replaceState(history.state, "", `#${h.id}`);
  const top = h.getBoundingClientRect().top + window.scrollY - SCROLL_OFFSET;
  window.scrollTo({ top: Math.max(0, top), behavior: "smooth" });
  // site-docs.js flashes the heading once the scroll settles.
  if (h.id) document.dispatchEvent(new CustomEvent("site:arrive", { detail: h.id }));
}

function el<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  className: string,
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag);
  node.className = className;
  return node;
}

export function mount(root: HTMLElement): () => void {
  const article = document.querySelector<HTMLElement>("[data-site-article]");
  if (!article) return () => {};

  const map = el("div", "smm-map");
  const inner = el("div", "smm-inner");
  const canvas = el("canvas", "smm-canvas");
  const clones = el("div", "smm-clones");
  const view = el("div", "smm-view");
  const labels = el("div", "");
  canvas.setAttribute("aria-hidden", "true");
  clones.setAttribute("aria-hidden", "true");
  // The clones carry live controls (copy buttons); keep them out of tab
  // order.
  clones.setAttribute("inert", "");
  inner.append(canvas, clones, view, labels);
  map.append(inner);
  root.replaceChildren(map);

  let g: Geometry | null = null;
  let lines: Line[] = [];
  let headEls: HTMLElement[] = [];
  let headButtons: HTMLButtonElement[] = [];
  // Set when a press on a heading label turned into a drag, so the click
  // that follows the release doesn't also jump to the heading.
  let suppressClick = false;

  const draw = () => {
    const ctx = canvas.getContext("2d");
    if (!g || !ctx) return;
    const dpr = window.devicePixelRatio || 1;
    const w = map.clientWidth;
    canvas.width = Math.round(w * dpr);
    canvas.height = Math.round(g.mapH * dpr);
    canvas.style.width = `${w}px`;
    canvas.style.height = `${g.mapH}px`;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, g.mapH);
    ctx.fillStyle =
      getComputedStyle(document.documentElement)
        .getPropertyValue("--color-console-ink-95")
        .trim() || "#fff";
    for (const l of lines) {
      const h = l.strong ? 1.8 : 1.1;
      ctx.globalAlpha = l.strong ? 0.45 : 0.17;
      ctx.fillRect(l.x * g.s, toMap(g, l.y) - h / 2, Math.max(2, l.w * g.s), h);
    }
    ctx.globalAlpha = 1;
  };

  const update = () => {
    if (!g) return;
    g.artTop = article.getBoundingClientRect().top + window.scrollY;
    const rel = window.scrollY - g.artTop;
    const range = Math.max(1, g.artH - window.innerHeight);
    g.scroll = (g.mapH - g.visH) * Math.max(0, Math.min(1, rel / range));
    inner.style.transform = `translateY(${-g.scroll}px)`;
    const top = Math.max(0, Math.min(toMap(g, rel), g.mapH - 4));
    const bottom = Math.max(top + 4, Math.min(toMap(g, rel + window.innerHeight), g.mapH));
    view.style.top = `${top}px`;
    view.style.height = `${bottom - top}px`;

    let idx = 0;
    headEls.forEach((h, i) => {
      if (h.getBoundingClientRect().top <= SCROLL_OFFSET) idx = i;
    });
    headButtons.forEach((b, i) => b.classList.toggle("is-active", i === idx));
  };

  // fitHeight is the tallest the map can be without its column scrolling:
  // the sticky column's max height less everything else in it (the card's
  // header, padding and borders), so the card ends inside the column.
  const fitHeight = () => {
    const side = map.closest<HTMLElement>(".rd-side");
    const max = side ? parseFloat(getComputedStyle(side).maxHeight) : NaN;
    if (!side || !Number.isFinite(max)) return window.innerHeight - FALLBACK_CHROME;
    return max - (side.scrollHeight - map.offsetHeight);
  };

  const measure = () => {
    const a = article.getBoundingClientRect();
    const width = map.clientWidth;
    if (!width || !a.width) return;
    const s = width / a.width;

    const visuals = [...article.querySelectorAll<HTMLElement>("[data-minimap]")].filter(
      (v) => v.offsetParent !== null && !v.parentElement?.closest("[data-minimap]"),
    );
    headEls = [...article.querySelectorAll<HTMLElement>("h1, h2")];
    const full: [number, number][] = visuals.map((v) => {
      const r = v.getBoundingClientRect();
      return [r.top - a.top - 6, r.bottom - a.top + 6];
    });
    // Headings keep the true scale too, with room above for the label.
    for (const h of headEls) {
      const r = h.getBoundingClientRect();
      full.push([r.top - a.top - 30, r.bottom - a.top + 14]);
    }
    const { segs, mapH } = buildSegs(full, a.height, s);
    const visH = Math.min(mapH, Math.max(160, fitHeight()));
    const geo: Geometry = {
      s,
      artTop: a.top + window.scrollY,
      artH: a.height,
      segs,
      mapH,
      visH,
      scroll: 0,
    };
    g = geo;

    const copies: HTMLElement[] = [];
    for (const v of visuals) {
      const r = v.getBoundingClientRect();
      const c = v.cloneNode(true) as HTMLElement;
      c.removeAttribute("id");
      c.querySelectorAll("[id]").forEach((n) => n.removeAttribute("id"));
      c.querySelectorAll("img").forEach((img) => (img.loading = "eager"));
      Object.assign(c.style, {
        position: "absolute",
        left: `${(r.left - a.left) * s}px`,
        top: `${toMap(geo, r.top - a.top)}px`,
        width: `${r.width}px`,
        // The page caps images at max-width: 100% of the rail, which would
        // shrink them before the scale applies.
        maxWidth: "none",
        margin: "0",
        transform: `scale(${s})`,
        transformOrigin: "0 0",
      });
      copies.push(c);
    }
    clones.replaceChildren(...copies);

    lines = [];
    for (const p of article.querySelectorAll("p, li")) {
      if (p.closest("[data-minimap]")) continue;
      if (p.tagName === "LI" && p.querySelector("p, ul, ol")) continue;
      lines.push(...linesOf(p, a, false));
      for (const b of p.querySelectorAll("strong, b")) lines.push(...linesOf(b, a, true));
    }

    headButtons = headEls.map((h) => {
      const b = el("button", "smm-head");
      b.type = "button";
      const text = headingText(h);
      b.textContent = text;
      b.title = text;
      b.classList.toggle("is-title", h.tagName === "H1");
      b.style.top = `${toMap(geo, h.getBoundingClientRect().top - a.top) - 2}px`;
      b.addEventListener("click", () => {
        if (!suppressClick) scrollToHeading(h);
      });
      return b;
    });
    labels.replaceChildren(...headButtons);

    map.style.height = `${visH}px`;
    inner.style.height = `${mapH}px`;
    draw();
    update();
  };

  // Dragging moves the viewport box with the pointer. A map that fits the
  // rail maps the pointer straight back to the article; a scrolling map
  // behaves like a scrollbar thumb. A press on a heading label only becomes
  // a drag once the pointer moves, so a plain press and release still
  // clicks the label.
  let grab: number | null = null;
  let pending: { y: number; grab: number; pointerId: number } | null = null;
  const dragTo = (y: number) => {
    if (!g || grab === null) return;
    const top = y - grab;
    if (g.mapH <= g.visH) {
      window.scrollTo({ top: toDoc(g, top) + g.artTop, behavior: "auto" });
    } else {
      const p = Math.max(0, Math.min(1, top / Math.max(1, g.visH - view.offsetHeight)));
      window.scrollTo({
        top: g.artTop + p * Math.max(1, g.artH - window.innerHeight),
        behavior: "auto",
      });
    }
  };
  const startDrag = (pointerId: number, at: number) => {
    map.setPointerCapture(pointerId);
    grab = at;
    map.classList.add("is-dragging");
  };
  const onDown = (e: PointerEvent) => {
    if (!g || e.button !== 0) return;
    suppressClick = false;
    const y = e.clientY - map.getBoundingClientRect().top;
    const vt = view.offsetTop - g.scroll;
    const vh = view.offsetHeight;
    const at = y >= vt && y <= vt + vh ? y - vt : vh / 2;
    if ((e.target as Element).closest("button")) {
      pending = { y, grab: at, pointerId: e.pointerId };
      return;
    }
    startDrag(e.pointerId, at);
    dragTo(y);
    e.preventDefault();
  };
  const onMove = (e: PointerEvent) => {
    const y = e.clientY - map.getBoundingClientRect().top;
    if (pending && Math.abs(y - pending.y) > 3) {
      suppressClick = true;
      startDrag(pending.pointerId, pending.grab);
      pending = null;
    }
    if (grab !== null) dragTo(y);
  };
  const onUp = () => {
    grab = null;
    pending = null;
    map.classList.remove("is-dragging");
  };
  map.addEventListener("pointerdown", onDown);
  map.addEventListener("pointermove", onMove);
  map.addEventListener("pointerup", onUp);
  map.addEventListener("pointercancel", onUp);

  let raf = 0;
  const onScroll = () => {
    if (raf) return;
    raf = requestAnimationFrame(() => {
      raf = 0;
      update();
    });
  };
  let timer: ReturnType<typeof setTimeout> | undefined;
  const remeasure = () => {
    clearTimeout(timer);
    timer = setTimeout(measure, 60);
  };
  window.addEventListener("scroll", onScroll, { passive: true });
  window.addEventListener("resize", remeasure);
  // Size changes (images loading, focus mode, the tab showing) invalidate
  // the clones.
  const resizeObs = new ResizeObserver(remeasure);
  resizeObs.observe(article);
  resizeObs.observe(map);
  // The theme toggle flips data-theme on <html>; the canvas reads colors.
  const themeObs = new MutationObserver(draw);
  themeObs.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
  void document.fonts?.ready.then(remeasure);
  measure();

  return () => {
    map.removeEventListener("pointerdown", onDown);
    map.removeEventListener("pointermove", onMove);
    map.removeEventListener("pointerup", onUp);
    map.removeEventListener("pointercancel", onUp);
    window.removeEventListener("scroll", onScroll);
    window.removeEventListener("resize", remeasure);
    resizeObs.disconnect();
    themeObs.disconnect();
    clearTimeout(timer);
    if (raf) cancelAnimationFrame(raf);
  };
}
