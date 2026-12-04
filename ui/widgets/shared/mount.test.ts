import { describe, expect, it, vi } from "vitest";

import type { WidgetDispose } from "./bootstrap";

// Each island's component is stubbed to a marker node so these tests pin only
// the mount contract: mount() owns its root and starts from an empty one.
// Solid's render() appends, so markup already in the root (a restored page
// snapshot, a remount over old output) would otherwise render twice.
const { stub } = vi.hoisted(() => ({
  stub: (name: string) => () => {
    const el = document.createElement("span");
    el.setAttribute("data-stub", name);
    return el;
  },
}));

vi.mock("../action-panel/ActionPanel", () => ({ ActionPanel: stub("action-panel") }));
vi.mock("../diff-viewer/view", () => ({ DiffViewer: stub("diff-viewer") }));
vi.mock("../live-patchsets/LivePatchsets", () => ({ LivePatchsets: stub("live-patchsets") }));
vi.mock("../review-signals/ReviewSignals", () => ({ ReviewSignals: stub("review-signals") }));

type Mount = (el: HTMLElement, props: never) => WidgetDispose;

const widgets: Array<[string, () => Promise<{ mount: Mount }>]> = [
  ["action-panel", () => import("../action-panel/index")],
  ["diff-viewer", () => import("../diff-viewer/index")],
  ["live-patchsets", () => import("../live-patchsets/index")],
  ["review-signals", () => import("../review-signals/index")],
];

describe("widget mount", () => {
  it.each(widgets)("%s clears its root before rendering", async (name, load) => {
    const { mount } = await load();
    const root = document.createElement("div");
    // What a restored snapshot leaves behind: the previous island's output.
    root.innerHTML = `<div data-stale><span data-stub="${name}"></span></div>`;
    document.body.append(root);
    try {
      const dispose = mount(root, {} as never);
      expect(root.querySelector("[data-stale]")).toBeNull();
      expect(root.querySelectorAll(`[data-stub="${name}"]`)).toHaveLength(1);
      dispose();
      expect(root.childNodes).toHaveLength(0);
    } finally {
      root.remove();
    }
  });
});
