// The server resources the review page's islands share. Each is defined once
// here, pairing its URL with the server events that mean it changed, so every
// island that reads or mutates one builds the identical resource: the store
// is URL-keyed, and agreeing on the address IS the cross-island contract (a
// mutation saved by one island re-renders the others).
import type { AggregateReview, Comment } from "./api-types";
import type { SSEEventName } from "./sse";
import { resource } from "./store";

// The review-aggregate URL, per viewed patchset: comment placement depends on
// the patchset, so each one is its own resource.
export function reviewAggregateURL(repo: string, reviewId: string, patchset: number): string {
  return `/api/v1/repos/${repo}/reviews/${reviewId}?view_patchset=${patchset}`;
}

// The review aggregate changes on any event on the review, and on its
// branch's events when the branch is known: sibling reviews' state moves
// stack-prefix landing.
export const aggregate = (repo: string, id: string, patchset: number, branch?: string) =>
  resource<AggregateReview>({
    url: reviewAggregateURL(repo, id, patchset),
    repo,
    topics: [`review:${repo}:${id}`, ...(branch ? [`branch:${repo}:${branch}`] : [])],
  });

export function prCommentsURL(repo: string, reviewId: string): string {
  return `/${repo}/reviews/${reviewId}/pr-comments`;
}

// The events that can change a PR-synced review's mirrored GitHub comments.
// The webhook receiver publishes comment.created for every synced GitHub
// comment, review, or inline comment change (publishSyncedCommentActivity);
// write-backs from this tab refresh directly. hello covers a gap: a stream
// (re)connect may have missed events.
export const PR_COMMENT_EVENTS: readonly SSEEventName[] = [
  "comment.created",
  "comment.edited",
  "comment.deleted",
  "hello",
];

// The mirrored GitHub comments live outside the native aggregate, so the
// aggregate refetch never sees them: only comment events (#282) refresh them.
export const prComments = (repo: string, id: string) =>
  resource<Comment[]>({
    url: prCommentsURL(repo, id),
    repo,
    topics: [`review:${repo}:${id}`],
    events: PR_COMMENT_EVENTS,
  });
