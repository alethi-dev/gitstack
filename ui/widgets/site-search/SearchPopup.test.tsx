import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render } from "@solidjs/testing-library";
import { keySegs, navigate, SearchPopup } from "./SearchPopup";
import { resetIndex, type SearchRecord } from "./search";

const rec = (over: Partial<SearchRecord>): SearchRecord => ({
  id: over.path + "::" + (over.hash || "intro"),
  path: "docs/a",
  hash: "",
  pageTitle: "A",
  sectionTitle: "",
  body: "",
  source: "docs",
  ...over,
});

// Seven docs sections about landing (two past the All cap), a post and a
// changelog entry.
const records: SearchRecord[] = [
  ...Array.from({ length: 7 }, (_, i) =>
    rec({
      path: "docs/landing",
      hash: `land-${i}`,
      pageTitle: "Landing",
      sectionTitle: `Land step ${i}`,
      body: "Reviews land bottom-up.",
    }),
  ),
  rec({
    path: "blog/intro",
    pageTitle: "Introducing GitStack",
    body: "Small reviews that land bottom-up.",
    source: "blog",
    date: "2026-07-29",
  }),
  rec({
    path: "changelog",
    hash: "landed-leftovers",
    pageTitle: "A landed branch no longer blocks commits",
    body: "After a stack landed.",
    source: "changelog",
    date: "2026-10-03",
    gsVersion: "0.7.2",
  }),
];

const popup = () => document.querySelector<HTMLElement>("[data-site-search-popup]");
const input = () => document.querySelector<HTMLInputElement>(".ss-input")!;
const groups = () =>
  [...document.querySelectorAll("[data-search-group]")].map((g) => g.textContent?.trim());
const selectedRow = () =>
  document.querySelector<HTMLElement>('[role="option"][aria-selected="true"]');
const pressed = () => document.querySelector('.ss-chip[aria-pressed="true"]')?.textContent;
const key = (k: string, init: KeyboardEventInit = {}) =>
  fireEvent.keyDown(input(), { key: k, bubbles: true, ...init });

function setup() {
  const button = document.createElement("button");
  button.setAttribute("data-site-search-open", "");
  document.body.appendChild(button);
  render(() => <SearchPopup indexURL="/docs/search-index.json" />);
  button.focus();
  button.click();
  return button;
}

async function type(q: string) {
  fireEvent.input(input(), { target: { value: q } });
  await vi.waitFor(() =>
    expect(document.querySelector("[data-search-item], [data-search-empty]")).not.toBeNull(),
  );
}

describe("SearchPopup", () => {
  beforeEach(() => {
    // jsdom has no layout, so no scrollIntoView.
    Element.prototype.scrollIntoView = vi.fn();
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify(records), { status: 200 })),
    );
  });
  afterEach(() => {
    cleanup();
    resetIndex();
    vi.unstubAllGlobals();
    document.body.innerHTML = "";
  });

  it("opens from a trigger and hands focus back to it on Escape", () => {
    const button = setup();
    expect(popup()).not.toBeNull();
    expect(button.getAttribute("aria-expanded")).toBe("true");
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    expect(popup()).toBeNull();
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(button);
  });

  it("closes on a press outside it, and from its esc button", () => {
    const button = setup();
    document.body.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    expect(popup()).toBeNull();
    button.click();
    expect(popup()).not.toBeNull();
    // A touch screen has no Escape key: the esc cap is a button.
    fireEvent.click(document.querySelector('button[aria-label="Close search"]')!);
    expect(popup()).toBeNull();
    expect(document.activeElement).toBe(button);
  });

  it("opens on / unless the visitor is typing in a field; Cmd/Ctrl+K reselects the query", async () => {
    const field = document.createElement("input");
    document.body.appendChild(field);
    render(() => <SearchPopup indexURL="/docs/search-index.json" />);
    fireEvent.keyDown(field, { key: "/" });
    expect(popup()).toBeNull();
    fireEvent.keyDown(document.body, { key: "/" });
    expect(popup()).not.toBeNull();

    await type("land");
    input().setSelectionRange(4, 4);
    fireEvent.keyDown(window, { key: "k", metaKey: true });
    await new Promise((r) => requestAnimationFrame(r));
    expect(popup()).not.toBeNull();
    expect([input().selectionStart, input().selectionEnd]).toEqual([0, 4]);
  });

  it("shows a hint for an empty box and a plain line when nothing matches", async () => {
    setup();
    expect(document.querySelector("[data-search-hint]")).not.toBeNull();
    await type("zzzzqqq");
    expect(document.querySelector("[data-search-empty]")?.textContent).toBe(
      'No results for "zzzzqqq".',
    );
  });

  it("groups hits docs, blog, changelog, capped with a more row", async () => {
    setup();
    await type("land");
    expect(groups()).toEqual(["Docs", "Blog", "Changelog"]);
    expect(document.querySelectorAll('[data-search-item="docs"]')).toHaveLength(5);
    expect(document.querySelector("[data-search-more]")?.textContent).toBe("2 more in docs");
    // The first row is highlighted, its page dimmed and the match marked.
    const first = selectedRow()!;
    expect(first.getAttribute("href")).toBe("/docs/landing#land-0");
    expect(first.querySelector(".ss-page")?.textContent).toBe("Landing › ");
    expect(first.querySelector(".ss-title .ss-mark")?.textContent).toBe("Land");
    // Posts show their date, changelog entries their release.
    const meta = [...document.querySelectorAll(".ss-meta")].map((m) => m.textContent);
    expect(meta).toContain("gs 0.7.2");
    expect(meta.some((m) => /^Jul 29/.test(m ?? ""))).toBe(true);
  });

  it("filters by chip; Shift+Tab cycles the chips and the more row switches to its kind", async () => {
    setup();
    await type("land");
    fireEvent.click(document.querySelector('[data-search-kind="blog"]')!);
    expect(pressed()).toBe("Blog");
    expect(groups()).toEqual(["Blog"]);
    expect(document.querySelector("[data-search-more]")).toBeNull();

    key("Tab", { shiftKey: true });
    expect(pressed()).toBe("Changelog");
    expect(groups()).toEqual(["Changelog"]);
    key("Tab", { shiftKey: true });
    expect(pressed()).toBe("All");

    // Enter on "2 more in docs" opens the Docs chip with every docs hit.
    for (let i = 0; i < 5; i++) key("ArrowDown");
    expect(selectedRow()?.hasAttribute("data-search-more")).toBe(true);
    key("Enter");
    expect(pressed()).toBe("Docs");
    expect(groups()).toEqual(["Docs"]);
    // A chip shows every hit of its kind, with no more row.
    expect(document.querySelectorAll('[data-search-item="docs"]')).toHaveLength(7);
    expect(document.querySelector("[data-search-more]")).toBeNull();
  });

  it("walks the rows with Tab and the arrows, wrapping, with focus kept in the input", async () => {
    setup();
    await type("land");
    input().focus();
    const ids = () => selectedRow()?.id;
    expect(ids()).toBe("site-search-opt-0");
    key("Tab");
    expect(ids()).toBe("site-search-opt-1");
    expect(input().getAttribute("aria-activedescendant")).toBe("site-search-opt-1");
    key("ArrowUp");
    key("ArrowUp");
    // 5 docs + more row + 1 blog + 1 changelog = 8 rows; up from the first wraps to the last.
    expect(ids()).toBe("site-search-opt-7");
    expect(selectedRow()?.getAttribute("href")).toBe("/changelog#landed-leftovers");
    key("Tab");
    expect(ids()).toBe("site-search-opt-0");
    expect(document.activeElement).toBe(input());
  });

  it("opens the highlighted row in a new tab on Cmd/Ctrl+Enter", async () => {
    const open = vi.fn();
    vi.stubGlobal("open", open);
    setup();
    await type("land");
    key("Enter", { ctrlKey: true });
    expect(open).toHaveBeenCalledWith("/docs/landing#land-0", "_blank", "noopener");
    expect(popup()).not.toBeNull();
  });

  it("leaves keys alone while an IME composes text", async () => {
    setup();
    await type("land");
    key("ArrowDown", { isComposing: true });
    key("Tab", { keyCode: 229 });
    expect(selectedRow()?.id).toBe("site-search-opt-0");
    key("Tab", { shiftKey: true, isComposing: true });
    expect(pressed()).toBe("All");
    const open = vi.fn();
    vi.stubGlobal("open", open);
    key("Enter", { ctrlKey: true, isComposing: true });
    expect(open).not.toHaveBeenCalled();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", isComposing: true }));
    expect(popup()).not.toBeNull();
  });

  it("keeps notes out of the listbox and labels each group", async () => {
    setup();
    expect(document.querySelector("[data-search-hint]")).not.toBeNull();
    expect(document.querySelector('[role="listbox"] [data-search-hint]')).toBeNull();
    await type("land");
    const group = document.querySelector<HTMLElement>('[role="listbox"] > [role="group"]')!;
    const label = document.getElementById(group.getAttribute("aria-labelledby")!);
    expect(label?.textContent).toBe("Docs");
    expect(group.querySelectorAll('[role="option"]')).toHaveLength(6);
  });
});

describe("key hints", () => {
  afterEach(() => {
    cleanup();
    document.body.innerHTML = "";
  });

  it("draws the glyphs no IBM Plex face carries instead of leaving them to a fallback font", () => {
    setup();
    const row = document.querySelector("[data-search-keyhints]")!;
    expect(row.textContent).not.toMatch(/[⌘↵⇧]/);
    expect(row.querySelectorAll(".ss-key-cap svg").length).toBeGreaterThanOrEqual(3);
    expect(keySegs("⇧tab")).toEqual(["⇧", "tab"]);
    expect(keySegs("Ctrl↵")).toEqual(["Ctrl", "↵"]);
    expect(keySegs("↑↓")).toEqual(["↑↓"]);
  });
});

describe("navigate", () => {
  afterEach(() => {
    document.body.innerHTML = "";
  });

  it("shows every changelog entry again when a filter hides the target", () => {
    // jsdom has no layout: count an element as shown while it is connected.
    const rects = vi.spyOn(Element.prototype, "getClientRects").mockImplementation(function (
      this: Element,
    ) {
      return (this.isConnected ? [{}] : []) as unknown as DOMRectList;
    });
    const scrolled = vi.fn();
    Element.prototype.scrollIntoView = scrolled;
    const all = document.createElement("button");
    all.setAttribute("data-changelog-filter", "all");
    all.addEventListener("click", () => {
      const entry = document.createElement("article");
      entry.id = "stack-bases";
      document.body.appendChild(entry);
    });
    document.body.appendChild(all);

    navigate(window.location.pathname + "#stack-bases");
    expect(scrolled).toHaveBeenCalledTimes(1);
    expect(scrolled.mock.instances[0]).toBe(document.getElementById("stack-bases"));
    expect(window.location.hash).toBe("#stack-bases");
    rects.mockRestore();
  });
});
