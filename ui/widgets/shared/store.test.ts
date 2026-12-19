import { describe, it, expect, vi } from "vitest";
import { createEffect, createRoot } from "solid-js";
import { createStore, inspectStore, resource, type StoreFetcher } from "./store";
import { aggregate, prComments, prCommentsURL } from "./resources";
import type { AggregateReview } from "./api-types";
import { createSSEBus, type SSEBus, type SSEMessage, type Topic } from "./sse";

function jsonRes(body: unknown, etag: string, status = 200): Response {
  const init: ResponseInit = {
    status,
    headers: { ETag: etag, "content-type": "application/json" },
  };
  return new Response(status === 304 ? null : JSON.stringify(body), init);
}

// A capturing SSE bus: records handlers per topic and lets tests fire events.
function makeSSE() {
  const handlers = new Map<Topic, Array<(msg: SSEMessage) => void>>();
  let unsubs = 0;
  const bus: SSEBus = {
    subscribe(_repo, topic, handler) {
      const arr = handlers.get(topic) ?? [];
      arr.push(handler);
      handlers.set(topic, arr);
      return () => {
        unsubs++;
        const cur = handlers.get(topic) ?? [];
        const i = cur.indexOf(handler);
        if (i >= 0) cur.splice(i, 1);
        if (cur.length === 0) handlers.delete(topic);
      };
    },
    connectionCount: () => handlers.size,
  };
  const fire = (topic: Topic, msg: SSEMessage) => {
    (handlers.get(topic) ?? []).forEach((h) => h(msg));
  };
  return { bus, fire, handlers, unsubCount: () => unsubs };
}

describe("store: use()", () => {
  const repo = "joel/gs";
  const topic = "review:joel/gs:R5";
  const branch = "branch:joel/gs:feat";
  const agg = resource<{ v: number }>({ url: "/agg", repo, topics: [topic, branch] });
  const noFetch: StoreFetcher = () => Promise.reject(new Error("no fetch"));

  it("seeds once: a later seed never overwrites data someone is listening to", () => {
    const { bus } = makeSSE();
    const s = createStore({ fetcher: noFetch, sse: bus });
    createRoot(() => {
      const a = s.use(agg, { seed: { data: { v: 1 }, etag: "e1" } });
      const b = s.use(agg, { seed: { data: { v: 0 }, etag: "e0" } });
      expect(a()).toEqual({ v: 1 });
      expect(b()).toEqual({ v: 1 });
    });
    expect(inspectStore(s).peek(agg.url)?.etag).toBe("e1");
  });

  it("a seed replaces data left over from an earlier page nobody listened to since", () => {
    const { bus } = makeSSE();
    const s = createStore({ fetcher: noFetch, sse: bus });
    const dispose = createRoot((d) => {
      s.use(agg, { seed: { data: { v: 1 }, etag: "e1" } });
      return d;
    });
    dispose(); // the island unmounted: the entry stays, but goes unheard
    createRoot(() => {
      // Another reader mounts first, without a seed; the seed still lands.
      const first = s.use(agg);
      const seeded = s.use(agg, { seed: { data: { v: 2 }, etag: "e2" } });
      expect(first()).toEqual({ v: 2 });
      expect(seeded()).toEqual({ v: 2 });
    });
  });

  it("fills in from an island-local fallback that is never shared", () => {
    const { bus } = makeSSE();
    const s = createStore({ fetcher: noFetch, sse: bus });
    createRoot(() => {
      const withFallback = s.use(agg, { fallback: () => ({ v: 0 }) });
      const without = s.use(agg);
      expect(withFallback()).toEqual({ v: 0 });
      expect(without()).toBeUndefined();
      expect(inspectStore(s).peek(agg.url)).toBeUndefined();
    });
  });

  it("listens on the resource's topics while any reader lives, refcounted", () => {
    const { bus, handlers } = makeSSE();
    const s = createStore({ fetcher: noFetch, sse: bus });
    const disposeA = createRoot((d) => {
      s.use(agg);
      return d;
    });
    const disposeB = createRoot((d) => {
      s.use(agg);
      return d;
    });
    expect(handlers.get(topic)?.length).toBe(1); // shared, not duplicated
    expect(handlers.get(branch)?.length).toBe(1);
    disposeA();
    expect(handlers.has(topic)).toBe(true); // B still reads it
    disposeB();
    expect(handlers.has(topic)).toBe(false);
    expect(handlers.has(branch)).toBe(false);
  });

  it("an event on any topic refetches once, conditioned on the ETag", async () => {
    const { bus, fire } = makeSSE();
    const etags: string[] = [];
    const fetcher: StoreFetcher = vi.fn(async (_url, init) => {
      etags.push(((init.headers ?? {}) as Record<string, string>)["If-None-Match"] ?? "");
      return jsonRes({ v: 2 }, "e2");
    });
    const s = createStore({ fetcher, sse: bus });
    const seen: unknown[] = [];
    const dispose = createRoot((d) => {
      const a = s.use(agg, { seed: { data: { v: 1 }, etag: "e1" } });
      createEffect(() => seen.push(a()));
      return d;
    });
    fire(topic, { event: "comment.created", data: {} });
    fire(branch, { event: "comment.created", data: {} });
    await vi.waitFor(() => expect(seen).toEqual([{ v: 1 }, { v: 2 }]));
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(etags).toEqual(["e1"]);
    dispose();
    fire(topic, { event: "comment.created", data: {} }); // nobody listens now
    await new Promise((r) => setTimeout(r, 0));
    expect(fetcher).toHaveBeenCalledTimes(1);
  });

  it("listens only for the resource's events when it names them", async () => {
    const { bus, fire } = makeSSE();
    const fetcher: StoreFetcher = vi.fn(async () => jsonRes([], "p1"));
    const s = createStore({ fetcher, sse: bus });
    const pr = resource<unknown[]>({ url: "/pr", repo, topics: [topic], events: ["hello"] });
    createRoot(() => s.use(pr, { seed: { data: [], etag: "" } }));
    fire(topic, { event: "lgtm.given", data: {} });
    await new Promise((r) => setTimeout(r, 0));
    expect(fetcher).not.toHaveBeenCalled();
    fire(topic, { event: "hello", data: {} });
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(1));
  });
});

describe("store: mutate / refresh / overlay / get", () => {
  const repo = "joel/gs";
  const topic = "review:joel/gs:R5";
  type Agg = { v: number; caps: { can: boolean } };
  const agg = resource<Agg>({ url: "/agg", repo, topics: [topic] });
  const seed = { data: { v: 0, caps: { can: true } }, etag: "e0" };
  const gated = () => {
    const gates: Array<(r: Response) => void> = [];
    const etags: string[] = [];
    const fetcher: StoreFetcher = vi.fn(
      (_url, init) =>
        new Promise<Response>((res) => {
          etags.push(((init.headers ?? {}) as Record<string, string>)["If-None-Match"] ?? "");
          gates.push(res);
        }),
    );
    return { fetcher, gates, etags };
  };

  it("save (the default) writes the response as the data and resolves with it", async () => {
    const { bus } = makeSSE();
    const s = createStore({ fetcher: () => Promise.reject(new Error("no fetch")), sse: bus });
    const seen: unknown[] = [];
    await createRoot(async () => {
      const a = s.use(agg, { seed });
      createEffect(() => seen.push(a()?.v));
      const next = { v: 1, caps: { can: false } };
      expect(await s.mutate(agg, { send: async () => ({ body: next, etag: "e1" }) })).toEqual(next);
    });
    expect(seen).toEqual([0, 1]);
    expect(inspectStore(s).peek(agg.url)?.etag).toBe("e1");
  });

  it("refresh refetches after send() and resolves with the refetched data", async () => {
    const { bus } = makeSSE();
    const order: string[] = [];
    const s = createStore({
      fetcher: async () => {
        order.push("get");
        return jsonRes({ v: 2, caps: { can: true } }, "e2");
      },
      sse: bus,
    });
    createRoot(() => s.use(agg, { seed }));
    const got = await s.mutate(agg, {
      send: async () => {
        order.push("send");
        return { landed: [] };
      },
      result: "refresh",
    });
    expect(order).toEqual(["send", "get"]);
    expect(got).toEqual({ v: 2, caps: { can: true } });
    expect(inspectStore(s).peek(agg.url)?.etag).toBe("e2");
  });

  it("keeps the optimistic change on top while an SSE refetch lands, then settles in one batch", async () => {
    const { bus, fire } = makeSSE();
    const s = createStore({
      fetcher: async () => jsonRes({ v: 5, caps: { can: true } }, "e5"),
      sse: bus,
    });
    let finish!: (r: { body: Agg; etag: string }) => void;
    const seen: Array<boolean | undefined> = [];
    const read = createRoot(() => {
      const a = s.use(agg, { seed });
      createEffect(() => seen.push(a()?.caps.can));
      return a;
    });
    const p = s.mutate(agg, {
      optimistic: (b) => ({ ...b, caps: { can: false } }),
      send: () => new Promise((res) => (finish = res)),
    });
    expect(read()!.caps.can).toBe(false);
    fire(topic, { event: "lgtm.given", data: {} }); // another tab's change
    await vi.waitFor(() => expect(inspectStore(s).peek<Agg>(agg.url)?.body.v).toBe(5));
    expect(read()).toEqual({ v: 5, caps: { can: false } }); // the change still wins
    finish({ body: { v: 6, caps: { can: false } }, etag: "e6" });
    await p;
    expect(read()).toEqual({ v: 6, caps: { can: false } });
    // Never flipped back to the pre-mutation value on the way.
    expect(seen.slice(1).every((can) => can === false)).toBe(true);
  });

  it("drops the change and rethrows send()'s error on failure", async () => {
    const { bus } = makeSSE();
    const s = createStore({ fetcher: () => Promise.reject(new Error("no fetch")), sse: bus });
    const read = createRoot(() => s.use(agg, { seed }));
    const apiErr = { code: "forbidden", message: "nope", status: 403 };
    await expect(
      s.mutate(agg, {
        optimistic: (b) => ({ ...b, caps: { can: false } }),
        send: () => Promise.reject(apiErr),
      }),
    ).rejects.toBe(apiErr);
    expect(read()).toEqual(seed.data);
    expect(inspectStore(s).peek(agg.url)?.etag).toBe("e0");
  });

  it("a saved response outranks a refetch that was already in flight", async () => {
    const { bus, fire } = makeSSE();
    const { fetcher, gates, etags } = gated();
    const s = createStore({ fetcher, sse: bus });
    createRoot(() => s.use(agg, { seed }));
    fire(topic, { event: "comment.created", data: {} }); // starts a GET
    await vi.waitFor(() => expect(gates.length).toBe(1));
    await s.mutate(agg, {
      send: async () => ({ body: { v: 9, caps: { can: true } }, etag: "e9" }),
    });
    gates[0](jsonRes({ v: 1, caps: { can: true } }, "e1")); // predates the save: ignored
    await vi.waitFor(() => expect(gates.length).toBe(2));
    expect(etags[1]).toBe("e9"); // the retry conditions on the saved ETag
    gates[1](jsonRes(null, "e9", 304));
    await new Promise((r) => setTimeout(r, 0));
    expect(inspectStore(s).peek<Agg>(agg.url)?.body.v).toBe(9);
  });

  it("refresh() waits for current data, ignoring a response that predates it", async () => {
    const { bus } = makeSSE();
    const { fetcher, gates } = gated();
    const s = createStore({ fetcher, sse: bus });
    const first = s.get(agg.url);
    const refreshed = s.refresh(agg);
    gates[0](jsonRes({ v: 1, caps: { can: true } }, "e1")); // started before refresh()
    await vi.waitFor(() => expect(gates.length).toBe(2));
    gates[1](jsonRes({ v: 2, caps: { can: true } }, "e2"));
    await refreshed;
    expect(await first).toEqual({ v: 2, caps: { can: true } });
    expect(inspectStore(s).peek<Agg>(agg.url)?.body.v).toBe(2);
  });

  it("an overlay lasts until disposed, across saves and refetches", async () => {
    const { bus } = makeSSE();
    const s = createStore({
      fetcher: async () => jsonRes({ v: 3, caps: { can: true } }, "e3"),
      sse: bus,
    });
    const read = createRoot(() => s.use(agg, { seed }));
    const dispose = s.overlay(agg, (b) => ({ ...b, caps: { can: false } }));
    await s.mutate(agg, {
      send: async () => ({ body: { v: 1, caps: { can: true } }, etag: "e1" }),
    });
    expect(read()).toEqual({ v: 1, caps: { can: false } });
    await s.refresh(agg);
    expect(read()).toEqual({ v: 3, caps: { can: false } });
    dispose();
    dispose(); // idempotent
    expect(read()).toEqual({ v: 3, caps: { can: true } });
  });

  it("get() caches by URL: deduped while in flight, then conditional on the ETag", async () => {
    const etags: string[] = [];
    let release!: () => void;
    const fetcher: StoreFetcher = vi.fn(async (_url, init) => {
      const etag = ((init.headers ?? {}) as Record<string, string>)["If-None-Match"] ?? "";
      etags.push(etag);
      if (!etag) await new Promise<void>((r) => (release = r));
      return etag ? jsonRes(null, etag, 304) : jsonRes({ lines: [1] }, "c1");
    });
    const s = createStore({ fetcher });
    const a = s.get("/ctx");
    const b = s.get("/ctx");
    await vi.waitFor(() => expect(etags.length).toBe(1));
    release();
    expect(await a).toEqual({ lines: [1] });
    expect(await b).toEqual({ lines: [1] });
    expect(await s.get("/ctx")).toEqual({ lines: [1] }); // a 304 reuses the body
    expect(etags).toEqual(["", "c1"]);
  });
});

describe("store: conditional GETs", () => {
  const agg = resource<{ v: number }>({ url: "/agg", repo: "joel/gs", topics: [] });

  it("a first get() stores the ETag and body", async () => {
    const fetcher: StoreFetcher = vi.fn(async () => jsonRes({ hello: "world" }, "etag-1"));
    const s = createStore({ fetcher });
    expect(await s.get<{ hello: string }>("/x")).toEqual({ hello: "world" });
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(inspectStore(s).peek("/x")?.etag).toBe("etag-1");
  });

  it("a seed's ETag conditions the next refetch, which settles on a 304", async () => {
    const { bus } = makeSSE();
    const calls: RequestInit[] = [];
    const fetcher: StoreFetcher = vi.fn(async (_url, init) => {
      calls.push(init);
      return jsonRes(null, "e2", 304);
    });
    const s = createStore({ fetcher, sse: bus });
    const read = createRoot(() => s.use(agg, { seed: { data: { v: 1 }, etag: "e2" } }));
    await s.refresh(agg);
    expect(read()).toEqual({ v: 1 });
    expect(calls[0].headers).toMatchObject({ "If-None-Match": "e2" });
  });

  it("a seed with an empty ETag makes the next GET unconditional", async () => {
    const { bus } = makeSSE();
    const calls: RequestInit[] = [];
    const fetcher: StoreFetcher = vi.fn(async (_url, init) => {
      calls.push(init);
      return jsonRes({ v: 2 }, "e3");
    });
    const s = createStore({ fetcher, sse: bus });
    createRoot(() => s.use(agg, { seed: { data: { v: 1 }, etag: "" } }));
    await s.refresh(agg);
    expect(calls[0].headers).toEqual({});
    expect(inspectStore(s).peek(agg.url)?.body).toEqual({ v: 2 });
  });

  it("an optimistic change applies over the island-local fallback before data exists", () => {
    const { bus } = makeSSE();
    const s = createStore({ fetcher: () => Promise.reject(new Error("no fetch")), sse: bus });
    type Agg = { v: number; caps: { can: boolean } };
    const r = resource<Agg>({ url: "/caps", repo: "joel/gs", topics: [] });
    const read = createRoot(() => s.use(r, { fallback: () => ({ v: 0, caps: { can: true } }) }));
    void s.mutate(r, {
      optimistic: (b) => ({ ...b, caps: { can: false } }),
      send: () => new Promise(() => {}),
    });
    expect(read()!.caps.can).toBe(false);
  });
});

describe("store: immutable responses", () => {
  const immutableRes = (body: unknown, etag: string, cc = "private, max-age=31536000, immutable") =>
    new Response(JSON.stringify(body), {
      headers: { ETag: etag, "content-type": "application/json", "Cache-Control": cc },
    });

  it("a later get() of an immutable response answers from the store with no request", async () => {
    const fetcher: StoreFetcher = vi.fn(async () => immutableRes({ v: 1 }, "e1"));
    const s = createStore({ fetcher });
    expect(await s.get("/pinned")).toEqual({ v: 1 });
    expect(await s.get("/pinned")).toEqual({ v: 1 });
    expect(fetcher).toHaveBeenCalledTimes(1);
  });

  it("never sets If-None-Match for an immutable entry, so the browser cache can answer", async () => {
    const calls: RequestInit[] = [];
    const fetcher: StoreFetcher = vi.fn(async (_url, init) => {
      calls.push(init);
      return immutableRes({ v: calls.length }, "e1");
    });
    const { bus } = makeSSE();
    const s = createStore({ fetcher, sse: bus });
    const r = resource<{ v: number }>({ url: "/pinned", repo: "joel/gs", topics: [] });
    await s.get("/pinned");
    await s.refresh(r);
    expect(calls).toHaveLength(2);
    for (const c of calls) expect(c.headers).toEqual({});
  });

  it("a revalidated response keeps conditional GETs", async () => {
    const calls: RequestInit[] = [];
    const fetcher: StoreFetcher = vi.fn(async (_url, init) => {
      calls.push(init);
      return calls.length === 1
        ? immutableRes({ v: 1 }, "e1", "private, no-cache")
        : jsonRes(null, "e1", 304);
    });
    const s = createStore({ fetcher });
    await s.get("/plain");
    expect(await s.get("/plain")).toEqual({ v: 1 });
    expect(calls).toHaveLength(2);
    expect(calls[1].headers).toEqual({ "If-None-Match": "e1" });
  });

  it("an evicted immutable entry is fetched again", async () => {
    const fetcher: StoreFetcher = vi.fn(async (url: string) => immutableRes({ url }, url));
    const s = createStore({ fetcher, maxEntries: 1 });
    await s.get("/a");
    await s.get("/b");
    await s.get("/a");
    expect(fetcher).toHaveBeenCalledTimes(3);
  });
});

describe("store: SSE-driven refetch", () => {
  const repo = "joel/gs";
  const topic = "review:joel/gs:R5";
  type Body = Record<string, unknown>;
  const agg = resource<Body>({ url: aggregate(repo, "R5", 1).url, repo, topics: [topic] });

  it("a 304 after a same-tab save leaves the saved data in place", async () => {
    const { bus, fire } = makeSSE();
    const fetcher: StoreFetcher = vi.fn(async () => jsonRes(null, "e2", 304));
    const s = createStore({ fetcher, sse: bus });
    const read = createRoot(() => s.use(agg));
    // The acting tab's mutation is saved before its SSE echo arrives.
    await s.mutate(agg, { send: async () => ({ body: { v: 2 }, etag: "e2" }) });
    fire(topic, { event: "lgtm.given", data: {} });
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(1));
    expect(read()).toEqual({ v: 2 });
  });

  it("back-to-back events during one in-flight GET force a trailing refetch", async () => {
    const { bus, fire } = makeSSE();
    const gates: Array<(r: Response) => void> = [];
    const fetcher: StoreFetcher = vi.fn(
      () =>
        new Promise<Response>((res) => {
          gates.push(res);
        }),
    );
    const s = createStore({ fetcher, sse: bus });
    createRoot(() => s.use(agg));
    fire(topic, { event: "comment.created", data: {} }); // starts a GET
    await vi.waitFor(() => expect(gates.length).toBe(1));
    fire(topic, { event: "comment.created", data: {} }); // echo joins mid-flight
    gates[0](jsonRes({ batch: "mid" }, "e1")); // mid-batch body: must not stick
    await vi.waitFor(() => expect(gates.length).toBe(2));
    gates[1](jsonRes({ batch: "final" }, "e2"));
    await vi.waitFor(() => expect(inspectStore(s).peek(agg.url)?.body).toEqual({ batch: "final" }));
  });

  it("swallows refetch errors and keeps the last-known data", async () => {
    const { bus, fire } = makeSSE();
    const fetcher: StoreFetcher = vi.fn(() => Promise.reject(new Error("offline")));
    const s = createStore({ fetcher, sse: bus });
    const read = createRoot(() => s.use(agg, { seed: { data: { v: 1 }, etag: "e1" } }));
    fire(topic, { event: "comment.created", data: {} });
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(1));
    expect(read()).toEqual({ v: 1 });
  });

  it("keeps filtered and unfiltered listeners on one URL apart", () => {
    const { bus, handlers } = makeSSE();
    const s = createStore({ fetcher: () => Promise.reject(new Error("no fetch")), sse: bus });
    const all = resource<Body>({ url: "/u", repo, topics: [topic] });
    const hello = resource<Body>({ url: "/u", repo, topics: [topic], events: ["hello"] });
    const dispose = createRoot((d) => {
      s.use(all);
      s.use(hello);
      return d;
    });
    expect(handlers.get(topic)?.length).toBe(2);
    dispose();
    expect(handlers.has(topic)).toBe(false);
  });
});

describe("store: eviction", () => {
  const okFetcher: StoreFetcher = async (url) => jsonRes({ url }, `e:${url}`);
  const r = (url: string) =>
    resource<{ v: number }>({ url, repo: "r/n", topics: ["review:r/n:R1"] });

  it("evicts the least recently used unheld entries past maxEntries", async () => {
    const s = createStore({ fetcher: okFetcher, maxEntries: 2 });
    const peek = inspectStore(s).peek;
    await s.get("/a");
    await s.get("/b");
    await s.get("/a"); // touch: /b is now the oldest
    await s.get("/c");
    expect(inspectStore(s).size()).toBe(2);
    expect(peek("/b")).toBeUndefined();
    expect(peek("/a")).toBeDefined();
    expect(peek("/c")).toBeDefined();
  });

  it("evicts by the approximate byte budget", async () => {
    const big = "x".repeat(100);
    const s = createStore({
      fetcher: async (url) => jsonRes({ url, big }, "e"),
      maxBytes: 250,
    });
    await s.get("/a");
    await s.get("/b");
    expect(inspectStore(s).size()).toBe(2);
    await s.get("/c");
    expect(inspectStore(s).peek("/a")).toBeUndefined();
    expect(inspectStore(s).size()).toBe(2);
  });

  it("never evicts read, overlaid, or in-flight entries", async () => {
    const { bus } = makeSSE();
    let release!: (r: Response) => void;
    const s = createStore({
      fetcher: (url) =>
        url === "/slow" ? new Promise<Response>((res) => (release = res)) : okFetcher(url, {}),
      sse: bus,
      maxEntries: 1,
    });
    const { peek, size } = inspectStore(s);
    const dispose = createRoot((d) => {
      s.use(r("/read"), { seed: { data: { v: 1 }, etag: "e" } });
      return d;
    });
    await s.mutate(r("/overlaid"), { send: async () => ({ body: { v: 1 }, etag: "e" }) });
    const clear = s.overlay(r("/overlaid"), (b) => b);
    const slow = s.get("/slow");
    await s.get("/free");
    await s.get("/free2");
    expect(peek("/free")).toBeUndefined(); // the older unheld entry went
    for (const u of ["/read", "/overlaid", "/free2"]) expect(peek(u)).toBeDefined();
    expect(size()).toBe(4);

    // Each hold released: the store trims back to its bound.
    release(jsonRes({ v: 1 }, "e"));
    await slow;
    clear();
    dispose();
    expect(size()).toBe(1);
  });

  it("keeps data nobody reads for the next mount while within budget", async () => {
    const { bus } = makeSSE();
    const s = createStore({ fetcher: okFetcher, sse: bus });
    const dispose = createRoot((d) => {
      s.use(r("/agg"), { seed: { data: { v: 1 }, etag: "e1" } });
      return d;
    });
    dispose();
    await s.get("/other");
    expect(inspectStore(s).peek("/agg")?.body).toEqual({ v: 1 });
  });

  it("an evicted URL refetches unconditionally", async () => {
    const calls: RequestInit[] = [];
    const s = createStore({
      fetcher: async (url, init) => {
        calls.push(init);
        return okFetcher(url, init);
      },
      maxEntries: 1,
    });
    await s.get("/a");
    await s.get("/b");
    await s.get("/a");
    expect(calls[2].headers).toEqual({});
  });
});

// A minimal EventSource stand-in, so the real bus (which tags an event with
// every subscribed topic it matched) drives the store end to end.
class StubES {
  static all: StubES[] = [];
  readyState = 1;
  listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
  constructor(public url: string) {
    StubES.all.push(this);
  }
  addEventListener(type: string, cb: (ev: MessageEvent) => void) {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), cb]);
  }
  close() {
    this.readyState = 2;
  }
  emit(type: string, data: unknown) {
    const ev = new MessageEvent(type, { data: JSON.stringify(data) });
    (this.listeners.get(type) ?? []).forEach((cb) => cb(ev));
  }
}

describe("store: one fetch per event per URL", () => {
  const repo = "joel/gs";
  const review = "review:joel/gs:R5";
  const branch = "branch:joel/gs:feat";
  const agg = aggregate(repo, "R5", 1, "feat").url;
  const pr = prCommentsURL(repo, "R5");
  const tick = () => new Promise((r) => setTimeout(r, 5));
  const v0 = { v: 0 } as unknown as AggregateReview;

  // The review page's reads: all three islands read the aggregate (review
  // and branch topics), and the diff viewer the filtered PR comments.
  async function reviewPage(fetcher: StoreFetcher) {
    StubES.all = [];
    const bus = createSSEBus({
      EventSourceCtor: StubES as unknown as typeof EventSource,
      debounceMs: 0,
    });
    const s = createStore({ fetcher, sse: bus });
    createRoot(() => {
      s.use(aggregate(repo, "R5", 1, "feat"), { seed: { data: v0, etag: "e0" } });
      s.use(aggregate(repo, "R5", 1, "feat"));
      s.use(aggregate(repo, "R5", 1, "feat"));
      s.use(prComments(repo, "R5"), { seed: { data: [], etag: "p0" } });
    });
    await tick();
    expect(StubES.all.length).toBe(1);
    return { es: StubES.all[0], s };
  }

  const calls = (fetcher: StoreFetcher, url: string) =>
    vi.mocked(fetcher).mock.calls.filter(([u]) => u === url).length;

  it("an event tagged with the review and branch topics fetches the aggregate once", async () => {
    const fetcher: StoreFetcher = vi.fn(async (url: string) => jsonRes({ url }, "e1"));
    const { es } = await reviewPage(fetcher);
    es.emit("comment.created", { topics: [review, branch] });
    await vi.waitFor(() => expect(calls(fetcher, pr)).toBe(1));
    await tick();
    expect(calls(fetcher, agg)).toBe(1);
  });

  it("an event after the request went out gets exactly one follow-up fetch", async () => {
    const gates: Array<(r: Response) => void> = [];
    const fetcher: StoreFetcher = vi.fn((url: string) =>
      url === agg
        ? new Promise<Response>((res) => gates.push(res))
        : Promise.resolve(jsonRes([], "p1")),
    );
    const { es, s } = await reviewPage(fetcher);
    es.emit("lgtm.given", { topics: [review, branch] });
    await vi.waitFor(() => expect(gates.length).toBe(1));
    es.emit("lgtm.given", { topics: [review, branch] }); // lands mid-flight
    gates[0](jsonRes({ v: 1 }, "e1")); // may predate the second event: refetch
    await vi.waitFor(() => expect(gates.length).toBe(2));
    gates[1](jsonRes({ v: 2 }, "e2"));
    await vi.waitFor(() => expect(inspectStore(s).peek(agg)?.body).toEqual({ v: 2 }));
    await tick();
    expect(calls(fetcher, agg)).toBe(2);
  });

  it("a reconnect's hello revalidates each watched URL once", async () => {
    const fetcher: StoreFetcher = vi.fn(async (_url: string, init: RequestInit) => {
      const etag = (init.headers as Record<string, string>)["If-None-Match"];
      return jsonRes(null, etag, 304);
    });
    const { es } = await reviewPage(fetcher);
    es.emit("hello", { topics: [review, branch] });
    await vi.waitFor(() => expect(calls(fetcher, pr)).toBe(1));
    await tick();
    expect(calls(fetcher, agg)).toBe(1);
  });
});
