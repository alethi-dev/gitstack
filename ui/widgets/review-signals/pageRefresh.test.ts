import { describe, it, expect, vi, afterEach } from "vitest";
import { subscribePageRefresh } from "./pageRefresh";
import type { SSEBus, SSEEventName, SSEMessage, Topic } from "../shared/sse";

// A bus that, like the real one, runs a handler once per event however
// many of its topics the event carries.
function makeBus() {
  const handlers = new Map<Topic, Set<(msg: SSEMessage) => void>>();
  const bus: SSEBus = {
    subscribe(_repo, topic, handler) {
      const set = handlers.get(topic) ?? new Set();
      set.add(handler);
      handlers.set(topic, set);
      return () => set.delete(handler);
    },
    connectionCount: () => 0,
  };
  const fire = (event: SSEEventName, topics: Topic[]) => {
    const hs = new Set<(msg: SSEMessage) => void>();
    topics.forEach((t) => handlers.get(t)?.forEach((h) => hs.add(h)));
    hs.forEach((h) => h({ event, data: {} }));
  };
  return { bus, fire, handlers };
}

const topics = ["review:joel/gs:R5", "branch:joel/gs:feat"];

describe("subscribePageRefresh", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("folds a burst of stack events into one refresh", () => {
    vi.useFakeTimers();
    const { bus, fire } = makeBus();
    const refresh = vi.fn();
    subscribePageRefresh(bus, "joel/gs", topics, { fire: refresh });

    // A land: the landed review, then the restacked one above it.
    fire("review.landed", topics);
    fire("review.restacked", [topics[1]]);
    fire("checks.updated", [topics[1]]);
    vi.advanceTimersByTime(299);
    expect(refresh).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it("ignores comment and thread events", () => {
    vi.useFakeTimers();
    const { bus, fire } = makeBus();
    const refresh = vi.fn();
    subscribePageRefresh(bus, "joel/gs", topics, { fire: refresh });

    for (const e of [
      "comment.created",
      "comment.edited",
      "comment.deleted",
      "thread.resolved",
      "thread.unresolved",
    ] as const) {
      fire(e, topics);
    }
    vi.runAllTimers();
    expect(refresh).not.toHaveBeenCalled();
  });

  it("skips the first hello and refreshes on a reconnect's", () => {
    vi.useFakeTimers();
    const { bus, fire } = makeBus();
    const refresh = vi.fn();
    subscribePageRefresh(bus, "joel/gs", topics, { fire: refresh });

    fire("hello", topics);
    vi.runAllTimers();
    expect(refresh).not.toHaveBeenCalled();

    fire("hello", topics);
    vi.runAllTimers();
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it("unsubscribes and drops a pending refresh", () => {
    vi.useFakeTimers();
    const { bus, fire, handlers } = makeBus();
    const refresh = vi.fn();
    const off = subscribePageRefresh(bus, "joel/gs", topics, { fire: refresh });

    fire("lgtm.given", topics);
    off();
    vi.runAllTimers();
    expect(refresh).not.toHaveBeenCalled();
    expect([...handlers.values()].every((s) => s.size === 0)).toBe(true);
  });
});
