// review-layout widget. A tiny vanilla-TS island (no Solid) that makes the
// review page's left "Navigate" rail drag-resizable, adds a one-click
// maximize/restore of the rail into a wide reading mode (issue #132), and
// installs the review bar's popover controller (popovers.ts), its fit
// check (barFit.ts) and the sticky strip's show/hide (stickyStrip.ts).
//
// It is mounted by the shared bootstrap on a WidgetMount div inside
// <main class="c__rv">. The rail column is driven by the --rv-rail-w CSS
// custom property set on the grid element; this module:
//   - restores saved widths (and the maximize choice) from localStorage on
//     mount,
//   - wires pointer drag on the .c__rv-resizer handles to update the var
//     live, clamping to sane min/max and persisting on release,
//   - wires the .c__rv-rail-maximize button (click + the "M" shortcut) to
//     jump the rail to a wide preset and back, composing with drag rather
//     than fighting it: maximize just sets --rv-rail-w, so a drag afterward
//     fine-tunes from there, and restore snaps back to the exact width the
//     rail had before maximize was pressed.
//
// Built as a module entry (loaded via /static/dist), so no inline <script> is
// needed and the page CSP is satisfied. Exports mount(el, props) to match the
// shared bootstrap contract; returns a disposer that removes its listeners.

import { isTypingTarget } from "../shared/keyboard";
import { installBarFit } from "./barFit";
import { installPopovers } from "./popovers";
import { installStickyStrip } from "./stickyStrip";
import { installVouchStrip } from "./vouchStrip";

const STORAGE_KEY = "gs:rv-panels:v1";

// The rail opens wider than its drag minimum (RAIL_DEFAULT) so stack titles
// and comment snippets read without a drag; ui/styles/review-layout.css
// declares --rv-rail-w with this exact default. Keep them in sync.
const RAIL_MIN = 180;
const RAIL_DEFAULT = 284;
// Raised from 480 so a drag can reach (and fine-tune past) the maximize
// preset below instead of clamping back down the moment the user drags.
const RAIL_MAX = 640;

// The "wide reading mode" width the maximize control jumps the rail to, with
// headroom below RAIL_MAX for a post-maximize drag to fine-tune wider still.
const RAIL_MAXIMIZE_WIDTH = 560;

interface SavedWidths {
  rail?: number;
  // Whether the rail is in maximize (wide reading mode). railRestoreWidth is
  // the width to snap back to on restore — captured once, when maximize is
  // first pressed, and left untouched by any fine-tune drag in between.
  railMaximized?: boolean;
  railRestoreWidth?: number;
}

function clamp(v: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, v));
}

function loadSaved(): SavedWidths {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw) as unknown;
    if (!parsed || typeof parsed !== "object") return {};
    const out: SavedWidths = {};
    const rec = parsed as Record<string, unknown>;
    const rail = rec.rail;
    if (typeof rail === "number" && Number.isFinite(rail))
      out.rail = clamp(rail, RAIL_MIN, RAIL_MAX);
    if (typeof rec.railMaximized === "boolean") out.railMaximized = rec.railMaximized;
    if (typeof rec.railRestoreWidth === "number" && Number.isFinite(rec.railRestoreWidth))
      out.railRestoreWidth = clamp(rec.railRestoreWidth, RAIL_MIN, RAIL_MAX);
    return out;
  } catch {
    return {};
  }
}

function save(widths: SavedWidths): void {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(widths));
  } catch {
    // storage disabled / full — live resize still works for this session.
  }
}

// mount wires the resizers. `el` is the WidgetMount div; the grid is its
// nearest .c__rv ancestor. No-op (returns a noop disposer) when the grid or
// resizers are absent, e.g. the diff-only / pending layouts.
export function mount(el: HTMLElement): () => void {
  const grid = el.closest<HTMLElement>(".c__rv");
  if (!grid) return () => {};

  const cleanups: Array<() => void> = [
    installPopovers(),
    installVouchStrip(),
    installBarFit(grid),
    installStickyStrip(),
  ];
  const widths: SavedWidths = loadSaved();

  if (widths.rail != null) grid.style.setProperty("--rv-rail-w", `${widths.rail}px`);

  const handles = grid.querySelectorAll<HTMLElement>('.c__rv-resizer[data-edge="rail"]');
  handles.forEach((handle) => {
    const min = RAIL_MIN;
    const max = RAIL_MAX;
    const cssVar = "--rv-rail-w";

    let dragging = false;
    let pointerId = -1;

    const widthFor = (clientX: number): number => {
      const rect = grid.getBoundingClientRect();
      // The rail grows from the grid's left edge.
      return clamp(Math.round(clientX - rect.left), min, max);
    };

    const onMove = (ev: PointerEvent) => {
      if (!dragging) return;
      ev.preventDefault();
      grid.style.setProperty(cssVar, `${widthFor(ev.clientX)}px`);
    };

    const end = (ev: PointerEvent) => {
      if (!dragging) return;
      dragging = false;
      handle.classList.remove("is-dragging");
      document.body.classList.remove("c__rv-resizing");
      try {
        handle.releasePointerCapture(pointerId);
      } catch {
        /* capture may already be gone */
      }
      const w = widthFor(ev.clientX);
      grid.style.setProperty(cssVar, `${w}px`);
      widths.rail = w;
      save(widths);
    };

    const onDown = (ev: PointerEvent) => {
      // Primary button / touch only.
      if (ev.button !== 0 && ev.pointerType === "mouse") return;
      dragging = true;
      pointerId = ev.pointerId;
      handle.classList.add("is-dragging");
      document.body.classList.add("c__rv-resizing");
      try {
        handle.setPointerCapture(pointerId);
      } catch {
        /* not supported — fall back to window listeners below */
      }
      ev.preventDefault();
    };

    handle.addEventListener("pointerdown", onDown);
    handle.addEventListener("pointermove", onMove);
    handle.addEventListener("pointerup", end);
    handle.addEventListener("pointercancel", end);
    cleanups.push(() => {
      handle.removeEventListener("pointerdown", onDown);
      handle.removeEventListener("pointermove", onMove);
      handle.removeEventListener("pointerup", end);
      handle.removeEventListener("pointercancel", end);
    });
  });

  // One-click maximize/restore of the rail (issue #132). The button lives on
  // the Stack section header (ui/views/review.templ), rendered only when the
  // resizers/this widget are also present, so it is never a dead control.
  const maximizeBtn = grid.querySelector<HTMLButtonElement>(
    '.c__rv-rail-maximize[data-action="rail-maximize"]',
  );
  if (maximizeBtn) {
    const railEl = grid.querySelector<HTMLDetailsElement>(".c__rv-rail");
    const iconExpand = maximizeBtn.querySelector<HTMLElement>('[data-icon="expand"]');
    const iconCollapse = maximizeBtn.querySelector<HTMLElement>('[data-icon="collapse"]');

    const reflectMaximizeState = () => {
      const on = widths.railMaximized === true;
      maximizeBtn.setAttribute("aria-pressed", String(on));
      maximizeBtn.title = on ? "Restore the rail width (M)" : "Maximize the rail (M)";
      iconExpand?.toggleAttribute("hidden", on);
      iconCollapse?.toggleAttribute("hidden", !on);
    };
    reflectMaximizeState();

    const toggleMaximize = () => {
      if (widths.railMaximized) {
        // Restore: snap back to the width captured just before maximize was
        // pressed, ignoring any fine-tune drag since then (widths.rail may
        // have moved; widths.railRestoreWidth has not).
        const restoreTo = widths.railRestoreWidth ?? RAIL_DEFAULT;
        widths.railMaximized = false;
        widths.rail = clamp(restoreTo, RAIL_MIN, RAIL_MAX);
        delete widths.railRestoreWidth;
      } else {
        widths.railRestoreWidth = widths.rail ?? RAIL_DEFAULT;
        widths.railMaximized = true;
        widths.rail = clamp(RAIL_MAXIMIZE_WIDTH, RAIL_MIN, RAIL_MAX);
        // Maximizing a collapsed rail should actually show the wide layout.
        if (railEl && !railEl.open) railEl.open = true;
      }
      grid.style.setProperty("--rv-rail-w", `${widths.rail}px`);
      save(widths);
      reflectMaximizeState();
    };

    // The button is a sibling of <summary> (ui/views/review.templ), not
    // nested inside it, so it no longer risks toggling the parent <details>
    // (the Stack section) on click. preventDefault is kept as a cheap no-op
    // guard in case that ever changes.
    const onClick = (ev: MouseEvent) => {
      ev.preventDefault();
      toggleMaximize();
    };
    maximizeBtn.addEventListener("click", onClick);
    cleanups.push(() => maximizeBtn.removeEventListener("click", onClick));

    // Keyboard: "m" toggles maximize. Ignored while typing in a field.
    const onKeydown = (ev: KeyboardEvent) => {
      if ((ev.key !== "m" && ev.key !== "M") || ev.metaKey || ev.ctrlKey || ev.altKey) return;
      if (isTypingTarget(ev.target)) return;
      ev.preventDefault();
      toggleMaximize();
    };
    window.addEventListener("keydown", onKeydown);
    cleanups.push(() => window.removeEventListener("keydown", onKeydown));
  }

  return () => {
    for (const c of cleanups) c();
  };
}
