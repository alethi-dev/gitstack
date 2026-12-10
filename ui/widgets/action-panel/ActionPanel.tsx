// ActionPanel Solid island: the right half of the review bar. One status
// button (StatusButton: approvals, checks and stack, and what comes next)
// and one next action for the viewer, rendered from the shared resource
// store (capabilities and status are derived, not copied); it owns the
// mutation flows. Role-aware: the author's action is the next step (Land,
// Run CI, or the auto-merge toggle) with the Land menu on its caret; a
// reviewer's is LGTM; on a PR-synced review it is Approve until the viewer
// has approved on GitHub, then Merge PR. Confirm steps open
// in a panel anchored above the bar. The confirm-step markup lives in
// confirms.tsx, the strategy models in strategies.tsx, bar copy in
// barText.ts, post-mutation navigation in redirects.ts, and error shaping
// in errors.ts.
import {
  createEffect,
  createSignal,
  Show,
  For,
  Switch,
  Match,
  onCleanup,
  type JSX,
} from "solid-js";
import type {
  AggregateReview,
  Capabilities,
  CheckRow,
  CIFile,
  Identity,
  LandTarget,
  PolicySource,
} from "../shared/api-types";
import {
  landLabel,
  landRowState,
  landShortLabel,
  landTargetCaption,
  landTitle,
  stackLGTMFailure,
  stackLGTMLabel,
  stackLGTMTitle,
} from "./barText";
import { StatusButton, type AskAgain, type PersonAction } from "./StatusButton";
import {
  AbandonIcon,
  CaretIcon,
  ChangesIcon,
  CheckAllIcon,
  CheckIcon,
  CrossIcon,
  DashedCircleIcon,
  FileIcon,
  MergeIcon,
  RevertIcon,
  SkipIcon,
  StopIcon,
  WarnIcon,
} from "./icons";
import { laneCIOf } from "./laneCI";
import { reviewStatus as gateStatus, countWord, openStack } from "./status";
import { followHeaderChip, stampChip } from "./headerChip";
import { askAgain, identityLabel, ownersRequested, signalPeople } from "./people";
import {
  mutations,
  type ApiError,
  type LandOptions,
  type LandResult,
  type RevertPlan,
  type StackLGTMResult,
} from "./mutations";
import { PublishAllIndicator } from "./publishAllIndicator";
import { defaultLandMergeKind, defaultLandMessage, type LandMergeKind } from "./landDefaults";
import { abandonRedirectURL, repoPageURL, reviewPageURL } from "./redirects";
import { actionErrorMessage, reconnectURL, staleTipMessage } from "./errors";
import type { Mutation, Store } from "../shared/store";
import { aggregate, prComments } from "../shared/resources";
import type { SSEBus } from "../shared/sse";

export interface ActionPanelProps {
  reviewId: string;
  repo: string;
  patchset: number;
  capabilities: Capabilities;
  reReviewEligibleAddressees: Identity[];
  initialAggregate?: AggregateReview;
  initialAggregateEtag?: string;
  automergeEnabled?: boolean;
  // mergeMethods are the repo-allowed GitHub merge methods (squash first) for a
  // PR-synced review; drives the "Merge PR" strategy selector. Absent/empty for
  // native reviews, which use the Land flow instead.
  mergeMethods?: string[];
  // viewerIsAuthor: the signed-in viewer wrote this review. The author's
  // next action is Land; a reviewer's is LGTM.
  viewerIsAuthor?: boolean;
  // viewerUlid: the signed-in viewer.
  viewerUlid?: string;
  // canEditReviewers: the viewer may change the reviewers, so the status
  // popover's reviewers row offers Edit, which opens the meta row's picker.
  canEditReviewers?: boolean;
  // landStackCount: this review plus the open reviews below it, the Land
  // label's count while the land is blocked (land_review_count is only set
  // when the server allows the land).
  landStackCount?: number;
  // viewerPrReview: on a PR-synced review, the viewer's standing GitHub
  // review of the pull request's current head, "approved" or
  // "changes_requested"; "" or absent when they have none.
  viewerPrReview?: string;
}

export interface ActionPanelDeps {
  store: Store;
  sse: SSEBus;
  navigate?: (url: string) => void;
}

// The confirm steps (Land, Abandon, Merge PR, Close PR) and their strategy
// pickers are a lazy chunk: most page views never open one, so they load on
// the first click that does. open() awaits the chunk before showing the step,
// so that click is never lost and the panel never renders half-empty. (A
// plain dynamic import rather than Solid's lazy(), which would pull Suspense
// into the shared chunk.)
type Confirms = typeof import("./confirms");
let confirmsLoad: Promise<Confirms> | undefined;

export function ActionPanel(props: ActionPanelProps & ActionPanelDeps) {
  // Deps are static for the island's life. Captured once so a JSX prop
  // expression (compiled to a getter) can't hand out a different instance
  // per access.
  const store = props.store;
  const [busy, setBusy] = createSignal<string | null>(null);
  const [error, setErrorText] = createSignal<string | null>(null);
  // movedTo is the patch the review moved to when an action was refused for
  // a stale tip; the error links to it. Any new error clears it.
  const [movedTo, setMovedTo] = createSignal<number | null>(null);
  const setError = (msg: string | null) => {
    setMovedTo(null);
    setErrorText(msg);
  };
  const patchURL = (n: number) => reviewPageURL(props.repo, props.reviewId, n);
  // movedPatch is the patch a stale-tip refusal names, if it names one.
  const movedPatch = (err: Partial<ApiError>): number | null => {
    const n = err.details?.patchset;
    return typeof n === "number" ? n : null;
  };
  const [confirmLand, setConfirmLand] = createSignal(false);
  const [landMergeKind, setLandMergeKind] = createSignal<LandMergeKind>(
    defaultLandMergeKind(props.initialAggregate),
  );
  const [confirmAbandon, setConfirmAbandon] = createSignal(false);
  // What the abandon step abandons: this review, or every open review of
  // the stack.
  const [abandonScope, setAbandonScope] = createSignal<"review" | "stack">("review");
  // PR-synced merge/close state. prNotice drives the success banner since a
  // GitHub write-back doesn't immediately flip the (git-derived) review
  // status — the webhook reconciles it later.
  const mergeMethods = () => props.mergeMethods ?? [];
  const [confirmMergePR, setConfirmMergePR] = createSignal(false);
  const [confirmClosePR, setConfirmClosePR] = createSignal(false);
  // The Revert step on a landed review: the landed stack it picks from
  // (loaded when the step opens), the review to revert up to, and the new
  // branch's name, which follows the pick until someone edits it.
  const [confirmRevert, setConfirmRevert] = createSignal(false);
  const [revertPlan, setRevertPlan] = createSignal<RevertPlan>();
  const [revertTop, setRevertTop] = createSignal(props.reviewId);
  const [revertBranch, setRevertBranch] = createSignal(`revert-${props.reviewId.toLowerCase()}`);
  const [revertBranchEdited, setRevertBranchEdited] = createSignal(false);
  const [mergeMethod, setMergeMethod] = createSignal<string>(mergeMethods()[0] ?? "squash");
  const [prNotice, setPRNotice] = createSignal<string | null>(null);
  let landMessageEl!: HTMLTextAreaElement;
  let abandonReasonEl!: HTMLTextAreaElement;
  let mergeMessageEl: HTMLTextAreaElement | undefined;
  const navigate = props.navigate ?? ((url: string) => window.location.assign(url));

  // The review's aggregate, listened to on the review and branch topics
  // (sibling LGTM state can affect stack-prefix landing).
  const review = aggregate(
    props.repo,
    props.reviewId,
    props.patchset,
    props.initialAggregate?.branch_name,
  );

  // Everything renders from the shared aggregate: a mutation saved by any
  // island (or an SSE-driven refetch in the store) notifies these
  // derivations directly. The page-load aggregate seeds the store; the
  // fallback (used only until data exists) is island-local, synthesized from
  // SSR props and never written to the store, so optimistic overlays apply
  // even on mounts without an initial aggregate.
  const fallbackAgg = (): AggregateReview =>
    props.initialAggregate ??
    ({ status: "open", capabilities: props.capabilities } as AggregateReview);
  const agg = store.use(review, {
    seed: props.initialAggregate && {
      data: props.initialAggregate,
      etag: props.initialAggregateEtag ?? "",
    },
    fallback: fallbackAgg,
  });
  const caps = (): Capabilities => agg()?.capabilities ?? props.capabilities;
  const reviewStatus = (): AggregateReview["status"] => agg()?.status ?? "open";

  async function pessimistic(op: string, m: Mutation<AggregateReview>) {
    // Snapshot the manifest before the call: SSE events for the mutation can
    // revalidate the shared store before the response arrives.
    const before = agg()?.manifest ?? null;
    setBusy(op);
    setError(null);
    try {
      const applied = await store.mutate(review, m);
      if (op === "abandon") {
        setConfirmAbandon(false);
        const nextURL = abandonRedirectURL(props.repo, props.reviewId, applied, before);
        if (nextURL) navigate(nextURL);
      } else if (op === "abandon-stack") {
        // Every review of the stack is abandoned: the bar turns Abandoned
        // here, and there is no review left to move to.
        setConfirmAbandon(false);
      }
    } catch (e) {
      setError(actionErrorMessage(e));
    } finally {
      setBusy(null);
    }
  }

  // Optimistic capability flip, shown over the shared aggregate. SSE
  // refetches during the round-trip update the data underneath; the flip
  // keeps winning until the mutation settles, when the response aggregate is
  // saved and the flip dropped in one batch.
  async function optimisticCaps(
    op: string,
    flip: (c: Capabilities) => Capabilities,
    send: () => Promise<{ body: AggregateReview; etag: string }>,
  ) {
    setBusy(op);
    setError(null);
    try {
      await store.mutate(review, {
        optimistic: (b) => ({ ...b, capabilities: flip(b.capabilities) }),
        send,
      });
    } catch (e) {
      setError(actionErrorMessage(e));
    } finally {
      setBusy(null);
    }
  }

  const lgtmOptimistic = () =>
    optimisticCaps(
      "lgtm",
      (c) => ({ ...c, can_lgtm: false, can_withdraw_lgtm: true }),
      () => mutations.lgtm(props.repo, props.reviewId, props.patchset),
    );

  const withdrawOptimistic = () =>
    optimisticCaps(
      "withdraw",
      (c) => ({ ...c, can_lgtm: true, can_withdraw_lgtm: false }),
      () => mutations.withdrawLgtm(props.repo, props.reviewId, props.patchset),
    );

  // The viewer's LGTM on every review of the stack they may LGTM
  // (stack_lgtm_ids). This review's own flips at once when it is one of
  // them; the reviews the server could not LGTM are named in the error
  // banner.
  const stackLGTMIDs = () => caps().stack_lgtm_ids ?? [];
  async function lgtmStack() {
    const self = stackLGTMIDs().includes(props.reviewId);
    let failed: StackLGTMResult["failed"] = [];
    await optimisticCaps(
      "lgtm-stack",
      (c) => ({
        ...c,
        stack_lgtm_ids: [],
        ...(self ? { can_lgtm: false, can_withdraw_lgtm: true } : {}),
      }),
      async () => {
        const res = await mutations.lgtmStack(props.repo, props.reviewId, props.patchset);
        failed = res.result.failed;
        return res;
      },
    );
    if (failed.length > 0) setError(stackLGTMFailure(failed));
  }

  // Stack-level automerge flag. Optimistic toggle: flip immediately, revert on
  // error. The value is independent of the (git-ETag-cached) aggregate, so it
  // lives in its own signal seeded from the server-rendered prop.
  const [automerge, setAutomerge] = createSignal<boolean>(props.automergeEnabled ?? false);
  async function toggleAutomerge() {
    const next = !automerge();
    setAutomerge(next);
    setBusy("automerge");
    setError(null);
    try {
      const res = await mutations.setAutomerge(props.repo, props.reviewId, next);
      setAutomerge(res.enabled);
    } catch (e) {
      setAutomerge(!next);
      setError(actionErrorMessage(e));
    } finally {
      setBusy(null);
    }
  }

  // automerge.changed is applied from its payload here: the flag lives
  // outside the git-derived aggregate (and its ETag), so the store's
  // refetch can never carry it to observers or other tabs.
  const onAutomerge = (msg: { event: string; data: Record<string, unknown> }) => {
    if (msg.event === "automerge.changed" && typeof msg.data.enabled === "boolean") {
      setAutomerge(msg.data.enabled);
    }
  };
  const offs = review.topics.map((t) => props.sse.subscribe(props.repo, t, onAutomerge));
  // While automerge is on, the author's action shows it instead of Land.
  const autoMerging = () => automerge() && reviewStatus() === "open";
  // A move of the ready line from this page (shell.js, [data-ready-move])
  // changes what the review needs: read it again now rather than wait for
  // the line's live event.
  const onReadyMoved = () => {
    store.refresh(review).catch(() => {});
  };
  document.body?.addEventListener("gs-ready-line-moved", onReadyMoved);
  onCleanup(() => {
    for (const off of offs) off();
    document.body?.removeEventListener("gs-ready-line-moved", onReadyMoved);
  });

  const landCount = () => Math.max(caps().land_review_count || props.landStackCount || 0, 1);
  const gates = () => gateStatus(agg(), caps(), props.reviewId);
  // The header's status chip shows the same state as the status button
  // (headerChip.ts).
  createEffect(() => stampChip(document, gates().chip, gates().chipWord));
  onCleanup(
    followHeaderChip(
      () => gates().chip,
      () => gates().chipWord,
    ),
  );
  const people = () => signalPeople(agg());
  // Request owners shows while the policy waits on an owner's LGTM that no
  // request has asked for yet.
  const requestOwners = () =>
    props.canEditReviewers === true &&
    agg()?.approval?.owner_lgtm_needed === true &&
    !ownersRequested(agg());
  // The line after the reviewers that asks the people holding an LGTM on an
  // earlier patch to look at the latest one: one re-review request each.
  const askAgainLine = (): AskAgain | null => {
    if (!caps().can_request_re_review) return null;
    const a = agg();
    const latest = Math.max(props.patchset, ...(a?.patchsets ?? []).map((p) => p.num));
    const eligible = caps().re_review_eligible_addressees ?? props.reReviewEligibleAddressees;
    const who = askAgain(a, eligible ?? [], latest);
    if (who.length === 0) return null;
    const names = who.map(identityLabel);
    const label = who.length === 1 ? `Ask ${names[0]} again` : `Ask ${who.length} again`;
    return {
      label,
      title: `Ask ${names.join(", ")} to review the latest patch`,
      run: () =>
        void pessimistic("rereview", {
          send: async () => {
            let last;
            for (const id of who) {
              last = await mutations.requestReReview(
                props.repo,
                props.reviewId,
                props.patchset,
                id.ulid,
                "",
              );
            }
            return last!;
          },
        }),
    };
  };
  const baseBranch = () => props.initialAggregate?.base_branch?.trim() || "base";
  // The code browser's page for a policy.star line a script error points
  // at: the base branch's file for the policy reviews are judged by, else
  // the file at this review's latest patch, or another review's page when
  // the file is that review's.
  const sourceURL = (src: PolicySource): string | null => {
    // Another review's own policy.star: its page, where that file is.
    if (src.review && src.review !== props.reviewId) {
      return `${repoPageURL(props.repo)}/reviews/${encodeURIComponent(src.review)}`;
    }
    const a = agg();
    const tip = [...(a?.patchsets ?? [])].sort((x, y) => y.num - x.num)[0]?.tip_sha;
    const rev = src.base ? a?.base_branch?.trim() : tip;
    if (!rev) return null;
    const path = src.path.split("/").map(encodeURIComponent).join("/");
    return `${repoPageURL(props.repo)}/blob/${encodeURIComponent(rev)}/${path}#L${src.line}`;
  };

  // The Land menu (the caret half of the split button) lists every prefix the
  // viewer could land, top of the stack first. Picking another review lands
  // the bottom of the stack through that review: one below leaves this review
  // open, one above lands this review too (CI only runs on the top, so that
  // is how a mid-stack review usually lands). landTarget is the review the
  // confirm step is for; null means this review.
  const landTargets = (): LandTarget[] => caps().land_targets ?? [];
  const hasOtherTargets = () => landTargets().some((t) => t.review_id !== props.reviewId);
  const [landTarget, setLandTarget] = createSignal<LandTarget | null>(null);
  const confirmLandCount = () => landTarget()?.review_count ?? landCount();
  const confirmLandID = () => landTarget()?.review_id ?? props.reviewId;
  const landDefaultMessage = () => {
    const t = landTarget();
    if (t) return t.title?.trim() || t.review_id;
    return defaultLandMessage(props.initialAggregate, props.reviewId);
  };

  // Run CI on a land target that CI never reached (a lower review's tip),
  // from the bar or a Land menu row: the server asks the builders for its
  // checks, and the revalidated aggregate tracks them as they report.
  function runCI(t: LandTarget) {
    return pessimistic("ci", {
      send: () => mutations.runCI(props.repo, t.review_id),
      result: "refresh",
    });
  }

  // Start the required checks on this review's tip (the policy's dispatch
  // workflow) from the checks row of the status popover. The refreshed
  // aggregate reads "Checks started" until the run reports.
  function runChecks() {
    return pessimistic("checks", {
      send: () => mutations.runChecks(props.repo, props.reviewId),
      result: "refresh",
    });
  }
  // Rerun an errored check, or every errored one, from the status popover:
  // whoever may push to the stack (the server's requireWriteOrOwnLane).
  // A lower review's per-review check reruns through that review: the
  // server reads each review's checks on its own tip, and the review is of
  // the same stack, so the same people may rerun it.
  const canRerun = () => caps().can_write === true || caps().can_set_ready === true;
  function rerun(send: () => Promise<unknown>) {
    return pessimistic("checks", { send, result: "refresh" });
  }
  // A per-review check's row may be named "triage (R12)" beside another
  // review's; the rerun names the check.
  const lower = (c: CheckRow) => c.review && c.review !== props.reviewId;
  const rerunRow = (c: CheckRow) =>
    mutations.rerunChecks(
      props.repo,
      c.review || props.reviewId,
      c.name.replace(` (${c.review})`, ""),
    );
  // Rerun all: this review's errored checks in one request, and each lower
  // review's errored row by name.
  const rerunAll = (rows: CheckRow[]) => {
    const errored = rows.filter((r) => r.state === "errored");
    return rerun(() =>
      Promise.all([
        ...(errored.some((r) => !lower(r))
          ? [mutations.rerunChecks(props.repo, props.reviewId)]
          : []),
        ...errored.filter(lower).map(rerunRow),
      ]),
    );
  };
  const rerunAction = (c: CheckRow): PersonAction | null =>
    c.state === "errored" && canRerun()
      ? { label: "Rerun", action: "rerun-check", run: () => void rerun(() => rerunRow(c)) }
      : null;
  const checksAction = (): PersonAction | null => {
    const c = caps();
    const rows = agg()?.checks?.required ?? [];
    if (rows.some((r) => r.state === "errored") && canRerun()) {
      return { label: "Rerun all", action: "rerun-all", run: () => void rerunAll(rows) };
    }
    if (!c.can_run_checks || c.checks_started || !rows.every((r) => r.state === "missing")) {
      return null;
    }
    return { label: "Run checks", action: "run-checks", run: () => void runChecks() };
  };

  // Approve CI on a contributor's lane or a pull request's review: CI runs
  // on the tip this page shows
  // (viewedHead, never a newer one a push brought since), and nothing
  // lands. When the button warns that the change touches CI setup files,
  // the press confirms them, for that same tip only. One press, no confirm
  // step: the warning is on the button.
  const laneCI = () => laneCIOf(agg(), caps());
  const approveCIOffered = () => isOpen() && (caps().can_approve_ci ?? false);
  // Re-run CI, once the approved tip's checks finished and one failed: the
  // same button and POST ask the approved tip again, which re-runs its
  // failed runs under the approval that stands (only a lane has one).
  const rerunCIOffered = () => {
    const c = agg()?.checks;
    return (
      isOpen() &&
      caps().can_write &&
      laneCI().live &&
      openStack(agg(), props.reviewId).at(-1) === props.reviewId &&
      c?.state === "failure" &&
      ![...c.required, ...c.optional].some((r) => r.state === "running" || r.state === "missing")
    );
  };
  const ciSlot = () => approveCIOffered() || rerunCIOffered();
  const ciFiles = (): CIFile[] => (ciSlot() ? (caps().ci_files ?? []) : []);
  const ciFilesShown = () => ciFiles().length > 0;
  const ciVerb = () => (approveCIOffered() ? "Approve" : "Re-run");
  async function approveCI() {
    const tip = viewedHead();
    const confirm = ciFilesShown() && tip !== "" && tip === laneCI().latestTip;
    setBusy("approve-ci");
    setError(null);
    try {
      await store.mutate(review, {
        send: () =>
          mutations.approveCI(props.repo, props.reviewId, {
            tip_sha: tip,
            ...(confirm ? { confirm_ci_files: true } : {}),
          }),
        result: "refresh",
      });
    } catch (e) {
      const err = e as Partial<ApiError>;
      if (err?.code === "tip_moved") {
        // The contributor pushed since the page loaded; nothing ran.
        store.refresh(review).catch(() => {});
        const n = movedPatch(err);
        setError(n !== null ? `Review moved to patch ${n}` : "Review moved");
        setMovedTo(n);
      } else if (err?.code === "ci_files_changed") {
        // The change touches CI setup files the button did not show: the
        // refreshed review turns it into the warning.
        store.refresh(review).catch(() => {});
      } else {
        setError(actionErrorMessage(e));
      }
    } finally {
      setBusy(null);
    }
  }
  // Cancel CI, while the checks of an approved lane or pull request tip
  // run: stops them and withdraws the approval, so the tip needs a new one
  // to run again.
  const cancelCIOffered = () =>
    isOpen() && !approveCIOffered() && laneCI().live && (caps().can_cancel_checks ?? false);
  function cancelCI() {
    return pessimistic("cancel-ci", {
      send: () => mutations.cancelChecks(props.repo, props.reviewId),
      result: "refresh",
    });
  }

  // landVia is where the land step was opened from: the plain Land, the
  // owner's land of a review no one else can approve ("owner", past its
  // approvals only), or the owner bypass, which skips what it names (the
  // LGTMs by the policy's owners_bypass, the required checks by
  // skip_checks).
  type LandVia = "plain" | "owner" | "bypass";
  const [landVia, setLandVia] = createSignal<LandVia>("plain");
  function openLand(target: LandTarget | null, via: LandVia = "plain") {
    setLandTarget(target && target.review_id !== props.reviewId ? target : null);
    void open(setConfirmLand).then(() => setLandVia(via));
  }

  // A land that takes every open review can delete the branch too, as gs
  // cleanup does from the CLI; the box starts checked. land_targets run top
  // down, so the first is the top of the stack.
  // A contributor's lane ("@<ulid>/<branch>") is theirs, never a branch a
  // land deletes, so it reads as no branch here.
  const branchName = () => {
    const b = agg()?.branch_name || props.initialAggregate?.branch_name || "";
    return b.startsWith("@") ? "" : b;
  };
  const landsWholeStack = () => landTargets()[0]?.review_id === confirmLandID();
  const [deleteBranch, setDeleteBranch] = createSignal(true);
  // What became of the branch after a land that asked to delete it.
  const [branchNotice, setBranchNotice] = createSignal<string | null>(null);

  // The tips a land through targetID merges, for its expected_tips: every
  // land target from targetID down to the bottom of the stack, this review
  // at the patchset the page shows (a push since then is not on screen, so
  // the server refuses the land rather than merge it). Undefined, landing
  // without the guard, when a merged review has no tip to name.
  function expectedTips(targetID: string): Record<string, string> | undefined {
    const targets = landTargets();
    const from = targets.findIndex((t) => t.review_id === targetID);
    if (from < 0) return undefined;
    const tips: Record<string, string> = {};
    for (const t of targets.slice(from)) {
      const tip = t.review_id === props.reviewId ? viewedHead() : t.tip_sha;
      if (!tip) return undefined;
      tips[t.review_id] = tip;
    }
    return tips;
  }

  // Landing keeps the viewer on this review: the refetched aggregate turns
  // the bar to "Landed in <base>", and the page header follows the land's
  // live events. Only a land below this review leaves the page, since it
  // restacks this review onto a new patchset the page doesn't show.
  async function landWithMessage() {
    const squash = landMergeKind() === "squash";
    const message = squash ? (landMessageEl?.value ?? "").trim() : "";
    if (squash && !message) {
      setError("commit message required");
      return;
    }
    const target = landTarget();
    const targetID = target?.review_id ?? props.reviewId;
    const withDelete = landsWholeStack() && deleteBranch() && branchName() !== "";
    const opts: LandOptions = squash
      ? { merge_kind: "squash", message }
      : { merge_kind: landMergeKind() };
    if (withDelete) opts.delete_branch = true;
    if (landVia() === "bypass" && bypass()?.skipChecks) opts.skip_checks = true;
    const tips = expectedTips(targetID);
    if (tips) opts.expected_tips = tips;
    // The confirmation holds only with the tip guard: a push since the page
    // loaded is refused stale_tip rather than run unseen.
    const shown = viewedHead();
    if (
      laneLandWarns() &&
      shown !== "" &&
      shown === laneCI().latestTip &&
      tips?.[props.reviewId] === shown
    ) {
      opts.confirm_ci_files = true;
    }
    const at = (id: string) => landTargets().findIndex((t) => t.review_id === id);
    const restacksThis = target !== null && at(target.review_id) > at(props.reviewId);
    // The step keeps saying "Landing..." until the reload replaces it.
    let reloading = false;
    setBusy("land");
    setError(null);
    try {
      if (restacksThis) {
        await mutations.land(props.repo, targetID, opts);
        reloading = true;
        navigate(reviewPageURL(props.repo, props.reviewId));
        return;
      }
      let result: LandResult = {};
      await store.mutate(review, {
        send: async () => {
          result = await mutations.land(props.repo, targetID, opts);
        },
        result: "refresh",
      });
      setConfirmLand(false);
      setLandTarget(null);
      if (withDelete) setBranchNotice(branchOutcome(branchName(), result));
    } catch (e) {
      const code = (e as Partial<ApiError>)?.code;
      if (code === "checks_started" || code === "mirror_pending") {
        // No required check had run on the tip, so the server started them
        // instead of landing (or will once GitHub has the tip): the
        // refreshed bar reads "Checks started" or "Waiting for GitHub".
        setConfirmLand(false);
        setLandTarget(null);
        store.refresh(review).catch(() => {});
      } else if (code === "ci_files_changed") {
        // The lane's change touches CI setup files Land did not show: the
        // refreshed review turns Land into the warning.
        setConfirmLand(false);
        setLandTarget(null);
        store.refresh(review).catch(() => {});
      } else if (code === "stale_tip") {
        setError(staleTipMessage(e as ApiError));
        // Reloading a numbered patch URL stays on that patch; the link opens
        // the latest one.
        const latest = Math.max(0, ...(agg()?.patchsets ?? []).map((p) => p.num));
        setMovedTo(movedPatch(e as ApiError) ?? (latest || null));
      } else {
        setError(actionErrorMessage(e));
      }
    } finally {
      if (!reloading) setBusy(null);
    }
  }

  // PR merge reuses the native squash default, mapped onto GitHub's
  // commit_title/commit_message. A rebase merge carries no message
  // (GitHub ignores it), so the textarea is hidden when "rebase" is selected.
  const mergePRDefaultMessage = () => defaultLandMessage(props.initialAggregate, props.reviewId);

  function chooseMergeMethod(method: string) {
    setMergeMethod(method);
    if (mergeMessageEl && method !== "rebase")
      mergeMessageEl.value = defaultLandMessage(props.initialAggregate, props.reviewId);
  }

  // Both PR write-backs hit GitHub and return {sha}/{ok}, not a review
  // aggregate — and the git-derived aggregate genuinely doesn't move until
  // the webhook reconciles it, so there is no authoritative body to save.
  // The merge/close actions are retired as a store overlay: it shadows the
  // still-permissive server caps for every island until this island
  // unmounts, and it merges cleanly once the webhook flips them for real.
  let prRetire: (() => void) | undefined;
  const retirePRCaps = () => {
    prRetire ??= store.overlay(review, (b) => ({
      ...b,
      capabilities: {
        ...b.capabilities,
        can_merge_pr: false,
        can_close_pr: false,
        can_review_pr: false,
      },
    }));
  };
  onCleanup(() => prRetire?.());

  async function submitPRWriteBack(op: string, notice: string, fn: () => Promise<void>) {
    setBusy(op);
    setError(null);
    try {
      await fn();
      retirePRCaps();
      setConfirmMergePR(false);
      setConfirmClosePR(false);
      setPRNotice(notice);
      // Nudge a refetch in case the aggregate moved for other reasons
      // (best-effort: the write-back already succeeded); the webhook's own
      // SSE echo reconciles the real status later.
      store.refresh(review).catch(() => {});
    } catch (e) {
      const url = reconnectURL(e);
      if (url) navigate(url);
      else setError(actionErrorMessage(e));
    } finally {
      setBusy(null);
    }
  }

  const submitMergePR = () => {
    const method = mergeMethod();
    const message = method === "rebase" ? "" : (mergeMessageEl?.value ?? "").trim();
    return submitPRWriteBack("merge-pr", "PR merged", () =>
      mutations.mergePR(props.repo, props.reviewId, { merge_method: method, message }),
    );
  };

  const submitClosePR = () =>
    submitPRWriteBack("close-pr", "PR closed", () => mutations.closePR(props.repo, props.reviewId));

  // The viewer's own GitHub review of the PR, approve or request changes.
  // It goes to GitHub as theirs, with their GitHub token; a viewer whose
  // token GitStack cannot use is sent to connect GitHub again. The state
  // starts from the page and follows what they submit here.
  const [prReview, setPRReview] = createSignal(props.viewerPrReview ?? "");
  const [confirmRequestChanges, setConfirmRequestChanges] = createSignal(false);
  const [changesBody, setChangesBody] = createSignal("");
  let changesBodyEl: HTMLTextAreaElement | undefined;
  // The PR head this page shows: the server refuses the review once the PR
  // has moved past it, so nobody approves commits they did not see.
  const viewedHead = () => agg()?.patchsets?.find((p) => p.num === props.patchset)?.tip_sha ?? "";
  async function submitPRReview(event: "APPROVE" | "REQUEST_CHANGES", body = "") {
    setBusy(event === "APPROVE" ? "pr-approve" : "pr-request-changes");
    setError(null);
    try {
      const head = viewedHead();
      const res = await mutations.reviewPR(props.repo, props.reviewId, {
        event,
        ...(body ? { body } : {}),
        ...(head ? { commit_id: head } : {}),
      });
      setPRReview(res.state);
      setConfirmRequestChanges(false);
      setChangesBody("");
      if (res.lgtm_error) setError(res.lgtm_error);
      // The review joins the mirrored GitHub comments, and its LGTM moves
      // the landing policy's count. Wait for the review before clearing
      // busy, so Approve is not offered again for a round trip; the
      // server's events refresh other tabs.
      store.refresh(prComments(props.repo, props.reviewId)).catch(() => {});
      await store.refresh(review).catch(() => {});
    } catch (e) {
      const url = reconnectURL(e);
      if (url) navigate(url);
      else setError(actionErrorMessage(e));
    } finally {
      setBusy(null);
    }
  }
  const openRequestChanges = () => {
    setChangesBody("");
    void open(setConfirmRequestChanges);
  };
  const submitRequestChanges = () =>
    submitPRReview("REQUEST_CHANGES", (changesBodyEl?.value ?? changesBody()).trim());

  const confirming = () =>
    confirmLand() ||
    confirmAbandon() ||
    confirmMergePR() ||
    confirmClosePR() ||
    confirmRevert() ||
    confirmRequestChanges();
  const cancelConfirms = () => {
    setConfirmLand(false);
    setConfirmAbandon(false);
    setConfirmMergePR(false);
    setConfirmClosePR(false);
    setConfirmRevert(false);
    setConfirmRequestChanges(false);
  };

  // Revert opens a revert stack covering the picked review and everything
  // below it in the landed stack, then sends the viewer to its top review.
  async function openRevert() {
    await open(setConfirmRevert);
    if (revertPlan()) return;
    try {
      setRevertPlan(await mutations.revertPlan(props.repo, props.reviewId));
    } catch (e) {
      setError(actionErrorMessage(e));
    }
  }
  function pickRevertTop(id: string) {
    setRevertTop(id);
    if (!revertBranchEdited()) setRevertBranch(`revert-${id.toLowerCase()}`);
  }
  async function submitRevert() {
    let leaving = false;
    setBusy("revert");
    setError(null);
    try {
      const res = await mutations.revert(props.repo, revertTop(), revertBranch().trim());
      leaving = true;
      navigate(reviewPageURL(props.repo, res.top_review_id));
    } catch (e) {
      setError(actionErrorMessage(e));
    } finally {
      if (!leaving) setBusy(null);
    }
  }
  const [confirms, setConfirms] = createSignal<Confirms>();
  const open = async (setter: (v: boolean) => void) => {
    try {
      const m = await (confirmsLoad ??= import("./confirms"));
      setConfirms(() => m);
    } catch {
      confirmsLoad = undefined;
      setError("couldn't load this step; reload the page");
      return;
    }
    cancelConfirms();
    setError(null);
    setter(true);
  };

  const isOpen = () => reviewStatus() === "open";
  const native = () => !caps().is_pr_synced;
  const isAuthor = () => props.viewerIsAuthor ?? false;
  // The open reviews of the stack, for "Abandon stack, 3 reviews".
  const stackCount = () => openStack(agg(), props.reviewId).length;
  const self = () => landTargets().find((t) => t.review_id === props.reviewId);

  // plainLand: the land is allowed with every gate met. can_land also holds
  // when a repo owner's bypass skips missing LGTMs, a policy.star block or
  // the linked issue the policy needs; the bar never offers that as the
  // plain Land (see bypass below).
  const plainLand = () =>
    caps().can_land && gates().approvals.tone === "ok" && !agg()?.issue_required;

  // The next step, the one action the bar offers: anyone who can land a
  // review whose gates are all met gets Land. Otherwise only the author
  // gets a step (a reviewer's action is LGTM):
  //   blocked:   a blocker nobody clears by waiting (a rebase, a review
  //              below not pushed, checks that never reported): Land,
  //              disabled. Auto-merge would wait forever, so it is not
  //              offered.
  //   run-ci:    a mid-stack review CI never reached; run it on this tip.
  //   automerge: what is left clears on its own (an LGTM, checks running,
  //              even a failing check a new push fixes), so arm auto-merge.
  //   auto-on:   auto-merge is armed; the button turns it off.
  //   owner:     no one else can approve the review (ownerLand), so the
  //              owner lands it past its approvals: Land as owner. When no
  //              required check ran on the tip, the land starts them;
  //              while they run it is disabled. Auto-merge would wait
  //              forever, so it is not offered.
  type Step = "land" | "blocked" | "run-ci" | "automerge" | "auto-on" | "owner";
  const step = (): Step | null => {
    if (!isOpen() || !native() || !caps().can_write) return null;
    // A contributor's lane whose checks have not run: the land starts them.
    if (caps().lane_starts_ci && !plainLand()) return "land";
    if (!isAuthor()) return plainLand() ? "land" : ownerLand() && ownerLandable() ? "owner" : null;
    if (autoMerging()) return "auto-on";
    if (plainLand()) return "land";
    const g = gates();
    if (g.stack.tone === "bad") return "blocked";
    const t = self();
    const runCI = g.checks.tone === "idle" && t?.can_run_ci;
    if (ownerLand()) return runCI && !ownerStartsChecks() ? "run-ci" : "owner";
    if (g.checks.tone === "missing") return "blocked";
    if (runCI) return "run-ci";
    if (caps().can_set_automerge) return "automerge";
    return "blocked";
  };

  const asOwner = () => (step() === "owner" ? " as owner" : "");
  // laneLandCIFiles: Land starts a contributor's lane's CI, and the change
  // touches files CI setup reads. Land warns as Approve CI does, and its
  // press confirms the files for the tip the page shows.
  const laneLandCIFiles = (): CIFile[] =>
    step() === "land" && caps().lane_starts_ci && !plainLand() ? (caps().ci_files ?? []) : [];
  const laneLandWarns = () => laneLandCIFiles().length > 0;
  const landButtonTitle = () =>
    caps().lane_starts_ci && !plainLand()
      ? `Runs the checks on ${props.reviewId}; land again once they pass`
      : landTitle(props.reviewId, landCount()) + asOwner();
  // ownerStartsChecks: no required check ran on the tip and GitStack can
  // start them, so Land as owner is clickable: the server starts them and
  // answers checks_started. ownerLandable: the owner's land can go now.
  const ownerStartsChecks = () =>
    (caps().can_run_checks ?? false) &&
    !caps().checks_started &&
    caps().land_blocked_by === "checks_missing";
  const ownerLandable = () => caps().can_land || ownerStartsChecks();
  // ownerLand: only the author could give what this review's approvals
  // lack (the server's unmeetable: no other owner for an owner LGTM, too
  // few other writers for its LGTMs), every review below it is approved,
  // and the viewer may land past the policy as an owner with no LGTM of
  // their own to give. That land is the only one the review can get.
  const ownerLand = () => {
    const a = agg()?.approval;
    if (!a || a.approved || !a.unmeetable) return false;
    if (!caps().can_bypass_approvals || caps().can_lgtm) return false;
    const judged = agg()?.stack_approved ?? {};
    const ids = openStack(agg(), props.reviewId);
    return ids.slice(0, ids.indexOf(props.reviewId)).every((id) => judged[id] !== false);
  };

  // The owner bypass: a repo owner or site admin may land past unmet
  // policy gates (LGTMs and a linked issue under owners_bypass, required checks by
  // skip_checks), and only those: never past a rebase, a review below not
  // pushed, or anything else. It lives at the foot of the status popover,
  // naming what it skips; the action button never uses it, and auto-merge
  // never does either.
  // prefixApproved: every open review from the bottom through id meets the
  // approval policy as judged with no bypass.
  const prefixApproved = (id: string) => {
    const judged = agg()?.stack_approved ?? {};
    const ids = openStack(agg(), props.reviewId);
    return ids.slice(0, ids.indexOf(id) + 1).every((r) => judged[r] !== false);
  };
  const CHECK_CODES = new Set(["checks_failed", "checks_pending", "checks_missing"]);
  const bypass = (): { skips: string[]; skipChecks: boolean } | null => {
    if (!isOpen() || !native() || plainLand()) return null;
    // Land as owner already lands it past its approvals.
    if (ownerLand() && caps().can_land) return null;
    const c = caps();
    const g = gates();
    const code = c.land_blocked_by;
    if (g.stack.tone === "bad" || (code && !CHECK_CODES.has(code))) return null;
    const skips: string[] = [];
    if (g.approvals.tone === "bad") {
      if (!c.can_bypass_approvals) return null;
      skips.push("Skips the policy block");
    } else if (g.approvals.tone === "wait") {
      if (!c.can_bypass_approvals) return null;
      skips.push(approvalSkip());
    }
    if (agg()?.issue_required) {
      if (!c.can_bypass_approvals) return null;
      skips.push("Skips the linked issue");
    }
    const skipChecks = g.checks.tone !== "ok";
    if (skipChecks) {
      if (!c.can_skip_checks) return null;
      skips.push(checksSkip());
    }
    return skips.length > 0 ? { skips, skipChecks } : null;
  };
  // approvalSkip names the LGTMs the bypass skips: this review's count when
  // it alone is short, else every review of the land still waiting.
  const approvalSkip = (): string => {
    const a = agg()?.approval;
    const judged = agg()?.stack_approved ?? {};
    const ids = openStack(agg(), props.reviewId);
    const short = ids
      .slice(0, ids.indexOf(props.reviewId) + 1)
      .filter((id) => (id === props.reviewId ? a && !a.approved : judged[id] === false));
    if (short.length > 1 || (short.length === 1 && short[0] !== props.reviewId)) {
      const list =
        short.length === 1 ? short[0] : `${short.slice(0, -1).join(", ")} and ${short.at(-1)}`;
      return `Skips the LGTMs on ${list}`;
    }
    const more = a ? Math.max(a.lgtms_needed - a.lgtms, 0) : 0;
    if (more > 0) return `Skips ${more} ${more === 1 ? "LGTM" : "LGTMs"}`;
    if (a && a.waiting_on.length > 0) return `Skips the LGTM from ${a.waiting_on.join(", ")}`;
    if (a?.owner_lgtm_needed) return "Skips an owner LGTM";
    return "Skips an LGTM";
  };
  const checksSkip = (): string => {
    const rows = agg()?.checks?.required ?? [];
    const n = (state: string) => rows.filter((r) => r.state === state).length;
    const parts: string[] = [];
    for (const [state, word] of [
      ["failing", "failing"],
      ["running", "running"],
      ["missing", "unreported"],
    ] as const) {
      const k = n(state);
      if (k > 0) parts.push(`${k} ${word} ${k === 1 ? "check" : "checks"}`);
    }
    return `Skips ${parts.join(", ") || "the required checks"}`;
  };
  const BypassSection = () => (
    <Show when={bypass()}>
      {(b) => (
        <div class="rv-bypass" data-testid="owner-bypass">
          <div class="rv-pop-sec">Owner bypass</div>
          <For each={b().skips}>
            {(line) => (
              <div class="rv-bypass-skip">
                <SkipIcon />
                {line}
              </div>
            )}
          </For>
          <div class="rv-bypass-act">
            <button
              type="button"
              role="menuitem"
              class="gs-btn gs-btn-sm rv-bypass-btn"
              data-action="land-bypass"
              data-popover-close
              disabled={busy() !== null}
              onClick={() => openLand(null, "bypass")}
            >
              {landLabel(landCount())} anyway
            </button>
          </div>
        </div>
      )}
    </Show>
  );

  // The Land menu, on the author's caret: land a lower prefix (when the
  // stack has one), then abandon this review or the whole stack.
  const canAbandonStack = () => (caps().can_abandon_stack ?? false) && stackCount() > 1;
  const hasLandMenu = () =>
    hasOtherTargets() || bypass() !== null || caps().can_abandon || canAbandonStack();
  const openAbandon = (scope: "review" | "stack") => {
    setAbandonScope(scope);
    void open(setConfirmAbandon);
  };
  // What the abandon step takes, and, for one review, what happens to its
  // commits: the server hands a lower review's slice to the review above it
  // as a new patchset (whose LGTMs reset), drops the top review's commits
  // from the branch, and leaves a lone review's commits on the branch.
  const abandonPrompt = () => {
    const ids = openStack(agg(), props.reviewId);
    if (abandonScope() === "review" || ids.length < 2) return `Abandons ${props.reviewId}.`;
    return `Abandons ${ids[0]} to ${ids[ids.length - 1]}.`;
  };
  const abandonConsequence = () => {
    if (abandonScope() === "stack") return "";
    const ids = openStack(agg(), props.reviewId);
    const at = ids.indexOf(props.reviewId);
    if (ids.length < 2 || at < 0) return "Its commits stay on the branch, outside any review.";
    if (at === ids.length - 1) return "Its commits are dropped from the branch.";
    const above = ids[at + 1];
    return `Its changes move into ${above}, and ${above}'s LGTMs reset.`;
  };
  const abandonLabel = () =>
    abandonScope() === "stack" ? `Abandon ${countWord(stackCount())}` : "Abandon review";
  const confirmAbandonNow = () =>
    abandonScope() === "stack"
      ? pessimistic("abandon-stack", {
          send: () =>
            mutations.abandonStack(
              props.repo,
              props.reviewId,
              props.patchset,
              abandonReasonEl?.value ?? "",
            ),
        })
      : pessimistic("abandon", {
          send: () =>
            mutations.abandon(
              props.repo,
              props.reviewId,
              props.patchset,
              abandonReasonEl?.value ?? "",
            ),
        });

  // The destructive items closing a menu: abandon this review, or every
  // open review of the stack. The owner's stack menu shows them too.
  const AbandonReviewItem = () => (
    <button
      type="button"
      role="menuitem"
      class="rv-pop-opt rv-danger-opt"
      data-action="abandon"
      disabled={busy() !== null}
      onClick={() => openAbandon("review")}
    >
      <AbandonIcon />
      <span class="rv-pop-txt">Abandon this review</span>
    </button>
  );
  const AbandonStackItem = () => (
    <button
      type="button"
      role="menuitem"
      class="rv-pop-opt rv-danger-opt"
      data-action="abandon-stack"
      disabled={busy() !== null}
      onClick={() => openAbandon("stack")}
    >
      <AbandonIcon />
      <span class="rv-pop-txt">
        Abandon stack <span class="dim">· {countWord(stackCount())}</span>
      </span>
    </button>
  );
  const AbandonItems = () => (
    <>
      <Show when={caps().can_abandon}>
        <AbandonReviewItem />
      </Show>
      <Show when={canAbandonStack()}>
        <AbandonStackItem />
      </Show>
    </>
  );

  // The LGTM items the reviewer's LGTM menu and the owner's stack menu
  // share: withdraw the viewer's LGTM on this review, and LGTM every review
  // of the stack still waiting on theirs.
  const WithdrawLGTMItem = () => (
    <button
      type="button"
      role="menuitem"
      class="rv-pop-opt"
      data-action="lgtm-withdraw"
      disabled={busy() !== null}
      onClick={() => void withdrawOptimistic()}
    >
      <CrossIcon />
      <span class="rv-pop-txt">Withdraw LGTM</span>
    </button>
  );
  const StackLGTMItem = () => (
    <button
      type="button"
      role="menuitem"
      class="rv-pop-opt"
      data-action="lgtm-stack"
      title={stackLGTMTitle(stackLGTMIDs())}
      disabled={busy() !== null}
      onClick={() => void lgtmStack()}
    >
      <CheckAllIcon />
      <span class="rv-pop-txt">{stackLGTMLabel(stackLGTMIDs())}</span>
    </button>
  );

  const LandMenu = () => (
    <div
      id="rv-pop-land"
      class="rv-pop rv-pop-right rv-land-menu"
      role="menu"
      aria-label="Land options"
      data-testid="land-menu"
      hidden
    >
      <Show when={hasOtherTargets()}>
        <div class="rv-pop-sec">Land up to</div>
        <For each={landTargets()}>
          {(t) => {
            // A prefix lands from here only with its gates met: a
            // can_land that holds only by the owner's LGTM bypass reads as
            // still waiting on its LGTMs, with no Land button.
            const plain = () => t.can_land && prefixApproved(t.review_id);
            const state = () =>
              t.can_land && !plain()
                ? { text: "Needs an LGTM", tone: "wait" as const }
                : landRowState(t);
            return (
              <div class="rv-land-row" data-review-id={t.review_id}>
                <span class="what">
                  <span class="id">{t.review_id}</span>
                  <span class="dim">
                    {" "}
                    · {landTargetCaption(t.review_count, t.review_id === props.reviewId)}
                  </span>
                  <small classList={{ [`is-${state().tone}`]: true }}>
                    <Show
                      when={state().tone === "ok"}
                      fallback={state().tone === "bad" ? <CrossIcon /> : <DashedCircleIcon />}
                    >
                      <CheckIcon />
                    </Show>
                    {state().text}
                  </small>
                </span>
                <Show
                  when={plain()}
                  fallback={
                    <Show when={t.can_run_ci}>
                      <button
                        type="button"
                        class="gs-btn gs-btn-sm gs-btn-secondary"
                        data-action="run-ci"
                        aria-label={`Run CI on ${t.review_id}`}
                        disabled={busy() !== null}
                        onClick={() => void runCI(t)}
                      >
                        Run CI
                      </button>
                    </Show>
                  }
                >
                  <button
                    type="button"
                    class="gs-btn gs-btn-sm gs-btn-land"
                    data-action="land-target"
                    data-popover-close
                    aria-label={landTitle(t.review_id, t.review_count)}
                    disabled={busy() !== null}
                    onClick={() => openLand(t)}
                  >
                    Land
                  </button>
                </Show>
              </div>
            );
          }}
        </For>
      </Show>
      <Show when={bypass()}>
        <Show when={hasOtherTargets()}>
          <div class="rv-pop-hr" role="separator" />
        </Show>
        <BypassSection />
      </Show>
      <Show when={(hasOtherTargets() || bypass()) && (caps().can_abandon || canAbandonStack())}>
        <div class="rv-pop-hr" role="separator" />
      </Show>
      <AbandonItems />
    </div>
  );

  // The caret half of the author's split button, opening the Land menu.
  const LandCaret = () => (
    <Show when={hasLandMenu()}>
      <button
        type="button"
        class="rv-land-more"
        data-testid="land-menu-trigger"
        data-popover-trigger
        aria-haspopup="menu"
        aria-controls="rv-pop-land"
        aria-expanded="false"
        aria-label="Land options"
        title="Land options"
        disabled={busy() !== null}
      >
        <CaretIcon split />
      </button>
      <LandMenu />
    </Show>
  );

  // A repo owner who did not write the review LGTMs it like a reviewer (or
  // lands it, once every gate is met), and the caret beside that holds the
  // stack-wide controls an owner has: auto-merge, the owner bypass when it
  // applies, and abandoning the stack.
  const reviewer = () => isOpen() && native() && !isAuthor();
  const ownerNotAuthor = () => reviewer() && (caps().can_abandon ?? false);
  // The stack LGTM is offered only when it takes a review besides this
  // one, which the plain LGTM already covers.
  const stackLGTMOffered = () => reviewer() && stackLGTMIDs().some((id) => id !== props.reviewId);
  const stackSpan = () => {
    const ids = openStack(agg(), props.reviewId);
    return ids.length > 1 ? `${ids[0]} to ${ids[ids.length - 1]}` : ids[0];
  };
  // The button that opens a reviewer's menu (menu: the owner's stack menu
  // or a reviewer's LGTM menu), in whichever face the action takes.
  const MenuTrigger = (p: {
    menu: "rv-pop-stack" | "rv-pop-lgtm";
    class: string;
    label: string;
    testid: string;
    children: JSX.Element;
  }) => (
    <button
      type="button"
      class={p.class}
      data-testid={p.testid}
      data-popover-trigger
      aria-haspopup="menu"
      aria-controls={p.menu}
      aria-expanded="false"
      aria-label={p.label}
      title={p.label}
      disabled={busy() !== null}
    >
      {p.children}
    </button>
  );
  const StackMenu = () => (
    <div
      id="rv-pop-stack"
      class="rv-pop rv-pop-right rv-menu"
      role="menu"
      aria-label="Stack options"
      data-testid="stack-menu"
      hidden
    >
      <Show when={step() === "land" && caps().can_lgtm}>
        <button
          type="button"
          role="menuitem"
          class="rv-pop-opt"
          data-action="lgtm"
          disabled={busy() !== null}
          onClick={lgtmOptimistic}
        >
          <CheckIcon />
          <span class="rv-pop-txt">LGTM</span>
        </button>
      </Show>
      <Show when={caps().can_withdraw_lgtm}>
        <WithdrawLGTMItem />
      </Show>
      <Show when={(step() === "land" && caps().can_lgtm) || caps().can_withdraw_lgtm}>
        <div class="rv-pop-hr" role="separator" />
      </Show>
      <div class="rv-pop-sec">Stack, {stackSpan()}</div>
      <Show when={stackLGTMOffered()}>
        <StackLGTMItem />
      </Show>
      <Show when={caps().can_set_automerge}>
        <button
          type="button"
          role="menuitemcheckbox"
          class="rv-pop-opt rv-toggle-row"
          data-action="automerge"
          data-testid="automerge-switch"
          aria-checked={automerge()}
          disabled={busy() !== null}
          onClick={toggleAutomerge}
        >
          <span class="rv-tl">
            <MergeIcon />
            Auto-merge
          </span>
          <span class="rv-switch" classList={{ "is-on": automerge() }} aria-hidden="true" />
        </button>
        <div class="rv-pop-hr" role="separator" />
      </Show>
      <Show when={bypass()}>
        <BypassSection />
        <div class="rv-pop-hr" role="separator" />
      </Show>
      <Show when={canAbandonStack()} fallback={<AbandonReviewItem />}>
        <AbandonStackItem />
      </Show>
    </div>
  );

  // A reviewer's LGTM menu, on the caret beside LGTM or on "You gave LGTM":
  // withdraw their LGTM, and LGTM the rest of the stack.
  const LGTMMenu = () => (
    <div
      id="rv-pop-lgtm"
      class="rv-pop rv-pop-right rv-menu"
      role="menu"
      aria-label="LGTM options"
      data-testid="lgtm-menu"
      hidden
    >
      <Show when={caps().can_withdraw_lgtm}>
        <WithdrawLGTMItem />
      </Show>
      <Show when={stackLGTMOffered()}>
        <Show when={caps().can_withdraw_lgtm}>
          <div class="rv-pop-hr" role="separator" />
        </Show>
        <div class="rv-pop-sec">Stack, {stackSpan()}</div>
        <StackLGTMItem />
      </Show>
    </div>
  );

  // A reviewer's action: LGTM, split with its menu when the stack LGTM is
  // offered, then "You gave LGTM", which opens the menu. On a review only
  // an owner may LGTM, the menu still offers the rest of the stack.
  // Someone who cannot write the repo may LGTM (a public repo's
  // non-member), which shows and never counts: their button is a plain
  // one, tagged so.
  const uncounted = () => !caps().can_write;
  const Uncounted = () => (
    <Show when={uncounted()}>
      <span class="rv-uncounted bw-full" data-testid="lgtm-uncounted">
        not counted
      </span>
    </Show>
  );
  const ReviewerAction = () => (
    <Switch>
      <Match when={caps().can_lgtm}>
        <div class="rv-land" classList={{ "is-split": stackLGTMOffered() }}>
          <button
            type="button"
            class={uncounted() ? "rv-btn rv-land-btn" : "rv-primary rv-land-btn"}
            data-action="lgtm"
            disabled={busy() !== null}
            onClick={lgtmOptimistic}
          >
            <CheckIcon heavy />
            LGTM
            <Uncounted />
          </button>
          <Show when={stackLGTMOffered()}>
            <MenuTrigger
              menu="rv-pop-lgtm"
              class="rv-land-more"
              label="LGTM options"
              testid="lgtm-menu-trigger"
            >
              <CaretIcon split />
            </MenuTrigger>
            <LGTMMenu />
          </Show>
        </div>
      </Match>
      <Match when={caps().can_withdraw_lgtm}>
        <div class="rv-land">
          <MenuTrigger
            menu="rv-pop-lgtm"
            class={uncounted() ? "rv-given is-uncounted" : "rv-given"}
            label="You gave LGTM. LGTM options"
            testid="lgtm-given"
          >
            <CheckIcon heavy />
            <span class="bw-full">You gave LGTM</span>
            <span class="bw-short">LGTM</span>
            <Uncounted />
            <CaretIcon split />
          </MenuTrigger>
          <LGTMMenu />
        </div>
      </Match>
      <Match when={stackLGTMOffered()}>
        <div class="rv-land">
          <MenuTrigger
            menu="rv-pop-lgtm"
            class="rv-btn"
            label="LGTM options"
            testid="lgtm-menu-trigger"
          >
            <span>Stack</span>
            <CaretIcon split />
          </MenuTrigger>
          <LGTMMenu />
        </div>
      </Match>
    </Switch>
  );

  // The owner's caret when Land is their action (the review is ready): the
  // same stack menu, which then also holds their LGTM.
  const OwnerCaret = () => (
    <>
      <button
        type="button"
        class="rv-land-more"
        data-testid="stack-menu-trigger"
        data-popover-trigger
        aria-haspopup="menu"
        aria-controls="rv-pop-stack"
        aria-expanded="false"
        aria-label="Stack options"
        title="Stack options"
        disabled={busy() !== null}
      >
        <CaretIcon split />
      </button>
      <StackMenu />
    </>
  );

  // A PR-synced review's one action follows the viewer's next step, as
  // LGTM and Land do on a native review: Approve until they have approved
  // the PR's current head on GitHub, then Merge PR. The PR's author (whom
  // GitHub never lets review their own PR) gets Merge PR. The caret holds
  // the rest: Request changes, Merge PR while Approve leads, and Close PR.
  const prReviewable = () => isOpen() && (caps().can_review_pr ?? false);
  const prMergeable = () => (caps().can_merge_pr ?? false) && !prNotice();
  // Approve is also the viewer's LGTM. A GitHub approval that is not one
  // (given on GitHub, or before a push withdrew it) while the landing
  // policy still wants an LGTM they can give leaves Approve offered.
  const prApproved = () =>
    prReview() === "approved" && !(caps().can_lgtm && agg()?.approval?.approved === false);
  const prPrimary = (): "approve" | "merge" | null => {
    if (prNotice()) return null;
    if (prReviewable() && !prApproved()) return "approve";
    return prMergeable() ? "merge" : null;
  };
  const prMenuMerge = () => prPrimary() === "approve" && prMergeable();
  const prMenuClose = () => (caps().can_close_pr ?? false) && !prNotice();
  const hasPRMenu = () => prReviewable() || prMenuMerge() || prMenuClose();
  const prReviewWords = (): { full: string; short: string } | null => {
    if (!prReviewable() || prNotice()) return null;
    if (prApproved()) return { full: "You approved", short: "Approved" };
    if (prReview() === "changes_requested") {
      return { full: "You requested changes", short: "Changes" };
    }
    return null;
  };
  const PRMenu = () => (
    <>
      <button
        type="button"
        class="rv-land-more"
        data-testid="pr-menu-trigger"
        data-popover-trigger
        aria-haspopup="menu"
        aria-controls="rv-pop-pr"
        aria-expanded="false"
        aria-label="PR options"
        title="PR options"
        disabled={busy() !== null}
      >
        <CaretIcon split />
      </button>
      <div
        id="rv-pop-pr"
        class="rv-pop rv-pop-right rv-menu"
        role="menu"
        aria-label="PR options"
        data-testid="pr-menu"
        hidden
      >
        <Show when={prReviewable()}>
          <button
            type="button"
            role="menuitem"
            class="rv-pop-opt"
            data-action="pr-request-changes"
            disabled={busy() !== null}
            onClick={openRequestChanges}
          >
            <ChangesIcon />
            <span class="rv-pop-txt">Request changes</span>
          </button>
        </Show>
        <Show when={prMenuMerge()}>
          <button
            type="button"
            role="menuitem"
            class="rv-pop-opt"
            data-action="merge-pr"
            disabled={busy() !== null}
            onClick={() => void open(setConfirmMergePR)}
          >
            <MergeIcon />
            <span class="rv-pop-txt">Merge PR</span>
          </button>
        </Show>
        <Show when={prMenuClose()}>
          <Show when={prReviewable() || prMenuMerge()}>
            <div class="rv-pop-hr" role="separator" />
          </Show>
          <button
            type="button"
            role="menuitem"
            class="rv-pop-opt rv-danger-opt"
            data-action="close-pr"
            disabled={busy() !== null}
            onClick={() => void open(setConfirmClosePR)}
          >
            <CrossIcon />
            <span class="rv-pop-txt">Close PR</span>
          </button>
        </Show>
      </div>
    </>
  );

  const AutomergeLabel = (p: { on: boolean }) => (
    <>
      <MergeIcon />
      <span class="bw-full">{p.on ? "Auto-merge on" : "Auto-merge"}</span>
      <span class="bw-short">Auto</span>
    </>
  );

  return (
    <div class="action-panel rv-actions" data-testid="action-panel">
      <Show when={autoMerging() && !isAuthor() && native()}>
        <span class="rv-automerge-note" data-testid="automerge-note" title={AUTOMERGE_TITLE}>
          <MergeIcon />
          <span class="bw-full">Auto-merge on</span>
          <span class="bw-short">Auto</span>
        </span>
      </Show>
      <StatusButton
        status={gates()}
        people={people()}
        askAgain={askAgainLine()}
        editReviewers={props.canEditReviewers === true}
        requestOwners={requestOwners()}
        checksAction={checksAction()}
        sourceURL={sourceURL}
        readyMove={caps().can_set_ready ? { repo: props.repo, reviewId: props.reviewId } : null}
        rerun={rerunAction}
        addBuilderURL={
          agg()?.checks?.can_add_builder
            ? `${repoPageURL(props.repo)}/settings?section=builders`
            : null
        }
        busy={busy() !== null}
      />
      <PublishAllIndicator
        ctx={{ repo: props.repo, reviewId: props.reviewId, patchset: props.patchset }}
        patchsetNum={props.patchset}
      />
      <Show when={branchNotice()}>
        <span
          class="action-panel-notice rv-status is-muted"
          data-testid="action-panel-branch-status"
        >
          {branchNotice()}
        </span>
      </Show>
      <Show when={prNotice()}>
        <span class="action-panel-notice rv-status is-success" data-testid="action-panel-pr-status">
          {prNotice()}
        </span>
      </Show>
      <Show when={ciSlot()}>
        <div class="rv-land">
          <button
            type="button"
            class="rv-btn rv-land-btn"
            classList={{ "rv-run-ci": !ciFilesShown(), "rv-ci-warn": ciFilesShown() }}
            data-action={approveCIOffered() ? "approve-ci" : "rerun-ci"}
            aria-describedby={ciFilesShown() ? "rv-ci-files" : undefined}
            title={ciFilesShown() ? undefined : `${ciVerb()} CI on ${props.reviewId}`}
            disabled={busy() !== null}
            onClick={() => void approveCI()}
          >
            <Show when={ciFilesShown()}>
              <WarnIcon />
            </Show>
            {ciVerb()} CI
          </button>
          <Show when={ciFilesShown()}>
            <CIFilesCard id="rv-ci-files" testid="approve-ci-files" files={ciFiles()} />
          </Show>
        </div>
      </Show>
      <Show when={cancelCIOffered()}>
        <div class="rv-land">
          <button
            type="button"
            class="rv-btn rv-land-btn rv-ci-cancel"
            data-action="cancel-ci"
            title={`Cancel CI on ${props.reviewId}`}
            disabled={busy() !== null}
            onClick={() => void cancelCI()}
          >
            <StopIcon />
            Cancel CI
          </button>
        </div>
      </Show>
      <Show when={step()}>
        {(st) => (
          <div class="rv-land" classList={{ "is-split": hasLandMenu() || ownerNotAuthor() }}>
            <Show when={st() === "land" || st() === "blocked" || st() === "owner"}>
              <button
                type="button"
                class="rv-primary rv-land-btn"
                classList={{ "rv-ci-warn": laneLandWarns() }}
                data-action={st() === "owner" ? "land-owner" : "land"}
                disabled={
                  busy() !== null || st() === "blocked" || (st() === "owner" && !ownerLandable())
                }
                aria-expanded={confirmLand() && !landTarget()}
                aria-label={landButtonTitle()}
                aria-describedby={laneLandWarns() ? "rv-land-ci-files" : undefined}
                title={laneLandWarns() ? undefined : landButtonTitle()}
                onClick={() =>
                  confirmLand() && !landTarget()
                    ? setConfirmLand(false)
                    : openLand(null, st() === "owner" ? "owner" : "plain")
                }
              >
                <Show when={laneLandWarns()}>
                  <WarnIcon />
                </Show>
                <span class="bw-full">{landLabel(landCount()) + asOwner()}</span>
                <span class="bw-short">{landShortLabel(landCount())}</span>
              </button>
            </Show>
            <Show when={laneLandWarns()}>
              <CIFilesCard id="rv-land-ci-files" testid="land-ci-files" files={laneLandCIFiles()} />
            </Show>
            <Show when={st() === "run-ci"}>
              <button
                type="button"
                class="rv-btn rv-land-btn rv-run-ci"
                data-action="bar-run-ci"
                title={`Run CI on ${props.reviewId} and the reviews below it`}
                disabled={busy() !== null}
                onClick={() => {
                  const t = self();
                  if (t) void runCI(t);
                }}
              >
                Run CI
              </button>
            </Show>
            <Show when={st() === "automerge" || st() === "auto-on"}>
              <button
                type="button"
                class="rv-btn rv-land-btn"
                data-action="automerge"
                data-testid="automerge-toggle"
                aria-pressed={st() === "auto-on"}
                title={st() === "auto-on" ? AUTOMERGE_TITLE : "Land the stack once it is ready"}
                disabled={busy() !== null}
                onClick={toggleAutomerge}
              >
                <AutomergeLabel on={st() === "auto-on"} />
              </button>
            </Show>
            <Show when={!ownerNotAuthor()} fallback={<OwnerCaret />}>
              <LandCaret />
            </Show>
          </div>
        )}
      </Show>
      <Show when={reviewer() && !step() && !ownerNotAuthor()}>
        <ReviewerAction />
      </Show>
      <Show when={ownerNotAuthor() && !step()}>
        <Show
          when={caps().can_lgtm}
          fallback={
            <div class="rv-land">
              <Show
                when={caps().can_withdraw_lgtm}
                fallback={
                  <MenuTrigger
                    menu="rv-pop-stack"
                    class="rv-btn"
                    label="Stack options"
                    testid="stack-menu-trigger"
                  >
                    <span>Stack</span>
                    <CaretIcon split />
                  </MenuTrigger>
                }
              >
                <MenuTrigger
                  menu="rv-pop-stack"
                  class="rv-given"
                  label="You gave LGTM. Stack options"
                  testid="lgtm-given"
                >
                  <CheckIcon heavy />
                  <span class="bw-full">You gave LGTM</span>
                  <span class="bw-short">LGTM</span>
                  <CaretIcon split />
                </MenuTrigger>
              </Show>
              <StackMenu />
            </div>
          }
        >
          <div class="rv-land is-split">
            <button
              type="button"
              class="rv-primary rv-land-btn"
              data-action="lgtm"
              disabled={busy() !== null}
              onClick={lgtmOptimistic}
            >
              <CheckIcon heavy />
              LGTM
            </button>
            <MenuTrigger
              menu="rv-pop-stack"
              class="rv-land-more"
              label="Stack options"
              testid="stack-menu-trigger"
            >
              <CaretIcon split />
            </MenuTrigger>
            <StackMenu />
          </div>
        </Show>
      </Show>
      <Show when={prReviewWords()}>
        {(w) => (
          <span
            class="rv-given"
            classList={{ "is-changes": prReview() === "changes_requested" }}
            data-testid="pr-review-given"
          >
            <Show when={prReview() === "approved"} fallback={<ChangesIcon />}>
              <CheckIcon heavy />
            </Show>
            <span class="bw-full">{w().full}</span>
            <span class="bw-short">{w().short}</span>
          </span>
        )}
      </Show>
      <Show when={prPrimary()}>
        {(primary) => (
          <div class="rv-land" classList={{ "is-split": hasPRMenu() }}>
            <Show
              when={primary() === "approve"}
              fallback={
                <button
                  type="button"
                  class="rv-primary rv-land-btn"
                  data-action="merge-pr"
                  disabled={busy() !== null}
                  aria-expanded={confirmMergePR()}
                  onClick={() =>
                    confirmMergePR() ? setConfirmMergePR(false) : void open(setConfirmMergePR)
                  }
                >
                  Merge PR
                </button>
              }
            >
              <button
                type="button"
                class="rv-primary rv-land-btn"
                data-action="pr-approve"
                title="Approve on GitHub as you"
                disabled={busy() !== null}
                onClick={() => void submitPRReview("APPROVE")}
              >
                <CheckIcon heavy />
                Approve
              </button>
            </Show>
            <Show when={hasPRMenu()}>
              <PRMenu />
            </Show>
          </div>
        )}
      </Show>
      <Show when={reviewStatus() === "landed" && caps().can_revert}>
        <button
          type="button"
          class="rv-btn"
          data-action="revert"
          aria-expanded={confirmRevert()}
          disabled={busy() !== null}
          onClick={() => (confirmRevert() ? setConfirmRevert(false) : void openRevert())}
        >
          <RevertIcon />
          Revert
        </button>
      </Show>
      <Show when={confirming()}>
        <div
          class="rv-confirm"
          role="dialog"
          aria-label={
            confirmLand()
              ? "Land"
              : confirmAbandon()
                ? abandonLabel()
                : confirmMergePR()
                  ? "Merge PR"
                  : confirmRevert()
                    ? "Revert"
                    : confirmRequestChanges()
                      ? "Request changes"
                      : "Close PR"
          }
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              e.stopPropagation();
              cancelConfirms();
            }
          }}
        >
          <Show when={confirms()} keyed>
            {(m) => (
              <>
                <Show when={confirmLand()}>
                  <p class="action-panel-confirm-prompt" data-testid="land-confirm-scope">
                    {landTitle(confirmLandID(), confirmLandCount())}.
                  </p>
                  <m.LandConfirm
                    busy={busy() !== null}
                    landing={busy() === "land"}
                    base={baseBranch()}
                    selected={landMergeKind()}
                    label={
                      landVia() === "bypass"
                        ? `${landLabel(confirmLandCount())} anyway`
                        : landVia() === "owner"
                          ? `${landLabel(confirmLandCount())} as owner`
                          : landLabel(confirmLandCount())
                    }
                    defaultMessage={landDefaultMessage()}
                    messageRef={(el) => (landMessageEl = el)}
                    branch={landsWholeStack() ? branchName() : ""}
                    deleteBranch={deleteBranch()}
                    onDeleteBranch={setDeleteBranch}
                    // Switching kinds remounts the message box (only a squash
                    // has one), so it starts again from the default.
                    onSelect={setLandMergeKind}
                    onConfirm={() => void landWithMessage()}
                    onCancel={() => setConfirmLand(false)}
                  />
                </Show>
                <Show when={confirmAbandon()}>
                  <p class="action-panel-confirm-prompt" data-testid="abandon-confirm-scope">
                    {abandonPrompt()}
                  </p>
                  <m.AbandonConfirm
                    busy={busy() !== null}
                    label={abandonLabel()}
                    consequence={abandonConsequence()}
                    reasonRef={(el) => (abandonReasonEl = el)}
                    onConfirm={() => void confirmAbandonNow()}
                    onCancel={() => setConfirmAbandon(false)}
                  />
                </Show>
                <Show when={confirmMergePR()}>
                  <m.MergePRConfirm
                    busy={busy() !== null}
                    methods={mergeMethods()}
                    selected={mergeMethod()}
                    base={baseBranch()}
                    defaultMessage={mergePRDefaultMessage()}
                    messageRef={(el) => (mergeMessageEl = el)}
                    onSelect={chooseMergeMethod}
                    onConfirm={submitMergePR}
                    onCancel={() => setConfirmMergePR(false)}
                  />
                </Show>
                <Show when={confirmRevert()}>
                  <m.RevertConfirm
                    busy={busy() !== null}
                    stack={revertPlan()?.stack}
                    reviewId={props.reviewId}
                    selected={revertTop()}
                    branch={revertBranch()}
                    onSelect={pickRevertTop}
                    onBranch={(name) => {
                      setRevertBranchEdited(true);
                      setRevertBranch(name);
                    }}
                    onConfirm={() => void submitRevert()}
                    onCancel={() => setConfirmRevert(false)}
                  />
                </Show>
                <Show when={confirmRequestChanges()}>
                  <m.RequestChangesConfirm
                    busy={busy() !== null}
                    bodyRef={(el) => (changesBodyEl = el)}
                    hasBody={changesBody().trim() !== ""}
                    onBody={setChangesBody}
                    onConfirm={() => void submitRequestChanges()}
                    onCancel={() => setConfirmRequestChanges(false)}
                  />
                </Show>
                <Show when={confirmClosePR()}>
                  <m.ClosePRConfirm
                    busy={busy() !== null}
                    onConfirm={submitClosePR}
                    onCancel={() => setConfirmClosePR(false)}
                  />
                </Show>
              </>
            )}
          </Show>
          <Show when={error()}>
            <div class="action-panel-error" data-testid="action-panel-error" role="alert">
              {error()}
              <MovedLink patchset={movedTo()} href={patchURL} />
            </div>
          </Show>
        </div>
      </Show>
      <Show when={error() && !confirming()}>
        <div class="rv-confirm rv-error-panel" role="alert">
          <div class="action-panel-error" data-testid="action-panel-error">
            {error()}
            <MovedLink patchset={movedTo()} href={patchURL} />
          </div>
          <button
            type="button"
            class="rv-error-dismiss"
            aria-label="Dismiss"
            onClick={() => setError(null)}
          >
            <CrossIcon />
          </button>
        </div>
      </Show>
    </div>
  );
}

// CIFilesCard is the card a button that runs a contributor's CI shows on
// hover or focus when the change touches files CI setup reads: Approve CI,
// and Land when the land starts the lane's CI.
function CIFilesCard(props: { id: string; testid: string; files: CIFile[] }) {
  return (
    <div
      id={props.id}
      class="rv-pop rv-pop-right rv-ci-files"
      role="tooltip"
      data-testid={props.testid}
    >
      <div class="rv-ci-files-head">
        <WarnIcon />
        <span>This review changes the CI you are about to run.</span>
      </div>
      <For each={props.files}>
        {(f) => (
          <div class="rv-check-row rv-ci-file" data-ci-file={f.path}>
            <FileIcon />
            <span class="name">{f.path}</span>
            <span class="state">
              <Show when={f.added > 0}>
                <span class="rv-ci-add">+{f.added}</span>
              </Show>
              <Show when={f.added > 0 && f.removed > 0}> </Show>
              <Show when={f.removed > 0}>
                <span class="rv-ci-del">-{f.removed}</span>
              </Show>
            </span>
          </div>
        )}
      </For>
    </div>
  );
}

// MovedLink opens the patch a refused action found the review had moved to.
function MovedLink(props: { patchset: number | null; href: (n: number) => string }) {
  return (
    <Show when={props.patchset}>
      {(n) => (
        <>
          {" "}
          <a href={props.href(n())}>Open patch {n()}</a>
        </>
      )}
    </Show>
  );
}

// branchOutcome is the bar's note on the branch after a land that asked to
// delete it.
function branchOutcome(branch: string, result: LandResult): string {
  if (result.branch_deleted) return `Deleted branch ${branch}`;
  if (result.branch_kept) return `Kept branch ${branch}: ${result.branch_kept}`;
  return `Branch ${branch} was already deleted`;
}

const AUTOMERGE_TITLE =
  "Auto-merge is on: the stack lands itself once it is approved and CI passes";
