// The Land step's defaults, kept out of strategies.tsx: the panel needs them
// at mount (its merge-kind signal starts from them), while the strategy
// pickers and confirm steps load lazily on first use (see ActionPanel).
import type { AggregateReview } from "../shared/api-types";
import type { LandOptions } from "./mutations";

export type LandMergeKind = LandOptions["merge_kind"];

// A review stored with the retired merge kind lands as squash, like one with
// no kind.
export function defaultLandMergeKind(aggregate?: AggregateReview): LandMergeKind {
  return aggregate?.default_merge_kind === "rebase" ? "rebase" : "squash";
}

// The squash commit's default message: the review's title.
export function defaultLandMessage(
  aggregate: AggregateReview | undefined,
  reviewId: string,
): string {
  return aggregate?.title?.trim() || reviewId;
}
