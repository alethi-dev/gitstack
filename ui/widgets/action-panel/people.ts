// The review's people as the review bar's status popover lists them:
// reviewers, LGTM holders and re-review addressees, one row each.
import type { Identity, LGTM, ReReviewRequest } from "../shared/api-types";

// identityLabel mirrors views.reviewIdentityLabel: handle, else name, else a
// truncated ULID.
export function identityLabel(id: Identity): string {
  if (id.handle) return id.handle;
  if (id.name) return id.name;
  if (id.ulid && id.ulid.length > 9) return id.ulid.slice(0, 9) + "...";
  return id.ulid ?? "";
}

// noted: an LGTM the landing policy never counts (its giver cannot write
// the repo), shown without the LGTM tint.
export type SignalState = "lgtm" | "noted" | "rereview" | "none";

export interface SignalPerson {
  key: string;
  label: string;
  initial: string;
  // avatarUrl is the person's GitHub avatar, or "" when they have none.
  avatarUrl: string;
  state: SignalState;
  stateLabel: string;
}

// signalPeople merges reviewers, LGTM holders, and re-review addressees into
// one list, one row per person: LGTM holders first, then people asked to
// re-review, then everyone else. Mirrors views.reviewSignalPeople, the
// server-rendered fallback. selfApproved are the handles of authors whose
// own LGTM counted on their agent's work (approval.self_approved).
export function signalPeople(
  reviewers: Identity[],
  lgtms: LGTM[],
  reReviews: ReReviewRequest[],
  selfApproved: string[] = [],
): SignalPerson[] {
  const byKey = new Map<string, { id: Identity; lgtm?: LGTM; rereview: boolean }>();
  const keyOf = (id: Identity) => id.ulid || id.handle || id.name;
  const touch = (id: Identity) => {
    const key = keyOf(id);
    let row = byKey.get(key);
    if (!row) {
      row = { id, rereview: false };
      byKey.set(key, row);
    }
    return row;
  };
  for (const l of lgtms) touch(l.reviewer).lgtm = l;
  for (const r of reReviews) touch(r.addressee).rereview = true;
  for (const id of reviewers) touch(id);
  const rank: Record<SignalState, number> = { lgtm: 0, rereview: 1, noted: 2, none: 3 };
  return [...byKey.entries()]
    .map(([key, row]) => {
      let state: SignalState = row.rereview ? "rereview" : "none";
      if (row.lgtm) state = row.lgtm.non_member ? "noted" : "lgtm";
      let stateLabel = "no vote";
      if (row.lgtm) {
        stateLabel = `LGTM on patch ${row.lgtm.granted_at_patchset}`;
        if (row.lgtm.non_member) stateLabel += ", not counted";
        else if (selfApproved.includes(row.id.handle)) stateLabel += " (self, agent-written)";
        if (row.rereview) stateLabel += ", re-review requested";
      } else if (row.rereview) {
        stateLabel = "re-review requested";
      }
      const label = identityLabel(row.id);
      return {
        key,
        label,
        initial: label.slice(0, 1).toUpperCase(),
        avatarUrl: row.id.avatar_url,
        state,
        stateLabel,
      };
    })
    .sort((a, b) => rank[a.state] - rank[b.state]);
}
