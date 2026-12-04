import type { Tour } from "./types";

const _registry = new Map<string, Tour>();

export function registerTour(t: Tour): void {
  _registry.set(t.id, t);
}

export function getTour(id: string): Tour | undefined {
  return _registry.get(id);
}
