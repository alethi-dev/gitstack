import { describe, it, expect } from "vitest";
import aggregate from "./fixtures/aggregate.json";
import capsAuthorOpenNoLgtm from "./fixtures/caps-author-open-no-lgtm.json";
import capsReviewerCanLgtm from "./fixtures/caps-reviewer-can-lgtm.json";
import capsReviewerHasLgtm from "./fixtures/caps-reviewer-has-lgtm.json";
import capsAuthorCanLand from "./fixtures/caps-author-can-land.json";
import capsLanded from "./fixtures/caps-landed.json";
import type { AggregateReview, Capabilities } from "./api-types";

// Compile-time check: typed assignment forces TS to verify shape.
const agg: AggregateReview = aggregate as AggregateReview;
const caps: Capabilities[] = [
  capsAuthorOpenNoLgtm,
  capsReviewerCanLgtm,
  capsReviewerHasLgtm,
  capsAuthorCanLand,
  capsLanded,
] as Capabilities[];

describe("fixture/type contract", () => {
  it("aggregate fixture has required top-level fields", () => {
    expect(agg.review_id).toBe("R5");
    expect(agg.capabilities).toBeDefined();
    expect(agg.patchsets.length).toBeGreaterThan(0);
    expect(typeof agg.author.handle).toBe("string");
  });

  it("every capability fixture has all required keys", () => {
    const required: Array<keyof Capabilities> = [
      "can_land",
      "land_blocked_by",
      "can_abandon",
      "can_lgtm",
      "land_review_count",
      "can_withdraw_lgtm",
      "can_request_re_review",
      "can_comment",
      "re_review_eligible_addressees",
      "resolvable_thread_ids",
      "splittable_at_shas",
      "mergeable_with_lower",
      "mergeable_with_upper",
      "reorderable",
      "editable_comment_ids",
      "deletable_comment_ids",
    ];
    for (const c of caps) {
      for (const k of required) {
        expect(c, `missing key ${k}`).toHaveProperty(k);
      }
    }
  });
});
