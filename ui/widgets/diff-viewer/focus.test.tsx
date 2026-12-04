import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { fireEvent, render } from "@solidjs/testing-library";
import { DiffViewer } from "./view";
import { createStore, type Store } from "../shared/store";
import type { SSEBus } from "../shared/sse";
import type { Comment } from "../shared/api-types";
import type { FileDiff } from "./types";

const tick = () => new Promise((r) => setTimeout(r, 0));
const stubSSE: SSEBus = { subscribe: () => () => {}, connectionCount: () => 0 };

function storeReturning(byFile: Record<string, FileDiff>): Store {
  return createStore({
    fetcher: (url) => {
      const file = new URL(url, "http://x").searchParams.get("file") ?? "";
      return Promise.resolve(
        new Response(JSON.stringify(byFile[file] ?? null), {
          status: 200,
          headers: { ETag: '"e"', "content-type": "application/json" },
        }),
      );
    },
    sse: stubSSE,
  });
}

function fd(over: Partial<FileDiff>): FileDiff {
  return {
    path: "a.go",
    old_path: null,
    status: "modified",
    binary: false,
    too_large: false,
    hunks: [],
    tip_sha: "t",
    base_sha: "b",
    base_tree_sha: "bt",
    ...over,
  };
}

// A file with a context, a del, and two add lines — enough to tell unified /
// split / new / old apart.
function mixedDiff(): FileDiff {
  return fd({
    path: "a.go",
    hunks: [
      {
        old_start: 1,
        old_lines: 2,
        new_start: 1,
        new_lines: 3,
        lines: [
          { kind: "context", content: "package a", old_num: 1, new_num: 1 },
          { kind: "del", content: "old", old_num: 2, new_num: null },
          { kind: "add", content: "new", old_num: null, new_num: 2 },
          { kind: "add", content: "extra", old_num: null, new_num: 3 },
        ],
      },
    ],
  });
}

const baseProps = {
  reviewId: "R1",
  patchsetNum: 2,
  repo: "ns/name",
  tipSha: "t",
  store: {} as Store, // every test passes a real store= after the spread
  sse: stubSSE,
};

const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];

beforeEach(() => {
  localStorage.clear();
});
afterEach(() => {
  localStorage.clear();
});

describe("diff layout toggle", () => {
  it("switches the rendered layout and persists the choice", async () => {
    const { container, getByTestId } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={storeReturning({ "a.go": mixedDiff() })}
      />
    ));
    await tick();
    // Default unified: single-column rows, no split rows.
    expect(container.querySelectorAll(".diff-row")).toHaveLength(4);
    expect(container.querySelector(".diff-row-split")).toBeNull();

    fireEvent.click(getByTestId("diff-view-split"));
    expect(container.querySelector(".diff-row-split")).toBeTruthy();
    expect(localStorage.getItem("gs:diff-view:v1")).toBe("split");

    fireEvent.click(getByTestId("diff-view-old"));
    // old: context + del only, no add rows.
    expect(container.querySelector('.diff-row[data-kind="add"]')).toBeNull();
    expect(container.querySelector('.diff-row[data-kind="del"]')).toBeTruthy();
    expect(localStorage.getItem("gs:diff-view:v1")).toBe("old");
  });

  it("seeds the initial layout from localStorage", async () => {
    localStorage.setItem("gs:diff-view:v1", "split");
    const { container, getByTestId } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={storeReturning({ "a.go": mixedDiff() })}
      />
    ));
    await tick();
    expect(container.querySelector(".diff-row-split")).toBeTruthy();
    expect(getByTestId("diff-view-split").getAttribute("aria-pressed")).toBe("true");
  });
});

describe("SSR control slots", () => {
  it("keeps the layout toggle in the diff toolbar and portals the focus button into the navbar", async () => {
    const focusSlot = document.createElement("div");
    focusSlot.setAttribute("data-diff-tools-slot", "");
    document.body.append(focusSlot);
    try {
      const { container } = render(() => (
        <div class="c__rv">
          <DiffViewer
            {...baseProps}
            files={files}
            comments={[]}
            store={storeReturning({ "a.go": mixedDiff() })}
          />
        </div>
      ));
      await tick();
      // The layout toggle sits with the other diff controls; the focus toggle
      // lands in the navbar and is not left in the diff toolbar.
      const toggle = container.querySelector(
        '.diff-viewer-toolbar [data-testid="diff-view-toggle"]',
      );
      expect(toggle).toBeTruthy();
      expect(focusSlot.querySelector('[data-testid="diff-focus-toggle"]')).toBeTruthy();
      expect(
        container.querySelector('.diff-viewer-toolbar [data-testid="diff-focus-toggle"]'),
      ).toBeNull();
      // Both still drive their state.
      (focusSlot.querySelector('[data-testid="diff-focus-toggle"]') as HTMLButtonElement).click();
      expect(container.querySelector(".c__rv")!.classList.contains("is-focus")).toBe(true);
      (toggle!.querySelector('[data-testid="diff-view-split"]') as HTMLButtonElement).click();
      expect(container.querySelector(".diff-row-split")).toBeTruthy();
    } finally {
      focusSlot.remove();
    }
  });

  it("replaces a focus toggle a previous mount left in the slot", async () => {
    const focusSlot = document.createElement("div");
    focusSlot.setAttribute("data-diff-tools-slot", "");
    // A restored page snapshot keeps the old island's portal output.
    focusSlot.innerHTML = '<div><button data-testid="diff-focus-toggle"></button></div>';
    document.body.append(focusSlot);
    try {
      render(() => (
        <div class="c__rv">
          <DiffViewer
            {...baseProps}
            files={files}
            comments={[]}
            store={storeReturning({ "a.go": mixedDiff() })}
          />
        </div>
      ));
      await tick();
      expect(focusSlot.querySelectorAll('[data-testid="diff-focus-toggle"]')).toHaveLength(1);
    } finally {
      focusSlot.remove();
    }
  });
});

describe("focus mode toggle", () => {
  it("hides the Focus button when not inside a review grid", async () => {
    const { queryByTestId } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={storeReturning({ "a.go": fd({}) })}
      />
    ));
    await tick();
    expect(queryByTestId("diff-focus-toggle")).toBeNull();
  });

  it("toggles is-focus on the grid and persists it", async () => {
    const { getByTestId, container } = render(() => (
      <div class="c__rv">
        <DiffViewer
          {...baseProps}
          files={files}
          comments={[]}
          store={storeReturning({ "a.go": fd({}) })}
        />
      </div>
    ));
    await tick();
    const grid = container.querySelector(".c__rv")!;
    const btn = getByTestId("diff-focus-toggle");

    // A toggle button: the label stays "Focus" and aria-pressed carries
    // the state, with the icon flipping between enter and exit.
    expect(btn.getAttribute("aria-pressed")).toBe("false");
    expect(btn.textContent).toBe("Focus");
    expect(btn.querySelector("[data-focus-icon]")!.getAttribute("data-focus-icon")).toBe("enter");

    fireEvent.click(btn);
    expect(grid.classList.contains("is-focus")).toBe(true);
    expect(localStorage.getItem("gs:rv-focus:v1")).toBe("1");
    expect(btn.getAttribute("aria-pressed")).toBe("true");
    expect(btn.textContent).toBe("Focus");
    expect(btn.querySelector("[data-focus-icon]")!.getAttribute("data-focus-icon")).toBe("exit");

    fireEvent.click(btn);
    expect(grid.classList.contains("is-focus")).toBe(false);
    expect(localStorage.getItem("gs:rv-focus:v1")).toBe("0");
    expect(btn.getAttribute("aria-pressed")).toBe("false");
  });

  it("styles the focus toggle as a top bar control", async () => {
    const { getByTestId } = render(() => (
      <div class="c__rv">
        <DiffViewer
          {...baseProps}
          files={files}
          comments={[]}
          store={storeReturning({ "a.go": fd({}) })}
        />
      </div>
    ));
    await tick();
    const btn = getByTestId("diff-focus-toggle");
    for (const cls of [
      "h-8",
      "rounded-lg",
      "border-console-line-strong",
      "bg-console-bg-2",
      "font-sans",
      "text-[13px]",
      "aria-pressed:bg-console-blue-bg",
    ]) {
      expect(btn.classList.contains(cls)).toBe(true);
    }
    // The label hides below xl but stays the accessible name.
    expect(btn.querySelector("span")!.className).toBe("max-xl:sr-only");
  });

  it("arms the drawer transition only once focus has applied, and drops it on exit", async () => {
    // is-drawer-ready gates the drawer's slide (review-layout.css). It must
    // arrive with is-focus, not before it, so entering focus snaps the rail
    // off-canvas instead of sliding it away, and it must leave with
    // is-focus so exiting snaps too.
    const { getByTestId, container } = render(() => (
      <div class="c__rv">
        <DiffViewer
          {...baseProps}
          files={files}
          comments={[]}
          store={storeReturning({ "a.go": fd({}) })}
        />
      </div>
    ));
    await tick();
    const grid = container.querySelector(".c__rv")!;
    expect(grid.classList.contains("is-drawer-ready")).toBe(false);
    fireEvent.click(getByTestId("diff-focus-toggle"));
    expect(grid.classList.contains("is-focus")).toBe(true);
    expect(grid.classList.contains("is-drawer-ready")).toBe(true);
    fireEvent.click(getByTestId("rv-drawer-toggle"));
    fireEvent.click(getByTestId("diff-focus-toggle"));
    expect(grid.className).toBe("c__rv");
  });

  it("animates entering and leaving through the shift state", async () => {
    // A wide screen without a reduced-motion preference animates.
    const saved = window.matchMedia;
    window.matchMedia = ((q: string) => ({
      matches: q.includes("min-width"),
      media: q,
    })) as unknown as typeof window.matchMedia;
    try {
      const { getByTestId, container } = render(() => (
        <div class="c__rv">
          <DiffViewer
            {...baseProps}
            files={files}
            comments={[]}
            store={storeReturning({ "a.go": fd({}) })}
          />
        </div>
      ));
      await tick();
      const grid = container.querySelector<HTMLElement>(".c__rv")!;
      const wait = () => new Promise((r) => setTimeout(r, 260));

      // Enter: the transitions arm, the look-alike shift state applies,
      // and settled focus mode swaps in once the motion is done.
      fireEvent.click(getByTestId("diff-focus-toggle"));
      expect(grid.className).toBe("c__rv is-focus-anim is-focus-shift");
      expect(grid.style.getPropertyValue("--rv-shift-w")).toBe("0px");
      await wait();
      expect(grid.className).toBe("c__rv is-focus is-drawer-ready");
      expect(grid.style.getPropertyValue("--rv-shift-w")).toBe("");

      // Leave: the shift state swaps back in, then animates to normal.
      fireEvent.click(getByTestId("diff-focus-toggle"));
      expect(grid.className).toBe("c__rv is-focus-anim");
      await wait();
      expect(grid.className).toBe("c__rv");

      // Toggling mid-flight reverses from where the motion is.
      fireEvent.click(getByTestId("diff-focus-toggle"));
      fireEvent.click(getByTestId("diff-focus-toggle"));
      expect(grid.className).toBe("c__rv is-focus-anim");
      await wait();
      expect(grid.className).toBe("c__rv");

      // Leaving with the drawer open closes the drawer first.
      fireEvent.click(getByTestId("diff-focus-toggle"));
      await wait();
      fireEvent.click(getByTestId("rv-drawer-toggle"));
      fireEvent.click(getByTestId("diff-focus-toggle"));
      expect(grid.className).toBe("c__rv is-focus is-drawer-ready");
      await wait();
      expect(grid.className).toBe("c__rv is-focus-anim");
      await wait();
      expect(grid.className).toBe("c__rv");
    } finally {
      window.matchMedia = saved;
    }
  });

  it("restores persisted focus on mount", async () => {
    localStorage.setItem("gs:rv-focus:v1", "1");
    const { getByTestId, container } = render(() => (
      <div class="c__rv">
        <DiffViewer
          {...baseProps}
          files={files}
          comments={[]}
          store={storeReturning({ "a.go": fd({}) })}
        />
      </div>
    ));
    await tick();
    expect(container.querySelector(".c__rv")!.classList.contains("is-focus")).toBe(true);
    expect(getByTestId("diff-focus-toggle").getAttribute("aria-pressed")).toBe("true");
  });

  it("responds to the f and Escape keys", async () => {
    const { container } = render(() => (
      <div class="c__rv">
        <DiffViewer
          {...baseProps}
          files={files}
          comments={[]}
          store={storeReturning({ "a.go": fd({}) })}
        />
      </div>
    ));
    await tick();
    const grid = container.querySelector(".c__rv")!;
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "f" }));
    expect(grid.classList.contains("is-focus")).toBe(true);
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    expect(grid.classList.contains("is-focus")).toBe(false);
  });

  it("opens the rail overlay drawer in focus mode", async () => {
    const { getByTestId, container } = render(() => (
      <div class="c__rv">
        <div class="c__rv-rail">
          <a href="#comment-x">nav</a>
        </div>
        <DiffViewer
          {...baseProps}
          files={files}
          comments={[]}
          store={storeReturning({ "a.go": fd({}) })}
        />
      </div>
    ));
    await tick();
    const grid = container.querySelector(".c__rv")!;
    fireEvent.click(getByTestId("diff-focus-toggle"));
    // The drawer toggle appears only in focus mode.
    fireEvent.click(getByTestId("rv-drawer-toggle"));
    expect(grid.classList.contains("is-drawer-open")).toBe(true);
    // Clicking a rail link dismisses the drawer.
    fireEvent.click(container.querySelector(".c__rv-rail a")!);
    expect(grid.classList.contains("is-drawer-open")).toBe(false);
  });

  it("force-opens a collapsed rail <details> when the drawer opens", async () => {
    // SSR renders the rail as <details>; a user can collapse it before
    // entering focus mode. The drawer exists to show the nav, so sliding it
    // in must not present the collapsed (body-hidden) state.
    const { getByTestId, container } = render(() => (
      <div class="c__rv">
        <details class="c__rv-rail">
          <summary>Navigate</summary>
          <a href="#comment-x">nav</a>
        </details>
        <DiffViewer
          {...baseProps}
          files={files}
          comments={[]}
          store={storeReturning({ "a.go": fd({}) })}
        />
      </div>
    ));
    await tick();
    const rail = container.querySelector<HTMLDetailsElement>("details.c__rv-rail")!;
    expect(rail.open).toBe(false);
    fireEvent.click(getByTestId("diff-focus-toggle"));
    fireEvent.click(getByTestId("rv-drawer-toggle"));
    expect(container.querySelector(".c__rv")!.classList.contains("is-drawer-open")).toBe(true);
    expect(rail.open).toBe(true);
  });
});

describe("minimal comment markers (focus mode)", () => {
  function commentedFiles() {
    return [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
  }
  function inlineComment(): Comment {
    return {
      comment_id: "c1",
      review_id: "R1",
      author: { ulid: "u", handle: "alice", name: "Alice", avatar_url: "" },
      body: "ping",
      body_html: "<p>ping</p>",
      anchor: { kind: "line", commit_sha: "sha", file: "a.go", start_line: 5, end_line: 5 },
      display: { status: "active", file: "a.go", start_line: 5, end_line: 5 },
      thread: { resolved: false },
      created_at: "2026-05-22T00:00:00Z",
      edited: false,
    };
  }
  function diffAt5(): FileDiff {
    return fd({
      hunks: [
        {
          old_start: 1,
          old_lines: 0,
          new_start: 5,
          new_lines: 1,
          lines: [{ kind: "add", content: "needs check", old_num: null, new_num: 5 }],
        },
      ],
    });
  }

  it("collapses inline threads to a marker that expands on click", async () => {
    localStorage.setItem("gs:rv-focus:v1", "1");
    const { container, getByTestId } = render(() => (
      <div class="c__rv">
        <DiffViewer
          {...baseProps}
          files={commentedFiles()}
          comments={[inlineComment()]}
          store={storeReturning({ "a.go": diffAt5() })}
        />
      </div>
    ));
    await tick();
    // Focus mode: no overlay row by default, just the on-line marker.
    expect(container.querySelector(".diff-overlay-row")).toBeNull();
    const marker = getByTestId("comment-marker-a.go-5");
    expect(marker.textContent).toContain("1");

    fireEvent.click(marker);
    const overlay = container.querySelector(".diff-overlay-row");
    expect(overlay).toBeTruthy();
    expect(overlay!.querySelector('[data-root-id="c1"]')).toBeTruthy();

    fireEvent.click(marker);
    expect(container.querySelector(".diff-overlay-row")).toBeNull();
  });

  it("keeps full inline threads (no marker) outside focus mode", async () => {
    const { container, queryByTestId } = render(() => (
      <div class="c__rv">
        <DiffViewer
          {...baseProps}
          files={commentedFiles()}
          comments={[inlineComment()]}
          store={storeReturning({ "a.go": diffAt5() })}
        />
      </div>
    ));
    await tick();
    expect(container.querySelector(".diff-overlay-row")).toBeTruthy();
    expect(queryByTestId("comment-marker-a.go-5")).toBeNull();
  });
});
