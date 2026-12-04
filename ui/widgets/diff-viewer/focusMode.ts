// Focus mode: a page-level presentation mode that strips the SSR chrome
// (Navigate rail, Details panel, review header) so the diff spans the full
// viewport. The island drives it by toggling `is-focus` on the `.c__rv` grid
// ancestor; CSS in app.css does the reshaping. This mirrors review-layout,
// which likewise reaches the grid from inside an island. The Navigate rail
// stays in the DOM and re-opens as a slide-in overlay drawer (is-drawer-open)
// so file/review/comment navigation survives focus mode. Everything no-ops
// when there's no grid ancestor (e.g. the uncovered-commit diff view mounted
// with a custom diffUrl), so the Focus button is hidden.
import { createEffect, createSignal, onCleanup, onMount, type Accessor } from "solid-js";
import { isTypingTarget } from "../shared/keyboard";
import { loadFocus, saveFocus } from "./prefs";

// FOCUS_MOTION_MS and DRAWER_MOTION_MS match the transition durations in
// review-layout.css.
const FOCUS_MOTION_MS = 200;
const DRAWER_MOTION_MS = 180;

// focusMotion reports whether focus mode animates: the two-column layout
// (the console breakpoint, 820px) without a reduced-motion preference.
function focusMotion(): boolean {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return false;
  return (
    window.matchMedia("(min-width: 820px)").matches &&
    !window.matchMedia("(prefers-reduced-motion: reduce)").matches
  );
}

export interface FocusMode {
  hasGrid: Accessor<boolean>;
  focus: Accessor<boolean>;
  drawerOpen: Accessor<boolean>;
  setDrawerOpen: (open: boolean) => void;
  setFocusMode: (on: boolean) => void;
  toggleFocus: () => void;
  toggleDrawer: () => void;
}

// createFocusMode wires the focus/drawer signals, the grid-class effect, the
// persisted preference, and the keyboard shortcuts. Must be called during
// component setup (it registers onMount/onCleanup on the caller's owner).
// getRoot is read at mount time to locate the `.c__rv` grid ancestor.
export function createFocusMode(getRoot: () => HTMLElement | undefined): FocusMode {
  let grid: HTMLElement | null = null;
  const [hasGrid, setHasGrid] = createSignal(false);
  const [focus, setFocus] = createSignal(false);
  const [drawerOpen, setDrawerOpen] = createSignal(false);
  const setFocusMode = (on: boolean) => {
    setFocus(on);
    if (!on) setDrawerOpen(false);
    saveFocus(on);
  };
  const toggleFocus = () => setFocusMode(!focus());
  const toggleDrawer = () => setDrawerOpen((v) => !v);
  onMount(() => {
    grid = getRoot()?.closest<HTMLElement>(".c__rv") ?? null;
    if (!grid) return;
    setHasGrid(true);
    if (loadFocus()) setFocus(true);
  });
  // Entering and leaving focus mode animate (review-layout.css): the rail
  // slides out to the left while its grid column closes, and the review
  // header collapses up; leaving plays the same motion in reverse. Both
  // run through one in-between state, is-focus-shift: the normal grid with
  // the rail column at 0, the rail translated off to the left at its
  // measured width, and the header at zero height. It looks exactly like
  // settled focus mode, so swapping between the two never shows a jump.
  // is-focus-anim carries the transitions only while a change is in
  // flight, so drag-resizing the rail or collapsing it never animates.
  //
  //   enter: normal -> (anim) shift -> settled is-focus
  //   leave: is-focus -> shift -> (anim) normal
  //
  // A change mid-flight just flips is-focus-shift and the transitions run
  // back from where they are. With the drawer open, leaving closes the
  // drawer first. Narrow screens (one-column layout) and reduced motion
  // switch instantly, as does restoring a saved preference on load.
  let timer: ReturnType<typeof setTimeout> | undefined;
  let applied = false;
  const flush = (el: HTMLElement) => void el.offsetWidth;
  const measure = (g: HTMLElement) => {
    const rail = g.querySelector<HTMLElement>(".c__rv-rail");
    const header = g.querySelector<HTMLElement>(".c__rv-header");
    g.style.setProperty("--rv-shift-w", `${rail?.offsetWidth ?? 0}px`);
    g.style.setProperty("--rv-header-h", `${header?.offsetHeight ?? 0}px`);
  };
  const clearMotion = (g: HTMLElement) => {
    g.classList.remove("is-focus-shift", "is-focus-anim");
    g.style.removeProperty("--rv-shift-w");
    g.style.removeProperty("--rv-header-h");
  };
  // settle arms the drawer's slide only after the off-canvas style has
  // applied, so arming it never starts a transition.
  const settle = (g: HTMLElement) => {
    clearMotion(g);
    g.classList.add("is-focus");
    flush(g);
    g.classList.add("is-drawer-ready");
  };
  const enter = (g: HTMLElement, instant: boolean) => {
    clearTimeout(timer);
    if (g.classList.contains("is-focus")) return;
    if (instant) {
      settle(g);
      return;
    }
    if (!g.classList.contains("is-focus-anim")) {
      measure(g);
      g.classList.add("is-focus-anim");
      flush(g);
    }
    g.classList.add("is-focus-shift");
    timer = setTimeout(() => settle(g), FOCUS_MOTION_MS + 20);
  };
  const leave = (g: HTMLElement, instant: boolean) => {
    clearTimeout(timer);
    if (instant) {
      g.classList.remove("is-focus", "is-drawer-ready", "is-drawer-open");
      clearMotion(g);
      return;
    }
    if (g.classList.contains("is-focus")) {
      if (g.classList.contains("is-drawer-open")) {
        g.classList.remove("is-drawer-open");
        timer = setTimeout(() => leave(g, false), DRAWER_MOTION_MS);
        return;
      }
      // Measure the normal layout, then swap in the look-alike shift state
      // before anything paints.
      g.classList.remove("is-focus", "is-drawer-ready");
      measure(g);
      g.classList.add("is-focus-shift");
      flush(g);
    }
    if (!g.classList.contains("is-focus-shift")) return;
    g.classList.add("is-focus-anim");
    g.classList.remove("is-focus-shift");
    timer = setTimeout(() => clearMotion(g), FOCUS_MOTION_MS + 20);
  };
  // One effect reflects focus/drawer signals onto the DOM. Reading hasGrid()
  // re-runs it once onMount resolves the grid, so a restored preference applies.
  createEffect(() => {
    hasGrid();
    if (!grid) return;
    const on = focus();
    const instant = !applied || !focusMotion();
    applied = true;
    if (on) enter(grid, instant);
    else leave(grid, instant);
    const drawer = on && drawerOpen();
    grid.classList.toggle("is-drawer-open", drawer);
    if (drawer) {
      // The rail is a <details> the user may have collapsed before entering
      // focus; a closed one slides in as an empty strip (its body is
      // UA-hidden). The drawer exists to show the nav, so force it open —
      // the same move review-layout's maximize makes on a collapsed rail.
      const rail = grid.querySelector<HTMLDetailsElement>("details.c__rv-rail");
      if (rail && !rail.open) rail.open = true;
    }
  });
  onCleanup(() => {
    clearTimeout(timer);
    if (grid) {
      grid.classList.remove("is-focus", "is-drawer-open", "is-drawer-ready");
      clearMotion(grid);
    }
  });
  // Keyboard: `f` toggles focus, `Esc` backs out (drawer first, then focus).
  // Ignore keystrokes originating in a text field so typing a comment is safe.
  if (typeof window !== "undefined") {
    const onKeydown = (e: KeyboardEvent) => {
      if (!hasGrid()) return;
      if (isTypingTarget(e.target)) return;
      if (e.key === "Escape") {
        if (drawerOpen()) setDrawerOpen(false);
        else if (focus()) setFocusMode(false);
        return;
      }
      if ((e.key === "f" || e.key === "F") && !e.metaKey && !e.ctrlKey && !e.altKey) {
        e.preventDefault();
        toggleFocus();
      }
    };
    window.addEventListener("keydown", onKeydown);
    onCleanup(() => window.removeEventListener("keydown", onKeydown));
  }
  return { hasGrid, focus, drawerOpen, setDrawerOpen, setFocusMode, toggleFocus, toggleDrawer };
}
