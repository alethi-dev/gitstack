// Rail refresh: the review page's left rail (the Comments section's counts
// and thread links, the Files section's comment pills) is server-rendered,
// while comments change in the diff-viewer island. The Comments section
// re-fetches itself as server HTML (hx-get, views.ReviewRailRefresh) on
// THREADS_CHANGED_EVENT from <body>; this module decides when to fire it.
import type { AggregateReview } from "../shared/api-types";

// Mirrors views.ReviewThreadsChangedEvent.
export const THREADS_CHANGED_EVENT = "gs-review-threads-changed";

// threadsFingerprint is everything in the aggregate the rail renders from:
// each comment's thread, placement, resolved state, and text (the rail shows
// a snippet), plus the stack's other threads. It moves on a new comment,
// reply, resolve, reopen, edit, or delete, and stays put on unrelated
// changes (an LGTM, a reviewer), so those cost no rail request.
export function threadsFingerprint(a: AggregateReview): string {
  const comments = (a.comments ?? []).map((c) => [
    c.comment_id,
    c.parent_id ?? "",
    c.thread?.resolved ? 1 : 0,
    c.edited ? 1 : 0,
    c.body,
    c.display?.status ?? "",
    c.display?.file ?? "",
    c.display?.start_line ?? 0,
    c.display?.end_line ?? 0,
  ]);
  const stack = (a.stack_threads ?? []).map((t) => [t.comment_id, t.resolved ? 1 : 0]);
  return JSON.stringify([comments, stack]);
}

// createRailRefresher returns a function to call with each aggregate the
// page's islands share. The first one only records a baseline (the server
// rendered the rail from the same data); each later one whose threads
// differ fires the refresh event once.
export function createRailRefresher(
  fire: () => void = () => document.body?.dispatchEvent(new CustomEvent(THREADS_CHANGED_EVENT)),
): (a: AggregateReview | undefined) => void {
  let last: string | undefined;
  return (a) => {
    if (!a) return;
    const next = threadsFingerprint(a);
    if (last !== undefined && next !== last) fire();
    last = next;
  };
}
