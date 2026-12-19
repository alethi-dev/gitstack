import { describe, expect, it } from "vitest";
import { startBackgroundPrefetch, type BackgroundPrefetchOptions } from "./prefetch";

const tick = () => new Promise((r) => setTimeout(r, 0));

// manualIdle is an idle scheduler a test advances by hand.
function manualIdle() {
  let waiting: Array<() => void> = [];
  return {
    idle: (cb: () => void) => void waiting.push(cb),
    // run fires every callback waiting now, then lets promises settle.
    run: async () => {
      const now = waiting;
      waiting = [];
      for (const cb of now) cb();
      await tick();
    },
    pending: () => waiting.length,
  };
}

// harness records which files the prefetch starts; each load resolves when
// the test calls finish(i) and rejects when it calls fail(i).
function harness(over: Partial<BackgroundPrefetchOptions> & { count: number }) {
  const started: number[] = [];
  const finishers = new Map<number, () => void>();
  const failers = new Map<number, (e: Error) => void>();
  const opts: BackgroundPrefetchOptions = {
    lines: () => 10,
    load: (i) => {
      started.push(i);
      return new Promise<void>((resolve, reject) => {
        finishers.set(i, resolve);
        failers.set(i, reject);
      });
    },
    ready: () => Promise.resolve(),
    ...over,
  };
  return {
    opts,
    started,
    finish: (i: number) => finishers.get(i)?.(),
    fail: (i: number) => failers.get(i)?.(new Error("store: 502")),
  };
}

describe("startBackgroundPrefetch", () => {
  it("waits for idle time and the visible files before starting", async () => {
    const clock = manualIdle();
    let release!: () => void;
    const ready = new Promise<void>((r) => (release = r));
    const h = harness({ count: 4, idle: clock.idle, ready: () => ready });
    startBackgroundPrefetch(h.opts);
    await clock.run();
    await clock.run();
    expect(h.started).toEqual([]);

    release();
    await tick();
    await clock.run();
    // Two lanes: the first two files, in order.
    expect(h.started).toEqual([0, 1]);
  });

  it("walks the files in order, two at a time, skipping ones with nothing to fetch", async () => {
    const clock = manualIdle();
    const h = harness({ count: 5, idle: clock.idle });
    const load = h.opts.load;
    h.opts.load = (i) => (i === 2 ? null : load(i));
    startBackgroundPrefetch(h.opts);
    await clock.run(); // first idle turn
    await clock.run(); // each lane's turn
    expect(h.started).toEqual([0, 1]);

    h.finish(0);
    await tick();
    await clock.run();
    // File 2 needs nothing, so the lane goes on to file 3.
    expect(h.started).toEqual([0, 1, 3]);
    h.finish(1);
    h.finish(3);
    await tick();
    await clock.run();
    expect(h.started).toEqual([0, 1, 3, 4]);
  });

  it("stops at the file budget", async () => {
    const clock = manualIdle();
    const h = harness({ count: 10, idle: clock.idle, maxFiles: 3 });
    startBackgroundPrefetch(h.opts);
    for (let k = 0; k < 6; k++) {
      await clock.run();
      for (const i of h.started) h.finish(i);
      await tick();
    }
    expect(h.started).toEqual([0, 1, 2]);
    expect(clock.pending()).toBe(0);
  });

  it("skips a file that would pass the line budget and goes on to smaller ones", async () => {
    const clock = manualIdle();
    const sizes = [100, 300, 50, 700, 10];
    const h = harness({ count: 5, idle: clock.idle, lines: (i) => sizes[i], maxLines: 1000 });
    startBackgroundPrefetch(h.opts);
    for (let k = 0; k < 6; k++) {
      await clock.run();
      for (const i of h.started) h.finish(i);
      await tick();
    }
    // 100 + 300 + 50 = 450; the 700-line file would make it 1150, so it is
    // skipped, and the 10-line file after it fits.
    expect(h.started).toEqual([0, 1, 2, 4]);
  });

  it("does nothing when the browser asks to save data", async () => {
    const clock = manualIdle();
    const h = harness({ count: 3, idle: clock.idle, saveData: true });
    startBackgroundPrefetch(h.opts);
    await clock.run();
    await clock.run();
    expect(h.started).toEqual([]);
    expect(clock.pending()).toBe(0);
  });

  it("stops both lanes after a failed load", async () => {
    const clock = manualIdle();
    const h = harness({ count: 6, idle: clock.idle });
    startBackgroundPrefetch(h.opts);
    await clock.run();
    await clock.run();
    expect(h.started).toEqual([0, 1]);
    h.fail(0);
    await tick();
    await clock.run();
    h.finish(1);
    await tick();
    await clock.run();
    expect(h.started).toEqual([0, 1]);
    expect(clock.pending()).toBe(0);
  });

  it("starts nothing more once stopped", async () => {
    const clock = manualIdle();
    const h = harness({ count: 6, idle: clock.idle });
    const stop = startBackgroundPrefetch(h.opts);
    await clock.run();
    await clock.run();
    expect(h.started).toEqual([0, 1]);
    stop();
    h.finish(0);
    h.finish(1);
    await tick();
    await clock.run();
    expect(h.started).toEqual([0, 1]);
  });
});
