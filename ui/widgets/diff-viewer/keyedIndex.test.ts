import { describe, expect, it } from "vitest";
import { createEffect, createRoot, createSignal } from "solid-js";
import { createKeyedIndex, sameItems } from "./keyedIndex";

// watch records every value a reader of `key` observes, one entry per run.
function watch(read: (key: string) => unknown, key: string): unknown[] {
  const seen: unknown[] = [];
  createEffect(() => seen.push(read(key)));
  return seen;
}

describe("createKeyedIndex", () => {
  it("notifies only the readers of keys whose value changed", async () => {
    await createRoot(async (dispose) => {
      const [map, setMap] = createSignal(new Map([["a", 1]]));
      const at = createKeyedIndex(map);
      const a = watch(at, "a");
      const b = watch(at, "b");
      const c = watch(at, "c");
      await Promise.resolve();
      expect([a, b, c]).toEqual([[1], [undefined], [undefined]]);

      setMap(
        new Map([
          ["a", 1],
          ["b", 2],
        ]),
      );
      expect(a).toEqual([1]); // same value: no re-run
      expect(b).toEqual([undefined, 2]);
      expect(c).toEqual([undefined]); // absent before and after

      setMap(new Map([["b", 2]]));
      expect(a).toEqual([1, undefined]); // removed
      expect(b).toEqual([undefined, 2]);
      dispose();
    });
  });

  it("uses the equality check to ignore equal-but-new values", async () => {
    await createRoot(async (dispose) => {
      const x = { id: 1 };
      const [map, setMap] = createSignal(new Map([["k", [x]]]));
      const at = createKeyedIndex(map, sameItems);
      const k = watch(at, "k");
      await Promise.resolve();
      setMap(new Map([["k", [x]]])); // a fresh array holding the same item
      expect(k).toHaveLength(1);
      setMap(new Map([["k", [x, { id: 2 }]]]));
      expect(k).toHaveLength(2);
      dispose();
    });
  });

  it("seeds a key first read after the source changed with its current value", () => {
    createRoot((dispose) => {
      const [map, setMap] = createSignal(new Map<string, number>());
      const at = createKeyedIndex(map);
      setMap(new Map([["late", 7]]));
      expect(at("late")).toBe(7);
      dispose();
    });
  });
});

describe("sameItems", () => {
  it("compares element identity and order", () => {
    const x = {};
    const y = {};
    expect(sameItems([x, y], [x, y])).toBe(true);
    expect(sameItems([x, y], [y, x])).toBe(false);
    expect(sameItems([x], [x, y])).toBe(false);
    expect(sameItems(undefined, undefined)).toBe(true);
    expect(sameItems([x], undefined)).toBe(false);
  });
});
