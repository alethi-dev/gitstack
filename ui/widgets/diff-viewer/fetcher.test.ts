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
  const urls: string[] = [];
  let getCalls = 0;
  const store = createStore({
    fetcher: (url) => {
      getCalls++;
      urls.push(url);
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
  return { store, releases, urls, getCalls: () => getCalls };
}

// files lists the files requested so far, in request order.
const files = (urls: string[]) => urls.map((u) => new URL(u, "http://x").searchParams.get("file"));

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

describe("createDiffFetcher priority", () => {
  const urlFor = (file: string) => `/diff?file=${file}`;

  it("holds background requests to their slots and lets visible ones through", async () => {
    const { store, urls } = deferredStore();
    const f = createDiffFetcher({ store, urlFor, limit: 6, backgroundLimit: 2 });
    for (const file of ["b1", "b2", "b3", "b4"]) void f.fetch(file, "background");
    await tick();
    expect(files(urls)).toEqual(["b1", "b2"]);

    void f.fetch("v1");
    void f.fetch("v2", "visible");
    await tick();
    expect(files(urls)).toEqual(["b1", "b2", "v1", "v2"]);
    expect(f.inFlight()).toBe(4);
  });

  it("gives a freed slot to a waiting visible file before queued background work", async () => {
    const { store, releases, urls } = deferredStore();
    const f = createDiffFetcher({ store, urlFor, limit: 2, backgroundLimit: 2 });
    for (const file of ["b1", "b2", "b3"]) void f.fetch(file, "background");
    void f.fetch("v1");
    await tick();
    expect(files(urls)).toEqual(["b1", "b2"]);

    releases[0](fd());
    await tick();
    expect(files(urls)).toEqual(["b1", "b2", "v1"]);
    releases[1](fd());
    await tick();
    expect(files(urls)).toEqual(["b1", "b2", "v1", "b3"]);
  });

  it("moves a queued background file ahead when it is asked for as visible", async () => {
    const { store, releases, urls } = deferredStore();
    const f = createDiffFetcher({ store, urlFor, limit: 1, backgroundLimit: 1 });
    const first = f.fetch("b1", "background");
    void f.fetch("b2", "background");
    const late = f.fetch("b3", "background");
    await tick();
    expect(files(urls)).toEqual(["b1"]);

    // The same request comes back, now in the visible lane.
    expect(f.fetch("b3")).toBe(late);
    releases[0](fd());
    await first;
    await tick();
    expect(files(urls)).toEqual(["b1", "b3"]);
  });

  it("shares one request between calls for the same file", async () => {
    const { store, releases, getCalls } = deferredStore();
    const f = createDiffFetcher({ store, urlFor });
    const a = f.fetch("a.go", "background");
    const b = f.fetch("a.go");
    expect(b).toBe(a);
    await tick();
    expect(getCalls()).toBe(1);
    releases[0](fd());
    await expect(a).resolves.toMatchObject({ path: "x" });
  });

  it("is idle once no visible request is running or waiting", async () => {
    const { store, releases } = deferredStore();
    const f = createDiffFetcher({ store, urlFor, limit: 6 });
    let idle = false;
    void f.fetch("v1");
    void f.fetch("bg", "background");
    void f.idle().then(() => (idle = true));
    await tick();
    expect(idle).toBe(false);

    releases[0](fd()); // v1 answers; the background request still runs
    await tick();
    expect(idle).toBe(true);

    // With nothing visible in flight, idle() answers at once.
    let again = false;
    void f.idle().then(() => (again = true));
    await tick();
    expect(again).toBe(true);
  });
});
