// The diff presentation controls: the layout-mode segmented toggle and the
// focus-mode toggle. Both are prop-driven (the DiffViewer owns the signals)
// so they render identically whether portaled into an SSR slot or inline in
// the diff toolbar.
import { For, Match, Show, Switch } from "solid-js";
import type { DiffView } from "./renderer";

// The diff-layout segmented control options, in display order. `title` is the
// accessible name + tooltip (the buttons render an icon, not text). Kept
// module-level so the order/titles are stable and easy to test.
export const DIFF_LAYOUTS: ReadonlyArray<{ value: DiffView; title: string }> = [
  { value: "unified", title: "Inline (unified) diff" },
  { value: "split", title: "Side-by-side diff" },
  { value: "new", title: "New version only" },
  { value: "old", title: "Old version only" },
];

// LayoutIcon draws a standard glyph per layout: stacked rows for the inline
// (unified) view, two columns for side-by-side, and +/- for the new/old
// single-side projections (the universal add/remove diff symbols).
export function LayoutIcon(props: { mode: DiffView }) {
  return (
    <svg
      class="diff-view-icon"
      viewBox="0 0 16 16"
      width="14"
      height="14"
      fill="none"
      stroke="currentColor"
      stroke-width="1.4"
      stroke-linecap="round"
      aria-hidden="true"
    >
      <Switch>
        <Match when={props.mode === "unified"}>
          <line x1="2.5" y1="4.5" x2="13.5" y2="4.5" />
          <line x1="2.5" y1="8" x2="13.5" y2="8" />
          <line x1="2.5" y1="11.5" x2="13.5" y2="11.5" />
        </Match>
        <Match when={props.mode === "split"}>
          <rect x="2.3" y="3" width="11.4" height="10" rx="1" />
          <line x1="8" y1="3" x2="8" y2="13" />
        </Match>
        <Match when={props.mode === "new"}>
          <line x1="8" y1="3.5" x2="8" y2="12.5" />
          <line x1="3.5" y1="8" x2="12.5" y2="8" />
        </Match>
        <Match when={props.mode === "old"}>
          <line x1="3.5" y1="8" x2="12.5" y2="8" />
        </Match>
      </Switch>
    </svg>
  );
}

// The layout-mode segmented toggle (inline / side-by-side / new / old) as icon
// buttons, rendered in the diff toolbar beside collapse/expand all.
export function LayoutToggle(props: { view: DiffView; onSelect: (view: DiffView) => void }) {
  return (
    <div class="rv-diff-tools">
      <div
        class="diff-view-toggle"
        role="group"
        aria-label="Diff layout"
        data-testid="diff-view-toggle"
      >
        <For each={DIFF_LAYOUTS}>
          {(opt) => (
            <button
              type="button"
              class="diff-view-toggle-btn"
              classList={{ "is-active": props.view === opt.value }}
              data-testid={`diff-view-${opt.value}`}
              aria-pressed={props.view === opt.value}
              aria-label={opt.title}
              title={opt.title}
              onClick={() => props.onSelect(opt.value)}
            >
              <LayoutIcon mode={opt.value} />
            </button>
          )}
        </For>
      </div>
    </div>
  );
}

// FOCUS_TOGGLE_CLASS styles the focus toggle as a top bar control, like the
// bar's Queue button: 32px tall, 8px radius, a strong-line border on bg-2,
// Plex Sans 13px, and the console focus ring. On (aria-pressed) it takes the
// blue tint of the bar's active controls. Below xl the label goes to screen
// readers only, leaving a square icon button, so the bar keeps its room for
// the location names on mid-width screens.
const FOCUS_TOGGLE_CLASS =
  "flex h-8 shrink-0 cursor-pointer items-center gap-2 rounded-lg border border-console-line-strong bg-console-bg-2 px-2.5 font-sans text-[13px] font-normal text-console-ink-80 hover:border-console-blue/45 hover:text-console-ink-95 focus-visible:outline focus-visible:outline-1 focus-visible:outline-offset-2 focus-visible:outline-console-blue aria-pressed:border-console-blue/50 aria-pressed:bg-console-blue-bg aria-pressed:text-console-blue max-xl:w-8 max-xl:justify-center max-xl:px-0";

// FocusIcon draws the toggle's glyph: arrows out to enter focus mode, arrows
// in to leave it.
function FocusIcon(props: { on: boolean }) {
  return (
    <svg
      class="h-4 w-4 shrink-0"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="1.75"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
      data-focus-icon={props.on ? "exit" : "enter"}
    >
      <Show when={props.on} fallback={<path d="M15 3h6v6M9 21H3v-6M21 3l-7 7M3 21l7-7" />}>
        <path d="M4 14h6v6M20 10h-6V4M14 10l7-7M3 21l7-7" />
      </Show>
    </svg>
  );
}

// The focus-mode toggle. Portaled into the always-visible top bar (or inline in
// the toolbar as a fallback); only shown when mounted inside a review grid.
// It is a toggle button: the label stays "Focus" and aria-pressed carries
// the state.
export function FocusToggle(props: { visible: boolean; focus: boolean; onToggle: () => void }) {
  return (
    <Show when={props.visible}>
      <button
        type="button"
        class={`diff-focus-toggle ${FOCUS_TOGGLE_CLASS}`}
        data-testid="diff-focus-toggle"
        aria-pressed={props.focus}
        title={props.focus ? "Exit focus mode (f)" : "Full-screen focus mode (f)"}
        onClick={() => props.onToggle()}
      >
        <FocusIcon on={props.focus} />
        <span class="max-xl:sr-only">Focus</span>
      </button>
    </Show>
  );
}
