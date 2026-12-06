import { createSignal, For, Show, onCleanup, onMount, type JSX } from "solid-js";

// ReviewPane is the homepage hero's picture, and a small working copy of
// the review page (ui/views/review.templ, review_bar.templ):
//
//   - click a rail row to switch the shown review
//   - LGTM approves the shown review
//   - Land lands the stack bottom-up through the shown review, in order,
//     stopping at the first review without an LGTM (the bar's "Land N
//     reviews"); landed rows go compact, like the real rail
//   - ··· resets the demo; the diff layout control (inline, side by side,
//     new version only, old version only) and collapse/expand work like the
//     product's (ui/widgets/diff-viewer)
//
// The server renders the first frame (homeReviewPane in
// ui/views/site_home.templ): R2 waiting on review. This island renders the
// same markup and takes over; keep the two in step. When the LGTM beat fires, after the hero's
// stack figure has landed, R2 gets its LGTM and "Land 2 reviews" arms,
// unless the visitor is already driving the demo.

// HomeReview is one demo review (views.HomeReview). Lines are the first hunk
// of its one file, each highlighted by the server.
export interface HomeReview {
  id: string;
  title: string;
  path: string;
  status: "added" | "modified";
  adds: number;
  dels: number;
  patch: number;
  comment?: { where: string; body: string };
  lines: DiffLine[];
}

export interface DiffLine {
  kind: "ctx" | "add" | "del";
  old: number; // 0 for none
  new: number; // 0 for none
  html: string;
}

// The LGTM beat, ms after the island mounts: once the hero's stack figure
// has landed (~7s), so only one thing on the page changes at a time. At
// once for reduced motion.
export const BEAT_MS = 8400;
const LAND_STEP_MS = 480;

type Layout = "unified" | "split" | "new" | "old";
// The diff layouts, as the product's toolbar orders and names them
// (ui/widgets/diff-viewer/layoutControls.tsx). "new" keeps context and
// additions, "old" keeps context and removals.
const LAYOUTS: Array<{ value: Layout; title: string }> = [
  { value: "unified", title: "Inline (unified) diff" },
  { value: "split", title: "Side-by-side diff" },
  { value: "new", title: "New version only" },
  { value: "old", title: "Old version only" },
];

type Flags = Record<string, boolean>;
interface State {
  current: string;
  approved: Flags;
  landed: Flags;
  landing: boolean;
  layout: Layout;
  collapsed: boolean;
}

function initial(ids: string[]): State {
  const flags = (on: (i: number) => boolean) =>
    Object.fromEntries(ids.map((id, i) => [id, on(i)])) as Flags;
  return {
    current: ids[1] ?? ids[0],
    approved: flags((i) => i === 0),
    landed: flags(() => false),
    landing: false,
    layout: "unified",
    collapsed: false,
  };
}

// landPlan is what Land would do from the shown review: land open reviews
// bottom-up through it, stopping at the first without an LGTM.
export function landPlan(
  ids: string[],
  s: Pick<State, "current" | "approved" | "landed">,
): { ids: string[]; blocker: string | null } {
  const upTo = ids.indexOf(s.current);
  const out: string[] = [];
  for (let i = 0; i <= upTo; i++) {
    const id = ids[i];
    if (s.landed[id]) continue;
    if (!s.approved[id]) return { ids: out, blocker: id };
    out.push(id);
  }
  return { ids: out, blocker: null };
}

// hunkHeader projects the hunk header onto the layout, and says what the
// projection hid (diff-viewer renderer.tsx hunkHeaderText / hiddenLineNote).
export function hunkHeader(lines: DiffLine[], layout: Layout): { text: string; hidden: string } {
  const olds = lines.filter((l) => l.kind !== "add").length;
  const news = lines.filter((l) => l.kind !== "del").length;
  const oldPart = olds === 0 ? "-0,0" : `-1,${olds}`;
  const newPart = `+1,${news}`;
  const text =
    layout === "new"
      ? `@@ ${newPart} @@`
      : layout === "old"
        ? `@@ ${oldPart} @@`
        : `@@ ${oldPart} ${newPart} @@`;
  const dropped = layout === "new" ? "del" : layout === "old" ? "add" : null;
  const n = dropped ? lines.filter((l) => l.kind === dropped).length : 0;
  const hidden =
    n === 0
      ? ""
      : `${n} ${dropped === "del" ? "removed" : "added"} line${n === 1 ? "" : "s"} hidden in this layout`;
  return { text, hidden };
}

// splitRows pairs lines for the side-by-side layout: context on both
// sides, and each run of removals row by row with the additions after it.
export function splitRows(lines: DiffLine[]): Array<[DiffLine | null, DiffLine | null]> {
  const rows: Array<[DiffLine | null, DiffLine | null]> = [];
  let i = 0;
  while (i < lines.length) {
    if (lines[i].kind === "ctx") {
      rows.push([lines[i], lines[i]]);
      i += 1;
      continue;
    }
    const dels: DiffLine[] = [];
    const adds: DiffLine[] = [];
    while (i < lines.length && lines[i].kind === "del") dels.push(lines[i++]);
    while (i < lines.length && lines[i].kind === "add") adds.push(lines[i++]);
    for (let k = 0; k < Math.max(dels.length, adds.length); k++) {
      rows.push([dels[k] ?? null, adds[k] ?? null]);
    }
  }
  return rows;
}

const num = (n: number) => (n ? String(n) : "");

// The header's chip and ribbon states, as the review page names them
// (views.reviewChip, views.reviewRibbonSegs): a landed review is "landed";
// one whose land waits on an LGTM, its own or one below, "need"; else
// "ready". A ribbon segment is "landed", "ok" (has its LGTM) or "need".
export type ChipState = "ready" | "need" | "landed";
export function chipState(
  ids: string[],
  s: Pick<State, "current" | "approved" | "landed">,
): ChipState {
  if (s.landed[s.current]) return "landed";
  return landPlan(ids, s).blocker ? "need" : "ready";
}
export function segState(s: Pick<State, "approved" | "landed">, id: string): string {
  if (s.landed[id]) return "landed";
  return s.approved[id] ? "ok" : "need";
}
const SEG_WORDS: Record<string, string> = {
  ok: "approved",
  need: "needs an LGTM",
  landed: "landed",
};

// The chip's word per state (views.reviewChipWords).
export const CHIP_WORDS: Record<ChipState, string> = {
  need: "Needs LGTM",
  ready: "Approved",
  landed: "Landed",
};

// The demo's reviewer: who gives an LGTM in the meta row.
const REVIEWER = "rosa";

// The review page's icons (ui/views/icons.templ), 16px grid, stroked.
function Ico(props: { d: string; circle?: boolean; head?: boolean }) {
  return (
    <svg
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      stroke-width="1.5"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      {props.circle && <circle cx="8" cy="8" r="5.5" />}
      {props.head && <circle cx="8" cy="5.25" r="2.5" />}
      <path d={props.d} />
    </svg>
  );
}
const ICO_LAYERS = "M8 2.75l5.25 2.75L8 8.25 2.75 5.5zM2.75 9.25L8 12l5.25-2.75";
const ICO_FOLDER = "M1.75 3.75h3.5l1.5 1.5h7.5v7h-12.5z";
function ChipIcon(props: { state: ChipState }) {
  return (
    <>
      {props.state === "ready" && <Ico circle d="M5.75 8.25l1.5 1.5 3-3.5" />}
      {props.state === "need" && (
        <Ico head d="M3.25 13.5c.5-2.75 2.4-4.25 4.75-4.25s4.25 1.5 4.75 4.25" />
      )}
      {props.state === "landed" && (
        <svg
          viewBox="0 0 16 16"
          fill="none"
          stroke="currentColor"
          stroke-width="1.5"
          stroke-linecap="round"
          aria-hidden="true"
        >
          <circle cx="4" cy="3.5" r="1.75" />
          <circle cx="4" cy="12.5" r="1.75" />
          <circle cx="12" cy="10" r="1.75" />
          <path d="M4 5.25v5.5M4 5.25c0 2.75 2.75 4.75 6.25 4.75" />
        </svg>
      )}
    </>
  );
}

function prefersReducedMotion(): boolean {
  return (
    typeof window.matchMedia === "function" &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches
  );
}

function LayoutIcon(props: { mode: Layout }) {
  return (
    <svg
      viewBox="0 0 16 16"
      width="14"
      height="14"
      fill="none"
      stroke="currentColor"
      stroke-width="1.4"
      stroke-linecap="round"
      aria-hidden="true"
    >
      {props.mode === "unified" && (
        <>
          <line x1="2.5" y1="4.5" x2="13.5" y2="4.5" />
          <line x1="2.5" y1="8" x2="13.5" y2="8" />
          <line x1="2.5" y1="11.5" x2="13.5" y2="11.5" />
        </>
      )}
      {props.mode === "split" && (
        <>
          <rect x="2.3" y="3" width="11.4" height="10" rx="1" />
          <line x1="8" y1="3" x2="8" y2="13" />
        </>
      )}
      {props.mode === "new" && (
        <>
          <line x1="8" y1="3.5" x2="8" y2="12.5" />
          <line x1="3.5" y1="8" x2="12.5" y2="8" />
        </>
      )}
      {props.mode === "old" && <line x1="3.5" y1="8" x2="12.5" y2="8" />}
    </svg>
  );
}

// Code is one highlighted line; an empty line keeps its height.
function Code(props: { line: DiffLine | null }) {
  return (
    <Show when={props.line?.html} fallback={" "}>
      {(html) => <span innerHTML={html()} />}
    </Show>
  );
}

function RailHead(props: { label: string; children?: JSX.Element }) {
  return (
    <div class="hm-rv-head">
      <span>{props.label}</span>
      {props.children}
    </div>
  );
}

// top is the server-rendered top bar (the app's brand and breadcrumb),
// moved into the island's pane as is: it never changes.
export function ReviewPane(props: { reviews: HomeReview[]; top?: Node; beatMs?: number }) {
  const reviews = props.reviews;
  const ids = reviews.map((r) => r.id);
  // One state value, replaced whole on each action (the React pane's
  // reducer); the pane is small enough that no finer tracking is needed.
  const [st, setSt] = createSignal<State>(initial(ids));
  const set = (patch: (p: State) => Partial<State>) => setSt((p) => ({ ...p, ...patch(p) }));
  const [menuOpen, setMenuOpen] = createSignal(false);
  let touched = false;
  let timers: number[] = [];
  let menuRef: HTMLDivElement | undefined;
  let moreRef: HTMLButtonElement | undefined;

  const later = (fn: () => void, ms: number) => {
    timers.push(window.setTimeout(fn, ms));
  };
  onCleanup(() => timers.forEach((t) => window.clearTimeout(t)));

  const lgtm = () => {
    set((p) => (p.landed[p.current] ? {} : { approved: { ...p.approved, [p.current]: true } }));
  };

  // The approval beat: R2 gets its LGTM, unless the visitor is already
  // driving the demo.
  onMount(() => {
    const beat = window.setTimeout(
      () => {
        if (!touched) lgtm();
      },
      prefersReducedMotion() ? 0 : (props.beatMs ?? BEAT_MS),
    );
    onCleanup(() => window.clearTimeout(beat));
  });

  // The ··· menu closes on an outside press and on Escape (focus back on
  // its button).
  const onDown = (e: PointerEvent) => {
    if (menuOpen() && !menuRef?.contains(e.target as Node)) setMenuOpen(false);
  };
  const onKey = (e: KeyboardEvent) => {
    if (menuOpen() && e.key === "Escape") {
      setMenuOpen(false);
      moreRef?.focus();
    }
  };
  document.addEventListener("pointerdown", onDown);
  document.addEventListener("keydown", onKey);
  onCleanup(() => {
    document.removeEventListener("pointerdown", onDown);
    document.removeEventListener("keydown", onKey);
  });

  // act runs a visitor's action; from then on the beat leaves the demo alone.
  const act = (fn: () => void) => {
    touched = true;
    fn();
  };

  const plan = () => landPlan(ids, st());
  const review = () => reviews.find((r) => r.id === st().current) ?? reviews[0];
  const isLanded = () => !!st().landed[review().id];
  const isApproved = () => !!st().approved[review().id];
  const chip = () => chipState(ids, st());
  // The landed row's tail: which reviews landed in the same land.
  const landedWith = () => {
    const below = ids.slice(0, ids.indexOf(review().id)).filter((id) => st().landed[id]).length;
    if (below === 0) return "";
    return below === 1 ? "with the review below it" : `with the ${below} reviews below it`;
  };
  const parentOf = (id: string) => {
    const i = ids.indexOf(id);
    return i === 0 ? "main" : ids[i - 1];
  };

  const land = () => {
    const p = plan();
    if (st().landing || p.ids.length === 0) return;
    touched = true;
    set(() => ({ landing: true }));
    p.ids.forEach((id, n) =>
      later(() => set((p) => ({ landed: { ...p.landed, [id]: true } })), 120 + n * LAND_STEP_MS),
    );
    later(() => set(() => ({ landing: false })), 120 + p.ids.length * LAND_STEP_MS);
  };

  const reset = () => {
    timers.forEach((t) => window.clearTimeout(t));
    timers = [];
    touched = true;
    setMenuOpen(false);
    setSt(initial(ids));
    // The menu item that had focus is gone; hand it back to its button.
    moreRef?.focus();
  };

  const landLabel = () => (plan().ids.length > 1 ? `Land ${plan().ids.length} reviews` : "Land");
  const blockedWhy = () => {
    const p = plan();
    if (p.ids.length > 0 || !p.blocker) return null;
    return p.blocker === review().id ? "needs an LGTM" : `${p.blocker} needs an LGTM`;
  };
  const hunk = () => hunkHeader(review().lines, st().layout);
  const rowClass = (r: HomeReview, n: number) => {
    const c = ["hm-stack-item"];
    if (st().landed[r.id]) c.push("is-landed");
    if (st().approved[r.id] && !st().landed[r.id]) c.push("is-approved");
    if (r.id === st().current) c.push("is-current");
    if (n === reviews.length - 1) c.push("is-last");
    return c.join(" ");
  };
  const Size = (p: { adds: number; dels: number }) => (
    <>
      <span class="add">+{p.adds}</span>
      {p.dels > 0 && <span class="del">-{p.dels}</span>}
    </>
  );

  return (
    <div
      class={`hm-rp hm-console${isLanded() ? " is-landed" : isApproved() ? " has-lgtm" : ""}`}
      role="region"
      aria-label="Try the review page: pick a review, LGTM it, then land the stack"
    >
      {props.top}

      <div class="hm-rp-body">
        <div class="hm-rp-rail">
          <RailHead label="Navigate">
            <span class="count">1 files</span>
          </RailHead>
          <RailHead label="Stack">
            <span class="hm-rv-toggle">-</span>
          </RailHead>
          <div class="hm-stack hm-rp-stack" role="group" aria-label="Reviews in this stack">
            <div class="hm-stack-base">
              <span class="node" />
              <span class="name">main</span>
              <span class="dim">base</span>
            </div>
            <For each={reviews}>
              {(r, n) => (
                <button
                  type="button"
                  class={rowClass(r, n())}
                  aria-current={r.id === st().current ? "true" : undefined}
                  onClick={() => act(() => set(() => ({ current: r.id })))}
                >
                  <span class="node" />
                  <span class="line">
                    <span class="id">{r.id}</span>
                    <span>{st().landed[r.id] ? "landed" : "open"}</span>
                    <Show when={st().approved[r.id] && !st().landed[r.id]}>
                      <span class="lgtm">LGTM</span>
                    </Show>
                    <span class="size">
                      <Size adds={r.adds} dels={r.dels} />
                    </span>
                  </span>
                  <span class="title">{r.title}</span>
                </button>
              )}
            </For>
          </div>
          <div style={{ "border-top": "1px solid var(--c-line-strong)" }}>
            <RailHead label="Files">
              <span class="count">1 · vs {parentOf(review().id)}</span>
            </RailHead>
          </div>
          <div
            class="hm-mono"
            style={{
              display: "flex",
              "align-items": "center",
              gap: "8px",
              padding: "10px 12px",
              "font-size": "12px",
            }}
          >
            <Show
              when={review().status === "added"}
              fallback={
                <span
                  style={{
                    "font-size": "10px",
                    color: "var(--c-amber)",
                    border: "1px solid rgba(245,185,90,0.4)",
                    padding: "0 4px",
                  }}
                >
                  M
                </span>
              }
            >
              <span
                style={{
                  "font-size": "10px",
                  color: "var(--c-add)",
                  border: "1px solid rgba(106,210,141,0.4)",
                  padding: "0 4px",
                }}
              >
                A
              </span>
            </Show>
            <span style={{ color: "var(--c-ink80)" }}>{review().path.split("/").pop()}</span>
            <span style={{ color: "var(--c-ink38)" }}>
              {review().path.split("/").slice(0, -1).join("/")}/
            </span>
            <span style={{ "margin-left": "auto", color: "var(--c-add)" }}>
              +{review().adds}
              {review().dels > 0 && (
                <span style={{ color: "var(--c-del)", "margin-left": "4px" }}>
                  -{review().dels}
                </span>
              )}
            </span>
          </div>
          <div style={{ "border-top": "1px solid var(--c-line-strong)" }}>
            <RailHead label="Comments">
              <span class="count">{review().comment ? "0 open · 1 resolved" : "0 open"}</span>
            </RailHead>
          </div>
          <div
            style={{
              padding: "10px 12px",
              display: "flex",
              "flex-direction": "column",
              gap: "4px",
            }}
          >
            <Show
              when={review().comment}
              fallback={
                <div class="hm-mono" style={{ "font-size": "11px", color: "var(--c-ink38)" }}>
                  No comments
                </div>
              }
            >
              {(c) => (
                <>
                  <div
                    class="hm-mono"
                    style={{
                      display: "flex",
                      "justify-content": "space-between",
                      "font-size": "11px",
                      color: "var(--c-ink65)",
                    }}
                  >
                    <span>{c().where}</span>
                    <span style={{ color: "var(--c-ink38)" }}>resolved</span>
                  </div>
                  <div style={{ "font-size": "12px", color: "var(--c-ink50)" }}>{c().body}</div>
                </>
              )}
            </Show>
          </div>
        </div>

        <div class="hm-rp-main">
          <div class="hm-rp-header">
            <div class="hm-rp-rib">
              <span class="hm-rp-ribstack">
                <Ico d={ICO_LAYERS} />
                add-billing
              </span>
              <span class="hm-rp-ribsegs" role="group" aria-label="Reviews in this stack">
                <For each={reviews}>
                  {(r) => (
                    <button
                      type="button"
                      class={`hm-rp-ribseg is-${segState(st(), r.id)}${
                        r.id === st().current ? " is-current" : ""
                      }`}
                      aria-label={`${r.id} ${r.title}, ${SEG_WORDS[segState(st(), r.id)]}`}
                      title={`${r.id} ${r.title}, ${SEG_WORDS[segState(st(), r.id)]}`}
                      aria-current={r.id === st().current ? "true" : undefined}
                      onClick={() => act(() => set(() => ({ current: r.id })))}
                    />
                  )}
                </For>
              </span>
              <span class="hm-rp-pos hm-mono">
                <b>{ids.indexOf(review().id) + 1}</b> of {ids.length}
              </span>
            </div>
            <div class="hm-rp-head">
              <span class="hm-rp-chip" data-state={chip()}>
                <ChipIcon state={chip()} />
                {CHIP_WORDS[chip()]}
              </span>
              <div class="hm-rp-title">
                <span class="hm-rp-tid">{review().id}</span>
                {review().title}
              </div>
              <span class="hm-rp-browse hm-mono">
                <Ico d={ICO_FOLDER} />
                Browse files
              </span>
              <div class="hm-rp-meta">
                <span class="hm-rp-person">
                  <span class="hm-rp-av" aria-hidden="true">
                    A
                  </span>
                  acme
                  <span class="age">Sep 24</span>
                </span>
                <Show when={isApproved()}>
                  <span class="hm-rp-lgtm">
                    <svg
                      viewBox="0 0 16 16"
                      fill="none"
                      stroke="currentColor"
                      stroke-width="1.75"
                      stroke-linecap="round"
                      stroke-linejoin="round"
                      aria-hidden="true"
                    >
                      <path d="M3 8.5l3.5 3.5L13 4.5" />
                    </svg>
                    LGTM
                    <span class="hm-rp-av" aria-hidden="true">
                      R
                    </span>
                    <span class="who">{REVIEWER}</span>
                  </span>
                </Show>
                <span class="hm-rp-size hm-mono">
                  <span>1 file</span>
                  <Size adds={review().adds} dels={review().dels} />
                </span>
              </div>
              <Show when={isLanded()}>
                <div class="hm-rp-notices">
                  <div class="hm-rp-notice">
                    <span class="ico">
                      <ChipIcon state="landed" />
                    </span>
                    <span class="txt">
                      Landed <b>just now</b> by <b>acme</b>
                      <Show when={landedWith()}>
                        <span class="dim"> · {landedWith()}</span>
                      </Show>
                    </span>
                    <span class="hm-rp-browse hm-mono">See in history</span>
                  </div>
                </div>
              </Show>
            </div>
          </div>
          <div style={{ margin: "0 28px", "border-top": "1px solid var(--c-line)" }} />
          <div
            style={{
              display: "flex",
              "align-items": "center",
              "justify-content": "space-between",
              padding: "14px 28px 12px",
            }}
          >
            <div class="hm-rp-seg" role="group" aria-label="Diff layout">
              <For each={LAYOUTS}>
                {(o) => (
                  <button
                    type="button"
                    class="hm-rp-tool"
                    aria-pressed={st().layout === o.value ? "true" : "false"}
                    aria-label={o.title}
                    title={o.title}
                    onClick={() => act(() => set(() => ({ layout: o.value })))}
                  >
                    <LayoutIcon mode={o.value} />
                  </button>
                )}
              </For>
            </div>
            <div class="hm-mono" style={{ display: "flex", gap: "8px", "font-size": "12px" }}>
              <button
                type="button"
                class="hm-rp-textbtn"
                onClick={() => act(() => set(() => ({ collapsed: true })))}
              >
                Collapse all
              </button>
              <button
                type="button"
                class="hm-rp-textbtn"
                onClick={() => act(() => set(() => ({ collapsed: false })))}
              >
                Expand all
              </button>
            </div>
          </div>
          <div class="hm-rp-file">
            <button
              type="button"
              class="hm-rp-filehead hm-mono"
              aria-expanded={st().collapsed ? "false" : "true"}
              onClick={() => act(() => set((p) => ({ collapsed: !p.collapsed })))}
            >
              <span style={{ color: "var(--c-blue)", width: "8px" }}>
                {st().collapsed ? "+" : "-"}
              </span>
              <span style={{ color: "var(--c-ink95)" }}>{review().path}</span>
              <span
                style={{
                  "margin-left": "auto",
                  "font-size": "10px",
                  "letter-spacing": "0.1em",
                  color: "var(--c-ink50)",
                  "text-transform": "uppercase",
                }}
              >
                {review().status}
              </span>
              <span style={{ "font-size": "11px" }}>
                <span style={{ color: "var(--c-add)" }}>+{review().adds}</span>
                {review().dels > 0 && (
                  <span style={{ color: "var(--c-del)", "margin-left": "6px" }}>
                    -{review().dels}
                  </span>
                )}
              </span>
            </button>
            <Show when={!st().collapsed}>
              <div class="hm-mono hm-rp-hunk">
                {hunk().text}
                <Show when={hunk().hidden}>
                  <span class="hm-rp-hunk-hidden">· {hunk().hidden}</span>
                </Show>
              </div>
              <div class={`hm-code hm-rp-code is-${st().layout}`}>
                <Show
                  when={st().layout === "split"}
                  fallback={
                    <For
                      each={review().lines.filter(
                        (l) =>
                          !(st().layout === "new" && l.kind === "del") &&
                          !(st().layout === "old" && l.kind === "add"),
                      )}
                    >
                      {(l) => (
                        <div class="cl">
                          <span class="gn">{st().layout === "new" ? "" : num(l.old)}</span>
                          <span class="gn gn-new">{st().layout === "old" ? "" : num(l.new)}</span>
                          <span class="cc" data-kind={l.kind}>
                            <Code line={l} />
                          </span>
                        </div>
                      )}
                    </For>
                  }
                >
                  <For each={splitRows(review().lines)}>
                    {([l, r]) => (
                      <div class="cl">
                        <span class="gn">{l ? num(l.old) : ""}</span>
                        <span class="cc" data-kind={l ? l.kind : "empty"}>
                          <Code line={l} />
                        </span>
                        <span class="gn">{r ? num(r.new) : ""}</span>
                        <span class="cc" data-kind={r ? r.kind : "empty"}>
                          <Code line={r} />
                        </span>
                      </div>
                    )}
                  </For>
                </Show>
              </div>
            </Show>
          </div>
          <div style={{ height: "22px" }} />

          <div class="hm-rp-bar">
            <div
              class="hm-mono"
              style={{
                display: "flex",
                "align-items": "center",
                gap: "14px",
                "font-size": "12px",
                color: "var(--c-ink80)",
              }}
            >
              <span style={{ display: "flex" }}>
                <span
                  style={{
                    border: "1px solid var(--c-line-strong)",
                    padding: "7px 10px",
                    "border-radius": "4px 0 0 4px",
                  }}
                >
                  Patch <b style={{ "font-weight": "600" }}>{review().patch}</b> of {review().patch}{" "}
                  <span style={{ color: "var(--c-ink38)" }}>▾</span>
                </span>
                <span
                  style={{
                    border: "1px solid var(--c-line-strong)",
                    "border-left": "0",
                    padding: "7px 10px",
                    color: "var(--c-ink50)",
                    "border-radius": "0 4px 4px 0",
                  }}
                >
                  {ids.indexOf(review().id) === 0 ? "vs base " : "vs parent "}
                  <b style={{ color: "var(--c-ink80)", "font-weight": "600" }}>
                    {parentOf(review().id)}
                  </b>{" "}
                  <span style={{ color: "var(--c-ink38)" }}>▾</span>
                </span>
              </span>
              <span style={{ width: "1px", height: "18px", background: "var(--c-line-strong)" }} />
              <span
                style={{ color: isApproved() ? "var(--c-add)" : "var(--c-ink50)" }}
                aria-live="polite"
              >
                {isApproved() ? "✓ 1 LGTM" : "0 LGTM"}{" "}
                <span style={{ color: "var(--c-ink38)" }}>▾</span>
              </span>
            </div>
            <div class="hm-mono hm-rp-actions">
              <Show
                when={!isLanded()}
                fallback={
                  <span class="hm-rp-status" role="status">
                    Landed in main
                  </span>
                }
              >
                <Show when={blockedWhy()}>
                  {(why) => (
                    <span class="hm-rp-blocked">
                      blocked: <span class="why">{why()}</span>
                    </span>
                  )}
                </Show>
                <div class="hm-rp-menuwrap" ref={menuRef}>
                  <button
                    ref={moreRef}
                    type="button"
                    class="rv-more hm-rp-btn"
                    aria-label="More actions"
                    aria-haspopup="menu"
                    aria-expanded={menuOpen() ? "true" : "false"}
                    onClick={() => setMenuOpen((o) => !o)}
                  >
                    ···
                  </button>
                  <Show when={menuOpen()}>
                    <div class="hm-rp-menu" role="menu">
                      <button
                        type="button"
                        role="menuitem"
                        onClick={reset}
                        ref={(el) => queueMicrotask(() => el.focus({ preventScroll: true }))}
                      >
                        Reset demo
                      </button>
                    </div>
                  </Show>
                </div>
                <button
                  type="button"
                  class={`hm-rp-btn${
                    !isApproved()
                      ? ""
                      : plan().ids.length > 0 && !st().landing
                        ? " primary hm-land"
                        : ""
                  }`}
                  disabled={plan().ids.length === 0 || st().landing}
                  onClick={land}
                >
                  {st().landing ? "Landing…" : landLabel()}
                </button>
                <Show
                  when={isApproved()}
                  fallback={
                    <button type="button" class="hm-rp-btn primary" onClick={() => act(lgtm)}>
                      LGTM
                    </button>
                  }
                >
                  <span class="hm-rp-given">✓ LGTM</span>
                </Show>
              </Show>
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}
