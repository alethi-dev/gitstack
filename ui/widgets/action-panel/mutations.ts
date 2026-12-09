// Thin REST wrappers for the review/LGTM mutations the ActionPanel
// issues. Each POSTs to an existing /api/v1/repos/{repo}/... handler; the
// review/LGTM ones return the post-mutation aggregate + strong ETag (Plan 0
// guarantee), the rest resolve to their own result or void.
// The X-CSRF-Token header is attached on every request (double-submit
// against the Plan -1 session cookie).

import type { AggregateReview } from "../shared/api-types";
import { getToken } from "../shared/csrf";
import { apiErrorFrom, type MutationResult } from "../shared/http";
import { announcePlanRequired } from "../shared/plan-required";

export type { ApiError, MutationResult } from "../shared/http";

export interface LandOptions {
  // History on the base branch is linear: a review lands as one squash
  // commit or as its own commits rebased on top.
  merge_kind: "squash" | "rebase";
  // The squash commit's message; a rebase land keeps each commit's own.
  message?: string;
  // Deletes the branch once the land leaves no open review on it.
  delete_branch?: boolean;
  // A repo owner's override of the required checks (the owner bypass).
  skip_checks?: boolean;
  // The tip the page showed for every review the land merges; the server
  // refuses with stale_tip if any of them moved since.
  expected_tips?: Record<string, string>;
  // Confirms the CI setup files a contributor's lane changes, when the
  // land starts its CI; the server answers ci_files_changed without it.
  confirm_ci_files?: boolean;
}

// The part of the land response the panel reads. branch_deleted and
// branch_kept are set only when the land asked to delete the branch;
// branch_kept says why it stayed.
export interface LandResult {
  base_branch?: string;
  branch_deleted?: boolean;
  branch_kept?: string;
}

export interface PRMergeOptions {
  merge_method: string;
  message: string;
}

// A GitHub pull request review the viewer submits on a PR-synced review:
// approve, or request changes with a body saying what. commit_id is the PR
// head the page showed; the server refuses it once the PR moved on.
export interface PRReviewInput {
  event: "APPROVE" | "REQUEST_CHANGES";
  body?: string;
  commit_id?: string;
}

// The recorded review, in GitHub's webhook spelling ("approved",
// "changes_requested"). An approval is also the viewer's LGTM, and Request
// changes withdraws it; lgtm_error says why that part failed when GitHub
// took the review anyway.
export interface PRReviewResult {
  state: string;
  github_id: number;
  html_url?: string;
  lgtm_error?: string;
}

// The landed stack a review belongs to, base first, as the Revert step
// lists it.
export interface RevertPlan {
  base_branch: string;
  stack: { review_id: string; title: string; merge_kind: string }[];
}

// The revert stack the server opened: its branch and reviews, bottom first.
export interface RevertResult {
  branch: string;
  review_ids: string[];
  top_review_id: string;
}

// What a stack LGTM did, bottom first: the reviews it LGTM'd, and the ones
// it could not with the error a single LGTM on each would have answered.
export interface StackLGTMResult {
  given: string[];
  failed: { review_id: string; code: string; message: string }[];
}

export interface AutomergeResult {
  enabled: boolean;
  branch: string;
}

// postRaw POSTs JSON with the CSRF header and throws a typed ApiError on a
// non-2xx response. Callers parse the success body in the shape they expect.
async function postRaw(url: string, body: unknown): Promise<Response> {
  const res = await fetch(url, {
    method: "POST",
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
  return res;
}

async function postMutation(url: string, body: unknown): Promise<MutationResult> {
  const res = await postRaw(url, body);
  const etag = res.headers.get("ETag") ?? "";
  const json = (await res.json()) as AggregateReview;
  return { body: json, etag };
}

// postAutomerge POSTs the automerge toggle, whose handler returns the new flag
// value ({enabled, branch}) rather than a review aggregate.
async function postAutomerge(url: string, body: unknown): Promise<AutomergeResult> {
  const res = await postRaw(url, body);
  return (await res.json()) as AutomergeResult;
}

const reviewMutURL = (repo: string, reviewId: string, op: string) =>
  `/api/v1/repos/${repo}/reviews/${reviewId}/${op}`;
const lgtmMutURL = (repo: string, op: string) => `/api/v1/repos/${repo}/lgtms/${op}`;
// The aggregate a mutation answers with is built for ?view_patchset (comment
// placement depends on it), and the panel saves it under the viewed
// patchset's aggregate URL, so every aggregate-returning mutation names it.
const viewing = (url: string, patchset: number) => `${url}?view_patchset=${patchset}`;

export const mutations = {
  // Land answers with the land result ({landed, restacked, ...}), not an
  // aggregate; the panel refetches the aggregate instead.
  land: (repo: string, reviewId: string, opts: LandOptions): Promise<LandResult> =>
    postRaw(reviewMutURL(repo, reviewId, "land"), opts).then((res) =>
      res.json().then(
        (body) => body as LandResult,
        // The land already committed; an unreadable body only loses the
        // branch outcome.
        () => ({}),
      ),
    ),
  abandon: (repo: string, reviewId: string, viewPatchset: number, reason: string) =>
    postMutation(viewing(reviewMutURL(repo, reviewId, "abandon"), viewPatchset), { reason }),
  // Abandons every open review of the review's stack, top first; answers
  // with this review's aggregate.
  abandonStack: (repo: string, reviewId: string, viewPatchset: number, reason: string) =>
    postMutation(viewing(reviewMutURL(repo, reviewId, "abandon_stack"), viewPatchset), {
      reason,
    }),
  lgtm: (repo: string, reviewId: string, viewPatchset: number) =>
    postMutation(viewing(reviewMutURL(repo, reviewId, "submit"), viewPatchset), {
      view_patchset: viewPatchset,
      ops: [],
      verdict: "lgtm",
    }),
  // The viewer's LGTM on every review of the stack they may LGTM (the
  // capability stack_lgtm_ids), each at its latest patchset. Answers with
  // this review's aggregate plus what it did, which is split off here.
  lgtmStack: async (
    repo: string,
    reviewId: string,
    viewPatchset: number,
  ): Promise<MutationResult & { result: StackLGTMResult }> => {
    const res = await postRaw(
      viewing(reviewMutURL(repo, reviewId, "lgtm_stack"), viewPatchset),
      {},
    );
    const etag = res.headers.get("ETag") ?? "";
    const { lgtm_stack, ...body } = (await res.json()) as AggregateReview & {
      lgtm_stack?: StackLGTMResult;
    };
    return { body, etag, result: lgtm_stack ?? { given: [], failed: [] } };
  },
  // The server reads repo from the path; the body carries only review_id.
  withdrawLgtm: (repo: string, reviewId: string, viewPatchset: number) =>
    postMutation(viewing(lgtmMutURL(repo, "withdraw"), viewPatchset), { review_id: reviewId }),
  requestReReview: (
    repo: string,
    reviewId: string,
    viewPatchset: number,
    addresseeULID: string,
    message: string,
  ) =>
    postMutation(viewing(lgtmMutURL(repo, "request_re_review"), viewPatchset), {
      review_id: reviewId,
      addressee: addresseeULID,
      message,
    }),
  // Stack-level automerge toggle. The server resolves the review's branch and
  // sets the per-branch flag; the response carries the new value.
  setAutomerge: (repo: string, reviewId: string, enabled: boolean): Promise<AutomergeResult> =>
    postAutomerge(reviewMutURL(repo, reviewId, "automerge"), { enabled }),
  // PR-synced write-backs. Both hit GitHub via the server and return a small
  // {sha} / {ok} body (not a review aggregate), so they resolve to void on
  // success; the panel refreshes capabilities afterward.
  mergePR: (repo: string, reviewId: string, opts: PRMergeOptions): Promise<void> =>
    postRaw(reviewMutURL(repo, reviewId, "pr/merge"), opts).then(() => undefined),
  closePR: (repo: string, reviewId: string): Promise<void> =>
    postRaw(reviewMutURL(repo, reviewId, "pr/close"), {}).then(() => undefined),
  // Approves or requests changes on the PR as the viewer's own GitHub
  // review. A viewer without a usable GitHub token gets
  // github_user_auth_required with details.auth_url.
  reviewPR: (repo: string, reviewId: string, input: PRReviewInput): Promise<PRReviewResult> =>
    postRaw(reviewMutURL(repo, reviewId, "pr/review"), input).then(
      (res) => res.json() as Promise<PRReviewResult>,
    ),
  // The landed stack the review belongs to, for the Revert step.
  revertPlan: async (repo: string, reviewId: string): Promise<RevertPlan> => {
    const res = await fetch(reviewMutURL(repo, reviewId, "revert"));
    if (!res.ok) throw await apiErrorFrom(res);
    return (await res.json()) as RevertPlan;
  },
  // Reverts reviewId and every review below it in its landed stack onto a
  // new branch, as a revert stack.
  revert: (repo: string, reviewId: string, branch: string): Promise<RevertResult> =>
    postRaw(reviewMutURL(repo, reviewId, "revert"), { branch }).then(
      (res) => res.json() as Promise<RevertResult>,
    ),
  // On-demand CI for a review's tip (one CI never reaches because it is not
  // the branch head). Returns the request, not an aggregate.
  runCI: (repo: string, reviewId: string): Promise<void> =>
    postRaw(reviewMutURL(repo, reviewId, "ci"), {}).then(() => undefined),
  // Starts the repo's [checks] dispatch workflow on a review's branch, to
  // test its tip. Returns the start, not an aggregate.
  runChecks: (repo: string, reviewId: string): Promise<void> =>
    postRaw(reviewMutURL(repo, reviewId, "checks/run"), {}).then(() => undefined),
  // A writer's approval of CI on a contributor's lane: CI runs on tip_sha,
  // the tip the page shows, and nothing lands. confirm_ci_files says the
  // approver saw the CI setup files the change touches. Returns the start,
  // not an aggregate.
  approveCI: (repo: string, reviewId: string, input: ApproveCIInput): Promise<void> =>
    postRaw(reviewMutURL(repo, reviewId, "ci"), input).then(() => undefined),
  // Sends an errored policy.star check's request to its builder again, or
  // with no check every errored one ("Rerun all").
  rerunChecks: (repo: string, reviewId: string, check?: string): Promise<void> =>
    postRaw(
      reviewMutURL(
        repo,
        reviewId,
        check ? `checks/${encodeURIComponent(check)}/rerun` : "checks/rerun",
      ),
      {},
    ).then(() => undefined),
  // Stops the CI GitStack started on the review's tip; on a lane it also
  // withdraws the CI approval.
  cancelChecks: (repo: string, reviewId: string): Promise<void> =>
    postRaw(reviewMutURL(repo, reviewId, "checks/cancel"), {}).then(() => undefined),
};

// The body of a lane CI approval (POST .../reviews/{id}/ci).
export interface ApproveCIInput {
  tip_sha: string;
  confirm_ci_files?: boolean;
}
