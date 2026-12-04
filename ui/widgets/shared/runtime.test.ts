import { describe, expect, it } from "vitest";
import { resource, inspectStore } from "./store";

// runtime.ts holds the process-wide singletons every widget shares: one
// resource store and one SSE bus. Module semantics make re-import return
// the SAME instance, so a mutation ActionPanel saves notifies DiffViewer
// and ReviewSignals.
describe("shared runtime singletons", () => {
  it("shares saved state across consumers of the singleton", async () => {
    const { store } = await import("./runtime");
    const r = resource<{ hello: string }>({
      url: "/api/v1/repos/ns/name/reviews/R1?patchset=1",
      repo: "ns/name",
      topics: [],
    });
    await store.mutate(r, { send: async () => ({ body: { hello: "world" }, etag: '"etag-1"' }) });
    const entry = inspectStore((await import("./runtime")).store).peek<{ hello: string }>(r.url);
    expect(entry?.body.hello).toBe("world");
    expect(entry?.etag).toBe('"etag-1"');
  });
});
