// Batch-submit every pending draft for a review. Submits run concurrently
// (Promise.allSettled) so partial failure is first-class: succeeded drafts are
// returned for the caller to clear, failed ones are preserved with their
// error. N parallel POSTs against the same user ref race on the server; all
// but one return 409 ref_contention, so each submit is retried with
// exponential backoff on that specific code only.

import type { Draft } from "./api-types";

export interface PublishFailure {
  draft: Draft;
  err: unknown; // ApiError-shaped ({code,message,status}) or a raw Error
}

export interface PublishAllResult {
  succeeded: Draft[];
  failed: PublishFailure[];
}

const RETRY_DELAYS = [50, 150, 450];

function isRefContention(e: unknown): boolean {
  return typeof e === "object" && e !== null && (e as { code?: unknown }).code === "ref_contention";
}

async function withRefContentionRetry(fn: () => Promise<void>): Promise<void> {
  for (let i = 0; i <= RETRY_DELAYS.length; i++) {
    try {
      await fn();
      return;
    } catch (e) {
      if (isRefContention(e) && i < RETRY_DELAYS.length) {
        await new Promise((r) => setTimeout(r, RETRY_DELAYS[i]));
        continue;
      }
      throw e;
    }
  }
}

export async function publishAll(
  drafts: Draft[],
  submit: (d: Draft) => Promise<void>,
): Promise<PublishAllResult> {
  const settled = await Promise.allSettled(
    drafts.map((d) => withRefContentionRetry(() => submit(d))),
  );
  const succeeded: Draft[] = [];
  const failed: PublishFailure[] = [];
  settled.forEach((s, i) => {
    if (s.status === "fulfilled") succeeded.push(drafts[i]);
    else failed.push({ draft: drafts[i], err: s.reason });
  });
  return { succeeded, failed };
}
