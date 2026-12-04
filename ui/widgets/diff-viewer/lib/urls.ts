// Mutation + aggregate URL builders. Paths match the chi route table in
// internal/server/httpapi/server.go:
//
//  - repo ("ns/name") is always two path segments: /api/v1/repos/{ns}/{name}
//  - submit reads review_id from the PATH.
//  - reply / edit / delete / resolve / unresolve read review_id from the
//    QUERY string (r.URL.Query().Get("review_id")), with the thread/comment
//    id in the path.
//  - Every mutation carries ?view_patchset=N, the patchset on screen: the
//    response aggregate is built for it (comment placement depends on it)
//    and saved under that patchset's aggregate URL.
//  - There is NO ?repo= query param anywhere; the routes read repo from the
//    path.

export interface ReviewCtx {
  repo: string; // "ns/name"
  reviewId: string; // "R5"
  patchset: number; // the viewed patchset
}

const base = (ctx: ReviewCtx) => `/api/v1/repos/${ctx.repo}`;

export function reviewSubmitUrl(ctx: ReviewCtx): string {
  return `${base(ctx)}/reviews/${ctx.reviewId}/submit?view_patchset=${ctx.patchset}`;
}

export function threadReplyUrl(ctx: ReviewCtx, rootId: string): string {
  return `${base(ctx)}/threads/${rootId}/reply?review_id=${ctx.reviewId}&view_patchset=${ctx.patchset}`;
}

export function commentEditUrl(ctx: ReviewCtx, commentId: string): string {
  return `${base(ctx)}/comments/${commentId}/edit?review_id=${ctx.reviewId}&view_patchset=${ctx.patchset}`;
}

export function commentDeleteUrl(ctx: ReviewCtx, commentId: string): string {
  return `${base(ctx)}/comments/${commentId}/delete?review_id=${ctx.reviewId}&view_patchset=${ctx.patchset}`;
}

export function threadResolveUrl(ctx: ReviewCtx, rootId: string): string {
  return `${base(ctx)}/threads/${rootId}/resolve?review_id=${ctx.reviewId}&view_patchset=${ctx.patchset}`;
}

export function threadUnresolveUrl(ctx: ReviewCtx, rootId: string): string {
  return `${base(ctx)}/threads/${rootId}/unresolve?review_id=${ctx.reviewId}&view_patchset=${ctx.patchset}`;
}

// Moderation (a public repo's maintainers): hide or show a comment again,
// which answers with the aggregate, and block or unblock a user on the
// repo, which does not.
export function commentHideUrl(ctx: ReviewCtx, commentId: string, hide: boolean): string {
  return `${base(ctx)}/comments/${commentId}/${hide ? "hide" : "unhide"}?review_id=${ctx.reviewId}&view_patchset=${ctx.patchset}`;
}

export function blocksUrl(ctx: ReviewCtx): string {
  return `${base(ctx)}/blocks`;
}

export function blockUrl(ctx: ReviewCtx, userUlid: string): string {
  return `${base(ctx)}/blocks/${encodeURIComponent(userUlid)}`;
}
