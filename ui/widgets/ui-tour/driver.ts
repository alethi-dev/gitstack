import { createSignal } from "solid-js";

export function makeDriver(count: number, initialIndex = 0) {
  // Clamp the initial index to the valid range [0, count-1].
  const clamped = Math.max(0, Math.min(count - 1, initialIndex));
  const [index, setIndex] = createSignal(clamped);
  return {
    index,
    next: () => setIndex((i) => Math.min(count - 1, i + 1)),
    back: () => setIndex((i) => Math.max(0, i - 1)),
  };
}
