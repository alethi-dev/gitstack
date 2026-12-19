// Background prefetch: once the files on screen have loaded and the page is
// idle, fetch the rest of the review's files in document order, so a reader
// scrolling through finds each file already there instead of a placeholder.

// How far into a review the prefetch reaches. Nearly every review fits
// whole: these allow well over a hundred files of typical size. Past the
// file cap the prefetch stops, and a file too big for the lines left is
// skipped; the files read first are still warm, and the viewport lookahead
// keeps loading ahead of the reader. The caps keep a very large review from
// sending hundreds of requests and rendering tens of thousands of rows the
// reader may never scroll to. Lines are counted as the
// unified diff shows them (a modified line is a removed and an added line).
export const PREFETCH_MAX_FILES = 150;
export const PREFETCH_MAX_LINES = 4000;
// Requests kept going at once. The fetcher holds background work to the
// same number of its slots, so this only paces the queue.
const LANES = 2;

export type IdleScheduler = (cb: () => void) => void;

// whenIdle runs cb when the main thread has a moment, or after a second at
// the latest; browsers without requestIdleCallback wait a short beat.
export const whenIdle: IdleScheduler = (cb) => {
  const ric = (
    globalThis as {
      requestIdleCallback?: (cb: () => void, o?: { timeout: number }) => number;
    }
  ).requestIdleCallback;
  if (typeof ric === "function") ric(() => cb(), { timeout: 1000 });
  else setTimeout(cb, 50);
};

// saveDataRequested reports the browser's data saver ("Save-Data").
export function saveDataRequested(): boolean {
  const nav = (globalThis as { navigator?: { connection?: { saveData?: boolean } } }).navigator;
  return nav?.connection?.saveData === true;
}

export interface BackgroundPrefetchOptions {
  /** Number of files, in document order. */
  count: number;
  /** Diff lines file i holds (counted toward PREFETCH_MAX_LINES); 0 for a
   *  file that will not be fetched, such as a collapsed one. */
  lines(i: number): number;
  /** Starts file i's background fetch; null when there is nothing to fetch
   *  (already requested, or collapsed). Settles when the file is in;
   *  rejects when its request failed, which ends the prefetch (the
   *  remaining files load as they scroll into view). */
  load(i: number): Promise<unknown> | null;
  /** Resolves when the files the reader is waiting on have loaded. */
  ready(): Promise<void>;
  idle?: IdleScheduler;
  saveData?: boolean;
  maxFiles?: number;
  maxLines?: number;
}

// startBackgroundPrefetch runs the prefetch and returns its stop function.
export function startBackgroundPrefetch(o: BackgroundPrefetchOptions): () => void {
  let stopped = false;
  const stop = () => {
    stopped = true;
  };
  if (o.saveData) return stop;
  const idle = o.idle ?? whenIdle;
  const maxFiles = o.maxFiles ?? PREFETCH_MAX_FILES;
  const maxLines = o.maxLines ?? PREFETCH_MAX_LINES;
  let next = 0;
  let files = 0;
  let lines = 0;

  // take starts the next file that needs fetching, or answers null once
  // every file is done or the file cap is spent. A file too big for the
  // lines left is skipped without counting, and the walk goes on to the
  // files after it. The budget covers the review's files from the top,
  // whether the prefetch or the reader's scrolling fetched them, so it
  // marks how far into the review the prefetch reaches.
  const take = (): Promise<unknown> | null => {
    while (next < o.count) {
      if (files + 1 > maxFiles) {
        next = o.count;
        return null;
      }
      const i = next++;
      const n = o.lines(i);
      if (lines + n > maxLines) continue; // too big for the lines left; a later file may fit
      files++;
      lines += n;
      const p = o.load(i);
      if (p) return p;
    }
    return null;
  };
  const idleTurn = () => new Promise<void>((resolve) => idle(resolve));
  const lane = async () => {
    for (;;) {
      await idleTurn();
      if (stopped) return;
      const p = take();
      if (!p) return;
      try {
        await p;
      } catch {
        stopped = true;
        return;
      }
    }
  };

  void idleTurn()
    .then(() => o.ready())
    .then(() => {
      for (let k = 0; k < LANES && !stopped; k++) void lane();
    });
  return stop;
}
