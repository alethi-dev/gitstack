// Tests for the review-layout island's one-click maximize/restore of the
// rail (issue #132). Drag-resize itself relies on PointerEvent, which this
// project's jsdom test environment does not implement, so those paths stay
// untested here; the maximize/restore/persist logic below is reachable
// through plain click() and KeyboardEvent, which jsdom supports.

import { describe, it, expect, beforeEach } from "vitest";
import { mount } from "./index";

const STORAGE_KEY = "gs:rv-panels:v1";

function buildReviewGrid(): {
  mountEl: HTMLElement;
  grid: HTMLElement;
  railEl: HTMLDetailsElement;
} {
  document.body.innerHTML = "";
  const grid = document.createElement("main");
  grid.className = "c__rv";

  const railEl = document.createElement("details");
  railEl.className = "c__rv-rail";
  railEl.open = true;

  const maximizeBtn = document.createElement("button");
  maximizeBtn.type = "button";
  maximizeBtn.className = "c__rv-rail-maximize";
  maximizeBtn.setAttribute("data-action", "rail-maximize");
  maximizeBtn.setAttribute("aria-pressed", "false");
  const iconExpand = document.createElement("span");
  iconExpand.setAttribute("data-icon", "expand");
  const iconCollapse = document.createElement("span");
  iconCollapse.setAttribute("data-icon", "collapse");
  iconCollapse.hidden = true;
  maximizeBtn.append(iconExpand, iconCollapse);
  railEl.append(maximizeBtn);

  const railResizer = document.createElement("div");
  railResizer.className = "c__rv-resizer c__rv-resizer-rail";
  railResizer.dataset.edge = "rail";

  const mountEl = document.createElement("div");

  grid.append(railEl, railResizer, mountEl);
  document.body.append(grid);
  return { mountEl, grid, railEl };
}

describe("review-layout: rail maximize", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it("jumps the rail to the wide preset on click and marks the button pressed", () => {
    const { mountEl, grid } = buildReviewGrid();
    const dispose = mount(mountEl);
    const btn = grid.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    expect(btn.getAttribute("aria-pressed")).toBe("false");

    btn.click();

    expect(btn.getAttribute("aria-pressed")).toBe("true");
    expect(grid.style.getPropertyValue("--rv-rail-w")).toBe("560px");
    expect(btn.querySelector('[data-icon="expand"]')).toHaveProperty("hidden", true);
    expect(btn.querySelector('[data-icon="collapse"]')).toHaveProperty("hidden", false);

    dispose();
  });

  it("restores the exact width the rail had before maximize was pressed", () => {
    // Seed a previously dragged width (e.g. from an earlier session), as if
    // the resizer had left the rail at 260px before this mount.
    localStorage.setItem(STORAGE_KEY, JSON.stringify({ rail: 260 }));
    const { mountEl, grid } = buildReviewGrid();
    const dispose = mount(mountEl);
    const btn = grid.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    expect(grid.style.getPropertyValue("--rv-rail-w")).toBe("260px");

    btn.click(); // maximize
    expect(grid.style.getPropertyValue("--rv-rail-w")).toBe("560px");

    btn.click(); // restore
    expect(grid.style.getPropertyValue("--rv-rail-w")).toBe("260px");
    expect(btn.getAttribute("aria-pressed")).toBe("false");

    dispose();
  });

  it("persists the maximize choice and restore width to localStorage", () => {
    const { mountEl } = buildReviewGrid();
    const dispose = mount(mountEl);
    const btn = document.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    btn.click();

    const saved = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? "{}");
    expect(saved.railMaximized).toBe(true);
    expect(saved.rail).toBe(560);
    expect(saved.railRestoreWidth).toBe(284); // RAIL_DEFAULT, the width before any drag

    dispose();
  });

  it("restores a maximized rail on a later mount from persisted state", () => {
    localStorage.setItem(
      STORAGE_KEY,
      JSON.stringify({ rail: 560, railMaximized: true, railRestoreWidth: 200 }),
    );
    const { mountEl, grid } = buildReviewGrid();
    const dispose = mount(mountEl);
    const btn = grid.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    expect(grid.style.getPropertyValue("--rv-rail-w")).toBe("560px");
    expect(btn.getAttribute("aria-pressed")).toBe("true");
    expect(btn.querySelector('[data-icon="collapse"]')).toHaveProperty("hidden", false);

    dispose();
  });

  it("opens a collapsed rail when maximized", () => {
    const { mountEl, grid, railEl } = buildReviewGrid();
    railEl.open = false;
    const dispose = mount(mountEl);
    const btn = grid.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    btn.click();

    expect(railEl.open).toBe(true);
    dispose();
  });

  it("prevents the default <summary> toggle when the button is clicked", () => {
    const { mountEl, grid } = buildReviewGrid();
    const dispose = mount(mountEl);
    const btn = grid.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    const ev = new MouseEvent("click", { bubbles: true, cancelable: true });
    btn.dispatchEvent(ev);

    expect(ev.defaultPrevented).toBe(true);
    dispose();
  });

  it("toggles via the M keyboard shortcut", () => {
    const { mountEl, grid } = buildReviewGrid();
    const dispose = mount(mountEl);
    const btn = grid.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "m", bubbles: true }));
    expect(btn.getAttribute("aria-pressed")).toBe("true");

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "M", bubbles: true }));
    expect(btn.getAttribute("aria-pressed")).toBe("false");

    dispose();
  });

  it("ignores the M shortcut while typing in a field", () => {
    const { mountEl, grid } = buildReviewGrid();
    const input = document.createElement("input");
    document.body.append(input);
    const dispose = mount(mountEl);
    const btn = grid.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    input.dispatchEvent(new KeyboardEvent("keydown", { key: "m", bubbles: true }));

    expect(btn.getAttribute("aria-pressed")).toBe("false");
    dispose();
  });

  it("ignores Cmd/Ctrl/Alt+M so it does not fight browser/OS shortcuts", () => {
    const { mountEl, grid } = buildReviewGrid();
    const dispose = mount(mountEl);
    const btn = grid.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "m", metaKey: true, bubbles: true }));

    expect(btn.getAttribute("aria-pressed")).toBe("false");
    dispose();
  });

  it("stops reacting to the shortcut after dispose", () => {
    const { mountEl, grid } = buildReviewGrid();
    const dispose = mount(mountEl);
    const btn = grid.querySelector<HTMLButtonElement>(".c__rv-rail-maximize")!;

    dispose();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "m", bubbles: true }));

    expect(btn.getAttribute("aria-pressed")).toBe("false");
  });

  it("no-ops when the maximize button is absent (e.g. HideDetails pages)", () => {
    const { mountEl, grid } = buildReviewGrid();
    grid.querySelector(".c__rv-rail-maximize")?.remove();
    expect(() => mount(mountEl)()).not.toThrow();
  });
});
