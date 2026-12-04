// Thin REST wrappers for the comment/thread mutations the DiffViewer issues.
// Same contract as action-panel/mutations.ts: each POSTs to an existing
// /api/v1/repos/{repo}/... handler, attaches the X-CSRF-Token header
// (double-submit against the session cookie), and returns the
// post-mutation aggregate + strong ETag. On failure it throws a flat
// ApiError; the calling widget reads `.message` for display and saves
// the returned aggregate to the shared store on success (SaveMutation).

import type { AggregateReview, Anchor } from "../shared/api-types";
import { getToken } from "../shared/csrf";
import { apiErrorFrom, type MutationResult } from "../shared/http";
import { announcePlanRequired } from "../shared/plan-required";
import {
  blocksUrl,
  blockUrl,
  commentHideUrl,
  commentDeleteUrl,
  commentEditUrl,
  reviewSubmitUrl,
  threadReplyUrl,
  threadResolveUrl,
  threadUnresolveUrl,
  type ReviewCtx,
} from "./lib/urls";

export type { ApiError, MutationResult } from "../shared/http";

// Runs a comment mutation and saves its response as the review aggregate
// (store.mutate on the viewer's aggregate resource), re-rendering every
// island that reads it; with "refresh", for a mutation that answers with
// no aggregate, refetches the aggregate after it instead. Rejects with
// send()'s ApiError.
export type SaveMutation = {
  (send: () => Promise<MutationResult>): Promise<unknown>;
  (send: () => Promise<unknown>, result: "refresh"): Promise<unknown>;
};

async function postMutation(url: string, body: unknown, method = "POST"): Promise<MutationResult> {
  const res = await fetch(url, {
    method,
    headers: {
      "content-type": "application/json",
      "X-CSRF-Token": getToken(),
    },
    body: JSON.stringify(body ?? {}),
  });
  if (!res.ok) {
    const e = await apiErrorFrom(res);
    announcePlanRequired(e);
    throw e;
  }
  const etag = res.headers.get("ETag") ?? "";
  const json = (await res.json()) as AggregateReview;
  return { body: json, etag };
}

export const mutations = {
  // New top-level comment, op-encoded on /submit. client_kind is omitted and
  // defaults to "human" server-side.
  composeComment: (ctx: ReviewCtx, anchor: Anchor, body: string) =>
    postMutation(reviewSubmitUrl(ctx), {
      ops: [{ op: "comment_created", anchor, body }],
    }),
  replyToThread: (ctx: ReviewCtx, rootId: string, body: string) =>
    postMutation(threadReplyUrl(ctx, rootId), { body }),
  editComment: (ctx: ReviewCtx, commentId: string, body: string) =>
    postMutation(commentEditUrl(ctx, commentId), { body }),
  deleteComment: (ctx: ReviewCtx, commentId: string) =>
    postMutation(commentDeleteUrl(ctx, commentId), {}),
  resolveThread: (ctx: ReviewCtx, rootId: string) =>
    postMutation(threadResolveUrl(ctx, rootId), {}),
  unresolveThread: (ctx: ReviewCtx, rootId: string) =>
    postMutation(threadUnresolveUrl(ctx, rootId), {}),
  hideComment: (ctx: ReviewCtx, commentId: string, hide: boolean) =>
    postMutation(commentHideUrl(ctx, commentId, hide), {}),
  // Blocking answers with no aggregate: run it with SaveMutation's
  // "refresh".
  blockUser: async (ctx: ReviewCtx, userUlid: string, block: boolean): Promise<void> => {
    if (block) await postMutation(blocksUrl(ctx), { user: userUlid });
    else await postMutation(blockUrl(ctx, userUlid), null, "DELETE");
  },
};
