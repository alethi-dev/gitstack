import { beforeEach, describe, expect, it } from "vitest";
import {
  MAX_REVIEW_PREFS,
  REVIEW_PREF_MAX_AGE_MS,
  loadReviewCommentsCollapsed,
  saveCollapsedFiles,
  saveReviewCommentsCollapsed,
  touchReviewPref,
} from "./prefs";

const collapsedKey = (n: number) => `gs:diff-collapsed:v1:acme/foo:R${n}:1:`;
const commentsKey = (n: number) => `gs:rv-comments-collapsed:v1:acme/foo:R${n}`;
const INDEX = "gs:review-prefs-index:v1";

beforeEach(() => {
  localStorage.clear();
});

describe("per-review pref pruning (#283)", () => {
  it("caps the number of per-review pref keys, dropping the least recently used", () => {
    for (let n = 0; n < MAX_REVIEW_PREFS + 5; n++) {
      saveCollapsedFiles(collapsedKey(n), new Set(["a.go"]));
    }
    for (let n = 0; n < 5; n++) expect(localStorage.getItem(collapsedKey(n))).toBeNull();
    expect(localStorage.getItem(collapsedKey(5))).not.toBeNull();
    expect(localStorage.getItem(collapsedKey(MAX_REVIEW_PREFS + 4))).not.toBeNull();
    expect(JSON.parse(localStorage.getItem(INDEX)!)).toHaveLength(MAX_REVIEW_PREFS);
  });

  it("keeps a pref that is read again as recently used", () => {
    saveReviewCommentsCollapsed(commentsKey(0), false);
    for (let n = 1; n < MAX_REVIEW_PREFS; n++) {
      saveCollapsedFiles(collapsedKey(n), new Set());
    }
    // Reading R0's choice marks it used, so the next save evicts R1 instead.
    expect(loadReviewCommentsCollapsed(commentsKey(0))).toBe(false);
    saveCollapsedFiles(collapsedKey(MAX_REVIEW_PREFS), new Set());
    expect(localStorage.getItem(commentsKey(0))).toBe("0");
    expect(localStorage.getItem(collapsedKey(1))).toBeNull();
  });

  it("drops prefs unused for longer than the max age", () => {
    const t0 = 1_000_000;
    touchReviewPref(collapsedKey(1), t0);
    localStorage.setItem(collapsedKey(1), "[]");
    touchReviewPref(collapsedKey(2), t0 + REVIEW_PREF_MAX_AGE_MS + 1);
    expect(localStorage.getItem(collapsedKey(1))).toBeNull();
  });

  it("adopts keys written before the index existed", () => {
    for (let n = 0; n < MAX_REVIEW_PREFS + 3; n++) {
      localStorage.setItem(commentsKey(n), "1");
    }
    localStorage.setItem("gs:diff-view:v1", "split"); // global prefs are untouched
    saveCollapsedFiles(collapsedKey(9999), new Set());
    const left = Object.keys(localStorage).filter((k) => k.startsWith("gs:rv-comments-"));
    expect(left.length).toBe(MAX_REVIEW_PREFS - 1);
    expect(localStorage.getItem(collapsedKey(9999))).toBe("[]");
    expect(localStorage.getItem("gs:diff-view:v1")).toBe("split");
  });
});
