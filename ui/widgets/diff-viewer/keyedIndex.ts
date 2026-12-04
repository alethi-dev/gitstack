// A per-key view of a reactive Map, for the diff's per-line lookups.
//
// Every rendered line asks "what threads sit on me?". Reading that straight
// off the placed-threads memo subscribes every line to the whole map, so any
// aggregate notification re-runs all of them (tens of thousands on a large
// review) even though at most a handful of lines changed. createKeyedIndex
// gives each key its own signal instead: when the source map changes, only
// keys whose value actually differs (by `equals`) notify their readers.

import { createComputed, createSignal, type Signal } from "solid-js";

export function createKeyedIndex<V>(
  source: () => ReadonlyMap<string, V>,
  equals: (a: V | undefined, b: V | undefined) => boolean = Object.is,
): (key: string) => V | undefined {
  const slots = new Map<string, Signal<V | undefined>>();
  let current: ReadonlyMap<string, V> = new Map();
  // Keys absent from both the old and new map hold undefined before and
  // after, so only the union of the two needs visiting: the cost follows the
  // number of keyed entries (lines with threads), not the lines rendered.
  createComputed(() => {
    const next = source();
    const prev = current;
    current = next;
    for (const k of prev.keys()) {
      if (!next.has(k)) slots.get(k)?.[1](undefined);
    }
    for (const [k, v] of next) slots.get(k)?.[1](() => v);
  });
  return (key) => {
    let slot = slots.get(key);
    if (!slot) {
      slot = createSignal<V | undefined>(current.get(key), { equals });
      slots.set(key, slot);
    }
    return slot[0]();
  };
}

// sameItems is the element-wise identity check for array values: a line's
// thread list is "unchanged" when it holds the same thread objects in the same
// order, which reuseThreads guarantees for threads a refresh did not touch.
export function sameItems<T>(a: readonly T[] | undefined, b: readonly T[] | undefined): boolean {
  if (a === b) return true;
  if (!a || !b || a.length !== b.length) return false;
  return a.every((x, i) => x === b[i]);
}
