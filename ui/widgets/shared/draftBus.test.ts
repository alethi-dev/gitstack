import { describe, expect, it, vi } from "vitest";
import { emitDraftChanged, subscribeDraftChanged } from "./draftBus";

describe("draftBus", () => {
  it("emits to all subscribers and supports unsubscribe", () => {
    const a = vi.fn();
    const b = vi.fn();
    const unsubA = subscribeDraftChanged("acme/foo", "R5", a);
    subscribeDraftChanged("acme/foo", "R5", b);

    emitDraftChanged("acme/foo", "R5");
    expect(a).toHaveBeenCalledOnce();
    expect(b).toHaveBeenCalledOnce();

    unsubA();
    emitDraftChanged("acme/foo", "R5");
    expect(a).toHaveBeenCalledOnce();
    expect(b).toHaveBeenCalledTimes(2);
  });

  it("scopes events by (repo, reviewId) — other reviews not notified", () => {
    const a = vi.fn();
    subscribeDraftChanged("acme/foo", "R5", a);
    emitDraftChanged("acme/foo", "R6");
    emitDraftChanged("other/bar", "R5");
    expect(a).not.toHaveBeenCalled();
  });
});
