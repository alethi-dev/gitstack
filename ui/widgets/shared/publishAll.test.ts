import { describe, expect, it, vi } from "vitest";
import { publishAll } from "./publishAll";
import type { Draft } from "./api-types";

function draft(key: string, body = "x"): Draft {
  return {
    key,
    kind: "reply",
    repo: "r",
    reviewId: "R1",
    patchsetNum: 1,
    replyToCommentId: "c",
    body,
    savedAt: 0,
  };
}

describe("publishAll", () => {
  it("returns succeeded for all drafts when every submit resolves", async () => {
    const drafts = [draft("k1"), draft("k2"), draft("k3")];
    const submit = vi.fn().mockResolvedValue(undefined);
    const res = await publishAll(drafts, submit);
    expect(res.succeeded.map((d) => d.key).sort()).toEqual(["k1", "k2", "k3"]);
    expect(res.failed).toEqual([]);
    expect(submit).toHaveBeenCalledTimes(3);
  });

  it("preserves failed drafts and surfaces their error; others still succeed", async () => {
    const drafts = [draft("k1"), draft("k2"), draft("k3")];
    const submit = vi
      .fn()
      .mockResolvedValueOnce(undefined)
      .mockRejectedValueOnce({ code: "forbidden", message: "nope", status: 403 })
      .mockResolvedValueOnce(undefined);
    const res = await publishAll(drafts, submit);
    expect(res.succeeded.map((d) => d.key)).toEqual(["k1", "k3"]);
    expect(res.failed).toEqual([
      { draft: drafts[1], err: { code: "forbidden", message: "nope", status: 403 } },
    ]);
  });

  it("runs all submits concurrently", async () => {
    const order: string[] = [];
    const submit = vi.fn(
      (d: Draft) =>
        new Promise<void>((resolve) =>
          setTimeout(
            () => {
              order.push(d.key);
              resolve();
            },
            d.key === "slow" ? 30 : 5,
          ),
        ),
    );
    const drafts = [draft("slow"), draft("fast")];
    await publishAll(drafts, submit);
    expect(order).toEqual(["fast", "slow"]); // proves parallel execution
  });

  it("retries ref_contention with backoff: two 409s then a 200 counts as succeeded", async () => {
    const submit = vi
      .fn()
      .mockRejectedValueOnce({ code: "ref_contention", message: "race", status: 409 })
      .mockRejectedValueOnce({ code: "ref_contention", message: "race", status: 409 })
      .mockResolvedValueOnce(undefined);
    const res = await publishAll([draft("k1")], submit);
    expect(submit).toHaveBeenCalledTimes(3);
    expect(res.succeeded.map((d) => d.key)).toEqual(["k1"]);
    expect(res.failed).toEqual([]);
  });

  it("does NOT retry non-ref_contention errors", async () => {
    const submit = vi.fn().mockRejectedValueOnce({ code: "forbidden", message: "no", status: 403 });
    const res = await publishAll([draft("k1")], submit);
    expect(submit).toHaveBeenCalledTimes(1);
    expect(res.failed).toHaveLength(1);
  });
});
