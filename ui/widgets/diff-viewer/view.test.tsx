import { describe, expect, it, onTestFinished, vi } from "vitest";
import { fireEvent, render, waitFor } from "@solidjs/testing-library";
import { DiffViewer, diffURL } from "./view";
import { createStore, type Store } from "../shared/store";
import { aggregate } from "../shared/resources";
import type { SSEBus } from "../shared/sse";
import type { Capabilities, Comment } from "../shared/api-types";
import type { FileDiff } from "./types";
import { pendingBodyHeight, pendingFileHeight } from "./pendingHeight";

const tick = () => new Promise((r) => setTimeout(r, 0));
const stubSSE: SSEBus = { subscribe: () => () => {}, connectionCount: () => 0 };

// storeWith builds a real store whose fetcher resolves each URL to a body.
function storeWith(resolve: (url: string) => unknown): Store {
  return createStore({
    fetcher: (url) =>
      Promise.resolve(
        new Response(JSON.stringify(resolve(url) ?? null), {
          status: 200,
          headers: { ETag: '"e"', "content-type": "application/json" },
        }),
      ),
    sse: stubSSE,
  });
}

// storeReturning resolves fetches by matching the file= query param to a
// supplied FileDiff map.
function storeReturning(byFile: Record<string, FileDiff>): Store {
  return storeWith((url) => byFile[new URL(url, "http://x").searchParams.get("file") ?? ""]);
}

function fd(over: Partial<FileDiff>): FileDiff {
  return {
    path: "x",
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

// recordingIO is a fake IntersectionObserver that records what is observed
// and lets a test report an element as intersecting.
function recordingIO() {
  const observed = new Set<Element>();
  let cb: IntersectionObserverCallback = () => {};
  let disconnected = false;
  class IO {
    constructor(c: IntersectionObserverCallback) {
      cb = c;
    }
    observe(el: Element) {
      observed.add(el);
    }
    unobserve(el: Element) {
      observed.delete(el);
    }
    disconnect() {
      disconnected = true;
      observed.clear();
    }
  }
  return {
    IO: IO as unknown as typeof IntersectionObserver,
    observed,
    enter: (el: Element) =>
      cb([{ target: el, isIntersecting: true } as IntersectionObserverEntry], {} as never),
    disconnected: () => disconnected,
  };
}

const baseProps = {
  reviewId: "R1",
  patchsetNum: 2,
  repo: "ns/name",
  tipSha: "t",
  store: {} as Store, // every test passes a real store= after the spread
  sse: stubSSE,
};

describe("DiffViewer composition", () => {
  it("renders one section per file", () => {
    const files = [
      { path: "a.go", old_path: null, status: "modified" as const, binary: false },
      { path: "b.go", old_path: null, status: "added" as const, binary: false },
    ];
    const { container } = render(() => (
      <DiffViewer {...baseProps} files={files} comments={[]} store={storeReturning({})} />
    ));
    expect(container.querySelectorAll(".diff-file-slot")).toHaveLength(2);
    expect(container.querySelector('.diff-file-slot[data-path="b.go"]')).toBeTruthy();
  });

  it("eagerly fetches and renders hunks for the first files", async () => {
    const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
    const diff = fd({
      path: "a.go",
      hunks: [
        {
          old_start: 1,
          old_lines: 1,
          new_start: 1,
          new_lines: 2,
          lines: [
            { kind: "context", content: "x", old_num: 1, new_num: 1 },
            { kind: "add", content: "y", old_num: null, new_num: 2 },
          ],
        },
      ],
    });
    const { container } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={storeReturning({ "a.go": diff })}
      />
    ));
    await tick();
    expect(container.querySelectorAll(".diff-row")).toHaveLength(2);
  });

  it("places an inline comment thread under its display line", async () => {
    const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
    const diff = fd({
      path: "a.go",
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
    const comment: Comment = {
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
    const { container } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[comment]}
        store={storeReturning({ "a.go": diff })}
      />
    ));
    await tick();
    const overlay = container.querySelector(".diff-overlay-row");
    expect(overlay).toBeTruthy();
    expect(overlay!.querySelector('[data-root-id="c1"]')).toBeTruthy();
  });

  it("routes a non-active-display comment to the outdated bucket", () => {
    const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
    const comment: Comment = {
      comment_id: "c9",
      review_id: "R1",
      author: { ulid: "u", handle: "bob", name: "Bob", avatar_url: "" },
      body: "stale",
      body_html: "<p>stale</p>",
      anchor: { kind: "line", commit_sha: "old", file: "a.go", start_line: 99, end_line: 99 },
      display: { status: "outdated", file: "a.go", start_line: 99 },
      thread: { resolved: false },
      created_at: "2026-05-22T00:00:00Z",
      edited: false,
    };
    const { getByTestId } = render(() => (
      <DiffViewer {...baseProps} files={files} comments={[comment]} store={storeReturning({})} />
    ));
    expect(getByTestId("outdated-bucket").querySelector('[data-root-id="c9"]')).toBeTruthy();
  });

  it("renders a binary stub for binary files", async () => {
    const files = [{ path: "logo.png", old_path: null, status: "modified" as const, binary: true }];
    const { getByTestId } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={storeReturning({ "logo.png": fd({ path: "logo.png", binary: true, hunks: null }) })}
      />
    ));
    await tick();
    expect(getByTestId("diff-binary")).toBeTruthy();
  });

  it("leaves zero parts out of a file header's line counts", async () => {
    localStorage.clear();
    const files = [
      {
        path: "bun.lock",
        old_path: null,
        status: "modified" as const,
        binary: false,
        added_lines: 10,
        modified_lines: 1,
        removed_lines: 0,
        auto_collapse: true,
        auto_collapse_reason: "lock file",
      },
    ];
    const store = storeWith(() => fd({ path: "bun.lock" }));
    const { getByTestId } = render(() => (
      <DiffViewer {...baseProps} files={files} comments={[]} store={store} />
    ));
    await tick();

    const counts = getByTestId("diff-file-header").querySelector(".diff-line-summary");
    expect(counts?.textContent).toBe("+10~1");
    expect(counts?.querySelector(".diff-line-del")).toBeNull();
  });

  it("starts auto-collapse files closed and waits to fetch until expanded", async () => {
    localStorage.clear();
    const files = [
      {
        path: "package.json",
        old_path: null,
        status: "modified" as const,
        binary: false,
        added_lines: 10,
        modified_lines: 1,
        removed_lines: 0,
        auto_collapse: true,
        auto_collapse_reason: "dependency manifest",
      },
    ];
    let calls = 0;
    const store = storeWith(() => {
      calls++;
      return fd({ path: "package.json" });
    });
    const { container, getByTestId } = render(() => (
      <DiffViewer {...baseProps} files={files} comments={[]} store={store} />
    ));

    await tick();
    expect(calls).toBe(0);
    expect(container.querySelector('.diff-file[data-collapsed="true"]')).toBeTruthy();
    expect(getByTestId("diff-file-header").textContent).toContain("dependency manifest");

    fireEvent.click(getByTestId("diff-file-header"));
    await tick();
    expect(calls).toBe(1);
  });

  it("uses a custom diff URL and hides comment UI for non-review diffs", async () => {
    const files = [
      { path: "docs/tip.txt", old_path: null, status: "added" as const, binary: false },
    ];
    const seen: string[] = [];
    const store = storeWith((url) => {
      seen.push(url);
      return fd({ path: "docs/tip.txt", status: "added" });
    });
    const { container } = render(() => (
      <DiffViewer
        {...baseProps}
        reviewId="uncovered"
        patchsetNum={0}
        diffUrl="/api/v1/repos/ns/name/branches/feature/uncovered/diff"
        commentsDisabled
        files={files}
        comments={[]}
        store={store}
      />
    ));
    await tick();
    expect(seen).toEqual([
      "/api/v1/repos/ns/name/branches/feature/uncovered/diff?file=docs%2Ftip.txt",
    ]);
    expect(container.querySelector('[data-testid="review-comments"]')).toBeNull();
    expect(container.querySelector('[data-testid="review-comment-open"]')).toBeNull();
  });

  it("keeps a pinned custom diff URL's query when adding the file", async () => {
    const seen: string[] = [];
    const store = storeWith((url) => {
      seen.push(url);
      return fd({ path: "a.go" });
    });
    render(() => (
      <DiffViewer
        {...baseProps}
        reviewId="commit"
        patchsetNum={0}
        diffUrl="/api/v1/repos/ns/name/commit/abc/diff?rv=v1"
        commentsDisabled
        files={[{ path: "a.go", old_path: null, status: "modified", binary: false }]}
        comments={[]}
        store={store}
      />
    ));
    await tick();
    expect(seen).toEqual(["/api/v1/repos/ns/name/commit/abc/diff?rv=v1&file=a.go"]);
  });
});

describe("diffURL", () => {
  it("pins a review diff to its tip, resolved base and render version", () => {
    const url = diffURL("ns/name", "R7", 3, "src/a.go", "parent", {
      tip: "t1",
      baseSha: "b1",
      version: "v1",
    });
    const u = new URL(url, "http://x");
    expect(u.pathname).toBe("/api/v1/repos/ns/name/reviews/R7/diff");
    expect(Object.fromEntries(u.searchParams)).toEqual({
      file: "src/a.go",
      patchset: "3",
      base: "parent",
      tip: "t1",
      base_sha: "b1",
      rv: "v1",
    });
  });

  it("leaves the URL unpinned unless tip, base and version are all known", () => {
    for (const pin of [{}, { tip: "t1", baseSha: "b1" }, { baseSha: "b1", version: "v1" }]) {
      expect(diffURL("ns/name", "R7", 3, "a.go", undefined, pin)).toBe(
        "/api/v1/repos/ns/name/reviews/R7/diff?file=a.go&patchset=3",
      );
    }
  });
});

describe("DiffViewer lazy loading", () => {
  it("stops watching a file once it loads and disconnects on unmount", async () => {
    const files = ["a.go", "b.go", "c.go"].map((path) => ({
      path,
      old_path: null,
      status: "modified" as const,
      binary: false,
    }));
    const io = recordingIO();
    let calls = 0;
    const store = storeWith((url) => {
      calls++;
      return fd({ path: new URL(url, "http://x").searchParams.get("file") ?? "" });
    });
    const { container, unmount } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={store}
        io={io.IO}
        prefetch={1}
        idle={() => {}}
      />
    ));
    await tick();
    expect(calls).toBe(1);
    // The eager file is never observed; the other two wait for the viewport.
    expect(io.observed.size).toBe(2);

    const b = container.querySelector('.diff-file-slot[data-path="b.go"]')!;
    io.enter(b);
    await tick();
    expect(calls).toBe(2);
    expect(io.observed.has(b)).toBe(false);
    expect(io.observed.size).toBe(1);
    // A repeat intersection report for a loaded file is a no-op.
    io.enter(b);
    await tick();
    expect(calls).toBe(2);

    unmount();
    expect(io.disconnected()).toBe(true);
  });
});

describe("DiffViewer loading placeholders", () => {
  it("reserves about the loaded diff's height while a file loads", async () => {
    localStorage.clear(); // no saved collapse state: auto_collapse applies
    const files = [
      {
        path: "a.go",
        old_path: null,
        status: "modified" as const,
        binary: false,
        added_lines: 12,
        modified_lines: 3,
      },
      {
        path: "go.sum",
        old_path: null,
        status: "modified" as const,
        binary: false,
        added_lines: 40,
        auto_collapse: true,
      },
    ];
    // Requests never answer, so both files stay pending.
    const store = createStore({ fetcher: () => new Promise<Response>(() => {}), sse: stubSSE });
    const { container } = render(() => (
      <DiffViewer {...baseProps} files={files} comments={[]} store={store} />
    ));
    await tick();
    const body = container.querySelector<HTMLElement>(
      '.diff-file-slot[data-path="a.go"] [data-testid="diff-placeholder"]',
    )!;
    const want = pendingBodyHeight(files[0], "unified");
    expect(want).toBeGreaterThan(300);
    expect(body.style.height).toBe(`${want}px`);
    const slot = container.querySelector<HTMLElement>('.diff-file-slot[data-path="a.go"]')!;
    expect(slot.style.getPropertyValue("contain-intrinsic-block-size")).toBe(
      `auto ${pendingFileHeight(files[0], "unified", false)}px`,
    );

    // The collapsed file reserves only its header.
    const sum = container.querySelector<HTMLElement>('.diff-file-slot[data-path="go.sum"]')!;
    expect(sum.querySelector('[data-testid="diff-placeholder"]')).toBeNull();
    expect(sum.style.getPropertyValue("contain-intrinsic-block-size")).toBe(
      `auto ${pendingFileHeight(files[1], "unified", true)}px`,
    );

    // Switching layout re-estimates: split pairs the modified lines on
    // rows that wrap long code.
    onTestFinished(() => localStorage.clear());
    fireEvent.click(container.querySelector('[data-testid="diff-view-split"]')!);
    expect(body.style.height).toBe(`${pendingBodyHeight(files[0], "split")}px`);
    expect(pendingBodyHeight(files[0], "split")).not.toBe(want);
  });
});

describe("DiffViewer background prefetch", () => {
  it("fetches the remaining files in order once the first ones load and the page idles", async () => {
    localStorage.clear(); // no saved collapse state: auto_collapse applies
    const paths = ["a.go", "b.go", "c.go", "d.go", "e.go"];
    const files = paths.map((path) => ({
      path,
      old_path: null,
      status: "modified" as const,
      binary: false,
      added_lines: 4,
      auto_collapse: path === "c.go",
    }));
    const seen: string[] = [];
    const store = storeWith((url) => {
      const file = new URL(url, "http://x").searchParams.get("file") ?? "";
      seen.push(file);
      return fd({ path: file });
    });
    const idles: Array<() => void> = [];
    const runIdle = async () => {
      const now = idles.splice(0);
      for (const cb of now) cb();
      await tick();
      await tick();
    };
    // A fake IntersectionObserver that never reports anything in view.
    class IO {
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    const { container } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={store}
        io={IO as unknown as typeof IntersectionObserver}
        prefetch={1}
        idle={(cb) => void idles.push(cb)}
      />
    ));
    await tick();
    expect(seen).toEqual(["a.go"]);

    await runIdle(); // the first screen has loaded and the page is idle
    await runIdle(); // each lane takes a file
    expect(seen).toEqual(["a.go", "b.go", "d.go"]);
    await runIdle();
    // The collapsed file is skipped.
    expect(seen).toEqual(["a.go", "b.go", "d.go", "e.go"]);
    await runIdle();
    expect(seen).toHaveLength(4);
    await waitFor(() =>
      expect(container.querySelectorAll('[data-testid="diff-placeholder"]')).toHaveLength(0),
    );
  });

  it("stays off when every file fetches eagerly", async () => {
    const files = ["a.go", "b.go"].map((path) => ({
      path,
      old_path: null,
      status: "modified" as const,
      binary: false,
    }));
    const idle = vi.fn();
    render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={storeReturning({})}
        prefetch={3}
        idle={idle}
      />
    ));
    await tick();
    expect(idle).not.toHaveBeenCalled();
  });

  // heldStore answers each file request only when the test says so.
  function heldStore() {
    const requests: Array<{ file: string; answer: (res: Response) => void; done: boolean }> = [];
    const store = createStore({
      fetcher: (url) =>
        new Promise<Response>((resolve) => {
          const file = new URL(url, "http://x").searchParams.get("file") ?? "";
          requests.push({ file, answer: resolve, done: false });
        }),
      sse: stubSSE,
    });
    // answer replies to the oldest unanswered request for file.
    const answer = async (file: string, status: 200 | 502) => {
      const r = requests.find((q) => q.file === file && !q.done)!;
      r.done = true;
      r.answer(
        status === 200
          ? new Response(JSON.stringify(fd({ path: file })), {
              status: 200,
              headers: { ETag: '"e"', "content-type": "application/json" },
            })
          : new Response("", { status: 502 }),
      );
      await tick();
      await tick();
    };
    const asked = (file: string) => requests.filter((q) => q.file === file).length;
    return { store, answer, asked, files: () => requests.map((q) => q.file) };
  }

  // mountHeld mounts four files, the first eager, with requests answered by
  // hand, a reporting IO, and an idle clock the test runs.
  async function mountHeld() {
    const files = ["a.go", "b.go", "c.go", "d.go"].map((path) => ({
      path,
      old_path: null,
      status: "modified" as const,
      binary: false,
      added_lines: 4,
    }));
    const held = heldStore();
    const io = recordingIO();
    const idles: Array<() => void> = [];
    const runIdle = async () => {
      const now = idles.splice(0);
      for (const cb of now) cb();
      await tick();
      await tick();
    };
    const { container } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={held.store}
        io={io.IO}
        prefetch={1}
        idle={(cb) => void idles.push(cb)}
      />
    ));
    await tick();
    expect(held.files()).toEqual(["a.go"]);
    await held.answer("a.go", 200);
    await runIdle(); // the first screen has loaded and the page is idle
    await runIdle(); // each lane takes a file
    expect(held.files()).toEqual(["a.go", "b.go", "c.go"]);
    const slot = (path: string) =>
      container.querySelector<HTMLElement>(`.diff-file-slot[data-path="${path}"]`)!;
    return { held, io, runIdle, slot };
  }

  it("a file whose background fetch failed loads when it scrolls into view", async () => {
    localStorage.clear();
    const { held, io, runIdle, slot } = await mountHeld();
    await held.answer("b.go", 502);
    // Nobody was waiting for it: no error, the placeholder stays.
    expect(slot("b.go").querySelector('[data-testid="diff-error"]')).toBeNull();
    expect(slot("b.go").querySelector('[data-testid="diff-placeholder"]')).not.toBeNull();
    // The failure ended the prefetch.
    await runIdle();
    await runIdle();
    expect(held.asked("d.go")).toBe(0);

    io.enter(slot("b.go"));
    await tick();
    expect(held.asked("b.go")).toBe(2);
    await held.answer("b.go", 200);
    await waitFor(() =>
      expect(slot("b.go").querySelector('[data-testid="diff-placeholder"]')).toBeNull(),
    );
    expect(slot("b.go").querySelector(".diff-file:not(.diff-file-loading)")).not.toBeNull();
    expect(slot("b.go").querySelector('[data-testid="diff-error"]')).toBeNull();
  });

  it("a file the reader scrolls to while its background request runs shares it and shows its error", async () => {
    localStorage.clear();
    const { held, io, slot } = await mountHeld();
    io.enter(slot("b.go"));
    await tick();
    expect(held.asked("b.go")).toBe(1);
    await held.answer("b.go", 502);
    await waitFor(() =>
      expect(slot("b.go").querySelector('[data-testid="diff-error"]')).not.toBeNull(),
    );
  });
});

describe("DiffViewer context expansion", () => {
  // Hunks at new line 4 and new line 20 in a 40-line file: gaps 1-3, 5-19,
  // 21-40. The stub cache serves the per-file diff and synthesizes
  // diff-context responses for whatever range is requested.
  function gapDiff(): FileDiff {
    return fd({
      path: "a.go",
      new_blob_lines: 40,
      hunks: [
        {
          old_start: 4,
          old_lines: 1,
          new_start: 4,
          new_lines: 1,
          lines: [{ kind: "context", content: "h0", old_num: 4, new_num: 4 }],
        },
        {
          old_start: 20,
          old_lines: 1,
          new_start: 20,
          new_lines: 1,
          lines: [{ kind: "context", content: "h1", old_num: 20, new_num: 20 }],
        },
      ],
    });
  }

  function expandingStore(diff: FileDiff, requested: string[]): Store {
    return storeWith((url) => {
      requested.push(url);
      if (!url.includes("/diff-context")) return diff;
      const p = new URL(url, "http://x").searchParams;
      const start = Number(p.get("start"));
      const end = Number(p.get("end"));
      return {
        path: p.get("path"),
        sha: p.get("sha"),
        start,
        end,
        total_lines: 40,
        block: false,
        lines: Array.from({ length: end - start + 1 }, (_, i) => ({
          content: `ctx${start + i}`,
        })),
      };
    });
  }

  it("reveals hidden lines and leaves them commentable", async () => {
    const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
    const requested: string[] = [];
    const { container, getByTestId, queryByTestId } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        capabilities={{ can_comment: true } as Capabilities}
        store={expandingStore(gapDiff(), requested)}
      />
    ));
    await tick();
    expect(container.querySelectorAll(".diff-row")).toHaveLength(2);

    fireEvent.click(getByTestId("gap-expand-down-5"));
    await tick();
    await tick();

    // 10 revealed context lines merged into the first hunk.
    expect(container.querySelectorAll(".diff-row")).toHaveLength(12);
    expect(container.textContent).toContain("ctx5");
    expect(container.textContent).toContain("ctx14");
    // The request hit the blob-range endpoint at the diff's tip SHA.
    expect(
      requested.some((u) =>
        u.includes("/api/v1/repos/ns/name/diff-context?path=a.go&sha=t&start=5&end=14"),
      ),
    ).toBe(true);
    // The remaining gap keeps an expander; the revealed lines are commentable.
    expect(queryByTestId("diff-gap-15")).toBeTruthy();
    expect(queryByTestId("compose-open-a.go-10")).toBeTruthy();
  });

  it("expand-all removes the gap and merges the hunks", async () => {
    const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
    const { container, getByTestId, queryByTestId } = render(() => (
      <DiffViewer
        {...baseProps}
        files={files}
        comments={[]}
        store={expandingStore(gapDiff(), [])}
      />
    ));
    await tick();
    fireEvent.click(getByTestId("gap-expand-all-5"));
    await tick();
    await tick();

    expect(queryByTestId("diff-gap-5")).toBeNull();
    // One merged hunk header instead of two.
    expect(container.querySelectorAll(".diff-hunk-header")).toHaveLength(1);
    expect(container.querySelectorAll(".diff-row")).toHaveLength(17);
  });

  // A reveal adds rows around the existing ones; it must not re-create the
  // rows it did not touch (beside a large hunk that is thousands of them).
  for (const view of ["unified", "split"] as const) {
    it(`keeps existing rows when a gap is revealed (${view})`, async () => {
      localStorage.setItem("gs:diff-view:v1", view);
      onTestFinished(() => localStorage.clear());
      const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
      const { container, getByTestId } = render(() => (
        <DiffViewer
          {...baseProps}
          files={files}
          comments={[]}
          store={expandingStore(gapDiff(), [])}
        />
      ));
      await tick();
      const rowSel = view === "split" ? ".diff-row-split" : ".diff-row";
      const [h0, h1] = Array.from(container.querySelectorAll(rowSel));
      expect(h1.textContent).toContain("h1");

      fireEvent.click(getByTestId("gap-expand-down-5"));
      await tick();
      await tick();
      let rows = Array.from(container.querySelectorAll(rowSel));
      expect(rows).toHaveLength(12);
      expect(rows[0]).toBe(h0);
      expect(rows[11]).toBe(h1);

      // Revealing the rest merges the two hunks. The merged hunk keeps the
      // larger side's rows (h0 plus its ten revealed lines); only the
      // one-line hunk below is re-created.
      const revealed = rows.slice(0, 11);
      fireEvent.click(getByTestId("gap-expand-all-15"));
      await tick();
      await tick();
      rows = Array.from(container.querySelectorAll(rowSel));
      expect(container.querySelectorAll(".diff-hunk-header")).toHaveLength(1);
      expect(rows).toHaveLength(17);
      revealed.forEach((r, i) => expect(rows[i]).toBe(r));
    });
  }
});

describe("DiffViewer block expansion", () => {
  it("fetches one anchored block range per adjacent hunk and merges both", async () => {
    const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
    const diff = fd({
      path: "a.go",
      new_blob_lines: 40,
      hunks: [
        {
          old_start: 4,
          old_lines: 1,
          new_start: 4,
          new_lines: 1,
          lines: [{ kind: "context", content: "h0", old_num: 4, new_num: 4 }],
        },
        {
          old_start: 20,
          old_lines: 1,
          new_start: 20,
          new_lines: 1,
          lines: [{ kind: "context", content: "h1", old_num: 20, new_num: 20 }],
        },
      ],
    });
    // Stub server: the block anchored below the gap (anchor 4) extends two
    // lines down; the block anchored above the hunk below (anchor 20) extends
    // two lines up. The middle stays hidden.
    const requested: string[] = [];
    const store = storeWith((url) => {
      requested.push(url);
      if (!url.includes("/diff-context")) return diff;
      const p = new URL(url, "http://x").searchParams;
      const anchor = Number(p.get("anchor"));
      const [start, end] =
        anchor === 4
          ? [Number(p.get("start")), Number(p.get("start")) + 1]
          : [Number(p.get("end")) - 1, Number(p.get("end"))];
      return {
        path: "a.go",
        sha: p.get("sha"),
        start,
        end,
        total_lines: 40,
        block: true,
        lines: Array.from({ length: end - start + 1 }, (_, i) => ({
          content: `blk${start + i}`,
        })),
      };
    });
    const { container, getByTestId, queryByTestId } = render(() => (
      <DiffViewer {...baseProps} files={files} comments={[]} store={store} />
    ));
    await tick();
    fireEvent.click(getByTestId("gap-expand-block-5"));
    await tick();
    await tick();

    expect(requested.filter((u) => u.includes("mode=block"))).toEqual([
      "/api/v1/repos/ns/name/diff-context?path=a.go&sha=t&start=5&end=19&mode=block&anchor=4",
      "/api/v1/repos/ns/name/diff-context?path=a.go&sha=t&start=5&end=19&mode=block&anchor=20",
    ]);
    // 2 hunk lines + 2 revealed below h0 + 2 revealed above h1.
    expect(container.querySelectorAll(".diff-row")).toHaveLength(6);
    expect(container.textContent).toContain("blk5");
    expect(container.textContent).toContain("blk19");
    // The unrevealed middle keeps its expander.
    expect(queryByTestId("diff-gap-7")).toBeTruthy();
  });
});

describe("DiffViewer findings", () => {
  const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
  const diff = fd({
    path: "a.go",
    hunks: [
      {
        old_start: 1,
        old_lines: 0,
        new_start: 3,
        new_lines: 1,
        lines: [{ kind: "add", content: "return 2", old_num: null, new_num: 3 }],
      },
    ],
  });
  const finding = {
    check: "triage",
    builder: "triage-bot",
    key: "magic:a.go",
    severity: "high",
    path: "a.go",
    line: 3,
    message: "Magic number returned",
  };
  const patchsets = [{ num: 1 }, { num: 2 }];

  // mount draws the viewer on a store whose aggregate agg() answers on
  // each fetch (the action panel loads it on the page), with the findings
  // list served by fetch.
  async function mount(over: { patchsetNum?: number; oldSideBase?: string }, agg: () => unknown) {
    const fetchMock = vi.fn((url: string) =>
      Promise.resolve(
        new Response(JSON.stringify(url.endsWith("/findings") ? { findings: [finding] } : null), {
          status: 200,
          headers: { "content-type": "application/json" },
        }),
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    onTestFinished(() => {
      vi.unstubAllGlobals();
    });
    const store = storeWith((url) => (url.includes("/diff?") ? diff : agg()));
    const view = render(() => (
      <DiffViewer
        {...baseProps}
        oldSideBase="b"
        {...over}
        files={files}
        comments={[]}
        store={store}
      />
    ));
    await store.refresh(aggregate("ns/name", "R1", over.patchsetNum ?? 2));
    return { ...view, store, fetchMock };
  }
  const shown = (c: HTMLElement) => c.querySelector('[data-finding="magic:a.go"]') !== null;

  it("draws the latest patchset's findings, and drops them when the aggregate has none", async () => {
    let total = 1;
    const { container, store } = await mount({}, () => ({
      review_id: "R1",
      patchsets,
      findings: { top: total ? [finding] : [], total },
      capabilities: {},
    }));
    await waitFor(() => expect(shown(container)).toBe(true));
    total = 0;
    await store.refresh(aggregate("ns/name", "R1", 2));
    await waitFor(() => expect(shown(container)).toBe(false));
  });

  it("draws no findings on an older patchset or against another base", async () => {
    const agg = () => ({
      review_id: "R1",
      patchsets,
      findings: { top: [finding], total: 1 },
      capabilities: {},
    });
    for (const over of [{ patchsetNum: 1 }, { oldSideBase: "" }]) {
      const { container, fetchMock, unmount } = await mount(over, agg);
      await tick();
      await tick();
      expect(container.querySelectorAll(".diff-row").length).toBeGreaterThan(0);
      expect(shown(container)).toBe(false);
      expect(fetchMock.mock.calls.some(([url]) => url.endsWith("/findings"))).toBe(false);
      unmount();
    }
  });
});
