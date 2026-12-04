// PR-synced write-backs: posting review-wide comments, inline comments, and
// replies to a GitHub-mirrored review, plus the in-place refresh of the
// mirrored ("external") comment list. Native comment ops don't apply on a
// PR-synced review, so the composer/reply flows submit through these instead
// (gated on the can_comment_pr / can_comment_pr_inline capabilities).
//
// The mirrored list is the prComments store resource: the store dedupes
// concurrent refetches, conditions them on the endpoint's ETag, and the
// viewer listens for comment events only (#282).
import type { AnchorSide } from "../shared/api-types";
import { getToken } from "../shared/csrf";
import { apiErrorFrom } from "../shared/http";
import { announcePlanRequired } from "../shared/plan-required";
import { prComments } from "../shared/resources";
import type { Store } from "../shared/store";

export interface PRSync {
  refetchExternal: () => Promise<void>;
  prCommentSubmit: (body: string) => Promise<void>;
  prReplySubmit: (rootId: string, body: string) => Promise<void>;
  prInlineCommentSubmit: (
    file: string,
    line: number,
    body: string,
    side?: AnchorSide,
  ) => Promise<void>;
}

// createPRSync builds the write-back closures for one mounted viewer. repo,
// reviewId, and tipSha are SSR props fixed for the life of the island, so
// plain values are captured (not accessors). A successful write-back
// refreshes the store's mirror list, which the viewer renders from.
export function createPRSync(opts: {
  repo: string;
  reviewId: string;
  tipSha?: string;
  store: Store;
}): PRSync {
  // Refresh the mirrored PR comments in place (no full reload) after a
  // write-back. The endpoint returns the server-rendered comment list, so the
  // new comment appears identically to a reload but without the blank/flicker.
  // Best-effort: the write-back already succeeded, and the next comment event
  // retries the refresh.
  const refetchExternal = async () => {
    try {
      await opts.store.refresh(prComments(opts.repo, opts.reviewId));
    } catch {
      /* transient; keep the last-known list */
    }
  };

  // Posts a review-wide comment to the PR write-back endpoint, then refetches
  // the mirrored comment list in place. Throws on failure for inline display.
  const prCommentSubmit = async (body: string) => {
    const res = await fetch(`/api/v1/repos/${opts.repo}/reviews/${opts.reviewId}/pr/comment`, {
      method: "POST",
      headers: { "content-type": "application/json", "X-CSRF-Token": getToken() },
      body: JSON.stringify({ body }),
    });
    if (!res.ok) {
      const e = await apiErrorFrom(res);
      announcePlanRequired(e);
      throw e;
    }
    await refetchExternal();
  };

  const prReplySubmit = async (rootId: string, body: string) => {
    const res = await fetch(`/api/v1/repos/${opts.repo}/reviews/${opts.reviewId}/pr/reply`, {
      method: "POST",
      headers: { "content-type": "application/json", "X-CSRF-Token": getToken() },
      body: JSON.stringify({ root_id: rootId, body }),
    });
    if (!res.ok) {
      const e = await apiErrorFrom(res);
      announcePlanRequired(e);
      throw e;
    }
    await refetchExternal();
  };

  // A new-side line is GitHub's RIGHT side; an old-side (removed) line is its
  // LEFT side, the PR diff's base, which is the page's default base for a
  // PR-synced review.
  const prInlineCommentSubmit = async (
    file: string,
    line: number,
    body: string,
    side: AnchorSide = "new",
  ) => {
    const res = await fetch(
      `/api/v1/repos/${opts.repo}/reviews/${opts.reviewId}/pr/inline-comment`,
      {
        method: "POST",
        headers: { "content-type": "application/json", "X-CSRF-Token": getToken() },
        body: JSON.stringify({
          commit_id: opts.tipSha ?? "",
          path: file,
          line,
          side: side === "old" ? "LEFT" : "RIGHT",
          body,
        }),
      },
    );
    if (!res.ok) {
      const e = await apiErrorFrom(res);
      announcePlanRequired(e);
      throw e;
    }
    await refetchExternal();
  };

  return { refetchExternal, prCommentSubmit, prReplySubmit, prInlineCommentSubmit };
}
