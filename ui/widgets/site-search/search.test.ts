import { describe, expect, it } from "vitest";
import MiniSearch from "minisearch";
import {
  buildIndex,
  withoutHeading,
  GROUP_CAP,
  MAX_HITS,
  groupHits,
  hitMeta,
  hitURL,
  markTerms,
  snippet,
  type SearchHit,
  type SearchRecord,
} from "./search";

const rec = (over: Partial<SearchRecord>): SearchRecord => ({
  id: "docs/a::intro",
  path: "docs/a",
  hash: "",
  pageTitle: "A",
  sectionTitle: "",
  body: "",
  source: "docs",
  ...over,
});

const hit = (over: Partial<SearchHit>): SearchHit => ({
  path: "docs/a",
  hash: "",
  pageTitle: "A",
  sectionTitle: "",
  snippet: "",
  source: "docs",
  date: "",
  gsVersion: "",
  ...over,
});

describe("site search", () => {
  const index = buildIndex(MiniSearch, [
    rec({
      id: "docs/reviews::gs-autostack",
      path: "docs/reviews",
      hash: "gs-autostack",
      pageTitle: "Reviews",
      sectionTitle: "gs autostack",
      body: "Decompose the current branch into reviews.",
    }),
    rec({
      id: "docs/reviews::gs-review-split",
      path: "docs/reviews",
      hash: "gs-review-split",
      pageTitle: "Reviews",
      sectionTitle: "gs review split",
      body: "Split a review in two; autostack can redo it.",
    }),
    rec({
      id: "blog/intro::intro",
      path: "blog/intro",
      pageTitle: "Introducing GitStack",
      body: "Stacked reviews on plain Git.",
      source: "blog",
      date: "2026-07-29",
    }),
    rec({
      id: "changelog::autostack-redo",
      path: "changelog",
      hash: "autostack-redo",
      pageTitle: "gs autostack can redo a carve",
      body: "Pass --reset to start over.",
      source: "changelog",
      date: "2026-10-01",
      gsVersion: "0.7.0",
    }),
  ]);

  it("ranks a section title hit first and links to its heading", () => {
    const hits = index.search("autostack");
    expect(hits.map((h) => h.hash)).toEqual(["gs-autostack", "autostack-redo", "gs-review-split"]);
    expect(hits[0]).toMatchObject({
      path: "docs/reviews",
      pageTitle: "Reviews",
      sectionTitle: "gs autostack",
      source: "docs",
    });
  });

  it("matches prefixes and small typos, and nothing for an empty query", () => {
    expect(index.search("introduc").map((h) => h.path)).toContain("blog/intro");
    expect(index.search("stackd").length).toBeGreaterThan(0);
    expect(index.search("   ")).toEqual([]);
  });

  it("snips around the first match", () => {
    const body = "x".repeat(60) + " needle " + "y".repeat(100);
    const s = snippet(body, ["needle"]);
    expect(s.startsWith("...")).toBe(true);
    expect(s.endsWith("...")).toBe(true);
    expect(s).toContain("needle");
    expect(snippet("short body", ["nope"])).toBe("short body");
    // A cut starts on a whole word.
    expect(snippet("a".repeat(30) + " lorem ipsum dolor sit amet, needle", ["needle"])).toBe(
      "...lorem ipsum dolor sit amet, needle",
    );
  });

  it("slices the snippet at the match in the original text", () => {
    // "İ" lowercases to two code units, which would shift an index found
    // in a lowercased copy.
    expect(snippet("İ".repeat(100) + " needle" + "z".repeat(10), ["NEEDLE"])).toBe(
      "...needle" + "z".repeat(10),
    );
  });

  it("never cuts a surrogate pair in half", () => {
    const lone = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/;
    const head = snippet("ab" + "😀".repeat(30) + "needle", ["needle"]);
    expect(head.startsWith("...😀")).toBe(true);
    expect(lone.test(head)).toBe(false);
    const tail = snippet("needle!" + "😀".repeat(60), ["needle"]);
    expect(tail.endsWith("😀...")).toBe(true);
    expect(lone.test(tail)).toBe(false);
  });

  it("keeps up to MAX_HITS per kind, so one kind can't crowd out the others", () => {
    const many = buildIndex(MiniSearch, [
      ...Array.from({ length: MAX_HITS + 5 }, (_, i) =>
        rec({ id: `docs/z::s${i}`, hash: `s${i}`, sectionTitle: "zebra", body: "zebra" }),
      ),
      rec({
        id: "blog/z::intro",
        path: "blog/z",
        body: "a long body that mentions zebra once",
        source: "blog",
      }),
    ]);
    const hits = many.search("zebra");
    expect(hits.filter((h) => h.source === "docs")).toHaveLength(MAX_HITS);
    expect(hits.filter((h) => h.source === "blog")).toHaveLength(1);
  });

  it("drops the heading the row already shows from the snippet text", () => {
    const sec = rec({ sectionTitle: "Land it", body: "Land it\nReviews land bottom-up." });
    expect(withoutHeading(sec)).toBe("Reviews land bottom-up.");
    const intro = rec({ pageTitle: "Getting Started", body: "Getting Started\nGitStack keeps" });
    expect(withoutHeading(intro)).toBe("GitStack keeps");
    const plain = rec({ sectionTitle: "Other", body: "Land it\nmore" });
    expect(withoutHeading(plain)).toBe("Land it\nmore");
  });

  it("marks the query's terms in a snippet", () => {
    expect(markTerms("Use gs sync, then GS push", "gs sync")).toEqual([
      { text: "Use ", match: false },
      { text: "gs", match: true },
      { text: " ", match: false },
      { text: "sync", match: true },
      { text: ", then ", match: false },
      { text: "GS", match: true },
      { text: " push", match: false },
    ]);
    // One-letter terms are not marked.
    expect(markTerms("a b", "a")).toEqual([{ text: "a b", match: false }]);
  });

  it("carries a changelog entry's date and release", () => {
    expect(index.search("redo")[0]).toMatchObject({
      source: "changelog",
      hash: "autostack-redo",
      date: "2026-10-01",
      gsVersion: "0.7.0",
    });
  });

  it("groups hits docs, blog, changelog and caps each group under All", () => {
    const hits = [
      hit({ source: "changelog", hash: "c1" }),
      ...Array.from({ length: GROUP_CAP + 2 }, (_, i) => hit({ hash: `d${i}` })),
      hit({ source: "blog", path: "blog/b" }),
    ];
    const all = groupHits(hits, "all");
    expect(all.map((g) => [g.source, g.hits.length, g.more])).toEqual([
      ["docs", GROUP_CAP, 2],
      ["blog", 1, 0],
      ["changelog", 1, 0],
    ]);
    // Rank order holds inside a group.
    expect(all[0].hits.map((h) => h.hash)).toEqual(["d0", "d1", "d2", "d3", "d4"]);
    // A kind's chip shows only that group, every hit, with no more row.
    const docs = groupHits(hits, "docs");
    expect(docs.map((g) => [g.source, g.hits.length, g.more])).toEqual([
      ["docs", GROUP_CAP + 2, 0],
    ]);
    expect(groupHits(hits, "blog").map((g) => g.source)).toEqual(["blog"]);
    expect(groupHits([], "all")).toEqual([]);
  });

  it("links a hit to its heading and labels its date or release", () => {
    expect(hitURL(hit({ path: "docs/reviews", hash: "gs-autostack" }))).toBe(
      "/docs/reviews#gs-autostack",
    );
    expect(hitURL(hit({ path: "blog/intro" }))).toBe("/blog/intro");
    const now = new Date(2026, 9, 4);
    expect(hitMeta(hit({ date: "2026-07-29" }), now)).toBe("");
    expect(hitMeta(hit({ source: "blog", date: "2026-07-29" }), now)).toBe("Jul 29");
    expect(hitMeta(hit({ source: "blog", date: "2025-12-03" }), now)).toBe("Dec 3, 2025");
    expect(hitMeta(hit({ source: "changelog", date: "2026-10-01", gsVersion: "0.7.0" }), now)).toBe(
      "gs 0.7.0",
    );
    expect(hitMeta(hit({ source: "changelog", date: "2026-09-25" }), now)).toBe("Sep 25");
  });
});
