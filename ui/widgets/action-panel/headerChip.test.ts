import { afterEach, describe, expect, it } from "vitest";
import type { AggregateReview } from "../shared/api-types";
import cases from "./fixtures/chip-states.json";
import { followHeaderChip, stampChip } from "./headerChip";
import { reviewStatus, type ChipState } from "./status";

// The same cases pin ui/server/review_chip.go's first paint
// (TestReviewChipStateMatchesBar), so the chip reads as the bar does
// before and after the island mounts.
describe("header chip state", () => {
  for (const c of cases) {
    it(c.name, () => {
      const agg = c.aggregate as unknown as AggregateReview;
      const st = reviewStatus(agg, agg.capabilities, agg.review_id);
      expect(st.chip).toBe(c.want);
      expect(st.chipWord).toBe((c as { want_word?: string }).want_word ?? "");
    });
  }
});

describe("stampChip", () => {
  afterEach(() => {
    document.body.innerHTML = "";
  });

  function chip(state: string): HTMLElement {
    document.body.innerHTML =
      `<header id="rv-header"><span data-review-chip="R24" data-state="${state}"><span data-chip-word>x</span></span></header>` +
      `<div id="rv-sticky"><span data-review-chip="R24" data-state="${state}"><span data-chip-word>x</span></span></div>`;
    return document.querySelector<HTMLElement>("[data-review-chip]")!;
  }

  it("stamps every chip's state and word", () => {
    const el = chip("neutral");
    stampChip(document, "ready");
    expect(el.dataset.state).toBe("ready");
    expect(el.querySelector("[data-chip-word]")).toHaveTextContent("Approved");
    expect(el.getAttribute("aria-label")).toBe("R24, Approved");
    const strip = document.querySelector<HTMLElement>("#rv-sticky [data-review-chip]")!;
    expect(strip.dataset.state).toBe("ready");
  });

  it("says the bar's headline when the state names a count or a check", () => {
    const el = chip("running");
    stampChip(document, "errored", "2 checks errored");
    expect(el.dataset.state).toBe("errored");
    expect(el.querySelector("[data-chip-word]")).toHaveTextContent("2 checks errored");
    expect(el.getAttribute("aria-label")).toBe("R24, 2 checks errored");
  });

  it("keeps a reverted review's chip, which the aggregate cannot know", () => {
    const el = chip("reverted");
    stampChip(document, "landed");
    expect(el.dataset.state).toBe("reverted");
  });

  it("leaves the uncovered page's chip alone", () => {
    const el = chip("uncovered");
    stampChip(document, "ready");
    expect(el.dataset.state).toBe("uncovered");
  });

  it("re-stamps a chip a header swap brought in", () => {
    let state: ChipState = "need";
    const off = followHeaderChip(() => state);
    const el = chip("ready");
    document.body.dispatchEvent(new CustomEvent("htmx:afterSwap"));
    expect(el.dataset.state).toBe("need");
    off();
    state = "failing";
    document.body.dispatchEvent(new CustomEvent("htmx:afterSwap"));
    expect(el.dataset.state).toBe("need");
  });
});
