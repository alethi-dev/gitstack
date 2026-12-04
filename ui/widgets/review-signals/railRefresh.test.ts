import { describe, it, expect } from "vitest";
import { createRailRefresher, threadsFingerprint } from "./railRefresh";
import type { AggregateReview, Comment } from "../shared/api-types";

function comment(id: string, overrides: Partial<Comment> = {}): Comment {
  return {
    comment_id: id,
    review_id: "R5",
    author: { ulid: "U-ANA", handle: "ana", name: "ana", avatar_url: "" },
    body: "body " + id,
    anchor: { kind: "line", file: "a.go", start_line: 3, end_line: 3 },
    display: { status: "active", file: "a.go", start_line: 3, end_line: 3 },
    thread: { resolved: false },
    created_at: "2026-10-05T00:00:00Z",
    edited: false,
    ...overrides,
  };
}

function agg(comments: Comment[], extra: Partial<AggregateReview> = {}): AggregateReview {
  return { review_id: "R5", comments, lgtms: [], ...extra } as unknown as AggregateReview;
}

describe("threadsFingerprint", () => {
  const base = agg([comment("c1")]);
  const fp = threadsFingerprint(base);

  it("moves with every change the rail renders", () => {
    const changed: AggregateReview[] = [
      agg([comment("c1"), comment("c2")]), // new thread
      agg([comment("c1"), comment("r1", { parent_id: "c1" })]), // reply
      agg([comment("c1", { thread: { resolved: true } })]), // resolve
      agg([comment("c1", { body: "edited", edited: true })]), // edit
      agg([]), // delete
      agg([
        comment("c1", {
          display: { status: "outdated", file: "a.go", start_line: 3, end_line: 3 },
        }),
      ]),
      agg([comment("c1")], {
        stack_threads: [
          {
            comment_id: "s1",
            review_id: "R4",
            review_title: "lower",
            author: { ulid: "U-BO", handle: "bo", name: "bo", avatar_url: "" },
            anchor: { kind: "review" },
            created_at: "2026-10-05T00:00:00Z",
            resolved: false,
          },
        ],
      }),
    ];
    for (const a of changed) expect(threadsFingerprint(a)).not.toBe(fp);
  });

  it("ignores changes the rail does not show", () => {
    const lgtmd = agg([comment("c1")], {
      lgtms: [
        {
          reviewer: { ulid: "U-BO", handle: "bo", name: "bo", avatar_url: "" },
          status: "active",
          withdrawn: false,
          granted_at_patchset: 1,
          latest_created_at: "2026-10-05T00:00:00Z",
          op_id: "op",
        },
      ],
    });
    expect(threadsFingerprint(lgtmd)).toBe(fp);
  });
});

describe("createRailRefresher", () => {
  it("records the first aggregate, then fires once per change of threads", () => {
    let fired = 0;
    const refresh = createRailRefresher(() => fired++);
    refresh(undefined);
    refresh(agg([comment("c1")]));
    expect(fired).toBe(0); // the server rendered the rail from this one
    refresh(agg([comment("c1")]));
    expect(fired).toBe(0);
    refresh(agg([comment("c1"), comment("c2")]));
    expect(fired).toBe(1);
    refresh(agg([comment("c1"), comment("c2", { thread: { resolved: true } })]));
    expect(fired).toBe(2);
  });

  it("dispatches the event the rail section listens for on body", () => {
    let seen = 0;
    const onEvent = () => seen++;
    document.body.addEventListener("gs-review-threads-changed", onEvent);
    try {
      const refresh = createRailRefresher();
      refresh(agg([]));
      refresh(agg([comment("c1")]));
      expect(seen).toBe(1);
    } finally {
      document.body.removeEventListener("gs-review-threads-changed", onEvent);
    }
  });
});
