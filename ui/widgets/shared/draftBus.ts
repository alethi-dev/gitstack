// Tiny pub/sub so the ActionPanel's publish-all indicator can re-count drafts
// owned by the DiffViewer without the two widgets importing each other.
// Scoped by (repo, reviewId); listeners receive no payload and re-scan
// localStorage themselves.

function topicKey(repo: string, reviewId: string): string {
  return `${repo}::${reviewId}`;
}

// keyedChannel is one pub/sub channel scoped by (repo, reviewId).
function keyedChannel<T>() {
  const subs = new Map<string, Set<(payload: T) => void>>();
  return {
    subscribe(repo: string, reviewId: string, fn: (payload: T) => void): () => void {
      const k = topicKey(repo, reviewId);
      let set = subs.get(k);
      if (set === undefined) {
        set = new Set();
        subs.set(k, set);
      }
      set.add(fn);
      return () => {
        const s = subs.get(k);
        if (s !== undefined) {
          s.delete(fn);
          if (s.size === 0) subs.delete(k);
        }
      };
    },
    emit(repo: string, reviewId: string, payload: T): void {
      const s = subs.get(topicKey(repo, reviewId));
      if (s === undefined) return;
      for (const fn of s) fn(payload);
    },
  };
}

const changed = keyedChannel<void>();

export function subscribeDraftChanged(
  repo: string,
  reviewId: string,
  listener: () => void,
): () => void {
  return changed.subscribe(repo, reviewId, listener);
}

export function emitDraftChanged(repo: string, reviewId: string): void {
  changed.emit(repo, reviewId, undefined);
}

// Separate channel for "these drafts were just published" so open editors can
// close themselves. Unlike draftChanged (a per-review "recount" nudge), this
// carries the exact set of published draft keys — an editor closes only when
// its own draft was among them, avoiding races with the debounced save path.
const published = keyedChannel<ReadonlySet<string>>();

export function subscribeDraftsPublished(
  repo: string,
  reviewId: string,
  listener: (keys: ReadonlySet<string>) => void,
): () => void {
  return published.subscribe(repo, reviewId, listener);
}

export function emitDraftsPublished(repo: string, reviewId: string, keys: string[]): void {
  published.emit(repo, reviewId, new Set(keys));
}
