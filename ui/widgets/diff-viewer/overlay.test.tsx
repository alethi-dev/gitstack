import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import { CommentThreadView, OutdatedBucket, type ThreadInteractionProps } from "./overlay";
import { createThreadUIState } from "./threadState";
import { createCaretMemory } from "./caretMemory";
import type { CommentThread } from "./comments";
import type { Comment } from "../shared/api-types";

function comment(over: Partial<Comment>): Comment {
  return {
    comment_id: "c1",
    review_id: "R1",
    author: { ulid: "u", handle: "alice", name: "Alice", avatar_url: "" },
    body: "needs a nil check",
    body_html: "<p>needs a <strong>nil</strong> check</p>",
    anchor: { kind: "line", commit_sha: "sha", file: "f.go", start_line: 3, end_line: 3 },
    thread: { resolved: false },
    created_at: "2026-05-22T00:00:00Z",
    edited: false,
    ...over,
  };
}

function thread(over: Partial<CommentThread> = {}): CommentThread {
  return {
    rootId: "c1",
    comments: [comment({})],
    file: "f.go",
    side: "new",
    startLine: 3,
    endLine: 3,
    inline: true,
    ...over,
  };
}

// CommentThreadView is controlled: the DiffViewer owns the collapse/reply
// state. Thread pairs it with its own state instance so these render-shape
// tests read like the single-thread case they are. The state itself is
// covered by threadState.test.ts.
function Thread(props: { thread: CommentThread; interactions?: ThreadInteractionProps }) {
  const ui = createThreadUIState(() => [props.thread]);
  return <CommentThreadView thread={props.thread} ui={ui} interactions={props.interactions} />;
}

afterEach(() => cleanup());

describe("CommentThreadView", () => {
  it("renders body_html via innerHTML (server-sanitized), not escaped text", () => {
    const { getByTestId } = render(() => <Thread thread={thread()} />);
    const body = getByTestId("comment-thread").querySelector(".comment-body")!;
    // The <strong> survives as a real element — proof it was set as HTML.
    expect(body.querySelector("strong")?.textContent).toBe("nil");
    // htmx stays out of it: a link in a comment is never boosted.
    expect(body.getAttribute("hx-boost")).toBe("false");
    expect(body.hasAttribute("hx-disable")).toBe(true);
  });

  it("renders the author handle and tags the root id", () => {
    const { getByTestId } = render(() => <Thread thread={thread()} />);
    const el = getByTestId("comment-thread");
    expect(el.getAttribute("data-root-id")).toBe("c1");
    expect(el.textContent).toContain("alice");
    expect(getByTestId("comment-thread-toggle").textContent).not.toContain("alice");
    expect(el.querySelectorAll(".comment-author")).toHaveLength(1);
    expect(el.querySelector(".comment-time")?.getAttribute("datetime")).toBe(
      "2026-05-22T00:00:00Z",
    );
  });

  it("labels an integration's comment as a bot, and only it", () => {
    const bot = thread({
      comments: [
        comment({
          author: {
            ulid: "i",
            handle: "Buildkite acme/api",
            name: "Buildkite acme/api",
            avatar_url: "",
            bot: true,
          },
        }),
      ],
    });
    const { getByTestId } = render(() => <Thread thread={bot} />);
    expect(getByTestId("comment-bot").textContent).toBe("bot");
    cleanup();
    const person = render(() => <Thread thread={thread()} />);
    expect(person.queryByTestId("comment-bot")).toBeNull();
  });

  it("renders the author avatar image when avatar_url is set", () => {
    const t = thread({
      comments: [
        comment({
          author: {
            ulid: "u",
            handle: "alice",
            name: "Alice",
            avatar_url: "https://avatars.githubusercontent.com/u/1?v=4",
          },
        }),
      ],
    });
    const { getByTestId } = render(() => <Thread thread={t} />);
    const img = getByTestId("comment-thread").querySelector(
      ".comment-avatar img",
    ) as HTMLImageElement | null;
    expect(img).toBeTruthy();
    expect(img!.getAttribute("src")).toBe("https://avatars.githubusercontent.com/u/1?v=4");
  });

  it("falls back to the author initial when there is no avatar_url", () => {
    const { getByTestId } = render(() => <Thread thread={thread()} />);
    const avatar = getByTestId("comment-thread").querySelector(".comment-avatar")!;
    expect(avatar.querySelector("img")).toBeNull();
    expect(avatar.textContent).toBe("A");
  });

  it("renders replies in order", () => {
    const t = thread({
      comments: [
        comment({ comment_id: "c1" }),
        comment({ comment_id: "c2", parent_id: "c1", body_html: "<p>reply</p>" }),
      ],
    });
    const { getByTestId } = render(() => <Thread thread={t} />);
    const ids = Array.from(getByTestId("comment-thread").querySelectorAll(".comment")).map((c) =>
      c.getAttribute("data-comment-id"),
    );
    expect(ids).toEqual(["c1", "c2"]);
    expect(getByTestId("comment-thread").querySelector(".comment-thread-count")!.textContent).toBe(
      "2 comments",
    );
  });

  it("collapses and expands a thread from its header", () => {
    const { getByTestId } = render(() => <Thread thread={thread()} />);
    expect(getByTestId("comment-thread").querySelector(".comment-body")).toBeTruthy();
    fireEvent.click(getByTestId("comment-thread-toggle"));
    expect(getByTestId("comment-thread").querySelector(".comment-body")).toBeNull();
    fireEvent.click(getByTestId("comment-thread-toggle"));
    expect(getByTestId("comment-thread").querySelector(".comment-body")).toBeTruthy();
  });

  it("folds and unfolds from anywhere on its header, not just the chevron", () => {
    const { getByTestId } = render(() => <Thread thread={thread()} />);
    const card = getByTestId("comment-thread");
    fireEvent.click(card.querySelector(".comment-thread-title")!);
    expect(card.querySelector(".comment-body")).toBeNull();
    fireEvent.click(card.querySelector(".comment-thread-count")!);
    expect(card.querySelector(".comment-body")).toBeTruthy();
  });

  it("starts resolved threads minimized", () => {
    const t = thread({
      comments: [comment({ thread: { resolved: true } })],
    });
    const { getByTestId } = render(() => <Thread thread={t} />);
    expect(getByTestId("comment-thread").getAttribute("data-resolved")).toBe("true");
    expect(getByTestId("comment-thread").querySelector(".comment-body")).toBeNull();
  });

  it("opens and cancels a reply only when the user asks for it", () => {
    const interactions = {
      ctx: { repo: "acme/foo", reviewId: "R1", patchset: 1 },
      patchsetNum: 1,
      caps: { can_comment: true },
      mutate: async () => undefined,
      caret: createCaretMemory(),
    };
    render(() => <Thread thread={thread()} interactions={interactions} />);
    expect(screen.queryByTestId("reply")).toBeNull();
    fireEvent.click(screen.getByTestId("reply-open"));
    expect(screen.queryByTestId("reply")).toBeTruthy();
    fireEvent.click(screen.getByTestId("reply-cancel"));
    expect(screen.queryByTestId("reply")).toBeNull();
  });
});

describe("CommentThreadView card header", () => {
  const ix = (caps = {}) => ({
    ctx: { repo: "acme/foo", reviewId: "R1", patchset: 1 },
    patchsetNum: 1,
    caps: { can_comment: true, resolvable_thread_ids: ["c1"], ...caps },
    mutate: async () => undefined,
    caret: createCaretMemory(),
  });
  const head = () => screen.getByTestId("comment-thread").querySelector(".comment-thread-head")!;

  it("reads Open, the line, the count, a Resolve action, and one chevron", () => {
    render(() => <Thread thread={thread()} interactions={ix()} />);
    expect(screen.getByTestId("comment-thread-state").textContent).toBe("Open");
    expect(head().querySelector(".comment-thread-title")!.textContent).toBe("Line 3");
    expect(head().querySelector(".comment-thread-count")!.textContent).toBe("1 comment");
    expect(screen.getByTestId("thread-resolve-toggle").textContent).toBe("Resolve");
    const toggle = screen.getByTestId("comment-thread-toggle");
    expect(toggle).toHaveProperty("tagName", "BUTTON");
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(toggle.getAttribute("aria-label")).toBe("Collapse thread");
    expect(head().querySelectorAll("button[data-testid='comment-thread-toggle']")).toHaveLength(1);
    expect(screen.queryByTestId("comment-thread-preview")).toBeNull();
  });

  it("names review-level threads Whole review and line ranges Lines a-b", () => {
    const { unmount } = render(() => (
      <Thread
        thread={thread({
          inline: false,
          file: null,
          startLine: null,
          comments: [comment({ anchor: { kind: "review" } })],
        })}
      />
    ));
    expect(head().querySelector(".comment-thread-title")!.textContent).toBe("Whole review");
    unmount();
    render(() => (
      <Thread
        thread={thread({
          comments: [
            comment({
              display: { status: "active", file: "f.go", start_line: 3, end_line: 6 },
            } as Partial<Comment>),
          ],
        })}
      />
    ));
    expect(head().querySelector(".comment-thread-title")!.textContent).toBe("Lines 3-6");
  });

  it("folds to a one-line preview, and a folded resolved card drops its action", () => {
    const t = thread({
      comments: [
        comment({ thread: { resolved: true }, body: "**nit**: name the `input`\n\nmore" }),
      ],
    });
    render(() => <Thread thread={t} interactions={ix({ reopenable_thread_ids: ["c1"] })} />);
    expect(screen.getByTestId("comment-thread-state").textContent).toBe("Resolved");
    expect(screen.getByTestId("comment-thread-preview").textContent).toBe(
      "alice: nit: name the input",
    );
    expect(screen.queryByTestId("thread-resolve-toggle")).toBeNull();
    const toggle = screen.getByTestId("comment-thread-toggle");
    expect(toggle.getAttribute("aria-label")).toBe("Expand thread");
    fireEvent.click(toggle);
    expect(screen.getByTestId("thread-resolve-toggle").textContent).toBe("Reopen");
    expect(screen.queryByTestId("comment-thread-preview")).toBeNull();
  });

  it("opens the Reply editor from the Reply... field and focuses it", async () => {
    render(() => <Thread thread={thread()} interactions={ix()} />);
    const field = screen.getByTestId("reply-open");
    expect(field.textContent).toBe("Reply...");
    fireEvent.click(field);
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId("reply-body")));
  });
});

describe("CommentThreadView PR-synced reply", () => {
  const interactions = (over = {}) => ({
    ctx: { repo: "acme/foo", reviewId: "R1", patchset: 1 },
    patchsetNum: 1,
    caps: { can_comment: false, can_comment_pr_inline: true },
    mutate: async () => undefined,
    caret: createCaretMemory(),
    ...over,
  });

  it("shows Reply when can_comment_pr_inline is set even though can_comment is false", () => {
    render(() => <Thread thread={thread({ rootId: "gh-rc-1" })} interactions={interactions()} />);
    expect(screen.getByTestId("reply-open")).toBeTruthy();
  });

  it("hides Reply on synced conversation/review threads (only gh-rc inline threads are repliable)", () => {
    render(() => <Thread thread={thread({ rootId: "gh-conv-7" })} interactions={interactions()} />);
    expect(screen.queryByTestId("reply-open")).toBeNull();
  });

  it("routes a reply through onReplySubmitOverride with the thread root id", async () => {
    const override = vi.fn().mockResolvedValue(undefined);
    render(() => (
      <Thread
        thread={thread({ rootId: "gh-rc-1" })}
        interactions={interactions({ onReplySubmitOverride: override })}
      />
    ));
    fireEvent.click(screen.getByTestId("reply-open"));
    fireEvent.input(screen.getByTestId("reply-body"), { target: { value: "on it" } });
    fireEvent.click(screen.getByTestId("reply-submit"));
    await waitFor(() => expect(override).toHaveBeenCalledWith("gh-rc-1", "on it"));
  });
});

describe("OutdatedBucket", () => {
  it("lists outdated threads and is empty-safe", () => {
    const outdated = [thread({ rootId: "c9", inline: false, file: null, startLine: null })];
    const { container } = render(() => (
      <OutdatedBucket threads={outdated} ui={createThreadUIState(() => outdated)} />
    ));
    expect(container.querySelectorAll(".comment-thread")).toHaveLength(1);
  });

  it("renders nothing when there are no outdated threads", () => {
    const { container } = render(() => (
      <OutdatedBucket threads={[]} ui={createThreadUIState(() => [])} />
    ));
    expect(container.querySelector('[data-testid="outdated-bucket"]')).toBeNull();
  });
});

describe("CommentThreadView, hidden comments", () => {
  it("folds a hidden comment served with no body to a Hidden row", () => {
    const hidden = comment({ hidden: true, body: "", body_html: "" });
    render(() => <Thread thread={thread({ comments: [hidden] })} />);
    expect(screen.getByTestId("comment-hidden").textContent).toContain("Hidden");
    expect(screen.queryByTestId("comment-reveal")).toBeNull();
    expect(screen.queryByText("alice")).toBeNull();
  });

  it("lets a maintainer, who is served the body, show it", () => {
    render(() => <Thread thread={thread({ comments: [comment({ hidden: true })] })} />);
    expect(document.querySelector(".comment-body")).toBeNull();
    fireEvent.click(screen.getByTestId("comment-reveal"));
    expect(document.querySelector(".comment-body")?.innerHTML).toContain("<strong>nil</strong>");
    expect(screen.getByText("hidden")).not.toBeNull();
  });
});
