// Comment navigation: resolving a left-rail shortcut (#comment-<id> /
// #review-comments) or a review-bar jump to its thread and bringing it into
// view, expanding the review-comments section, the owning file, or the
// thread itself first when needed. Placement (scroll spot, ring, focus) lives
// in threadJump.ts.
import type { CommentThread } from "./comments";
import { flashThread, placeThread } from "./threadJump";

// Run step() once per animation frame until it returns true or the budget is
// spent — used to wait out async section-expand / file-fetch / Solid render
// before scrolling to an element that doesn't exist yet.
export function pollFrames(step: () => boolean, maxTries: number) {
  let tries = 0;
  const tick = () => {
    if (step()) return;
    if (tries++ < maxTries && typeof requestAnimationFrame === "function") {
      requestAnimationFrame(tick);
    }
  };
  if (typeof requestAnimationFrame === "function") requestAnimationFrame(tick);
  else tick();
}

export interface CommentNav {
  handleCommentTarget: (hash: string | null | undefined) => void;
  // revealThread brings one thread into view the way every jump does: expand
  // what hides it, scroll it to the jump spot, ring it, and focus its header.
  revealThread: (rootId: string) => void;
}

// createCommentNav builds the thread navigation shared by the rail's comment
// shortcuts and the review bar's open-thread jump. threadById looks a root
// comment up in the current placement; expandReviewComments opens the
// (default-collapsed) review-comments section; expandFile un-collapses one
// file so its diff (and the thread overlay) can render and fetch;
// prepareThread un-hides the thread itself (a collapsed thread, a focus-mode
// marker); growRoom adds space after the diff so the last threads can reach
// the jump spot too.
export function createCommentNav(opts: {
  threadById: (rootId: string) => CommentThread | undefined;
  expandReviewComments: () => void;
  expandFile: (file: string) => void;
  prepareThread?: (thread: CommentThread) => void;
  growRoom?: (px: number) => void;
}): CommentNav {
  let cancelPlacement: () => void = () => {};
  const land = (el: HTMLElement) => {
    cancelPlacement();
    cancelPlacement = placeThread(el, { growRoom: opts.growRoom });
    flashThread(el);
  };
  // Wait for the thread's element (the section expanding, the file fetching,
  // Solid rendering), then land on it. An inline thread's file is lazily
  // loaded when it nears the viewport, so if the thread hasn't rendered after
  // a few frames, bring the file header into view to start that fetch.
  const revealThread = (rootId: string) => {
    if (typeof document === "undefined") return;
    const thread = opts.threadById(rootId);
    if (thread?.inline && thread.file) {
      opts.expandFile(thread.file);
    } else {
      opts.expandReviewComments();
    }
    if (thread) opts.prepareThread?.(thread);
    let tries = 0;
    let nudged = false;
    pollFrames(() => {
      const el = document.querySelector<HTMLElement>(`[data-root-id="${CSS.escape(rootId)}"]`);
      if (el) {
        land(el);
        return true;
      }
      if (!nudged && ++tries > 3 && thread?.inline && thread.file) {
        const fileEl = document.getElementById(`file-${thread.file}`);
        if (fileEl) {
          fileEl.scrollIntoView({ block: "start" });
          nudged = true;
        }
      }
      return false;
    }, 120);
  };
  // The left-rail "Comments" shortcuts target #comment-<id> (one per thread,
  // inline or review-wide) and #review-comments (the whole section).
  const commentPrefix = "#comment-";
  const handleCommentTarget = (hash: string | null | undefined) => {
    if (!hash) return;
    if (hash === "#review-comments") {
      opts.expandReviewComments();
      return;
    }
    if (!hash.startsWith(commentPrefix)) return;
    revealThread(decodeURIComponent(hash.slice(commentPrefix.length)));
  };
  return { handleCommentTarget, revealThread };
}
