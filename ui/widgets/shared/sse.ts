// SSE multiplexer. Widgets subscribe to a (repo, topic) pair; the bus
// ref-counts subscribers and keeps ONE EventSource per repo whose URL
// carries the union of subscribed topics. Browsers cap HTTP/1.1
// connections at six per host, so a stream per topic let three review
// tabs starve every other request (#273).
//
// The server tags each event's JSON payload with the subscribed topics it
// matched (`topics`), and the bus fans it out to those topics' handlers,
// each handler at most once per event.
//
// When the topic set changes, the bus opens a replacement stream for the
// new set and closes the old one only once the replacement says `hello`
// (the server subscribes before it writes hello), so topics present in
// both never miss an event. Changes are debounced, and hold() defers them
// entirely while the widget driver mounts a page's islands, so a page's
// initial burst of subscriptions opens one connection. The last
// unsubscribe for a repo closes its stream at once.
//
// The browser auto-reconnects a dropped stream, and the server says
// `hello` on every connection, so subscribers revalidate exactly once per
// reconnect, on that hello (the server subscribes before it writes it, so
// nothing after it is missed). An `error` alone delivers nothing: the
// browser fires one per failed retry, and revalidating then only fired
// doomed requests at a server that is down (#282). A stream the browser
// gave up on (readyState CLOSED, e.g. a proxy's 502 during a deploy) is
// reopened here with backoff.
//
// The EventSource is constructed withCredentials:true so the Plan -1
// session cookie attaches to the cross-fetch stream.

// Single source of truth for event names: every name here gets an
// EventSource listener, and SSEEventName is derived from it, so a name
// cannot exist in the type without a registered listener (the server-side
// guard test greps this list).
const KNOWN_EVENTS = [
  "review.updated",
  "review.landed",
  "review.abandoned",
  "review.restacked",
  "review.needs_rebase",
  "review.stack_changed",
  "review.retitled",
  "review.ci_requested",
  "reviewer.added",
  "reviewer.removed",
  "automerge.changed",
  "comment.created",
  "comment.edited",
  "comment.deleted",
  "thread.resolved",
  "thread.unresolved",
  "lgtm.given",
  "lgtm.withdrawn",
  "request_re_review.created",
  "checks.updated",
  "stack.ready_line",
  "hello",
] as const;

export type SSEEventName = (typeof KNOWN_EVENTS)[number];

export interface SSEMessage {
  event: SSEEventName;
  data: Record<string, unknown>;
}

export type Topic = string; // "review:<repo>:<id>" or "branch:<repo>:<branch>"

export interface Unsubscribe {
  (): void;
}

export interface SSEBus {
  /** Subscribe to one topic on one repo. Returns an unsubscribe fn. */
  subscribe(repo: string, topic: Topic, handler: (msg: SSEMessage) => void): Unsubscribe;
  /** For testing: open EventSources, counting a replacement still connecting. */
  connectionCount(): number;
}

/** The bus as the page runtime owns it. Widgets only subscribe; the widget
 *  driver also holds it while it mounts a page's islands. */
export interface HoldableSSEBus extends SSEBus {
  /** Defer stream changes until the returned release fn runs (or maxHoldMs
   *  passes), then apply them at once. */
  hold(): () => void;
}

export interface SSEOptions {
  /** Build the EventSource URL for a repo's topic set. Default:
   *  `/api/v1/repos/${repo}/events?review=<id>&branch=<name>...`. */
  urlFor?(repo: string, topics: Topic[]): string;
  /** Inject EventSource constructor (testing). */
  EventSourceCtor?: typeof EventSource;
  /** Quiet period before a topic-set change reconnects. Default 50ms. */
  debounceMs?: number;
  /** Longest a hold() defers stream changes. Default 3000ms. */
  maxHoldMs?: number;
  /** First delay before reopening a stream the browser closed; doubles per
   *  failed attempt up to 30s. Default 1000ms. */
  reopenMs?: number;
}

const MAX_REOPEN_MS = 30_000;
// EventSource.CLOSED; spelled out so injected constructors need not carry it.
const ES_CLOSED = 2;

type Handler = (msg: SSEMessage) => void;

// One EventSource and the topic set its URL subscribes.
interface Stream {
  es: EventSource;
  topics: Set<Topic>;
}

interface RepoConn {
  handlers: Map<Topic, Set<Handler>>;
  /** The stream events are read from. */
  live: Stream | null;
  /** A replacement for a changed topic set, promoted on its hello. */
  next: Stream | null;
  timer: ReturnType<typeof setTimeout> | null;
  /** Pending reopen of a live stream the browser closed. */
  reopenTimer: ReturnType<typeof setTimeout> | null;
  /** Consecutive reopens without a hello; drives the backoff. */
  reopens: number;
}

// topic is "review:<repo>:<id>" or "branch:<repo>:<branch>". <repo> is
// "<ns>/<name>" (contains no colon), so the tail after the 2nd colon is the
// id/branch. The server bounds a stream at 8 topics; a page uses two.
const topicParam = (topic: Topic) => {
  const i1 = topic.indexOf(":");
  const i2 = topic.indexOf(":", i1 + 1);
  const param = topic.slice(0, i1) === "review" ? "review" : "branch";
  return `${param}=${encodeURIComponent(topic.slice(i2 + 1))}`;
};

const defaultUrlFor = (repo: string, topics: Topic[]) =>
  `/api/v1/repos/${repo}/events?${topics.map(topicParam).join("&")}`;

const sameTopics = (a: Set<Topic> | undefined, b: Topic[]) =>
  !!a && a.size === b.length && b.every((t) => a.has(t));

export function createSSEBus(opts: SSEOptions = {}): HoldableSSEBus {
  const ECtor =
    opts.EventSourceCtor ?? (globalThis as { EventSource: typeof EventSource }).EventSource;
  const urlFor = opts.urlFor ?? defaultUrlFor;
  const debounceMs = opts.debounceMs ?? 50;
  const maxHoldMs = opts.maxHoldMs ?? 3000;
  const reopenMs = opts.reopenMs ?? 1000;
  const conns = new Map<string, RepoConn>();
  let holds = 0;

  // Each handler runs once per event even when it subscribed to several of
  // the event's topics.
  function deliver(c: RepoConn, topics: Iterable<Topic>, msg: SSEMessage) {
    const hs = new Set<Handler>();
    for (const t of topics) c.handlers.get(t)?.forEach((h) => hs.add(h));
    hs.forEach((h) => h(msg));
  }

  function onEvent(c: RepoConn, stream: Stream, name: SSEEventName, raw: string) {
    let data: Record<string, unknown> = {};
    try {
      data = JSON.parse(raw);
    } catch {
      /* non-JSON payload */
    }
    if (stream === c.next && name === "hello") {
      // The replacement is subscribed server-side: retire the old stream.
      // Topics the old stream carried saw no gap, so only newly added ones
      // get the hello (their subscribers' cue to revalidate).
      const prev = c.live;
      prev?.es.close();
      c.live = stream;
      c.next = null;
      c.reopens = 0;
      deliver(
        c,
        [...stream.topics].filter((t) => !prev?.topics.has(t)),
        { event: name, data },
      );
      return;
    }
    if (stream !== c.live) return;
    if (name === "hello") c.reopens = 0;
    // An untagged payload goes to every topic on the stream.
    const tagged = Array.isArray(data.topics)
      ? data.topics.filter((t): t is Topic => typeof t === "string" && stream.topics.has(t))
      : null;
    deliver(c, tagged ?? stream.topics, { event: name, data });
  }

  function open(repo: string, c: RepoConn, topics: Topic[]): Stream {
    const es = new ECtor(urlFor(repo, topics), { withCredentials: true });
    const stream: Stream = { es, topics: new Set(topics) };
    for (const name of KNOWN_EVENTS) {
      es.addEventListener(name, (ev: MessageEvent) => onEvent(c, stream, name, ev.data as string));
    }
    es.addEventListener("error", () => {
      // A stream the browser is retrying needs nothing: a replacement's
      // hello still retires the old stream, and a live stream's next
      // connection says hello. Only one the browser gave up on needs us.
      if (es.readyState !== ES_CLOSED) return;
      if (stream === c.live || stream === c.next) scheduleReopen(repo, c);
    });
    return stream;
  }

  // The browser stops retrying after a non-200 response. Drop the dead
  // stream(s) and let reconcile open a fresh one for the current topic
  // set; its hello is the revalidation cue.
  function scheduleReopen(repo: string, c: RepoConn) {
    if (c.reopenTimer) return;
    const delay = Math.min(reopenMs * 2 ** c.reopens, MAX_REOPEN_MS);
    c.reopens++;
    c.reopenTimer = setTimeout(() => {
      c.reopenTimer = null;
      if (conns.get(repo) !== c) return;
      if (c.next?.es.readyState === ES_CLOSED) c.next = null;
      if (c.live?.es.readyState === ES_CLOSED) {
        // A pending replacement becomes the stream to wait on; its hello
        // reaches every topic since nothing was live.
        c.live = c.next;
        c.next = null;
      }
      reconcile(repo, c);
    }, delay);
  }

  // Point the repo's stream at the current topic set, if it differs.
  function reconcile(repo: string, c: RepoConn) {
    if (c.timer) clearTimeout(c.timer);
    c.timer = null;
    const want = [...c.handlers.keys()];
    if (sameTopics((c.next ?? c.live)?.topics, want)) return;
    if (c.next) {
      c.next.es.close();
      c.next = null;
    }
    if (sameTopics(c.live?.topics, want)) return;
    const stream = open(repo, c, want);
    if (c.live) c.next = stream;
    else c.live = stream;
  }

  // Debounce a topic-set change. While the bus is held, the release
  // reconciles instead.
  function schedule(repo: string, c: RepoConn) {
    if (c.timer) clearTimeout(c.timer);
    c.timer = null;
    if (holds > 0) return;
    c.timer = setTimeout(() => {
      c.timer = null;
      if (holds === 0) reconcile(repo, c);
    }, debounceMs);
  }

  function closeConn(repo: string, c: RepoConn) {
    if (c.timer) clearTimeout(c.timer);
    if (c.reopenTimer) clearTimeout(c.reopenTimer);
    c.live?.es.close();
    c.next?.es.close();
    if (conns.get(repo) === c) conns.delete(repo);
  }

  return {
    subscribe(repo, topic, handler) {
      let c = conns.get(repo);
      if (!c) {
        c = {
          handlers: new Map(),
          live: null,
          next: null,
          timer: null,
          reopenTimer: null,
          reopens: 0,
        };
        conns.set(repo, c);
      }
      const conn = c;
      let set = conn.handlers.get(topic);
      if (!set) {
        set = new Set<Handler>();
        conn.handlers.set(topic, set);
      }
      set.add(handler);
      if (!(conn.next ?? conn.live)?.topics.has(topic)) schedule(repo, conn);

      let done = false;
      return () => {
        if (done) return;
        done = true;
        const s = conn.handlers.get(topic);
        if (!s) return;
        s.delete(handler);
        if (s.size > 0) return;
        conn.handlers.delete(topic);
        if (conn.handlers.size === 0) closeConn(repo, conn);
        else schedule(repo, conn);
      };
    },
    hold() {
      holds++;
      let released = false;
      const release = () => {
        if (released) return;
        released = true;
        clearTimeout(cap);
        holds--;
        if (holds > 0) return;
        for (const [repo, c] of conns) reconcile(repo, c);
      };
      const cap = setTimeout(release, maxHoldMs);
      return release;
    },
    connectionCount() {
      let n = 0;
      conns.forEach((c) => {
        if (c.live) n++;
        if (c.next) n++;
      });
      return n;
    },
  };
}
