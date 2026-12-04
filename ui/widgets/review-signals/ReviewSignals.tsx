import { createEffect, onCleanup } from "solid-js";
import type { LGTM } from "../shared/api-types";
import type { Store } from "../shared/store";
import type { SSEBus } from "../shared/sse";
import { aggregate } from "../shared/resources";
import { subscribePageRefresh } from "./pageRefresh";
import { createRailRefresher } from "./railRefresh";

// ReviewSignals keeps the review page's server HTML in step with the live
// review (issue #126): the main pane's LGTM, landed and abandoned classes,
// the page refresh of the header and Stack rail when the stack moves, and
// the Comments rail when threads change. It renders nothing itself: the
// review bar's status button (the action-panel island) shows approvals and
// checks.

export interface ReviewSignalsProps {
  reviewId: string;
  repo: string;
  patchset: number;
  branch: string;
  initialApproved: boolean;
}

// The store owns event-driven revalidation of the aggregate (use() below);
// the SSE bus is here only to tell the page's server HTML when the stack
// moved (pageRefresh.ts).
export interface ReviewSignalsDeps {
  store: Store;
  sse: SSEBus;
}

// activeLgtms mirrors the server-side row filter (reviewLGTMRows): only
// active, non-withdrawn LGTMs render.
function activeLgtms(lgtms: LGTM[] | undefined): LGTM[] {
  return (lgtms ?? []).filter((l) => !l.withdrawn && l.status === "active");
}

export function ReviewSignals(props: ReviewSignalsProps & ReviewSignalsDeps) {
  // Deps are static for the island's life. Captured once so a JSX prop
  // expression (compiled to a getter) can't hand out a different instance
  // per access.
  const store = props.store;
  // The classes derive from the shared aggregate; the SSR props fill in
  // until it has data (ActionPanel seeds the page-load aggregate, and any
  // island's mutation saves fresher ones). The store listens on the review
  // and its branch: any event there refetches the aggregate.
  const agg = store.use(aggregate(props.repo, props.reviewId, props.patchset, props.branch));
  // Approved means the repo's approval policy is met (the aggregate's
  // verdict) with at least one LGTM counting toward it: under min_lgtms = 2
  // one LGTM is not enough, and under min_lgtms = 0 a review nobody has
  // approved meets the policy but must not read as LGTM'd. SSR stamps the
  // same state until the live aggregate has data.
  const approved = () => {
    const a = agg();
    if (!a) return props.initialApproved;
    return a.approval
      ? a.approval.approved && a.approval.lgtms > 0
      : activeLgtms(a.lgtms).length > 0;
  };

  // Live `has-lgtm` on the main pane: a state class (no styling of its own
  // since the header's chip and ribbon carry the state) that tests and
  // scripts read. It is stamped server-side by views.reviewMainClass; drive
  // it from the same aggregate the bar renders from so it never lags.
  //
  // Gating mirrors reviewMainClass: is-uncovered / is-pending-publish are
  // page-shape states it short-circuits before ever considering LGTMs
  // (the aggregate can't move them), so leave those panes alone; otherwise
  // only an open review with active LGTMs carries the class. Until a live
  // snapshot exists the SSR-stamped class is already correct, so no-op.
  //
  // No onCleanup needed beyond Solid's effect disposal: across an hx-boost
  // swap the pane HTML is replaced by fresh SSR, so a class left on the
  // discarded element is unreachable.
  //
  // The pane's is-landed / is-abandoned classes follow the aggregate the
  // same way, so a review that lands while the page is open takes them with
  // the bar; the header's chip and landed strip come from the page refresh
  // below.
  createEffect(() => {
    const a = agg();
    if (!a) return;
    const el = document.querySelector(".c__rv-main");
    if (!el) return; // island can mount without the pane (tests)
    if (el.classList.contains("is-uncovered") || el.classList.contains("is-pending-publish")) {
      return;
    }
    el.classList.toggle("is-landed", a.status === "landed");
    el.classList.toggle("is-abandoned", a.status === "abandoned");
    el.classList.toggle("has-lgtm", a.status === "open" && approved());
  });

  // The header and the rail's Stack section are server HTML. When the
  // review or its stack changes (here or by someone else, over SSE), ask
  // them to re-fetch themselves (pageRefresh.ts).
  onCleanup(
    subscribePageRefresh(props.sse, props.repo, [
      `review:${props.repo}:${props.reviewId}`,
      ...(props.branch ? [`branch:${props.repo}:${props.branch}`] : []),
    ]),
  );

  // The left rail's Comments and Files sections are server HTML. When the
  // review's threads change (a comment posted, answered, resolved, edited,
  // or deleted here, or by someone else over SSE), ask them to re-fetch
  // themselves (railRefresh.ts).
  const refreshRail = createRailRefresher();
  createEffect(() => refreshRail(agg()));

  return null;
}
