import { afterEach, beforeEach, describe, it, expect, vi } from "vitest";
import { createSSEBus, type SSEMessage } from "./sse";

class StubEventSource {
  static instances: StubEventSource[] = [];
  url: string;
  withCredentials: boolean;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;
  onopen: ((ev: Event) => void) | null = null;
  listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
  closed = false;
  readyState = 0;
  constructor(url: string, init?: { withCredentials?: boolean }) {
    this.url = url;
    this.withCredentials = init?.withCredentials ?? false;
    StubEventSource.instances.push(this);
  }
  addEventListener(type: string, cb: (ev: MessageEvent) => void) {
    const arr = this.listeners.get(type) ?? [];
    arr.push(cb);
    this.listeners.set(type, arr);
  }
  removeEventListener(type: string, cb: (ev: MessageEvent) => void) {
    const arr = this.listeners.get(type) ?? [];
    this.listeners.set(
      type,
      arr.filter((c) => c !== cb),
    );
  }
  close() {
    this.closed = true;
    this.readyState = 2;
  }
  // A connection error. `gaveUp` models the browser closing the stream for
  // good (non-200) instead of retrying.
  fail(gaveUp = false) {
    if (gaveUp) this.readyState = 2;
    (this.listeners.get("error") ?? []).forEach((cb) => cb(new MessageEvent("error")));
  }
  emit(type: string, data: unknown) {
    const ev = new MessageEvent(type, { data: JSON.stringify(data) });
    (this.listeners.get(type) ?? []).forEach((cb) => cb(ev));
  }
}

beforeEach(() => {
  vi.useFakeTimers();
  StubEventSource.instances = [];
});
afterEach(() => {
  vi.useRealTimers();
});

const newBus = () =>
  createSSEBus({ EventSourceCtor: StubEventSource as unknown as typeof EventSource });

// Let the debounce elapse so pending topic-set changes connect.
const settle = () => vi.advanceTimersByTime(60);

// The server's hello for a stream: tagged with every topic the URL holds.
const hello = (es: StubEventSource, topics: string[]) => es.emit("hello", { topics });

describe("sse: subscribe + dispatch", () => {
  it("delivers events matching the subscribed topic with the session cookie", () => {
    const bus = newBus();
    const got: SSEMessage[] = [];
    bus.subscribe("joel/gitstack", "review:joel/gitstack:R5", (m) => got.push(m));
    settle();
    expect(StubEventSource.instances.length).toBe(1);
    const es = StubEventSource.instances[0];
    expect(es.withCredentials).toBe(true);
    expect(es.url).toBe("/api/v1/repos/joel/gitstack/events?review=R5");
    es.emit("review.updated", { review_id: "R5", topics: ["review:joel/gitstack:R5"] });
    expect(got).toEqual([
      {
        event: "review.updated",
        data: { review_id: "R5", topics: ["review:joel/gitstack:R5"] },
      },
    ]);
  });
});

describe("sse: one stream per repo", () => {
  it("opens one EventSource for a burst of topics and fans events out by topic", () => {
    const bus = newBus();
    const review: SSEMessage[] = [];
    const branch: SSEMessage[] = [];
    bus.subscribe("r/n", "review:r/n:R5", (m) => review.push(m));
    bus.subscribe("r/n", "branch:r/n:feat", (m) => branch.push(m));
    bus.subscribe("r/n", "review:r/n:R5", () => {});
    expect(StubEventSource.instances.length).toBe(0);
    settle();
    expect(StubEventSource.instances.length).toBe(1);
    expect(bus.connectionCount()).toBe(1);
    const es = StubEventSource.instances[0];
    expect(es.url).toBe("/api/v1/repos/r/n/events?review=R5&branch=feat");

    es.emit("comment.created", { review_id: "R5", topics: ["review:r/n:R5"] });
    es.emit("lgtm.given", { review_id: "R6", topics: ["branch:r/n:feat"] });
    expect(review.map((m) => m.event)).toEqual(["comment.created"]);
    expect(branch.map((m) => m.event)).toEqual(["lgtm.given"]);
  });

  it("runs a handler once for an event on several of its topics", () => {
    const bus = newBus();
    const got: string[] = [];
    const h = (m: SSEMessage) => got.push(m.event);
    bus.subscribe("r/n", "review:r/n:R5", h);
    bus.subscribe("r/n", "branch:r/n:feat", h);
    settle();
    StubEventSource.instances[0].emit("automerge.changed", {
      topics: ["review:r/n:R5", "branch:r/n:feat"],
    });
    expect(got).toEqual(["automerge.changed"]);
  });

  it("delivers an untagged payload to every topic on the stream", () => {
    const bus = newBus();
    const got: string[] = [];
    bus.subscribe("r/n", "review:r/n:R5", () => got.push("review"));
    bus.subscribe("r/n", "branch:r/n:feat", () => got.push("branch"));
    settle();
    StubEventSource.instances[0].emit("review.updated", { review_id: "R5" });
    expect(got).toEqual(["review", "branch"]);
  });

  it("keeps separate streams for separate repos", () => {
    const bus = newBus();
    bus.subscribe("a/x", "review:a/x:R1", () => {});
    bus.subscribe("b/y", "review:b/y:R1", () => {});
    settle();
    expect(StubEventSource.instances.map((es) => es.url)).toEqual([
      "/api/v1/repos/a/x/events?review=R1",
      "/api/v1/repos/b/y/events?review=R1",
    ]);
  });
});

describe("sse: topic-set changes", () => {
  it("reconnects once with the union when a topic is added later", () => {
    const bus = newBus();
    const review: string[] = [];
    const branch: string[] = [];
    bus.subscribe("r/n", "review:r/n:R5", (m) => review.push(m.event));
    settle();
    const first = StubEventSource.instances[0];
    hello(first, ["review:r/n:R5"]);
    expect(review).toEqual(["hello"]);

    bus.subscribe("r/n", "branch:r/n:feat", (m) => branch.push(m.event));
    // A second subscriber on a topic the stream already has changes nothing.
    bus.subscribe("r/n", "review:r/n:R5", () => {});
    settle();
    expect(StubEventSource.instances.length).toBe(2);
    const second = StubEventSource.instances[1];
    expect(second.url).toBe("/api/v1/repos/r/n/events?review=R5&branch=feat");

    // Until the replacement says hello, the old stream still serves.
    expect(first.closed).toBe(false);
    expect(bus.connectionCount()).toBe(2);
    first.emit("comment.created", { topics: ["review:r/n:R5"] });
    expect(review).toEqual(["hello", "comment.created"]);

    // The replacement's hello retires the old stream and reaches only the
    // newly added topic; the kept topic had no gap to revalidate.
    hello(second, ["review:r/n:R5", "branch:r/n:feat"]);
    expect(first.closed).toBe(true);
    expect(bus.connectionCount()).toBe(1);
    expect(review).toEqual(["hello", "comment.created"]);
    expect(branch).toEqual(["hello"]);

    second.emit("lgtm.given", { topics: ["review:r/n:R5", "branch:r/n:feat"] });
    // A late frame from the retired stream is ignored.
    first.emit("comment.created", { topics: ["review:r/n:R5"] });
    expect(review).toEqual(["hello", "comment.created", "lgtm.given"]);
    expect(branch).toEqual(["hello", "lgtm.given"]);
    expect(StubEventSource.instances.length).toBe(2);
  });

  it("drops a removed topic with one reconnect", () => {
    const bus = newBus();
    bus.subscribe("r/n", "review:r/n:R5", () => {});
    const offBranch = bus.subscribe("r/n", "branch:r/n:feat", () => {});
    settle();
    hello(StubEventSource.instances[0], ["review:r/n:R5", "branch:r/n:feat"]);
    offBranch();
    settle();
    expect(StubEventSource.instances.length).toBe(2);
    expect(StubEventSource.instances[1].url).toBe("/api/v1/repos/r/n/events?review=R5");
  });

  it("supersedes a replacement that has not said hello yet", () => {
    const bus = newBus();
    bus.subscribe("r/n", "review:r/n:R5", () => {});
    settle();
    const first = StubEventSource.instances[0];
    bus.subscribe("r/n", "branch:r/n:feat", () => {});
    settle();
    const second = StubEventSource.instances[1];
    bus.subscribe("r/n", "review:r/n:R6", () => {});
    settle();
    const third = StubEventSource.instances[2];
    expect(second.closed).toBe(true);
    expect(first.closed).toBe(false);
    expect(third.url).toBe("/api/v1/repos/r/n/events?review=R5&branch=feat&review=R6");
    hello(third, ["review:r/n:R5", "branch:r/n:feat", "review:r/n:R6"]);
    expect(first.closed).toBe(true);
    expect(bus.connectionCount()).toBe(1);
  });

  it("does not reconnect when a change is undone inside the debounce", () => {
    const bus = newBus();
    bus.subscribe("r/n", "review:r/n:R5", () => {});
    settle();
    const off = bus.subscribe("r/n", "branch:r/n:feat", () => {});
    off();
    settle();
    expect(StubEventSource.instances.length).toBe(1);
  });
});

describe("sse: hold", () => {
  it("defers connecting until the hold is released, then connects once", () => {
    const bus = newBus();
    const release = bus.hold();
    bus.subscribe("r/n", "review:r/n:R5", () => {});
    vi.advanceTimersByTime(500);
    bus.subscribe("r/n", "branch:r/n:feat", () => {});
    vi.advanceTimersByTime(500);
    expect(StubEventSource.instances.length).toBe(0);
    release();
    expect(StubEventSource.instances.length).toBe(1);
    expect(StubEventSource.instances[0].url).toBe("/api/v1/repos/r/n/events?review=R5&branch=feat");
    settle();
    expect(StubEventSource.instances.length).toBe(1);
  });

  it("releases on its own after maxHoldMs", () => {
    const bus = createSSEBus({
      EventSourceCtor: StubEventSource as unknown as typeof EventSource,
      maxHoldMs: 1000,
    });
    bus.hold();
    bus.subscribe("r/n", "review:r/n:R5", () => {});
    vi.advanceTimersByTime(999);
    expect(StubEventSource.instances.length).toBe(0);
    vi.advanceTimersByTime(1);
    expect(StubEventSource.instances.length).toBe(1);
  });
});

describe("sse: ref-counting", () => {
  it("closes the EventSource when the last subscriber unsubscribes", () => {
    const bus = newBus();
    const off1 = bus.subscribe("r/n", "review:r/n:R1", () => {});
    const off2 = bus.subscribe("r/n", "review:r/n:R1", () => {});
    settle();
    expect(bus.connectionCount()).toBe(1);
    off1();
    expect(StubEventSource.instances[0].closed).toBe(false);
    off2();
    expect(StubEventSource.instances[0].closed).toBe(true);
    expect(bus.connectionCount()).toBe(0);
  });

  it("closes the stream across topics, including a pending replacement", () => {
    const bus = newBus();
    const offs = [bus.subscribe("r/n", "review:r/n:R1", () => {})];
    settle();
    offs.push(bus.subscribe("r/n", "branch:r/n:feat", () => {}));
    settle();
    expect(bus.connectionCount()).toBe(2);
    offs.forEach((off) => off());
    expect(StubEventSource.instances.every((es) => es.closed)).toBe(true);
    expect(bus.connectionCount()).toBe(0);
    settle();
    expect(StubEventSource.instances.length).toBe(2);
  });

  it("closes a stream that never connected without opening one", () => {
    const bus = newBus();
    const off = bus.subscribe("r/n", "review:r/n:R1", () => {});
    off();
    settle();
    expect(StubEventSource.instances.length).toBe(0);
  });
});

describe("sse: reconnect", () => {
  it("delivers nothing on errors while the browser retries", () => {
    const bus = newBus();
    const got: SSEMessage[] = [];
    bus.subscribe("r/n", "review:r/n:R2", (m) => got.push(m));
    settle();
    const es = StubEventSource.instances[0];
    hello(es, ["review:r/n:R2"]);
    got.length = 0;
    es.fail();
    es.fail();
    es.fail();
    expect(got).toEqual([]);
    expect(StubEventSource.instances.length).toBe(1);
  });

  it("revalidates once, on the hello of the reconnected stream", () => {
    const bus = newBus();
    const got: SSEMessage[] = [];
    bus.subscribe("r/n", "review:r/n:R2", (m) => got.push(m));
    settle();
    const es = StubEventSource.instances[0];
    hello(es, ["review:r/n:R2"]);
    got.length = 0;
    es.fail();
    es.fail();
    // The browser's retry connects: the server says hello again.
    hello(es, ["review:r/n:R2"]);
    expect(got.map((m) => m.event)).toEqual(["hello"]);
  });

  it("reopens a stream the browser gave up on, with backoff", () => {
    const bus = createSSEBus({
      EventSourceCtor: StubEventSource as unknown as typeof EventSource,
      reopenMs: 1000,
    });
    const got: SSEMessage[] = [];
    bus.subscribe("r/n", "review:r/n:R2", (m) => got.push(m));
    settle();
    const first = StubEventSource.instances[0];
    hello(first, ["review:r/n:R2"]);
    got.length = 0;

    first.fail(true);
    expect(got).toEqual([]);
    vi.advanceTimersByTime(999);
    expect(StubEventSource.instances.length).toBe(1);
    vi.advanceTimersByTime(1);
    expect(StubEventSource.instances.length).toBe(2);
    const second = StubEventSource.instances[1];
    expect(second.url).toBe(first.url);

    // Still down: the next attempt waits twice as long.
    second.fail(true);
    vi.advanceTimersByTime(1999);
    expect(StubEventSource.instances.length).toBe(2);
    vi.advanceTimersByTime(1);
    const third = StubEventSource.instances[2];
    expect(third).toBeDefined();

    // Back up: its hello is the one revalidation cue.
    hello(third, ["review:r/n:R2"]);
    expect(got.map((m) => m.event)).toEqual(["hello"]);
    expect(bus.connectionCount()).toBe(1);
  });

  it("stops reopening once the last subscriber leaves", () => {
    const bus = newBus();
    const off = bus.subscribe("r/n", "review:r/n:R2", () => {});
    settle();
    StubEventSource.instances[0].fail(true);
    off();
    vi.advanceTimersByTime(60_000);
    expect(StubEventSource.instances.length).toBe(1);
  });

  it("ignores errors on a replacement that has not connected", () => {
    const bus = newBus();
    const got: SSEMessage[] = [];
    bus.subscribe("r/n", "review:r/n:R2", (m) => got.push(m));
    settle();
    bus.subscribe("r/n", "branch:r/n:feat", () => {});
    settle();
    const next = StubEventSource.instances[1];
    next.fail();
    expect(got).toEqual([]);
  });
});

describe("sse: known events", () => {
  it("dispatches thread.unresolved", () => {
    const bus = newBus();
    const got: SSEMessage[] = [];
    bus.subscribe("r/n", "review:r/n:R3", (m) => got.push(m));
    settle();
    StubEventSource.instances[0].emit("thread.unresolved", { thread_id: "c1" });
    expect(got).toEqual([{ event: "thread.unresolved", data: { thread_id: "c1" } }]);
  });
});
