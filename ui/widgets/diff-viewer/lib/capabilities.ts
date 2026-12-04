// Pure capability-matrix lookups so every render path agrees on what the
// current user may do. The arrays come straight off the aggregate's
// `capabilities` block (api-types.ts Capabilities). editable/deletable always
// hold the same set server-side (author-only), but both helpers are kept so
// callers stay explicit.

import type { Capabilities } from "../../shared/api-types";

// Only the id arrays are needed here; accept a structural subset so callers
// (and test fixtures) can pass a partial capabilities object.
type CapIds = Partial<
  Pick<
    Capabilities,
    | "resolvable_thread_ids"
    | "reopenable_thread_ids"
    | "editable_comment_ids"
    | "deletable_comment_ids"
  >
>;

export interface CommentLike {
  comment_id: string;
}

export function canEdit(c: CommentLike, caps: CapIds): boolean {
  return (caps.editable_comment_ids ?? []).includes(c.comment_id);
}

export function canDelete(c: CommentLike, caps: CapIds): boolean {
  return (caps.deletable_comment_ids ?? []).includes(c.comment_id);
}

export function canResolve(threadRootId: string, caps: CapIds): boolean {
  return (caps.resolvable_thread_ids ?? []).includes(threadRootId);
}

// canReopen: the viewer may unresolve this resolved thread (same people who
// may resolve it: its author or the review's author).
export function canReopen(threadRootId: string, caps: CapIds): boolean {
  return (caps.reopenable_thread_ids ?? []).includes(threadRootId);
}
