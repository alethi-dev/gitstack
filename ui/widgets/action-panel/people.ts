// The review's people as the review bar's status popover lists them: the
// requested reviewers, then whoever approved unasked or had an LGTM a new
// patch cleared, one row each with one state word. Mirrors
// ui/server/review_reviewers.go (reviewerEntries), which draws the same
// list in the meta row and the reviewer picker.
import type { AggregateReview, Identity, LGTM } from "../shared/api-types";

// identityLabel mirrors views.reviewIdentityLabel: handle, else name, else a
// truncated ULID.
export function identityLabel(id: Identity): string {
  if (id.handle) return id.handle;
  if (id.name) return id.name;
  if (id.ulid && id.ulid.length > 9) return id.ulid.slice(0, 9) + "...";
  return id.ulid ?? "";
}

// The avatar ring: lgtm green (approved), rereview amber (an LGTM a new
// patch cleared), noted (an LGTM the landing policy never counts) and none
// without one.
export type SignalState = "lgtm" | "noted" | "rereview" | "none";

export interface SignalPerson {
  key: string;
  label: string;
  initial: string;
  // avatarUrl is the person's GitHub avatar, or "" when they have none.
  avatarUrl: string;
  state: SignalState;
  // stateLabel is the one word beside the handle: approved, cleared,
  // commented, waiting, queued (a draft's), or can't approve.
  stateLabel: string;
  // detail is what the row's hover title adds: "LGTM on patch 3".
  detail: string;
  requested: boolean;
  // struck: they can't approve, so the handle is struck through.
  struck: boolean;
}

// The patchset kinds that withdraw a review's LGTMs (store.ResetsLGTMs):
// new content. A rebase keeps them.
const RESETS = new Set(["fast_forward", "force_push"]);

// clearedBy names the patch that cleared an LGTM given on patch granted.
function clearedBy(agg: AggregateReview, granted: number): string {
  const ps = (agg.patchsets ?? []).find((p) => p.num > granted && RESETS.has(p.kind));
  return ps ? `cleared by patch ${ps.num}` : "cleared by a later patch";
}

// isDraft says the review is open above its stack's ready line, so its
// requested reviewers have not been told.
export function isDraft(agg: AggregateReview | undefined): boolean {
  return (
    (agg?.status ?? "open") === "open" &&
    agg?.ready === false &&
    agg?.stack_ready !== undefined &&
    agg?.stack_ready !== null
  );
}

// signalPeople lists the review's reviewers with their state, in the
// order the meta row shows them: requested reviewers as they were asked,
// then the people who approved without being asked or whose LGTM a new
// patch cleared.
export function signalPeople(
  agg: AggregateReview | undefined,
  cantApprove: readonly string[] = [],
): SignalPerson[] {
  if (!agg) return [];
  const cannot = new Set(cantApprove);
  const draft = isDraft(agg);
  const lgtms = new Map<string, LGTM>();
  for (const l of agg.lgtms ?? []) if (l.reviewer.ulid) lgtms.set(l.reviewer.ulid, l);
  const reReview = new Set((agg.re_review_requests ?? []).map((r) => r.addressee.ulid));
  const commented = new Set<string>();
  const openThreads = new Map<string, number>();
  for (const c of agg.comments ?? []) {
    commented.add(c.author.ulid);
    if (!c.parent_id && !c.thread?.resolved && !c.hidden) {
      openThreads.set(c.author.ulid, (openThreads.get(c.author.ulid) ?? 0) + 1);
    }
  }
  const selfApproved = new Set(agg.approval?.self_approved ?? []);

  const entry = (id: Identity, requested: boolean): SignalPerson => {
    const label = identityLabel(id);
    const l = lgtms.get(id.ulid);
    const active = !!l && l.status === "active" && !l.withdrawn;
    const cleared = !!l && !active && l.client_kind === "system";
    let state: SignalState = "none";
    let word: string;
    let detail: string;
    let struck = false;
    const cant = (!!l && !!l.non_member) || cannot.has(id.ulid);
    if (active && cant) {
      state = "noted";
      word = "can't approve";
      detail = `LGTM on patch ${l!.granted_at_patchset}, not counted`;
      struck = true;
    } else if (active) {
      state = "lgtm";
      word = "approved";
      detail = `LGTM on patch ${l!.granted_at_patchset}`;
      if (l!.client_kind === "agent") detail += " from an agent";
      if (selfApproved.has(id.handle)) detail += " (self, agent-written)";
    } else if (cant) {
      word = "can't approve";
      detail = "Can't approve this review";
      struck = true;
    } else if (cleared) {
      state = "rereview";
      word = "cleared";
      detail = `LGTM on patch ${l!.granted_at_patchset}, ${clearedBy(agg, l!.granted_at_patchset)}`;
    } else if (commented.has(id.ulid)) {
      word = "commented";
      const n = openThreads.get(id.ulid) ?? 0;
      detail =
        n === 0 ? "Commented, no LGTM" : `${n} open ${n === 1 ? "thread" : "threads"}, no LGTM`;
    } else if (draft) {
      word = "queued";
      detail = `Notified when ${agg.review_id} is ready`;
    } else {
      word = "waiting";
      detail = "No LGTM yet";
    }
    if (reReview.has(id.ulid)) detail += ", asked to look again";
    if (!requested) detail += ", not requested";
    return {
      key: id.ulid || id.handle || id.name,
      label,
      initial: label.slice(0, 1).toUpperCase(),
      avatarUrl: id.avatar_url,
      state,
      stateLabel: word,
      detail,
      requested,
      struck,
    };
  };

  const out: SignalPerson[] = [];
  const seen = new Set<string>();
  for (const id of agg.reviewers ?? []) {
    const key = id.ulid || id.handle || id.name;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(entry(id, true));
  }
  for (const l of agg.lgtms ?? []) {
    const id = l.reviewer;
    if (!id.ulid || seen.has(id.ulid) || id.bot) continue;
    const active = l.status === "active" && !l.withdrawn;
    if (!active && l.client_kind !== "system") continue;
    seen.add(id.ulid);
    out.push(entry(id, false));
  }
  return out;
}

// askAgain are the people the author may ask to look at the latest patch:
// those holding an LGTM on an earlier patch whom the server lets them ask
// (re_review_eligible_addressees), and have not been asked since.
export function askAgain(
  agg: AggregateReview | undefined,
  eligible: Identity[],
  latestPatchset: number,
): Identity[] {
  if (!agg || eligible.length === 0) return [];
  const asked = new Set((agg.re_review_requests ?? []).map((r) => r.addressee.ulid));
  const earlier = new Set(
    (agg.lgtms ?? [])
      .filter(
        (l) =>
          l.status === "active" &&
          !l.withdrawn &&
          !l.non_member &&
          l.granted_at_patchset < latestPatchset,
      )
      .map((l) => l.reviewer.ulid),
  );
  return eligible.filter((id) => earlier.has(id.ulid) && !asked.has(id.ulid));
}
