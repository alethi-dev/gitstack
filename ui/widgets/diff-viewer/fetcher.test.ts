import { describe, expect, it, vi } from "vitest";
import { createDiffFetcher } from "./fetcher";
import { createStore } from "../shared/store";
import type { FileDiff } from "./types";

const tick = () => new Promise((r) => setTimeout(r, 0));

function fd(tip = "t"): FileDiff {
  return {
    path: "x",
    old_path: null,
    status: "modified",
    binary: false,
    too_large: false,
    hunks: [],
    tip_sha: tip,
    base_sha: "b",
    base_tree_sha: "bt",
  };
}

// deferredStore returns a Store whose fetches never resolve until the
// matching release fn is called, letting the test drive concurrency
// precisely.
function deferredStore() {
  const releases: Array<(body: FileDiff) => void> = [];
  let getCalls = 0;
  const store = createStore({
    fetcher: () => {
      getCalls++;
      return new Promise<Response>((resolve) => {
        releases.push((body) =>
          resolve(
            new Response(JSON.stringify(body), {
              status: 200,
              headers: { ETag: '"e"', "content-type": "application/json" },
            }),
          ),
        );
      });
    },
  });
  return { store, releases, getCalls: () => getCalls };
}

describe("createDiffFetcher concurrency cap", () => {
  it("queues the 7th request until one of the first 6 resolves", async () => {
    const { store, releases, getCalls } = deferredStore();
    const f = createDiffFetcher({ store, urlFor: (file) => `/diff?file=${file}`, limit: 6 });

    for (let i = 0; i < 7; i++) void f.fetch(`file${i}`);
    await tick();
    expect(getCalls()).toBe(6); // 7th is still queued behind the semaphore

    releases[0](fd()); // resolve the first in-flight request
    await tick();
    expect(getCalls()).toBe(7); // freed slot lets the 7th start
  });
});

describe("createDiffFetcher tip_sha race", () => {
  it("fires onTipMismatch when a file response reports a newer tip", async () => {
    const { store, releases } = deferredStore();
    const onTipMismatch = vi.fn();
    const f = createDiffFetcher({
      store,
      urlFor: (file) => `/diff?file=${file}`,
      expectedTip: "tip-3",
      onTipMismatch,
    });
    const p = f.fetch("a.go");
    await tick();
    releases[0](fd("tip-4")); // server computed against a newer patchset tip
    await p;
    expect(onTipMismatch).toHaveBeenCalledWith("tip-4");
  });

  it("does not fire onTipMismatch when tips agree", async () => {
    const { store, releases } = deferredStore();
    const onTipMismatch = vi.fn();
    const f = createDiffFetcher({
      store,
      urlFor: (file) => `/diff?file=${file}`,
      expectedTip: "tip-3",
      onTipMismatch,
    });
    const p = f.fetch("a.go");
    await tick();
    releases[0](fd("tip-3"));
    await p;
    expect(onTipMismatch).not.toHaveBeenCalled();
  });
});
