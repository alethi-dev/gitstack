import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";
import { DiffViewer } from "./view";
import { createStore, type Store } from "../shared/store";
import type { SSEBus, SSEMessage } from "../shared/sse";
import type { AggregateReview, Comment } from "../shared/api-types";
import type { FileDiff } from "./types";

const tick = () => new Promise((r) => setTimeout(r, 0));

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

function captureSSE(): { sse: SSEBus; fire: (m: SSEMessage) => void } {
  const handlers: Array<(m: SSEMessage) => void> = [];
  return {
    sse: {
      subscribe: (_r, _t, h) => {
        handlers.push(h);
        return () => {};
      },
      connectionCount: () => 0,
    },
    fire: (m) => handlers.forEach((h) => h(m)),
  };
}

// Real store over a stub fetcher: file= query → a FileDiff; /pr-comments →
// prComments(); otherwise → the aggregate body. Wire the same captured bus
// into the store when a test fires SSE events (the store owns aggregate and
// mirrored-comment revalidation).
function storeFor(
  byFile: Record<string, FileDiff>,
  aggregate?: AggregateReview,
  sse: SSEBus = captureSSE().sse,
  prComments: () => Comment[] = () => [],
): Store {
  return createStore({
    fetcher: (url) => {
      if (url.endsWith("/pr-comments")) {
        return Promise.resolve(
          new Response(JSON.stringify(prComments()), {
            status: 200,
            headers: { "content-type": "application/json" },
          }),
        );
      }
      const file = new URL(url, "http://x").searchParams.get("file");
      const body = file !== null ? byFile[file] : aggregate;
      return Promise.resolve(
        new Response(JSON.stringify(body ?? null), {
          status: 200,
          headers: { ETag: '"e"', "content-type": "application/json" },
        }),
      );
    },
    sse,
  });
}

function comment(over: Partial<Comment>): Comment {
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
    ...over,
  };
}

const line5Diff = fd({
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

const files = [{ path: "a.go", old_path: null, status: "modified" as const, binary: false }];
const base = { reviewId: "R1", patchsetNum: 2, repo: "ns/name", tipSha: "t", files };
const canComment = { can_comment: true };

afterEach(() => {
  cleanup();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("DiffViewer interactions", () => {
  it("layers capability-gated thread controls onto an inline thread", async () => {
    const caps = {
      resolvable_thread_ids: ["c1"],
      editable_comment_ids: ["c1"],
      deletable_comment_ids: ["c1"],
    };
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={caps as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    expect(screen.queryByTestId("thread-resolve-toggle")).toBeTruthy();
    expect(screen.queryByTestId("thread-address-toggle")).toBeNull();
    expect(screen.queryByTestId("comment-edit")).toBeTruthy();
  });

  it("opens a composer when the per-line compose trigger is clicked", async () => {
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    const trigger = container.querySelector('[data-testid="compose-open-a.go-5"]') as HTMLElement;
    expect(trigger).toBeTruthy();
    expect(screen.queryByTestId("composer-body")).toBeNull();
    // A real click leaves focus on the trigger; the composer takes it anyway.
    trigger.focus();
    fireEvent.click(trigger);
    expect(screen.queryByTestId("composer-body")).toBeTruthy();
    await tick();
    expect(document.activeElement).toBe(screen.getByTestId("composer-body"));
  });

  it("reopens a line composer's draft with the caret at its end", async () => {
    render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("compose-open-a.go-5"));
    fireEvent.input(screen.getByTestId("composer-body"), { target: { value: "half typed" } });
    fireEvent.click(screen.getByTestId("composer-cancel"));
    await tick();
    expect(screen.queryByTestId("composer-body")).toBeNull();
    (document.activeElement as HTMLElement | null)?.blur();

    fireEvent.click(screen.getByTestId("compose-open-a.go-5"));
    await tick();
    const body = screen.getByTestId("composer-body") as HTMLTextAreaElement;
    expect(body.value).toBe("half typed");
    expect(document.activeElement).toBe(body);
    expect(body.selectionStart).toBe("half typed".length);
    expect(body.selectionEnd).toBe("half typed".length);
  });

  it("focuses the edit box when Edit is clicked", async () => {
    const caps = { can_comment: true, editable_comment_ids: ["c1"] };
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={caps as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("comment-edit"));
    await tick();
    const body = screen.getByTestId("edit-body") as HTMLTextAreaElement;
    expect(document.activeElement).toBe(body);
    expect(body.selectionStart).toBe("ping".length);
  });

  it("composes an inline comment in split view with the same new-side anchor", async () => {
    // Split view used to render no compose trigger and no thread overlays at
    // all, so anyone sitting in side-by-side (commonly a review's own author)
    // could only reply or comment review-wide.
    localStorage.setItem("gs:diff-view:v1", "split");
    const fetchMock = vi.fn(() =>
      Promise.resolve(
        new Response(JSON.stringify({ comments: [], capabilities: canComment }), {
          status: 200,
          headers: { ETag: '"e2"', "content-type": "application/json" },
        }),
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    expect(container.querySelector(".diff-row-split")).toBeTruthy();

    const trigger = container.querySelector('[data-testid="compose-open-a.go-5"]') as HTMLElement;
    expect(trigger).toBeTruthy();
    fireEvent.click(trigger);
    // The composer lands in a full-width overlay row under the paired line.
    const cell = container.querySelector(".diff-overlay-row .diff-overlay-cell")!;
    expect(cell.getAttribute("colspan")).toBe("4");
    expect(cell.querySelector('[data-testid="composer-body"]')).toBeTruthy();

    fireEvent.input(screen.getByTestId("composer-body"), { target: { value: "off by one" } });
    fireEvent.click(screen.getByTestId("composer-submit"));
    await tick();
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe("/api/v1/repos/ns/name/reviews/R1/submit?view_patchset=2");
    expect(JSON.parse(init.body as string)).toEqual({
      ops: [
        {
          op: "comment_created",
          anchor: {
            kind: "line",
            file: "a.go",
            start_line: 5,
            end_line: 5,
            commit_sha: "t",
          },
          body: "off by one",
        },
      ],
    });
  });

  // A hunk that removes old line 3 and adds new line 3 in its place.
  const removedLineDiff = fd({
    path: "a.go",
    hunks: [
      {
        old_start: 3,
        old_lines: 1,
        new_start: 3,
        new_lines: 1,
        lines: [
          { kind: "del", content: "return 1", old_num: 3, new_num: null },
          { kind: "add", content: "return 2", old_num: null, new_num: 3 },
        ],
      },
    ],
  });
  const oldSideThread = comment({
    comment_id: "old1",
    body: "why drop this?",
    body_html: "<p>why drop this?</p>",
    anchor: {
      kind: "line",
      commit_sha: "base",
      file: "a.go",
      start_line: 3,
      end_line: 3,
      side: "old",
    },
    display: { status: "active", file: "a.go", start_line: 3, end_line: 3, side: "old" },
  });

  for (const view of ["unified", "split"] as const) {
    it(`comments on a removed line in ${view} view with an old-side anchor`, async () => {
      localStorage.setItem("gs:diff-view:v1", view);
      const fetchMock = vi.fn(() =>
        Promise.resolve(
          new Response(JSON.stringify({ comments: [], capabilities: canComment }), {
            status: 200,
            headers: { ETag: '"e2"', "content-type": "application/json" },
          }),
        ),
      );
      vi.stubGlobal("fetch", fetchMock);
      const { container } = render(() => (
        <DiffViewer
          {...base}
          oldSideBase="base"
          comments={[]}
          capabilities={canComment as never}
          store={storeFor({ "a.go": removedLineDiff })}
          sse={captureSSE().sse}
        />
      ));
      await tick();
      const trigger = container.querySelector(
        '[data-testid="compose-open-old-a.go-3"]',
      ) as HTMLElement;
      expect(trigger).toBeTruthy();
      fireEvent.click(trigger);
      expect(screen.getByText("Old line 3")).toBeTruthy();
      await tick();
      expect(document.activeElement).toBe(screen.getByTestId("composer-body"));
      fireEvent.input(screen.getByTestId("composer-body"), { target: { value: "why drop this?" } });
      fireEvent.click(screen.getByTestId("composer-submit"));
      await tick();
      const [, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
      expect(JSON.parse(init.body as string).ops[0].anchor).toEqual({
        kind: "line",
        file: "a.go",
        start_line: 3,
        end_line: 3,
        commit_sha: "base",
        side: "old",
      });
    });
  }

  it("places an old-side thread under its removed line", async () => {
    const { container } = render(() => (
      <DiffViewer
        {...base}
        oldSideBase="base"
        comments={[oldSideThread]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": removedLineDiff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    const rows = [...container.querySelectorAll("tr")];
    const del = rows.findIndex((r) => r.getAttribute("data-kind") === "del");
    expect(rows[del + 1].classList.contains("diff-overlay-row")).toBe(true);
    expect(rows[del + 1].textContent).toContain("why drop this?");
    expect(rows[del + 1].textContent).toContain("Old line 3");
  });

  it("opens a new single-line composer on shift-click from an old-side composer", async () => {
    localStorage.setItem("gs:diff-view:v1", "unified");
    // Old line 3 gives way to new lines 3-5.
    const widenedDiff = fd({
      path: "a.go",
      hunks: [
        {
          old_start: 3,
          old_lines: 1,
          new_start: 3,
          new_lines: 3,
          lines: [
            { kind: "del", content: "return 1", old_num: 3, new_num: null },
            { kind: "add", content: "x := 2", old_num: null, new_num: 3 },
            { kind: "add", content: "y := x", old_num: null, new_num: 4 },
            { kind: "add", content: "return y", old_num: null, new_num: 5 },
          ],
        },
      ],
    });
    const { container } = render(() => (
      <DiffViewer
        {...base}
        oldSideBase="base"
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": widenedDiff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    fireEvent.click(container.querySelector('[data-testid="compose-open-old-a.go-3"]')!);
    fireEvent.input(screen.getByTestId("composer-body"), { target: { value: "half typed" } });
    fireEvent.click(screen.getByTestId("compose-open-a.go-5"), { shiftKey: true });
    // A plain new-side composer on line 5, not a range from the old line.
    expect(screen.getAllByTestId("composer-body")).toHaveLength(1);
    expect(screen.getByText("Line 5")).toBeTruthy();
    expect(screen.queryByText("Lines 3-5")).toBeNull();
    expect(screen.queryByText("Old line 3")).toBeNull();
    expect((screen.getByTestId("composer-body") as HTMLTextAreaElement).value).toBe("");
    // The old-side draft is still saved under its own anchor.
    fireEvent.click(container.querySelector('[data-testid="compose-open-old-a.go-3"]')!);
    expect(screen.getByText("Old line 3")).toBeTruthy();
    expect((screen.getByTestId("composer-body") as HTMLTextAreaElement).value).toBe("half typed");
  });

  it("keeps old-side threads off the diff when it is drawn against another base", async () => {
    // No oldSideBase: the page compares against a base the thread's line
    // numbers do not count, so it waits in the outdated list and removed
    // lines offer no trigger.
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[oldSideThread]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": removedLineDiff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    expect(container.querySelector('[data-testid="compose-open-old-a.go-3"]')).toBeNull();
    const rows = [...container.querySelectorAll("tr")];
    const del = rows.findIndex((r) => r.getAttribute("data-kind") === "del");
    expect(rows[del + 1]?.classList.contains("diff-overlay-row")).toBe(false);
    expect(container.textContent).toContain("why drop this?");
  });

  it("opens a review-wide composer from the review comments panel", async () => {
    render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    // The review-comments section is collapsed by default; expand it to reach
    // the thread list and the Add-comment button at its bottom.
    fireEvent.click(screen.getByTestId("review-comments-toggle"));
    expect(screen.getByTestId("review-comments").textContent).toContain("No review-wide comments.");
    fireEvent.click(screen.getByTestId("review-comment-open"));
    expect(screen.queryByTestId("composer-body")).toBeTruthy();
  });

  it("collapses the review-comments section by default and shows a thread count", async () => {
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({ comment_id: "rv1", anchor: { kind: "review" }, display: undefined })]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    // Collapsed by default: the body (threads + the new-comment field) is not
    // rendered, but the header's counts and preview say what is hidden.
    expect(screen.getByTestId("review-comments-count").textContent).toBe("1 open");
    expect(screen.getByTestId("review-comments-preview").textContent).toMatch(/^Newest: /);
    expect(screen.getByTestId("review-comments-toggle").textContent).toBe("Show");
    expect(screen.queryByTestId("review-comment-open")).toBeNull();
    expect(screen.queryByTestId("comment-thread")).toBeNull();
    // Expanding reveals the thread (expanded, body visible) and the new-comment field.
    fireEvent.click(screen.getByTestId("review-comments-toggle"));
    expect(screen.getByTestId("review-comments-toggle").textContent).toBe("Hide");
    expect(screen.queryByTestId("review-comments-preview")).toBeNull();
    expect(screen.getByTestId("review-comment-open")).toBeTruthy();
    expect(screen.getByTestId("comment-thread")).toBeTruthy();
    expect(screen.getByTestId("comment-thread").querySelector(".comment-body")).not.toBeNull();
  });

  it("collapse-all and expand-all also toggle the review-comments section", async () => {
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({ comment_id: "rv1", anchor: { kind: "review" }, display: undefined })]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    // Collapsed by default (the Add-comment button lives inside the body).
    expect(screen.queryByTestId("review-comment-open")).toBeNull();
    fireEvent.click(screen.getByTestId("diff-expand-all"));
    expect(screen.getByTestId("review-comment-open")).toBeTruthy();
    fireEvent.click(screen.getByTestId("diff-collapse-all"));
    expect(screen.queryByTestId("review-comment-open")).toBeNull();
  });

  it("expands the review-comments section when a #review-comments shortcut is clicked", async () => {
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({ comment_id: "rv1", anchor: { kind: "review" }, display: undefined })]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    expect(screen.queryByTestId("review-comment-open")).toBeNull();
    // Stand in for the left-rail shortcut: a link targeting #review-comments.
    // preventDefault stops jsdom from actually navigating (which would persist
    // location.hash and leak into later tests); the document click listener the
    // diff-viewer installs still fires and expands the section.
    const link = document.createElement("a");
    link.setAttribute("href", "#review-comments");
    link.addEventListener("click", (e) => e.preventDefault());
    document.body.appendChild(link);
    fireEvent.click(link);
    expect(screen.getByTestId("review-comment-open")).toBeTruthy();
    document.body.removeChild(link);
  });

  it("expands and scrolls to the targeted thread when a #comment-<id> shortcut is clicked", async () => {
    if (!Element.prototype.scrollIntoView) {
      // jsdom does not implement scrollIntoView; provide a stub to spy on.
      Element.prototype.scrollIntoView = () => {};
    }
    const scrollSpy = vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
    render(() => (
      <DiffViewer
        {...base}
        comments={[
          comment({ comment_id: "rv1", anchor: { kind: "review" }, display: undefined }),
          comment({ comment_id: "rv2", anchor: { kind: "review" }, display: undefined }),
        ]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    // Section collapsed by default → the second thread is not even rendered yet.
    expect(screen.queryByTestId("review-comment-open")).toBeNull();
    // Stand in for the left-rail shortcut: a link targeting a specific thread.
    const link = document.createElement("a");
    link.setAttribute("href", "#comment-rv2");
    link.addEventListener("click", (e) => e.preventDefault());
    document.body.appendChild(link);
    fireEvent.click(link);
    // The section expands and the *targeted* thread (rv2, not the first) is the
    // element scrolled into view.
    await waitFor(() => expect(scrollSpy).toHaveBeenCalled());
    expect(screen.getByTestId("review-comment-open")).toBeTruthy();
    const scrolled = scrollSpy.mock.instances[
      scrollSpy.mock.instances.length - 1
    ] as unknown as Element;
    expect(scrolled.getAttribute("data-root-id")).toBe("rv2");
    document.body.removeChild(link);
    scrollSpy.mockRestore();
  });

  it("scrolls the targeted inline thread to the top when a #comment-<id> shortcut is clicked", async () => {
    if (!Element.prototype.scrollIntoView) {
      Element.prototype.scrollIntoView = () => {};
    }
    const scrollSpy = vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
    render(() => (
      <DiffViewer
        {...base}
        // Default comment() is an active inline thread on a.go:5 (rendered by
        // line5Diff), so its rail shortcut points at #comment-c1.
        comments={[comment({ comment_id: "c1" })]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    // Stand in for the left-rail shortcut: a link targeting the inline thread.
    const link = document.createElement("a");
    link.setAttribute("href", "#comment-c1");
    link.addEventListener("click", (e) => e.preventDefault());
    document.body.appendChild(link);
    fireEvent.click(link);
    // The inline thread (not its file header) is what ends up scrolled to top.
    await waitFor(() => {
      const last = scrollSpy.mock.instances[
        scrollSpy.mock.instances.length - 1
      ] as unknown as Element;
      expect(last?.getAttribute("data-root-id")).toBe("c1");
    });
    document.body.removeChild(link);
    scrollSpy.mockRestore();
  });

  it("refreshes mirrored PR comments when a comment SSE event fires", async () => {
    const synced = comment({
      comment_id: "gh-conv-9",
      anchor: { kind: "review" },
      display: undefined,
      body: "ship it",
      body_html: "<p>ship it</p>",
    });
    const prFetch = vi.fn(() => [synced]);
    const sseHook = captureSSE();
    render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        externalComments={[]}
        capabilities={{ can_comment: false, can_comment_pr: true, is_pr_synced: true } as never}
        store={storeFor(
          { "a.go": line5Diff },
          {
            comments: [],
            capabilities: { can_comment: false, can_comment_pr: true, is_pr_synced: true },
          } as unknown as AggregateReview,
          sseHook.sse,
          prFetch,
        )}
        sse={sseHook.sse}
      />
    ));
    await tick();
    // No mirror refresh until an event arrives, and none for events that
    // cannot change the mirrored list.
    sseHook.fire({ event: "lgtm.given", data: {} });
    sseHook.fire({ event: "review.updated", data: {} });
    await tick();
    expect(prFetch).not.toHaveBeenCalled();
    // A comment event on the review topic refetches the mirrored comment list.
    sseHook.fire({ event: "comment.created", data: {} });
    await tick();
    expect(prFetch).toHaveBeenCalledTimes(1);
    // A burst delivered before the request goes out coalesces into one.
    sseHook.fire({ event: "comment.created", data: {} });
    sseHook.fire({ event: "comment.edited", data: {} });
    sseHook.fire({ event: "comment.created", data: {} });
    await tick();
    expect(prFetch).toHaveBeenCalledTimes(2);
    // The synced comment shows up live — expand the section to read it.
    fireEvent.click(screen.getByTestId("review-comments-toggle"));
    expect(screen.getByTestId("review-comments").textContent).toContain("ship it");
  });

  it("writes a review-wide comment back to GitHub and refreshes in place (no reload)", async () => {
    const newComment = comment({
      comment_id: "gh-conv-1",
      anchor: { kind: "review" },
      display: undefined,
      body: "looks good",
      body_html: "<p>looks good</p>",
    });
    const fetchMock = vi.fn((url: string, opts?: RequestInit) => {
      if (opts?.method === "POST") {
        return Promise.resolve({ ok: true, text: () => Promise.resolve("") } as Response);
      }
      // The /pr-comments refetch goes through the store (prFetch).
      throw new Error(`unexpected GET ${url}`);
    });
    const prFetch = vi.fn(() => [newComment]);
    vi.stubGlobal("fetch", fetchMock);
    const reload = vi.fn();
    vi.stubGlobal("location", { reload });

    render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={{ can_comment: false, can_comment_pr: true, is_pr_synced: true } as never}
        store={storeFor({ "a.go": line5Diff }, undefined, undefined, prFetch)}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    // Inline composing stays disabled (no can_comment_pr_inline).
    expect(screen.queryByTestId("compose-open-a.go-5")).toBeNull();
    // Expand the (default-collapsed) review-comments section to reach its controls.
    fireEvent.click(screen.getByTestId("review-comments-toggle"));
    // Review-wide commenting is enabled and posts to the PR write-back route.
    const open = screen.getByTestId("review-comment-open");
    expect(open).toBeEnabled();
    fireEvent.click(open);
    fireEvent.input(screen.getByTestId("composer-body"), { target: { value: "looks good" } });
    fireEvent.click(screen.getByTestId("composer-submit"));
    await tick();
    // POST fired to write-back route.
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/repos/ns/name/reviews/R1/pr/comment",
      expect.objectContaining({ method: "POST" }),
    );
    // The pr-comments refresh ran through the store.
    expect(prFetch).toHaveBeenCalled();
    // No full-page reload.
    expect(reload).not.toHaveBeenCalled();
    // The posted comment appears in the (expanded) review-comments panel.
    expect(screen.getByTestId("review-comments").textContent).toContain("looks good");
  });

  it("posts to /pr/inline-comment and refreshes in place (no reload) for a PR-synced inline compose", async () => {
    const newInlineComment = comment({
      comment_id: "gh-conv-2",
      anchor: { kind: "line", commit_sha: "t", file: "a.go", start_line: 5, end_line: 5 },
      display: { status: "active", file: "a.go", start_line: 5, end_line: 5 },
      body: "nit",
      body_html: "<p>nit</p>",
    });
    const fetchMock = vi.fn((url: string, opts?: RequestInit) => {
      if (opts?.method === "POST") {
        return Promise.resolve({ ok: true, text: () => Promise.resolve("") } as Response);
      }
      throw new Error(`unexpected GET ${url}`);
    });
    const prFetch = vi.fn(() => [newInlineComment]);
    vi.stubGlobal("fetch", fetchMock);
    const reload = vi.fn();
    vi.stubGlobal("location", { reload });

    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={
          { can_comment: false, can_comment_pr_inline: true, is_pr_synced: true } as never
        }
        store={storeFor({ "a.go": line5Diff }, undefined, undefined, prFetch)}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    const trigger = container.querySelector('[data-testid="compose-open-a.go-5"]') as HTMLElement;
    expect(trigger).toBeTruthy();
    fireEvent.click(trigger);
    fireEvent.input(screen.getByTestId("composer-body"), { target: { value: "nit" } });
    fireEvent.click(screen.getByTestId("composer-submit"));
    await tick();
    // POST to inline-comment with correct body.
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/repos/ns/name/reviews/R1/pr/inline-comment",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({
          commit_id: "t",
          path: "a.go",
          line: 5,
          side: "RIGHT",
          body: "nit",
        }),
      }),
    );
    // The pr-comments refresh ran through the store.
    expect(prFetch).toHaveBeenCalled();
    // No full-page reload.
    expect(reload).not.toHaveBeenCalled();
  });

  it("posts to /pr/reply and refreshes in place (no reload) for a PR-synced inline reply", async () => {
    // Seed a mirrored review-comment thread (rootId must start with "gh-rc-")
    const rootComment = comment({
      comment_id: "gh-rc-10",
      anchor: { kind: "line", commit_sha: "t", file: "a.go", start_line: 5, end_line: 5 },
      display: { status: "active", file: "a.go", start_line: 5, end_line: 5 },
      body: "root",
      body_html: "<p>root</p>",
    });
    const replyComment = comment({
      comment_id: "gh-rc-11",
      anchor: { kind: "line", commit_sha: "t", file: "a.go", start_line: 5, end_line: 5 },
      display: { status: "active", file: "a.go", start_line: 5, end_line: 5 },
      body: "agreed",
      body_html: "<p>agreed</p>",
      parent_id: "gh-rc-10",
    });
    const fetchMock = vi.fn((url: string, opts?: RequestInit) => {
      if (opts?.method === "POST") {
        return Promise.resolve({ ok: true, text: () => Promise.resolve("") } as Response);
      }
      throw new Error(`unexpected GET ${url}`);
    });
    const prFetch = vi.fn(() => [rootComment, replyComment]);
    vi.stubGlobal("fetch", fetchMock);
    const reload = vi.fn();
    vi.stubGlobal("location", { reload });

    render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        externalComments={[rootComment]}
        capabilities={
          { can_comment: false, can_comment_pr_inline: true, is_pr_synced: true } as never
        }
        store={storeFor({ "a.go": line5Diff }, undefined, undefined, prFetch)}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    // Reply button should be visible on the seeded gh-rc thread.
    const replyBtn = screen.getByTestId("reply-open");
    expect(replyBtn).toBeTruthy();
    fireEvent.click(replyBtn);
    fireEvent.input(screen.getByTestId("reply-body"), { target: { value: "agreed" } });
    fireEvent.click(screen.getByTestId("reply-submit"));
    await tick();
    // POST fired to reply write-back route with correct body.
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/repos/ns/name/reviews/R1/pr/reply",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({ root_id: "gh-rc-10", body: "agreed" }),
      }),
    );
    // The pr-comments refresh ran through the store.
    expect(prFetch).toHaveBeenCalled();
    // No full-page reload.
    expect(reload).not.toHaveBeenCalled();
  });

  it("disables review comments and hides line composers without comment permission", async () => {
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={{ can_comment: false } as never}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    // Expand the default-collapsed section to reach the Add-comment button.
    fireEvent.click(screen.getByTestId("review-comments-toggle"));
    expect(screen.getByTestId("review-comment-open")).toBeDisabled();
    expect(container.querySelector('[data-testid="compose-open-a.go-5"]')).toBeNull();
    expect(screen.queryByTestId("reply-open")).toBeNull();
  });

  it("collapses and expands file diffs from the header and toolbar", async () => {
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        store={storeFor({ "a.go": line5Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    expect(container.querySelector(".diff-table")).toBeTruthy();
    fireEvent.click(screen.getByTestId("diff-file-header"));
    expect(container.querySelector(".diff-table")).toBeNull();
    fireEvent.click(screen.getByTestId("diff-expand-all"));
    expect(container.querySelector(".diff-table")).toBeTruthy();
    fireEvent.click(screen.getByTestId("diff-collapse-all"));
    expect(container.querySelector(".diff-table")).toBeNull();
  });

  it("remembers collapsed files across remounts", async () => {
    const store = storeFor({ "a.go": line5Diff });
    const first = render(() => (
      <DiffViewer {...base} comments={[]} store={store} sse={captureSSE().sse} />
    ));
    await tick();
    expect(first.container.querySelector(".diff-table")).toBeTruthy();
    fireEvent.click(screen.getByTestId("diff-file-header"));
    expect(first.container.querySelector(".diff-table")).toBeNull();

    cleanup();
    const second = render(() => (
      <DiffViewer {...base} comments={[]} store={store} sse={captureSSE().sse} />
    ));
    await tick();
    expect(second.container.querySelector(".diff-table")).toBeNull();
    expect(screen.getByTestId("diff-file-header")).toHaveAttribute("aria-expanded", "false");

    fireEvent.click(screen.getByTestId("diff-file-header"));
    await tick();
    expect(second.container.querySelector(".diff-table")).toBeTruthy();
  });

  it("re-renders the comment list when an SSE comment.created event arrives", async () => {
    const newAgg = {
      review_id: "R1",
      comments: [
        comment({
          comment_id: "c2",
          display: { status: "active", file: "a.go", start_line: 5, end_line: 5 },
        }),
      ],
      capabilities: {},
    } as unknown as AggregateReview;
    const { sse, fire } = captureSSE();
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        store={storeFor({ "a.go": line5Diff }, newAgg, sse)}
        sse={sse}
      />
    ));
    await tick();
    expect(container.querySelector('[data-root-id="c2"]')).toBeNull();
    fire({ event: "comment.created", data: {} });
    await waitFor(() => {
      expect(container.querySelector('[data-root-id="c2"]')).toBeTruthy();
    });
  });

  it("refreshes the aggregate on its branch's events too, like the other review islands", async () => {
    const newAgg = {
      review_id: "R1",
      comments: [comment({ comment_id: "c2" })],
      capabilities: {},
    } as unknown as AggregateReview;
    const byTopic = new Map<string, (m: SSEMessage) => void>();
    const sse: SSEBus = {
      subscribe: (_r, topic, h) => {
        byTopic.set(topic, h);
        return () => byTopic.delete(topic);
      },
      connectionCount: () => 0,
    };
    const { container, unmount } = render(() => (
      <DiffViewer
        {...base}
        branch="feat"
        comments={[]}
        store={storeFor({ "a.go": line5Diff }, newAgg, sse)}
        sse={sse}
      />
    ));
    await tick();
    expect([...byTopic.keys()].sort()).toEqual(["branch:ns/name:feat", "review:ns/name:R1"]);
    byTopic.get("branch:ns/name:feat")!({ event: "lgtm.given", data: {} });
    await waitFor(() => {
      expect(container.querySelector('[data-root-id="c2"]')).toBeTruthy();
    });
    unmount();
    expect(byTopic.size).toBe(0);
  });

  it("keeps an open reply editor across an aggregate notification", async () => {
    // The revalidation returns the same comments, so nothing about the thread
    // the reader is replying to has changed. The reply editor is state, not
    // data: it must survive the notification.
    const agg = {
      review_id: "R1",
      comments: [comment({})],
      capabilities: canComment,
    } as unknown as AggregateReview;
    const { sse, fire } = captureSSE();
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff }, agg, sse)}
        sse={sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("reply-open"));
    fireEvent.input(screen.getByTestId("reply-body"), { target: { value: "half typed" } });

    fire({ event: "lgtm.given", data: {} });
    await tick();
    // Still open, and still holding text that the 200ms draft debounce has
    // not persisted yet (drafts.load reads the pending write).
    expect(screen.getByTestId("reply-body")).toHaveValue("half typed");
  });

  // Preserving the text is not the whole bug. The complaint is being
  // interrupted mid-typing, and a caret that jumps to the end of the draft (or
  // out of the field entirely) is the same interruption in a quieter form.
  // An unrelated notification leaves a thread's DOM alone, but one that
  // changes the thread itself (here: someone else's reply lands) rebuilds its
  // view. The editors below are brand-new DOM nodes after such a
  // notification, so these assert a deliberate restore, not incidental
  // survival.
  const otherReply = comment({
    comment_id: "c9",
    parent_id: "c1",
    body: "me too",
    body_html: "<p>me too</p>",
    created_at: "2026-05-22T01:00:00Z",
  });
  it("keeps focus and caret in the reply editor across an aggregate notification", async () => {
    const { sse, fire } = captureSSE();
    const agg = { review_id: "R1", comments: [comment({})] } as unknown as AggregateReview;
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff }, agg, sse)}
        sse={sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("reply-open"));
    const before = screen.getByTestId("reply-body") as HTMLTextAreaElement;
    before.focus();
    fireEvent.input(before, { target: { value: "half typed" } });
    before.setSelectionRange(4, 4); // caret mid-word, as if still typing

    agg.comments.push(otherReply);
    fire({ event: "comment.created", data: {} });
    await tick();

    const after = screen.getByTestId("reply-body") as HTMLTextAreaElement;
    expect(after).not.toBe(before); // the node really was replaced
    expect(document.activeElement).toBe(after);
    expect(after.selectionStart).toBe(4);
    expect(after.selectionEnd).toBe(4);
  });

  it("keeps focus and caret in the comment edit box across an aggregate notification", async () => {
    const caps = { can_comment: true, editable_comment_ids: ["c1"] };
    const { sse, fire } = captureSSE();
    const agg = {
      review_id: "R1",
      comments: [comment({})],
      capabilities: caps,
    } as unknown as AggregateReview;
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={caps as never}
        store={storeFor({ "a.go": line5Diff }, agg, sse)}
        sse={sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("comment-edit"));
    const before = screen.getByTestId("edit-body") as HTMLTextAreaElement;
    before.focus();
    fireEvent.input(before, { target: { value: "ping, revised" } });
    before.setSelectionRange(6, 6);

    agg.comments.push(otherReply);
    fire({ event: "comment.created", data: {} });
    await tick();

    const after = screen.getByTestId("edit-body") as HTMLTextAreaElement;
    expect(after).not.toBe(before);
    expect(document.activeElement).toBe(after);
    expect(after.selectionStart).toBe(6);
  });

  it("leaves an open composer untouched when its line's thread changes", async () => {
    // The composer shares its line's overlay row with the thread. The row's
    // content updates in place, so even a change to that very thread must not
    // rebuild the composer the reader is typing in.
    const { sse, fire } = captureSSE();
    const agg = { review_id: "R1", comments: [comment({})] } as unknown as AggregateReview;
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff }, agg, sse)}
        sse={sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("compose-open-a.go-5"));
    await tick(); // the open's own focus lands before the reader can type
    const before = screen.getByTestId("composer-body") as HTMLTextAreaElement;
    expect(document.activeElement).toBe(before);
    fireEvent.input(before, { target: { value: "needs a test" } });
    before.setSelectionRange(5, 5);

    agg.comments.push(otherReply);
    fire({ event: "comment.created", data: {} });
    await waitFor(() => expect(container.textContent).toContain("me too"));

    const after = screen.getByTestId("composer-body") as HTMLTextAreaElement;
    expect(after).toBe(before);
    expect(document.activeElement).toBe(after);
    expect(after.selectionStart).toBe(5);
  });

  it("does not pull focus back to an editor the reader has left", async () => {
    // The restore must be a repair, never a grab. If focus has moved on before
    // the rebuild, the editor comes back unfocused like any other remount.
    const { sse, fire } = captureSSE();
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={canComment as never}
        store={storeFor(
          { "a.go": line5Diff },
          { review_id: "R1", comments: [comment({})] } as unknown as AggregateReview,
          sse,
        )}
        sse={sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("reply-open"));
    const ta = screen.getByTestId("reply-body") as HTMLTextAreaElement;
    ta.focus();
    fireEvent.input(ta, { target: { value: "half typed" } });
    const elsewhere = screen.getByTestId("reply-cancel") as HTMLElement;
    elsewhere.focus(); // reader tabs away without closing the editor

    fire({ event: "lgtm.given", data: {} });
    await tick();

    expect(screen.getByTestId("reply-body")).toBeTruthy(); // still open
    expect(document.activeElement).not.toBe(screen.getByTestId("reply-body"));
  });

  it("keeps an open comment edit and its text across an aggregate notification", async () => {
    // An edit draft is never persisted, so a rebuild used to discard it
    // outright, with no localStorage copy to fall back on.
    const caps = { can_comment: true, editable_comment_ids: ["c1"] };
    const agg = {
      review_id: "R1",
      comments: [comment({})],
      capabilities: caps,
    } as unknown as AggregateReview;
    const { sse, fire } = captureSSE();
    render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={caps as never}
        store={storeFor({ "a.go": line5Diff }, agg, sse)}
        sse={sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("comment-edit"));
    fireEvent.input(screen.getByTestId("edit-body"), { target: { value: "ping, revised" } });

    fire({ event: "lgtm.given", data: {} });
    await tick();
    expect(screen.getByTestId("edit-body")).toHaveValue("ping, revised");
  });

  it("leaves thread DOM in place across an unrelated aggregate notification", async () => {
    const { sse, fire } = captureSSE();
    const agg = { review_id: "R1", comments: [comment({})] } as unknown as AggregateReview;
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff }, agg, sse)}
        sse={sse}
      />
    ));
    await tick();
    const before = container.querySelector('[data-root-id="c1"]');
    expect(before).toBeTruthy();

    fire({ event: "lgtm.given", data: {} });
    await tick();
    expect(container.querySelector('[data-root-id="c1"]')).toBe(before);
  });

  it("opens a composer without rebuilding another line's thread", async () => {
    const twoLines = fd({
      path: "a.go",
      hunks: [
        {
          old_start: 1,
          old_lines: 0,
          new_start: 5,
          new_lines: 2,
          lines: [
            { kind: "add", content: "needs check", old_num: null, new_num: 5 },
            { kind: "add", content: "and this", old_num: null, new_num: 6 },
          ],
        },
      ],
    });
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": twoLines })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    const thread = container.querySelector('[data-root-id="c1"]');
    expect(thread).toBeTruthy();

    fireEvent.click(screen.getByTestId("compose-open-a.go-6"));
    expect(screen.getByTestId("composer-body")).toBeTruthy();
    expect(container.querySelector('[data-root-id="c1"]')).toBe(thread);

    // Moving the composer onto the thread's own line keeps the thread too:
    // the row already exists, so only its composer slot changes.
    fireEvent.click(screen.getByTestId("compose-open-a.go-5"));
    expect(container.querySelector('[data-root-id="c1"]')).toBe(thread);
    expect(container.querySelectorAll('[data-testid="composer-body"]')).toHaveLength(1);
  });

  it("keeps a manual thread collapse across an aggregate notification", async () => {
    const agg = {
      review_id: "R1",
      comments: [comment({})],
      capabilities: canComment,
    } as unknown as AggregateReview;
    const { sse, fire } = captureSSE();
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[comment({})]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": line5Diff }, agg, sse)}
        sse={sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("comment-thread-toggle"));
    expect(container.querySelector(".comment-body")).toBeNull();

    fire({ event: "lgtm.given", data: {} });
    await tick();
    expect(container.querySelector(".comment-body")).toBeNull();
  });
});

// Lines 5..7 added in one hunk: room for a range.
const lines5to7Diff = fd({
  path: "a.go",
  hunks: [
    {
      old_start: 1,
      old_lines: 0,
      new_start: 5,
      new_lines: 3,
      lines: [
        { kind: "add", content: "five", old_num: null, new_num: 5 },
        { kind: "add", content: "six", old_num: null, new_num: 6 },
        { kind: "add", content: "seven", old_num: null, new_num: 7 },
      ],
    },
  ],
});

// jsdom has no PointerEvent; the drag reads only a MouseEvent plus pointerId.
class FakePointerEvent extends MouseEvent {
  pointerId = 1;
  constructor(type: string, init: MouseEventInit = {}) {
    super(type, { bubbles: true, cancelable: true, ...init });
  }
}

describe("DiffViewer line-range selection", () => {
  const rowFor = (container: HTMLElement, n: number) =>
    container.querySelector<HTMLElement>(`tr[data-new-num="${n}"]`)!;
  const selectedLines = (container: HTMLElement) =>
    [...container.querySelectorAll("tr.is-line-selected")].map((tr) =>
      Number(tr.getAttribute("data-new-num")),
    );
  // The overlay row's composer sits right under the given line's row.
  const composerUnder = (container: HTMLElement, n: number) =>
    rowFor(container, n).nextElementSibling?.querySelector('[data-testid="composer-body"]') ?? null;

  // Press line `from`'s trigger, move onto line `to`, release, and deliver
  // the click a real release produces on the trigger.
  function drag(container: HTMLElement, from: number, to: number) {
    const trigger = container.querySelector<HTMLElement>(
      `[data-testid="compose-open-a.go-${from}"]`,
    )!;
    (document as unknown as { elementFromPoint: unknown }).elementFromPoint = () =>
      rowFor(container, to).querySelector("td");
    trigger.dispatchEvent(new FakePointerEvent("pointerdown", { button: 0, clientY: 10 }));
    window.dispatchEvent(new FakePointerEvent("pointermove", { clientY: 50 }));
    const during = selectedLines(container);
    window.dispatchEvent(new FakePointerEvent("pointerup", { clientY: 50 }));
    fireEvent.click(trigger);
    return during;
  }

  afterEach(() => {
    delete (document as unknown as { elementFromPoint?: unknown }).elementFromPoint;
  });

  it("drags across lines, opens the composer under the last one, and posts a range anchor", async () => {
    const fetchMock = vi.fn(() =>
      Promise.resolve(
        new Response(JSON.stringify({ comments: [], capabilities: canComment }), {
          status: 200,
          headers: { ETag: '"e2"', "content-type": "application/json" },
        }),
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": lines5to7Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    // Highlighted live while dragging, and still while the composer is open.
    expect(drag(container, 5, 7)).toEqual([5, 6, 7]);
    expect(selectedLines(container)).toEqual([5, 6, 7]);
    // One composer, under line 7 (the trailing click opened no second one).
    expect(container.querySelectorAll('[data-testid="composer-body"]')).toHaveLength(1);
    expect(composerUnder(container, 7)).toBeTruthy();
    await tick();
    expect(document.activeElement).toBe(composerUnder(container, 7));

    fireEvent.input(screen.getByTestId("composer-body"), { target: { value: "this block" } });
    fireEvent.click(screen.getByTestId("composer-submit"));
    await tick();
    const [, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(JSON.parse(init.body as string).ops[0].anchor).toEqual({
      kind: "range",
      file: "a.go",
      start_line: 5,
      end_line: 7,
      commit_sha: "t",
    });
  });

  it("orders an upward drag", async () => {
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": lines5to7Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    drag(container, 7, 6);
    expect(selectedLines(container)).toEqual([6, 7]);
    expect(composerUnder(container, 7)).toBeTruthy();
  });

  it("clears the selection when Escape cancels the composer", async () => {
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": lines5to7Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    drag(container, 5, 6);
    fireEvent.keyDown(screen.getByTestId("composer-body"), { key: "Escape" });
    expect(screen.queryByTestId("composer-body")).toBeNull();
    expect(selectedLines(container)).toEqual([]);
  });

  it("keeps a plain click a single-line comment", async () => {
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": lines5to7Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    drag(container, 6, 6);
    expect(selectedLines(container)).toEqual([6]);
    expect(composerUnder(container, 6)).toBeTruthy();
  });

  it("extends the open composer's selection on shift-click and carries its draft", async () => {
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": lines5to7Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    fireEvent.click(screen.getByTestId("compose-open-a.go-5"));
    fireEvent.input(screen.getByTestId("composer-body"), { target: { value: "half typed" } });
    fireEvent.click(screen.getByTestId("compose-open-a.go-7"), { shiftKey: true });
    expect(selectedLines(container)).toEqual([5, 6, 7]);
    const body = composerUnder(container, 7) as HTMLTextAreaElement;
    expect(body).toBeTruthy();
    expect(body.value).toBe("half typed");
    // Shift-click back inside the span shrinks it from the same start.
    fireEvent.click(screen.getByTestId("compose-open-a.go-6"), { shiftKey: true });
    expect(selectedLines(container)).toEqual([5, 6]);
  });

  it("renders a range thread under its last line and marks its span", async () => {
    const rangeThread = comment({
      anchor: { kind: "range", commit_sha: "sha", file: "a.go", start_line: 5, end_line: 7 },
      display: { status: "active", file: "a.go", start_line: 5, end_line: 7 },
    });
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[rangeThread]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": lines5to7Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    const marked = [...container.querySelectorAll("tr.in-thread-span")].map((tr) =>
      Number(tr.getAttribute("data-new-num")),
    );
    expect(marked).toEqual([5, 6, 7]);
    expect(
      rowFor(container, 7).nextElementSibling?.querySelector('[data-root-id="c1"]'),
    ).toBeTruthy();
    expect(rowFor(container, 5).nextElementSibling?.classList.contains("diff-overlay-row")).toBe(
      false,
    );
    expect(container.querySelector('[data-root-id="c1"]')?.textContent).toContain("Lines 5-7");
  });

  it("keeps PR-synced inline comments to single lines", async () => {
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[]}
        capabilities={
          { can_comment: false, can_comment_pr_inline: true, is_pr_synced: true } as never
        }
        store={storeFor({ "a.go": lines5to7Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    drag(container, 5, 7);
    expect(selectedLines(container)).toEqual([5]);
    expect(composerUnder(container, 5)).toBeTruthy();
    expect(screen.getByTestId("compose-open-a.go-5").getAttribute("title")).toBe(
      "Comment on this line",
    );
  });

  it("highlights a thread's lines while the reader is in its card", async () => {
    const rangeComment = comment({
      anchor: { kind: "range", commit_sha: "t", file: "a.go", start_line: 5, end_line: 7 },
      display: { status: "active", file: "a.go", start_line: 5, end_line: 7 },
    });
    const { container } = render(() => (
      <DiffViewer
        {...base}
        comments={[rangeComment]}
        capabilities={canComment as never}
        store={storeFor({ "a.go": lines5to7Diff })}
        sse={captureSSE().sse}
      />
    ));
    await tick();
    expect(selectedLines(container)).toEqual([]);
    screen.getByTestId("comment-thread").dispatchEvent(new FakePointerEvent("pointerdown"));
    await tick();
    expect(selectedLines(container)).toEqual([5, 6, 7]);
    // A press anywhere outside a thread card clears it.
    document.body.dispatchEvent(new FakePointerEvent("pointerdown"));
    await tick();
    expect(selectedLines(container)).toEqual([]);
  });
});

describe("DiffViewer Markdown preview default", () => {
  const readme = fd({
    path: "README.md",
    hunks: [
      {
        old_start: 1,
        old_lines: 0,
        new_start: 5,
        new_lines: 1,
        lines: [{ kind: "add", content: "# Hi", old_num: null, new_num: 5 }],
      },
    ],
  });
  const mdFiles = [
    { path: "README.md", old_path: null, status: "modified" as const, binary: false },
  ];
  const onReadme = (over: Partial<Comment>) =>
    comment({
      anchor: { kind: "line", commit_sha: "sha", file: "README.md", start_line: 5, end_line: 5 },
      display: { status: "active", file: "README.md", start_line: 5, end_line: 5 },
      ...over,
    });
  // The file diff as storeFor serves it, plus the rendered Markdown the
  // Preview tab loads (/blob/...?render=markdown).
  function mdStore(): Store {
    return createStore({
      fetcher: (url) => {
        const u = new URL(url, "http://x");
        const body =
          u.searchParams.get("render") === "markdown"
            ? { html: "<h1>Hi</h1>" }
            : u.searchParams.get("file") === "README.md"
              ? readme
              : null;
        return Promise.resolve(
          new Response(JSON.stringify(body), {
            status: 200,
            headers: { ETag: '"e"', "content-type": "application/json" },
          }),
        );
      },
      sse: captureSSE().sse,
    });
  }
  const renderViewer = (comments: Comment[]) =>
    render(() => (
      <DiffViewer
        {...base}
        files={mdFiles}
        comments={comments}
        capabilities={canComment as never}
        store={mdStore()}
        sse={captureSSE().sse}
      />
    ));

  it("opens a Markdown file rendered", async () => {
    renderViewer([]);
    await waitFor(() =>
      expect(screen.getByTestId("diff-md-preview").querySelector("article h1")?.textContent).toBe(
        "Hi",
      ),
    );
    expect(screen.getByTestId("diff-md-preview-tab").getAttribute("aria-pressed")).toBe("true");
    expect(document.querySelector(".diff-table")).toBeNull();
  });

  it("opens a Markdown file with an open thread on its diff", async () => {
    renderViewer([onReadme({ comment_id: "c1" })]);
    await waitFor(() => expect(screen.getByTestId("comment-thread")).toBeTruthy());
    expect(screen.queryByTestId("diff-md-preview")).toBeNull();
    expect(screen.getByTestId("diff-md-diff-tab").getAttribute("aria-pressed")).toBe("true");
  });

  it("switches a previewed file to its diff when a thread jump targets it", async () => {
    if (!Element.prototype.scrollIntoView) {
      Element.prototype.scrollIntoView = () => {};
    }
    vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
    // A resolved thread leaves the file on Preview.
    renderViewer([onReadme({ comment_id: "c1", thread: { resolved: true } })]);
    await waitFor(() => expect(screen.getByTestId("diff-md-preview")).toBeTruthy());
    const link = document.createElement("a");
    link.setAttribute("href", "#comment-c1");
    link.addEventListener("click", (e) => e.preventDefault());
    document.body.appendChild(link);
    fireEvent.click(link);
    await waitFor(() => expect(document.querySelector('[data-root-id="c1"]')).not.toBeNull());
    expect(screen.queryByTestId("diff-md-preview")).toBeNull();
    document.body.removeChild(link);
  });
});
