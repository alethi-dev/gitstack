// Open-thread jump for the review bar: "p ‹ 1 of 3 open › n". The
// DiffViewer owns the live comment threads, so it renders this control and
// portals it into the bar's [data-thread-nav-slot]. Jumping reuses the rail's
// comment navigation (commentNav.ts), which expands a collapsed file or the
// review-comments section before scrolling the thread into view.
import { Show, createMemo, createSignal, onCleanup } from "solid-js";
import { isTypingTarget } from "../shared/keyboard";
import { threadLine, type CommentThread, type PlacedThreads } from "./comments";

// openThreadOrder lists the unresolved threads in reading order: review-wide
// threads first, then inline threads by file (in the diff's file order) and
// the line they render under, then any outdated ones.
export function openThreadOrder(placed: PlacedThreads, fileOrder: string[]): CommentThread[] {
  const fileIndex = new Map(fileOrder.map((f, i) => [f, i]));
  const open = (t: CommentThread) => !(t.comments[0]?.thread?.resolved ?? false);
  const inline = [...placed.inline.values()].flat().filter(open);
  inline.sort((a, b) => {
    const fa = fileIndex.get(a.file ?? "") ?? Number.MAX_SAFE_INTEGER;
    const fb = fileIndex.get(b.file ?? "") ?? Number.MAX_SAFE_INTEGER;
    if (fa !== fb) return fa - fb;
    return (threadLine(a) ?? 0) - (threadLine(b) ?? 0);
  });
  return [...placed.review.filter(open), ...inline, ...placed.outdated.filter(open)];
}

export interface ThreadNavProps {
  threads: () => CommentThread[];
  onJump: (rootId: string) => void;
}

// ThreadNav renders the prev/next control and binds the p/n shortcuts
// (ignored while typing, and with any modifier held). The label between the
// buttons has a fixed width per bar step (review-bar.css), so the buttons
// never move when it changes from "3 open" to "1 of 3 open".
export function ThreadNav(props: ThreadNavProps) {
  const [currentId, setCurrentId] = createSignal<string | null>(null);
  const total = () => props.threads().length;
  // Position of the last thread jumped to, or -1 before the first jump (or
  // once that thread is resolved and leaves the list).
  const index = createMemo(() => {
    const id = currentId();
    return id ? props.threads().findIndex((t) => t.rootId === id) : -1;
  });

  const jump = (delta: 1 | -1) => {
    const list = props.threads();
    if (list.length === 0) return;
    const at = index();
    const next =
      at < 0 ? (delta > 0 ? 0 : list.length - 1) : (at + delta + list.length) % list.length;
    const target = list[next];
    setCurrentId(target.rootId);
    props.onJump(target.rootId);
  };

  if (typeof window !== "undefined") {
    const onKeydown = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey || isTypingTarget(e.target)) return;
      if (e.key === "n") {
        e.preventDefault();
        jump(1);
      } else if (e.key === "p") {
        e.preventDefault();
        jump(-1);
      }
    };
    window.addEventListener("keydown", onKeydown);
    onCleanup(() => window.removeEventListener("keydown", onKeydown));
  }

  const position = () => (index() < 0 ? null : index() + 1);

  return (
    <Show when={total() > 0}>
      <nav class="rv-tnav" aria-label="Open threads" data-testid="thread-nav">
        <button
          type="button"
          class="rv-tnav-btn"
          data-testid="thread-prev"
          title="Previous open thread (p)"
          aria-label="Previous open thread"
          aria-keyshortcuts="p"
          onClick={() => jump(-1)}
        >
          <span class="kb bw-full" aria-hidden="true">
            p
          </span>
          <span aria-hidden="true">‹</span>
        </button>
        <span class="rv-tnav-label" data-testid="thread-nav-label" aria-live="polite">
          <Show
            when={position()}
            fallback={
              <>
                <span class="bw-full">{total()} open</span>
                <span class="bw-short">{total()}</span>
              </>
            }
          >
            {(n) => (
              <>
                <span class="bw-full">
                  {n()} of {total()} open
                </span>
                <span class="bw-short">
                  {n()}/{total()}
                </span>
              </>
            )}
          </Show>
        </span>
        <button
          type="button"
          class="rv-tnav-btn"
          data-testid="thread-next"
          title="Next open thread (n)"
          aria-label="Next open thread"
          aria-keyshortcuts="n"
          onClick={() => jump(1)}
        >
          <span aria-hidden="true">›</span>
          <span class="kb bw-full" aria-hidden="true">
            n
          </span>
        </button>
      </nav>
    </Show>
  );
}
