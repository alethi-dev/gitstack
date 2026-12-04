import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";
import { createSignal } from "solid-js";

import { ThreadNav, openThreadOrder } from "./threadNav";
import { groupThreads, placeThreads, type CommentThread } from "./comments";
import type { Comment } from "../shared/api-types";

afterEach(() => cleanup());

function comment(
  id: string,
  opts: Partial<Comment> & { file?: string; line?: number } = {},
): Comment {
  const inline = opts.file !== undefined;
  return {
    comment_id: id,
    review_id: "R5",
    author: { ulid: "u", handle: "dana", name: "dana", avatar_url: "" },
    body: id,
    body_html: id,
    anchor: inline
      ? { kind: "line", file: opts.file, start_line: opts.line, end_line: opts.line }
      : { kind: "review" },
    display: inline
      ? { status: "active", file: opts.file, start_line: opts.line, end_line: opts.line }
      : undefined,
    thread: opts.thread ?? { resolved: false },
    created_at: "2026-07-01T00:00:00Z",
    edited: false,
  } as unknown as Comment;
}

describe("openThreadOrder", () => {
  it("orders review-wide threads first, then inline by file order and line, skipping resolved", () => {
    const placed = placeThreads(
      groupThreads([
        comment("b-20", { file: "b.go", line: 20 }),
        comment("a-9", { file: "a.go", line: 9 }),
        comment("wide"),
        comment("b-3", { file: "b.go", line: 3 }),
        comment("done", { file: "a.go", line: 1, thread: { resolved: true } }),
      ]),
    );
    expect(openThreadOrder(placed, ["a.go", "b.go"]).map((t) => t.rootId)).toEqual([
      "wide",
      "a-9",
      "b-3",
      "b-20",
    ]);
  });
});

function threads(ids: string[]): CommentThread[] {
  return ids.map((id) => ({
    rootId: id,
    comments: [],
    file: null,
    side: "new" as const,
    startLine: null,
    endLine: null,
    inline: false,
  }));
}

describe("ThreadNav", () => {
  it("renders nothing with no open threads", () => {
    const { container } = render(() => <ThreadNav threads={() => []} onJump={() => {}} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("counts before the first jump, then tracks the position through next and previous", () => {
    const onJump = vi.fn();
    render(() => <ThreadNav threads={() => threads(["t1", "t2", "t3"])} onJump={onJump} />);
    const label = screen.getByTestId("thread-nav-label");
    expect(label.querySelector(".bw-full")).toHaveTextContent("3 open");
    expect(label.querySelector(".bw-short")).toHaveTextContent("3");

    fireEvent.click(screen.getByTestId("thread-next"));
    expect(onJump).toHaveBeenLastCalledWith("t1");
    expect(label.querySelector(".bw-full")).toHaveTextContent("1 of 3 open");
    expect(label.querySelector(".bw-short")).toHaveTextContent("1/3");

    fireEvent.click(screen.getByTestId("thread-prev"));
    expect(onJump).toHaveBeenLastCalledWith("t3");
    expect(label.querySelector(".bw-full")).toHaveTextContent("3 of 3 open");
  });

  it("binds n and p, but not while typing or with a modifier", () => {
    const onJump = vi.fn();
    render(() => (
      <>
        <textarea data-testid="box" />
        <ThreadNav threads={() => threads(["t1", "t2"])} onJump={onJump} />
      </>
    ));
    fireEvent.keyDown(window, { key: "n" });
    expect(onJump).toHaveBeenLastCalledWith("t1");
    fireEvent.keyDown(window, { key: "n" });
    expect(onJump).toHaveBeenLastCalledWith("t2");
    fireEvent.keyDown(window, { key: "p" });
    expect(onJump).toHaveBeenLastCalledWith("t1");

    onJump.mockClear();
    fireEvent.keyDown(screen.getByTestId("box"), { key: "n" });
    fireEvent.keyDown(window, { key: "n", metaKey: true });
    expect(onJump).not.toHaveBeenCalled();
  });

  it("keeps its place when the thread list changes around the current thread", () => {
    const [list, setList] = createSignal(threads(["t1", "t2", "t3"]));
    render(() => <ThreadNav threads={list} onJump={() => {}} />);
    fireEvent.click(screen.getByTestId("thread-next"));
    fireEvent.click(screen.getByTestId("thread-next"));
    const label = screen.getByTestId("thread-nav-label");
    expect(label.querySelector(".bw-short")).toHaveTextContent("2/3");
    setList(threads(["t2", "t3"])); // t1 resolved
    expect(label.querySelector(".bw-short")).toHaveTextContent("1/2");
  });
});
