import { describe, it, expect, beforeEach } from "vitest";
// Import a fresh copy of registry state for each test by using a local map.
// Because the registry module is cached by vite/vitest, we test its exported
// functions directly and rely on isolated test data.

import { registerTour, getTour } from "./registry";

describe("registry", () => {
  it("registers and retrieves a tour by id", () => {
    registerTour({ id: "test-tour", steps: [{ target: "#foo", body: "hello" }] });
    const t = getTour("test-tour");
    expect(t).toBeDefined();
    expect(t?.id).toBe("test-tour");
    expect(t?.steps).toHaveLength(1);
  });

  it("returns undefined for an unknown id", () => {
    expect(getTour("does-not-exist-xyzzy")).toBeUndefined();
  });

  it("overwrites a tour if re-registered with the same id", () => {
    registerTour({ id: "dup", steps: [{ target: "#a", body: "v1" }] });
    registerTour({
      id: "dup",
      steps: [
        { target: "#b", body: "v2" },
        { target: "#c", body: "v3" },
      ],
    });
    const t = getTour("dup");
    expect(t?.steps).toHaveLength(2);
    expect(t?.steps[0].target).toBe("#b");
  });
});
