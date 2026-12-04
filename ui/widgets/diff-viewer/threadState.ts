// Per-thread view state for the comment overlay: which threads are collapsed
// and which have an open reply editor.
//
// This state deliberately does NOT live inside CommentThreadView. A thread
// object is rebuilt by groupThreads() whenever its content changes (a reply,
// an edit, a resolve; reuseThreads keeps only untouched threads), and Solid's
// <For> is reference-keyed — so a new object tears down and rebuilds its
// CommentThreadView, and any signal held inside one is destroyed and reseeded
// with it. That is how a review event used to close a reviewer's open reply
// editor mid-typing, back when every notification rebuilt every thread.
//
// Keyed by the thread's root comment id (stable domain identity) and held by
// the DiffViewer, the state survives any number of re-renders, the same way
// composeAt and expandedMarkers already do.

import { createEffect, createSignal } from "solid-js";
import type { CommentThread } from "./comments";

// Per-comment edit state, keyed by comment id. Same reasoning as the thread
// state above: EditDelete is rebuilt along with its thread, and an edit draft
// is not persisted anywhere, so a component-local signal meant an unrelated
// event silently discarded whatever the author had retyped.
export interface CommentEditState {
  /** Whether this comment's edit form is open. */
  editing(commentId: string): boolean;
  /** The in-progress edit text; empty when the form is closed. */
  editDraft(commentId: string): string;
  openEdit(commentId: string, body: string): void;
  setEditDraft(commentId: string, body: string): void;
  closeEdit(commentId: string): void;
}

export interface ThreadUIState extends CommentEditState {
  /** Whether the thread's body is hidden. Defaults to "collapsed iff resolved". */
  collapsed(thread: CommentThread): boolean;
  toggleCollapsed(thread: CommentThread): void;
  /** Whether the thread's reply editor is open. */
  replying(thread: CommentThread): boolean;
  setReplying(thread: CommentThread, open: boolean): void;
}

function isResolved(thread: CommentThread): boolean {
  return thread.comments[0]?.thread.resolved ?? false;
}

// createThreadUIState owns the overlay's per-thread state for the life of the
// island. `threads` is the current thread list; it is read reactively to spot
// resolve transitions.
export function createThreadUIState(threads: () => CommentThread[]): ThreadUIState {
  // Explicit collapse choices only. A thread with no entry falls back to the
  // resolved-derived default, which is what the per-thread signal used to seed
  // itself with.
  const [collapsed, setCollapsed] = createSignal<ReadonlyMap<string, boolean>>(new Map());
  const [replying, setReplying] = createSignal<ReadonlySet<string>>(new Set());
  // Open edit forms, comment id -> in-progress text. Membership is "the form
  // is open", so there is no separate editing flag to keep in sync.
  const [edits, setEdits] = createSignal<ReadonlyMap<string, string>>(new Map());

  const isCollapsed = (thread: CommentThread) =>
    collapsed().get(thread.rootId) ?? isResolved(thread);

  // Resolving a thread minimizes it and drops its reply editor. Previously a
  // per-component effect; it moves here with the state it writes, so the
  // transition is tracked once per thread rather than once per mount of that
  // thread's view. A thread that first appears already resolved is not a
  // transition: the default above already renders it collapsed.
  let seen = new Map<string, boolean>();
  createEffect(() => {
    const next = new Map<string, boolean>();
    const justResolved: string[] = [];
    for (const t of threads()) {
      const resolved = isResolved(t);
      next.set(t.rootId, resolved);
      if (resolved && seen.get(t.rootId) === false) justResolved.push(t.rootId);
    }
    seen = next;
    if (justResolved.length === 0) return;
    setCollapsed((prev) => {
      const m = new Map(prev);
      for (const id of justResolved) m.set(id, true);
      return m;
    });
    setReplying((prev) => {
      const s = new Set(prev);
      for (const id of justResolved) s.delete(id);
      return s;
    });
  });

  return {
    collapsed: isCollapsed,
    toggleCollapsed(thread) {
      const nextValue = !isCollapsed(thread);
      setCollapsed((prev) => new Map(prev).set(thread.rootId, nextValue));
    },
    replying(thread) {
      return replying().has(thread.rootId);
    },
    setReplying(thread, open) {
      setReplying((prev) => {
        const s = new Set(prev);
        if (open) s.add(thread.rootId);
        else s.delete(thread.rootId);
        return s;
      });
    },
    editing(commentId) {
      return edits().has(commentId);
    },
    editDraft(commentId) {
      return edits().get(commentId) ?? "";
    },
    openEdit(commentId, body) {
      setEdits((prev) => new Map(prev).set(commentId, body));
    },
    setEditDraft(commentId, body) {
      setEdits((prev) => new Map(prev).set(commentId, body));
    },
    closeEdit(commentId) {
      setEdits((prev) => {
        if (!prev.has(commentId)) return prev;
        const m = new Map(prev);
        m.delete(commentId);
        return m;
      });
    },
  };
}
