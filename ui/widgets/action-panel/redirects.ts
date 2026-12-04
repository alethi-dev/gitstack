// Page URLs the panel navigates to, and where it sends the viewer after an
// abandon removes the review from the stack. (A land keeps the viewer on the review.)
// Pure URL computation over the manifest snapshot taken before the mutation
// (`before`) and the response aggregate — no DOM or fetch here.
import type { AggregateReview, BranchManifest } from "../shared/api-types";

// repoPageURL is the repo home, each path segment encoded.
export function repoPageURL(repo: string): string {
  return "/" + repo.split("/").map(encodeURIComponent).join("/");
}

// reviewPageURL is a review's page, or one of its patches when patch is set.
export function reviewPageURL(repo: string, id: string, patch?: number): string {
  const url = `${repoPageURL(repo)}/reviews/${encodeURIComponent(id)}`;
  return patch === undefined ? url : `${url}/${patch}`;
}

export function abandonRedirectURL(
  repo: string,
  reviewId: string,
  aggregate: AggregateReview,
  before?: BranchManifest | null,
): string | null {
  if (aggregate.status !== "abandoned") return null;
  // The server hands an abandoned slice to the row directly after it in the
  // manifest. Web lands leave landed rows in the manifest while
  // position_in_stack counts open reviews only, so the pre-abandon manifest
  // row order is the reliable source when this review is in it.
  const beforeRows = before?.reviews ?? [];
  const beforeIndex = beforeRows.findIndex((row) => row.review_id === reviewId);
  if (beforeIndex >= 0) {
    const next = beforeRows[beforeIndex + 1];
    return next?.review_id ? reviewPageURL(repo, next.review_id) : repoPageURL(repo);
  }
  const rows = aggregate.manifest?.reviews ?? [];
  const originalIndex = Math.max(aggregate.position_in_stack - 1, 0);
  const absorbing = rows[originalIndex];
  if (absorbing?.review_id && absorbing.review_id !== reviewId) {
    return reviewPageURL(repo, absorbing.review_id);
  }
  // No review above absorbed the slice: the top or the only review was
  // abandoned. Abandoning the top moves the branch ref down to the new top,
  // so the branch has no uncovered commits to show; the repo home is the
  // page sure to exist.
  return repoPageURL(repo);
}
