// localStorage-backed comment drafts. Writes are debounced 200ms and
// coalesced per key; cleared on successful submit. The key scheme:
//
//   gs:draft:v1:${repo}:${reviewId}:${patchsetNum}:${kind}:${ref}
//
// where kind ∈ {compose, reply}. ref is the anchor identity for compose
// (commit_sha:file:start-end) or the root comment ULID for reply. repo
// contains a "/" but never a ":", so the fixed-position segments are
// recoverable by splitting on ":".

import type { Anchor, Draft } from "./api-types";
import { emitDraftChanged } from "./draftBus";

const PREFIX = "gs:draft:v1:";
const DEBOUNCE_MS = 200;

interface PendingWrite {
  timer: ReturnType<typeof setTimeout>;
  draft: Draft;
}

// Debounced writes that have not reached localStorage yet. This is the newest
// text the user typed, so it is also what load() must return: an editor that
// remounts inside the debounce window (the comment overlay rebuilds whenever
// the review aggregate notifies) would otherwise come back holding text up to
// 200ms stale.
const pending = new Map<string, PendingWrite>();

// In-memory mirror of every persisted draft, so listForReview (run on each
// draft-changed nudge, i.e. per debounced keystroke) never walks and parses
// all of localStorage (#283). One scan builds it on first use; this module's
// writes and clears keep it current, and so do other tabs' writes (storage
// events). localStorage stays the source of truth: load() reads it directly.
let index: Map<string, Draft> | null = null;

function parseDraft(raw: string | null): Draft | null {
  if (raw === null) return null;
  try {
    return JSON.parse(raw) as Draft;
  } catch {
    return null;
  }
}

function draftIndex(): Map<string, Draft> {
  if (index !== null) return index;
  const built = new Map<string, Draft>();
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i);
      if (k === null || !k.startsWith(PREFIX)) continue;
      const draft = parseDraft(localStorage.getItem(k));
      if (draft !== null) built.set(k, draft);
    }
  } catch {
    // storage disabled: nothing persisted to list
  }
  index = built;
  return built;
}

/** Drop the in-memory index so the next list rescans storage. For tests
 *  that write localStorage directly. */
export function resetDraftIndex(): void {
  index = null;
}

function writeNow(key: string, draft: Draft): void {
  try {
    localStorage.setItem(key, JSON.stringify(draft));
    index?.set(key, draft);
  } catch {
    // quota exceeded or storage disabled — silently keep the in-memory
    // signal as the source of truth; the draft just won't survive reload.
  }
  // Emit AFTER the write so a re-count sees the persisted draft (the count
  // reads localStorage, which is only current once the debounce flushes).
  emitForKey(key);
}

// Notify the publish-all indicator that this review's draft set changed.
// repo/reviewId are the fixed segments of the key (repo has no ":").
function emitForKey(key: string): void {
  const parts = key.split(":");
  const repo = parts[3];
  const reviewId = parts[4];
  if (repo !== undefined && reviewId !== undefined) {
    emitDraftChanged(repo, reviewId);
  }
}

export function keyForCompose(
  repo: string,
  reviewId: string,
  patchsetNum: number,
  anchor: Anchor,
): string {
  const sha = anchor.commit_sha ?? "";
  const file = anchor.file ?? "";
  const start = anchor.start_line ?? 0;
  const end = anchor.end_line ?? start;
  // The old side's key keeps its own spelling; the new side's is the one
  // drafts have always been saved under.
  const ref = `${sha}:${file}:${anchor.side === "old" ? "old:" : ""}${start}-${end}`;
  return `${PREFIX}${repo}:${reviewId}:${patchsetNum}:compose:${ref}`;
}

export function keyForReply(
  repo: string,
  reviewId: string,
  patchsetNum: number,
  rootCommentId: string,
): string {
  return `${PREFIX}${repo}:${reviewId}:${patchsetNum}:reply:${rootCommentId}`;
}

export function save(key: string, draft: Draft): void {
  const existing = pending.get(key);
  if (existing !== undefined) clearTimeout(existing.timer);
  const timer = setTimeout(() => {
    pending.delete(key);
    writeNow(key, draft);
  }, DEBOUNCE_MS);
  pending.set(key, { timer, draft });
}

// flush persists every debounced draft right now. Registered on pagehide
// below; also exported so callers with a better moment can force it.
export function flush(): void {
  if (pending.size === 0) return;
  // Snapshot first: writeNow notifies draft-count subscribers, which may
  // save() or clear() re-entrantly.
  const queued = Array.from(pending.entries());
  pending.clear();
  for (const [key, write] of queued) {
    clearTimeout(write.timer);
    writeNow(key, write.draft);
  }
}

// The debounce window is small but it is exactly where a reader is still
// typing, and a page that goes away inside it drops the text on the floor.
// pagehide is the one event that fires for all three exits — reload, boosted
// navigation, and tab close — including when the page enters the bfcache.
if (typeof window !== "undefined") {
  window.addEventListener("pagehide", flush);
  // Another tab saved, cleared, or published a draft: mirror it and nudge
  // this tab's draft count.
  window.addEventListener("storage", (e) => {
    if (e.key === null) {
      index = null; // storage.clear()
      return;
    }
    if (!e.key.startsWith(PREFIX)) return;
    if (index !== null) {
      const draft = parseDraft(e.newValue);
      if (draft === null) index.delete(e.key);
      else index.set(e.key, draft);
    }
    emitForKey(e.key);
  });
}

export function load(key: string): Draft | null {
  const queued = pending.get(key);
  if (queued !== undefined) return queued.draft;
  return parseDraft(localStorage.getItem(key));
}

export function clear(key: string): void {
  const existing = pending.get(key);
  if (existing !== undefined) {
    clearTimeout(existing.timer);
    pending.delete(key);
  }
  localStorage.removeItem(key);
  index?.delete(key);
  emitForKey(key);
}

// Every persisted draft for one review patchset; a draft with a newer
// debounced write pending reports that text.
export function listForReview(repo: string, reviewId: string, patchsetNum: number): Draft[] {
  const prefix = `${PREFIX}${repo}:${reviewId}:${patchsetNum}:`;
  const out: Draft[] = [];
  for (const [k, draft] of draftIndex()) {
    if (!k.startsWith(prefix)) continue;
    out.push(pending.get(k)?.draft ?? draft);
  }
  return out;
}
