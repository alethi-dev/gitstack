// Resource store: the single owner of fetching, conditional GETs, and
// SSE-driven revalidation for shared server data (review aggregates,
// mirrored PR comments, per-file diffs, context lines).
//
// A resource (resources.ts) pairs a URL with the server events that mean it
// changed. Islands render straight from the store instead of each keeping its
// own copy, so a mutation saved by one island re-renders every island that
// reads the resource, and no island needs its own defence against a refetch
// racing a mutation (the SSE staleness class):
//
//  - use(resource, {seed, fallback}) is the live read. It seeds the data
//    once from server-rendered props, listens on the resource's topics while
//    any reader lives (an event refetches it, conditionally on its ETag), and
//    renders an island-local fallback until data exists. A 304 needs no
//    handling at all: it means readers already render current data.
//  - mutate(resource, {optimistic, send, result}) is the write path. The
//    optimistic change is layered over the data, so SSE refetches update
//    the data underneath without ever flipping it back mid-flight; the
//    response (or a refetch) is saved and the change dropped in one batch.
//    refresh() refetches and waits; overlay() is a change that lasts until
//    disposed; get() is the cached read for data nobody reads live.
//  - Staleness is prevented with a monotonic per-entry generation token:
//    every write and refetch bumps it, and a response is discarded (and the
//    fetch retried, conditioning on the newer ETag) whenever the token moved
//    after the request started. A discarded retry against current data
//    revalidates with a cheap 304.
//  - Topic subscriptions are refcounted per (url, repo, topic, filter), so
//    islands can mount and unmount freely (the bootstrap driver churns them
//    on every htmx navigation), and one SSE event costs one request per
//    resource however many of its topics it matched. Data survives the last
//    reader for the next mount.
//  - Memory is bounded. Data outlives its islands so a revisit (back
//    to a review after a boosted navigation) renders at once and revalidates
//    with a cheap 304, but only within a budget: an entry nobody holds (no
//    reader, no listener, no overlay, no request in flight) is evicted least
//    recently used first once the store exceeds maxEntries or the
//    approximate byte budget. Per-file diffs and context lines are only ever
//    read with get() (the viewer keeps its own copy), so they are always
//    evictable.
//  - A response the server marks immutable (Cache-Control: immutable, a
//    content-pinned diff URL) never changes, so get() answers from its
//    entry without asking again, and a refetch sends no If-None-Match: a
//    script-set validator makes the browser skip its HTTP cache (Fetch
//    spec, HTTP-network-or-cache fetch), and that cache is what serves the
//    URL on a reload or in a new tab.
//
// Solid-native by choice: every consumer of fetched state is a Solid island
// (the one vanilla-TS widget, review-layout, touches no server data), so
// reads are plain signal-backed accessors and Solid's reactivity is the
// subscription mechanism.

import { batch, createSignal, getOwner, onCleanup } from "solid-js";
import type { SSEBus, SSEEventName, Topic, Unsubscribe } from "./sse";

export interface SnapshotEntry<T = unknown> {
  url: string;
  etag: string;
  body: T;
}

export interface StoreFetcher {
  (url: string, init: RequestInit): Promise<Response>;
}

/** One piece of server data with an address: the URL it is fetched from,
 *  paired with the server events that mean it changed. Define each kind
 *  once (resources.ts) so every island builds the identical resource. */
export interface Resource<T> {
  url: string;
  repo: string;
  topics: Topic[];
  /** Narrows the topics to these events (any event when omitted). */
  events?: readonly SSEEventName[];
  /** Type-only: the data's shape. Never set. */
  readonly data?: T;
}

export function resource<T>(r: Omit<Resource<T>, "data">): Resource<T> {
  return r;
}

export interface UseOptions<T> {
  /** Server-rendered data and its ETag. Written only when the store has
   *  no data for the resource, or its data went unheard (nobody listened
   *  since it was written, so it may have missed changes). A live entry is
   *  never overwritten by a later seed. */
  seed?: { data: T; etag: string };
  /** Fills in until data exists; island-local, never written to the store. */
  fallback?: () => T;
}

/** A mutation of one resource. send() performs the request; on success its
 *  response is saved as the resource's data ("save", the default: the
 *  endpoint answers with the resource) or the resource is refetched
 *  ("refresh": the endpoint answers with something else). */
export type Mutation<T> =
  | {
      /** Shown on top of the data until the mutation settles. */
      optimistic?: (d: T) => T;
      send: () => Promise<{ body: T; etag: string }>;
      result?: "save";
    }
  | {
      optimistic?: (d: T) => T;
      send: () => Promise<unknown>;
      result: "refresh";
    };

export interface Store {
  /** Live read: an accessor over the resource's data with overlays applied.
   *  Seeds it (see UseOptions) and listens on its topics while any reader's
   *  owner lives: an event refetches it (conditionally, on its ETag). */
  use<T>(r: Resource<T>, o?: UseOptions<T>): () => T | undefined;
  /** Shows the optimistic change, runs send(), then saves the response or
   *  refetches (see Mutation) and drops the change, in one batch. On failure
   *  drops the change and rethrows send()'s error. Resolves with the
   *  resource's new data. */
  mutate<T>(r: Resource<T>, m: Mutation<T>): Promise<T>;
  /** Refetches the resource now and resolves once its data is current. */
  refresh(r: Resource<unknown>): Promise<void>;
  /** A local change layered over the resource's data until the returned
   *  disposer runs (not tied to one request). */
  overlay<T>(r: Resource<T>, patch: (d: T) => T): () => void;
  /** One-off cached read for data nobody reads live: conditional GET on
   *  the last ETag, deduped with any request in flight, never resolving
   *  with a response that predates a newer write. Data the server marked
   *  immutable is answered from the store with no request. */
  get<T>(url: string): Promise<T>;
}

/** Read-only views into a store's entries, for tests only. */
export interface StoreInspection {
  /** The entry's data and ETag, without overlays or tracking. */
  peek<T>(url: string): SnapshotEntry<T> | undefined;
  /** Number of entries. */
  size(): number;
}

const inspections = new WeakMap<Store, StoreInspection>();

/** Test-only: inspect a store's entries. Never call from widget code. */
export function inspectStore(s: Store): StoreInspection {
  const i = inspections.get(s);
  if (!i) throw new Error("store: not created by createStore");
  return i;
}

export interface StoreOptions {
  fetcher?: StoreFetcher;
  /** Bus use() listens on. Optional so non-SSE tests can omit it. */
  sse?: SSEBus;
  /** Most entries kept once unheld ones become evictable. */
  maxEntries?: number;
  /** Approximate budget, in JSON characters, for fetched bodies. */
  maxBytes?: number;
}

// A review page holds one aggregate plus a diff entry per file; the budget
// keeps a few recently visited large reviews warm without letting a long
// session of browsing grow the tab without bound.
const DEFAULT_MAX_ENTRIES = 400;
const DEFAULT_MAX_BYTES = 24 * 1024 * 1024;

const defaultFetcher: StoreFetcher = (url, init) => fetch(url, init);

interface TopicSub {
  count: number;
  off: Unsubscribe;
}

interface Entry {
  url: string;
  /** Monotonic staleness token; bumped by every write and refetch. */
  gen: number;
  /** The token that the current base is known-valid for. */
  validatedGen: number;
  base?: { body: unknown; etag: string };
  /** The base came from a response marked immutable: it never changes. */
  immutable: boolean;
  overlays: Array<(body: unknown) => unknown>;
  inflight: Promise<unknown> | null;
  revalidating: boolean;
  watchers: number;
  /** Live use() accessors (released when their owner disposes). */
  readers: number;
  /** Approximate size of the base body (its JSON length; 0 if written). */
  bytes: number;
  /** The base was written, or kept, while nobody listened on the
   *  entry's topics: it may have missed changes, so a seed (fresher
   *  server-rendered data) may replace it. */
  unheard: boolean;
  topicSubs: Map<string, TopicSub>;
  track: () => void;
  notify: () => void;
}

export function createStore(opts: StoreOptions = {}): Store {
  const fetcher = opts.fetcher ?? defaultFetcher;
  const maxEntries = opts.maxEntries ?? DEFAULT_MAX_ENTRIES;
  const maxBytes = opts.maxBytes ?? DEFAULT_MAX_BYTES;
  // Insertion order is recency order: ensure() moves a touched entry to the
  // end, so iteration starts at the least recently used.
  const entries = new Map<string, Entry>();
  let totalBytes = 0;

  function ensure(url: string): Entry {
    let e = entries.get(url);
    if (e) {
      entries.delete(url);
      entries.set(url, e);
      return e;
    }
    const [track, notify] = createSignal(undefined, { equals: false });
    e = {
      url,
      gen: 0,
      validatedGen: -1,
      immutable: false,
      overlays: [],
      inflight: null,
      revalidating: false,
      watchers: 0,
      readers: 0,
      bytes: 0,
      unheard: false,
      topicSubs: new Map(),
      track: track as () => void,
      notify: () => notify(undefined),
    };
    entries.set(url, e);
    return e;
  }

  function setBase(e: Entry, body: unknown, etag: string, bytes: number) {
    e.base = { body, etag };
    e.unheard = e.watchers === 0;
    totalBytes += bytes - e.bytes;
    e.bytes = bytes;
  }

  const held = (e: Entry) =>
    e.watchers > 0 ||
    e.readers > 0 ||
    e.overlays.length > 0 ||
    e.inflight !== null ||
    e.revalidating;

  // Evict unheld entries, least recently used first, until the store is
  // back within budget. Held entries are skipped, never dropped: a reader
  // or watcher holds its Entry object directly, so a replacement entry for
  // the same URL would never reach it. `keep` spares the entry the caller
  // just wrote (a seed that a use() is about to read).
  function trim(keep?: Entry) {
    if (entries.size <= maxEntries && totalBytes <= maxBytes) return;
    for (const [url, e] of entries) {
      if (entries.size <= maxEntries && totalBytes <= maxBytes) return;
      if (e === keep || held(e)) continue;
      entries.delete(url);
      totalBytes -= e.bytes;
    }
  }

  // One request loop per entry. Retries whenever the generation token
  // moved after the request started: the response may predate the
  // write or refetch, so it must not apply. The retry conditions
  // on the entry's current ETag, so already-current data settles
  // with a 304.
  async function run<T>(e: Entry): Promise<T> {
    for (;;) {
      const startGen = e.gen;
      const headers: Record<string, string> = {};
      const etag = e.immutable ? "" : (e.base?.etag ?? "");
      if (etag) headers["If-None-Match"] = etag;
      const res = await fetcher(e.url, { headers });
      if (res.status === 304) {
        if (e.gen !== startGen) continue;
        if (!e.base) throw new Error(`store: 304 with no snapshot for ${e.url}`);
        e.validatedGen = startGen;
        return e.base.body as T;
      }
      if (!res.ok) throw new Error(`store: ${res.status} for ${e.url}`);
      const newEtag = res.headers.get("ETag") ?? "";
      // Read as text to size the body for the byte budget.
      const text = await res.text();
      const body = JSON.parse(text) as T;
      if (e.gen !== startGen) continue;
      setBase(e, body, newEtag, text.length);
      e.immutable = /(^|,)\s*immutable\s*(,|$)/i.test(res.headers.get("Cache-Control") ?? "");
      e.validatedGen = startGen;
      e.notify();
      return body;
    }
  }

  function fetchInto<T>(e: Entry): Promise<T> {
    if (e.inflight) return e.inflight as Promise<T>;
    const p = run<T>(e).finally(() => {
      if (e.inflight === p) e.inflight = null;
      trim(e);
    });
    e.inflight = p;
    return p;
  }

  // Revalidate until the base is valid for the latest generation.
  // Single-threaded JS makes the loop airtight: markStale() can only run
  // while this is suspended at an await, and the condition is re-checked
  // after every await — so a bump during an in-flight request is never
  // missed. Errors are swallowed (transient; the next event retries).
  async function revalidate(e: Entry): Promise<void> {
    if (e.revalidating) return;
    e.revalidating = true;
    try {
      while (e.validatedGen !== e.gen) {
        await fetchInto(e);
      }
    } catch {
      /* transient — keep last-known state until the next event */
    } finally {
      e.revalidating = false;
      trim(e);
    }
  }

  // A reader holds e for as long as its owner lives. Created outside any
  // owner, it has no end of life to observe, so it holds the entry for good.
  function read<T>(e: Entry, fallback?: () => T | undefined): () => T | undefined {
    e.readers++;
    if (getOwner()) {
      onCleanup(() => {
        e.readers--;
        trim();
      });
    }
    return () => {
      e.track();
      let cur = (e.base?.body as T | undefined) ?? fallback?.();
      if (cur === undefined) return undefined;
      for (const patch of e.overlays) cur = patch(cur) as T;
      return cur;
    };
  }

  // The one write path for authoritative data (seeds, mutation responses).
  // Bumps the generation, so a request already in flight discards its
  // older response.
  function write(e: Entry, body: unknown, etag: string) {
    e.immutable = false;
    e.gen++;
    e.validatedGen = e.gen;
    setBase(e, body, etag, 0);
    e.notify();
    trim(e);
  }

  function markStale(e: Entry) {
    e.gen++;
    // Revalidate a microtask later, so every invalidation one SSE event
    // causes lands before the request goes out. A listener subscribes per
    // topic and the bus tags an event with each topic it matched, so an
    // event on the review and its branch invalidates twice; started at
    // once, the first request would go out and the second bump would
    // discard it and refetch. A request already in flight still retries.
    if (e.watchers > 0) {
      queueMicrotask(() => {
        if (e.watchers > 0) void revalidate(e);
      });
    }
  }

  // SSE-driven invalidation: an event on the topics (narrowed to `events`
  // when given) marks the entry stale and revalidates it. Topic
  // subscriptions are refcounted per (repo, topic, filter) so islands can
  // mount and unmount freely.
  function listen(
    e: Entry,
    repo: string,
    topics: Topic[],
    events?: readonly SSEEventName[],
  ): Unsubscribe {
    const bus = opts.sse;
    if (!bus) throw new Error("store: listening requires an SSE bus");
    e.watchers++;
    const only = events ? new Set<SSEEventName>(events) : null;
    const offs = topics.map((topic) => {
      const key = `${repo}::${topic}::${only ? [...only].sort().join(",") : "*"}`;
      let sub = e.topicSubs.get(key);
      if (!sub) {
        sub = {
          count: 0,
          off: bus.subscribe(repo, topic, (msg) => {
            if (!only || only.has(msg.event)) markStale(e);
          }),
        };
        e.topicSubs.set(key, sub);
      }
      const s = sub;
      s.count++;
      return () => {
        s.count--;
        if (s.count === 0) {
          s.off();
          e.topicSubs.delete(key);
        }
      };
    });
    let done = false;
    return () => {
      if (done) return;
      done = true;
      e.watchers--;
      if (e.watchers === 0 && e.base) e.unheard = true;
      for (const off of offs) off();
      trim();
    };
  }

  // Layer a patch over the base. Returns an idempotent disposer.
  function addOverlay(e: Entry, patch: (body: unknown) => unknown): () => void {
    e.overlays.push(patch);
    e.notify();
    let cleared = false;
    return () => {
      if (cleared) return;
      cleared = true;
      const i = e.overlays.indexOf(patch);
      if (i >= 0) e.overlays.splice(i, 1);
      e.notify();
      trim();
    };
  }

  // Refetch now: any response already in flight predates this call, so the
  // generation bump makes it retry.
  function refetch<T>(e: Entry): Promise<T> {
    markStale(e);
    return fetchInto<T>(e);
  }

  const store: Store = {
    use<T>(r: Resource<T>, o: UseOptions<T> = {}): () => T | undefined {
      const e = ensure(r.url);
      const seeded = o.seed !== undefined && (!e.base || e.unheard);
      if (seeded) write(e, o.seed!.data, o.seed!.etag);
      const unlisten = listen(e, r.repo, r.topics, r.events);
      // The seed is the server's render, and listening starts now.
      if (seeded) e.unheard = false;
      if (getOwner()) onCleanup(unlisten);
      return read(e, o.fallback);
    },

    async mutate<T>(r: Resource<T>, m: Mutation<T>): Promise<T> {
      const drop = m.optimistic
        ? addOverlay(ensure(r.url), m.optimistic as (body: unknown) => unknown)
        : () => {};
      try {
        const res = await m.send();
        // Looked up again: with no overlay holding it, the entry may have
        // been evicted while the request was out.
        const e = ensure(r.url);
        if (m.result === "refresh") {
          const body = await refetch<T>(e);
          drop();
          return body;
        }
        const { body, etag } = res as { body: T; etag: string };
        batch(() => {
          write(e, body, etag);
          drop();
        });
        return body;
      } catch (err) {
        drop();
        throw err;
      }
    },

    async refresh(r: Resource<unknown>): Promise<void> {
      await refetch(ensure(r.url));
    },

    overlay<T>(r: Resource<T>, patch: (d: T) => T): () => void {
      return addOverlay(ensure(r.url), patch as (body: unknown) => unknown);
    },

    get<T>(url: string): Promise<T> {
      const e = ensure(url);
      if (e.immutable && e.base && !e.inflight && e.validatedGen === e.gen) {
        return Promise.resolve(e.base.body as T);
      }
      return fetchInto<T>(e);
    },
  };
  inspections.set(store, {
    peek<T>(url: string): SnapshotEntry<T> | undefined {
      const e = entries.get(url);
      if (!e?.base) return undefined;
      return { url, etag: e.base.etag, body: e.base.body as T };
    },
    size: () => entries.size,
  });
  return store;
}
