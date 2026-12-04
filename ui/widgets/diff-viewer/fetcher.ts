import type { Store } from "../shared/store";
import type { FileDiff } from "./types";

export interface DiffFetcherOptions {
  store: Store;
  /** Build the per-file diff URL (also the cache key for in-flight dedup). */
  urlFor(file: string): string;
  /** Max concurrent in-flight requests. Spec §DiffViewer: 6. */
  limit?: number;
  /** The patchset tip the widget loaded; a file response reporting a
   *  different tip_sha means the patchset advanced under us. */
  expectedTip?: string;
  onTipMismatch?(observedTip: string): void;
}

export interface DiffFetcher {
  fetch(file: string): Promise<FileDiff>;
  /** In-flight count (testing/diagnostics). */
  inFlight(): number;
}

// createDiffFetcher caps concurrency with a small semaphore and leans on the
// shared store for in-flight dedup + conditional GETs. The semaphore bounds
// parallelism so a large review doesn't fire hundreds of git-diff requests at
// once; the store guarantees two viewport observers racing the same file
// share one fetch.
export function createDiffFetcher(opts: DiffFetcherOptions): DiffFetcher {
  const limit = opts.limit ?? 6;
  let active = 0;
  const waiters: Array<() => void> = [];

  const acquire = () =>
    new Promise<void>((resolve) => {
      if (active < limit) {
        active++;
        resolve();
      } else {
        waiters.push(() => {
          active++;
          resolve();
        });
      }
    });

  const release = () => {
    active--;
    const next = waiters.shift();
    if (next) next();
  };

  return {
    async fetch(file: string): Promise<FileDiff> {
      await acquire();
      try {
        const body = await opts.store.get<FileDiff>(opts.urlFor(file));
        if (opts.expectedTip && body.tip_sha && body.tip_sha !== opts.expectedTip) {
          opts.onTipMismatch?.(body.tip_sha);
        }
        return body;
      } finally {
        release();
      }
    },
    inFlight: () => active,
  };
}
