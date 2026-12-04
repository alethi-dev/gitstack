import { describe, expect, it } from "vitest";
import { createRoot, createSignal } from "solid-js";
import { createThreadUIState } from "./threadState";
import type { CommentThread } from "./comments";
import type { Comment } from "../shared/api-types";

// Effects are queued, not synchronous; let the pending flush land.
const tick = () => new Promise((r) => setTimeout(r, 0));

function comment(over: Partial<Comment> = {}): Comment {
  return {
    comment_id: "c1",
    review_id: "R1",
    author: { ulid: "u", handle: "alice", name: "Alice", avatar_url: "" },
    body: "needs a nil check",
    body_html: "<p>needs a nil check</p>",
    anchor: { kind: "line", commit_sha: "sha", file: "f.go", start_line: 3, end_line: 3 },
    thread: { resolved: false },
    created_at: "2026-05-22T00:00:00Z",
    edited: false,
    ...over,
  };
}

function thread(rootId: string, resolved = false): CommentThread {
  return {
    rootId,
    comments: [comment({ comment_id: rootId, thread: { resolved } })],
    file: "f.go",
    side: "new",
    startLine: 3,
    endLine: 3,
    inline: true,
  };
}

describe("createThreadUIState", () => {
  it("defaults to collapsed exactly when the thread is resolved", () =>
    createRoot((dispose) => {
      const state = createThreadUIState(() => [thread("c1"), thread("c2", true)]);
      expect(state.collapsed(thread("c1"))).toBe(false);
      expect(state.collapsed(thread("c2", true))).toBe(true);
      dispose();
    }));

  it("keeps collapse and reply state keyed by root id across rebuilt thread objects", () =>
    createRoot((dispose) => {
      // groupThreads allocates brand-new objects on every aggregate
      // notification. The state must follow the root id, not the object.
      const [threads, setThreads] = createSignal([thread("c1")]);
      const state = createThreadUIState(threads);

      state.toggleCollapsed(thread("c1"));
      state.setReplying(thread("c1"), true);

      setThreads([thread("c1")]); // same thread, fresh object
      const rebuilt = threads()[0];
      expect(state.collapsed(rebuilt)).toBe(true);
      expect(state.replying(rebuilt)).toBe(true);
      dispose();
    }));

  it("toggles collapse from the resolved-derived default", () =>
    createRoot((dispose) => {
      const resolved = thread("c1", true);
      const state = createThreadUIState(() => [resolved]);
      expect(state.collapsed(resolved)).toBe(true);
      state.toggleCollapsed(resolved);
      expect(state.collapsed(resolved)).toBe(false);
      dispose();
    }));

  it("minimizes a thread and drops its reply editor when it becomes resolved", async () =>
    createRoot(async (dispose) => {
      const [threads, setThreads] = createSignal([thread("c1")]);
      const state = createThreadUIState(threads);
      await tick();
      state.setReplying(threads()[0], true);
      // Record an explicit "expanded" first, so the assertion below cannot be
      // satisfied by the resolved-derived default alone.
      state.toggleCollapsed(threads()[0]);
      state.toggleCollapsed(threads()[0]);
      expect(state.collapsed(threads()[0])).toBe(false);

      setThreads([thread("c1", true)]);
      await tick();

      expect(state.collapsed(threads()[0])).toBe(true);
      expect(state.replying(threads()[0])).toBe(false);
      dispose();
    }));

  it("keeps an edit form and its text keyed by comment id", () =>
    createRoot((dispose) => {
      const state = createThreadUIState(() => [thread("c1")]);
      expect(state.editing("c1")).toBe(false);
      expect(state.editDraft("c1")).toBe("");

      state.openEdit("c1", "original");
      expect(state.editing("c1")).toBe(true);
      expect(state.editDraft("c1")).toBe("original");

      state.setEditDraft("c1", "original, revised");
      expect(state.editDraft("c1")).toBe("original, revised");
      expect(state.editing("c2")).toBe(false); // scoped to the one comment

      state.closeEdit("c1");
      expect(state.editing("c1")).toBe(false);
      expect(state.editDraft("c1")).toBe("");
      dispose();
    }));

  it("does not treat a thread that first appears resolved as a transition", async () =>
    createRoot(async (dispose) => {
      const [threads, setThreads] = createSignal([thread("c1")]);
      const state = createThreadUIState(threads);
      await tick();

      setThreads([thread("c1"), thread("c2", true)]);
      await tick();

      // c2 renders collapsed by default, but no explicit choice was recorded:
      // expanding it must stick.
      const c2 = threads()[1];
      expect(state.collapsed(c2)).toBe(true);
      state.toggleCollapsed(c2);
      expect(state.collapsed(c2)).toBe(false);
      dispose();
    }));
});
