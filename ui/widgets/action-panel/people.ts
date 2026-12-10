// The review's people and groups as the review bar's status popover lists
// them: the server's reviewer states (aggregate.reviewer_states), one row
// each with one state word. Mirrors ui/server/review_reviewers.go
// (reviewerEntries), which draws the same list in the meta row and the
// reviewer picker.
import type { AggregateReview, Identity, ReviewerState } from "../shared/api-types";

// identityLabel mirrors views.reviewIdentityLabel: handle, else name, else a
// truncated ULID.
export function identityLabel(id: Identity): string {
  if (id.handle) return id.handle;
  if (id.name) return id.name;
  if (id.ulid && id.ulid.length > 9) return id.ulid.slice(0, 9) + "...";
  return id.ulid ?? "";
}

// The avatar ring: lgtm green (approved), rereview amber (an LGTM a new
// patch made outdated), noted (an LGTM the landing policy never counts) and none
// without one.
export type SignalState = "lgtm" | "noted" | "rereview" | "none";

export interface SignalPerson {
  key: string;
  label: string;
  initial: string;
  // avatarUrl is the person's GitHub avatar, or "" when they have none.
  avatarUrl: string;
  // group: a group request (the repo's owners, a policy group), drawn with
  // the group glyph.
  group: boolean;
  state: SignalState;
  // stateLabel is the one word beside the handle: approved, outdated,
  // commented, waiting, queued (a draft's), or can't approve.
  stateLabel: string;
  // detail is what the row's hover title adds: "LGTM on patch 3".
  detail: string;
  requested: boolean;
  // struck: their LGTM would not count, so the handle is struck through.
  struck: boolean;
  // groups: the groups a person is in among those the review may request;
  // a group's own name for a group.
  groups: string[];
}

// forNeed splits people by the LGTM need they could meet: each need that
// names groups lists those groups and their members, in order; rest is
// everyone no such need lists.
export function forNeed(
  people: SignalPerson[],
  needs: (string[] | undefined)[],
): { lists: (SignalPerson[] | null)[]; rest: SignalPerson[] } {
  const shown = new Set<string>();
  const lists = needs.map((groups) => {
    if (!groups || groups.length === 0) return null;
    const list = people.filter((p) => p.groups.some((g) => groups.includes(g)));
    for (const p of list) shown.add(p.key);
    return list;
  });
  return { lists, rest: people.filter((p) => !shown.has(p.key)) };
}

// The patchset kinds that withdraw a review's LGTMs (store.ResetsLGTMs):
// new content. A rebase keeps them.
const RESETS = new Set(["fast_forward", "force_push"]);

// outdatedBy names the patch that made an LGTM given on patch granted
// outdated: "patch 3 changed the code".
function outdatedBy(agg: AggregateReview, granted: number): string {
  const ps = (agg.patchsets ?? []).find((p) => p.num > granted && RESETS.has(p.kind));
  return ps ? `patch ${ps.num} changed the code` : "a later patch changed the code";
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

// groupDetail is a waiting group's title: "Any 1 of 3 people in security".
function groupDetail(name: string, size: number): string {
  return `Any 1 of ${size === 1 ? "1 person" : `${size} people`} in ${name}`;
}

// signalPeople lists the review's reviewers with their state, in the
// server's order: requested people as they were asked, then requested
// groups, then whoever holds an LGTM unasked.
export function signalPeople(agg: AggregateReview | undefined): SignalPerson[] {
  if (!agg) return [];
  const draft = isDraft(agg);
  const reReview = new Set((agg.re_review_requests ?? []).map((r) => r.addressee.ulid));
  const selfApproved = new Set(agg.approval?.self_approved ?? []);
  const out: SignalPerson[] = [];
  for (const st of agg.reviewer_states ?? []) {
    if (st.person?.bot) continue;
    out.push(signalPerson(agg, st, draft, reReview, selfApproved));
  }
  return out;
}

function signalPerson(
  agg: AggregateReview,
  st: ReviewerState,
  draft: boolean,
  reReview: Set<string>,
  selfApproved: Set<string>,
): SignalPerson {
  const group = st.kind === "group" && !!st.group;
  const label = group ? st.group!.name : st.person ? identityLabel(st.person) : st.key;
  const lgtm = `LGTM on patch ${st.lgtm_patchset ?? 0}`;
  let state: SignalState = "none";
  let word = "";
  let detail = "";
  let struck = false;
  switch (st.state) {
    case "approved":
      state = "lgtm";
      word = "approved";
      detail = group && st.met_by ? `Met by ${identityLabel(st.met_by)}, ${lgtm}` : lgtm;
      if (st.lgtm_client_kind === "agent") detail += " from an agent";
      if (!group && selfApproved.has(label)) detail += " (self, agent-written)";
      break;
    case "outdated":
      state = "rereview";
      word = "outdated";
      detail = `${lgtm}; ${outdatedBy(agg, st.lgtm_patchset ?? 0)}`;
      break;
    case "cannot_approve":
      word = "can't approve";
      struck = true;
      if (group) {
        detail = `No one in ${label} can approve this review`;
      } else if ((st.lgtm_patchset ?? 0) > 0 && st.lgtm_client_kind !== "system") {
        state = "noted";
        detail = `${lgtm}, not counted`;
      } else {
        detail = "Can't approve this review";
      }
      break;
    case "commented": {
      word = "commented";
      const n = st.open_threads;
      detail =
        n === 0 ? "Commented, no LGTM" : `${n} open ${n === 1 ? "thread" : "threads"}, no LGTM`;
      break;
    }
    default:
      if (draft) {
        word = "queued";
        detail = `Notified when ${agg.review_id} is ready`;
      } else {
        word = "waiting";
        detail = group ? groupDetail(label, st.group!.size) : "No LGTM yet";
      }
  }
  if (st.source === "github" && st.requested) detail += ", requested on GitHub";
  if (!group && st.person && reReview.has(st.person.ulid)) detail += ", asked to look again";
  if (!st.requested) detail += ", not requested";
  return {
    key: st.key,
    label,
    initial: label.slice(0, 1).toUpperCase(),
    avatarUrl: group ? "" : (st.person?.avatar_url ?? ""),
    group,
    state,
    stateLabel: word,
    detail,
    requested: st.requested,
    struck,
    groups: group ? [label] : (st.groups ?? []),
  };
}

// ownersRequested says the review's reviewers include the repo's owners.
export function ownersRequested(agg: AggregateReview | undefined): boolean {
  return (agg?.reviewer_states ?? []).some((s) => s.key === "owners" && s.requested);
}

// askAgain are the people the author may ask to look at the latest patch:
// those holding an LGTM on an earlier patch, or an outdated one (a new
// patch changed the code), whom the server lets them ask (re_review_eligible_addressees)
// and who have not been asked since.
export function askAgain(
  agg: AggregateReview | undefined,
  eligible: Identity[],
  latestPatchset: number,
): Identity[] {
  if (!agg || eligible.length === 0) return [];
  const asked = new Set((agg.re_review_requests ?? []).map((r) => r.addressee.ulid));
  const earlier = new Set(
    (agg.lgtms ?? [])
      .filter((l) =>
        l.status === "active" && !l.withdrawn
          ? !l.non_member && l.granted_at_patchset < latestPatchset
          : l.client_kind === "system",
      )
      .map((l) => l.reviewer.ulid),
  );
  return eligible.filter((id) => earlier.has(id.ulid) && !asked.has(id.ulid));
}
