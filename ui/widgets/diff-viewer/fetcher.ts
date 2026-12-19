import type { Store } from "../shared/store";
import type { FileDiff } from "./types";

// "visible": a file on or near the screen, which the reader is waiting for.
// "background": a file fetched ahead of the reader while the page is idle.
export type FetchPriority = "visible" | "background";

export interface DiffFetcherOptions {
  store: Store;
  /** Build the per-file diff URL (also the cache key for in-flight dedup). */
  urlFor(file: string): string;
  /** Max concurrent in-flight requests. Spec §DiffViewer: 6. */
  limit?: number;
  /** Max of those slots background requests may hold at once, so a file
   *  the reader scrolls to always finds a free slot. */
  backgroundLimit?: number;
  /** The patchset tip the widget loaded; a file response reporting a
   *  different tip_sha means the patchset advanced under us. */
  expectedTip?: string;
  onTipMismatch?(observedTip: string): void;
}

export interface DiffFetcher {
  /** The file's diff. A file already requested shares that request; asking
   *  at "visible" for one still queued at "background" moves it ahead. */
  fetch(file: string, priority?: FetchPriority): Promise<FileDiff>;
  /** Resolves once no visible-priority request is running or queued. */
  idle(): Promise<void>;
  /** In-flight count (testing/diagnostics). */
  inFlight(): number;
}

interface Job {
  file: string;
  priority: FetchPriority;
  /** Holds a background slot: it started at background priority. */
  background: boolean;
  promise: Promise<FileDiff>;
  start(): void;
}

// createDiffFetcher caps concurrency with a small two-lane semaphore and
// leans on the shared store for in-flight dedup + conditional GETs. The cap
// bounds parallelism so a large review doesn't fire hundreds of git-diff
// requests at once; the store guarantees two viewport observers racing the
// same file share one fetch. A free slot goes to the oldest waiting visible
// request first, and background requests only ever take up to
// backgroundLimit slots, so prefetching never delays a file the reader is
// waiting for.
export function createDiffFetcher(opts: DiffFetcherOptions): DiffFetcher {
  const limit = opts.limit ?? 6;
  const backgroundLimit = Math.min(opts.backgroundLimit ?? 2, limit);
  let active = 0;
  let activeBackground = 0;
  const queued: Record<FetchPriority, Job[]> = { visible: [], background: [] };
  // Every job from request to answer, by file.
  const jobs = new Map<string, Job>();
  let idleWaiters: Array<() => void> = [];

  const foregroundBusy = () => {
    for (const j of jobs.values()) if (j.priority === "visible") return true;
    return false;
  };
  const settleIdle = () => {
    if (foregroundBusy() || idleWaiters.length === 0) return;
    const waiters = idleWaiters;
    idleWaiters = [];
    for (const w of waiters) w();
  };

  const pump = () => {
    while (active < limit) {
      let job = queued.visible.shift();
      if (!job) {
        if (activeBackground >= backgroundLimit) return;
        job = queued.background.shift();
        if (!job) return;
        job.background = true;
        activeBackground++;
      }
      active++;
      job.start();
    }
  };

  const run = async (file: string): Promise<FileDiff> => {
    const body = await opts.store.get<FileDiff>(opts.urlFor(file));
    if (opts.expectedTip && body.tip_sha && body.tip_sha !== opts.expectedTip) {
      opts.onTipMismatch?.(body.tip_sha);
    }
    return body;
  };

  const enqueue = (file: string, priority: FetchPriority): Job => {
    let start!: () => void;
    const started = new Promise<void>((resolve) => (start = resolve));
    const job: Job = {
      file,
      priority,
      background: false,
      start,
      promise: started.then(() =>
        run(file).finally(() => {
          active--;
          if (job.background) activeBackground--;
          jobs.delete(file);
          pump();
          settleIdle();
        }),
      ),
    };
    jobs.set(file, job);
    queued[priority].push(job);
    pump();
    return job;
  };

  // promote moves a file the reader now waits for into the visible lane.
  // A background request already running keeps its slot.
  const promote = (job: Job) => {
    if (job.priority === "visible") return;
    job.priority = "visible";
    const i = queued.background.indexOf(job);
    if (i >= 0) {
      queued.background.splice(i, 1);
      queued.visible.push(job);
      pump();
    }
  };

  return {
    fetch(file: string, priority: FetchPriority = "visible"): Promise<FileDiff> {
      const job = jobs.get(file);
      if (job) {
        if (priority === "visible") promote(job);
        return job.promise;
      }
      return enqueue(file, priority).promise;
    },
    idle(): Promise<void> {
      return new Promise<void>((resolve) => {
        idleWaiters.push(resolve);
        settleIdle();
      });
    },
    inFlight: () => active,
  };
}
