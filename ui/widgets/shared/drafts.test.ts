import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  clear,
  flush,
  keyForCompose,
  keyForReply,
  listForReview,
  load,
  resetDraftIndex,
  save,
} from "./drafts";
import { subscribeDraftChanged } from "./draftBus";
import type { Draft } from "./api-types";

function replyDraft(key: string, body = "x"): Draft {
  return {
    key,
    kind: "reply",
    repo: "r",
    reviewId: "R1",
    patchsetNum: 1,
    replyToCommentId: "c",
    body,
    savedAt: 0,
  };
}
function composeDraft(key: string, body = "x"): Draft {
  return {
    key,
    kind: "compose",
    repo: "acme/foo",
    reviewId: "R5",
    patchsetNum: 3,
    anchor: { kind: "line", file: "f.go", start_line: 1, end_line: 1, commit_sha: "s" },
    body,
    savedAt: 0,
  };
}

beforeEach(() => {
  localStorage.clear();
  resetDraftIndex();
  vi.useFakeTimers();
});

describe("drafts key scheme", () => {
  it("compose key encodes v1, repo, review, patchset, anchor", () => {
    const k = keyForCompose("acme/foo", "R5", 3, {
      kind: "line",
      file: "foo.go",
      start_line: 42,
      end_line: 42,
      commit_sha: "abc",
    });
    expect(k).toBe("gs:draft:v1:acme/foo:R5:3:compose:abc:foo.go:42-42");
  });

  it("reply key encodes v1, repo, review, patchset, root comment id", () => {
    const k = keyForReply("acme/foo", "R5", 3, "01ABCROOT");
    expect(k).toBe("gs:draft:v1:acme/foo:R5:3:reply:01ABCROOT");
  });
});

describe("drafts.save debounce", () => {
  it("does not write to localStorage until 200ms elapse", () => {
    const k = keyForReply("r", "R1", 1, "c");
    save(k, replyDraft(k, "hi"));
    expect(localStorage.getItem(k)).toBeNull();
    vi.advanceTimersByTime(199);
    expect(localStorage.getItem(k)).toBeNull();
    vi.advanceTimersByTime(1);
    expect(localStorage.getItem(k)).not.toBeNull();
  });

  it("coalesces multiple saves within 200ms into one write", () => {
    const k = keyForReply("r", "R1", 1, "c");
    save(k, replyDraft(k, "a"));
    save(k, replyDraft(k, "ab"));
    save(k, replyDraft(k, "abc"));
    vi.advanceTimersByTime(200);
    expect(JSON.parse(localStorage.getItem(k)!).body).toBe("abc");
  });
});

describe("drafts.load and drafts.clear", () => {
  it("load returns null when key absent", () => {
    expect(load("gs:draft:v1:none")).toBeNull();
  });

  it("load returns the saved draft after debounce flush", () => {
    const k = keyForReply("r", "R1", 1, "c");
    save(k, replyDraft(k, "hi"));
    vi.advanceTimersByTime(200);
    expect(load(k)?.body).toBe("hi");
  });

  it("clear removes the key and cancels any pending debounced write", () => {
    const k = keyForReply("r", "R1", 1, "c");
    save(k, replyDraft(k, "hi"));
    clear(k);
    vi.advanceTimersByTime(200);
    expect(localStorage.getItem(k)).toBeNull();
  });
});

describe("drafts.flush", () => {
  it("load returns the newest text while the write is still debounced", () => {
    const k = keyForReply("r", "R1", 1, "c");
    save(k, replyDraft(k, "half typ"));
    expect(localStorage.getItem(k)).toBeNull();
    expect(load(k)?.body).toBe("half typ");
    vi.advanceTimersByTime(200);
  });

  it("writes every debounced draft at once and cancels the pending timers", () => {
    const a = keyForReply("r", "R1", 1, "ca");
    const b = keyForReply("r", "R1", 1, "cb");
    save(a, replyDraft(a, "one"));
    save(b, replyDraft(b, "two"));
    flush();
    expect(JSON.parse(localStorage.getItem(a)!).body).toBe("one");
    expect(JSON.parse(localStorage.getItem(b)!).body).toBe("two");
    localStorage.clear();
    vi.advanceTimersByTime(200);
    expect(localStorage.getItem(a)).toBeNull();
  });

  it("flushes on pagehide, so text typed inside the debounce survives a reload", () => {
    const k = keyForReply("r", "R1", 1, "c");
    save(k, replyDraft(k, "survive me"));
    expect(localStorage.getItem(k)).toBeNull();
    window.dispatchEvent(new Event("pagehide"));
    expect(JSON.parse(localStorage.getItem(k)!).body).toBe("survive me");
    vi.advanceTimersByTime(200);
  });
});

describe("drafts change notifications", () => {
  it("save emits draftChanged (scoped to the key's repo+review) after the flush", () => {
    const k = keyForReply("acme/foo", "R5", 3, "c");
    const fn = vi.fn();
    subscribeDraftChanged("acme/foo", "R5", fn);
    save(k, replyDraft(k, "hi"));
    expect(fn).not.toHaveBeenCalled(); // not until the debounce flush
    vi.advanceTimersByTime(200);
    expect(fn).toHaveBeenCalledOnce();
  });

  it("clear emits draftChanged immediately", () => {
    const k = keyForReply("acme/foo", "R5", 3, "c");
    const fn = vi.fn();
    subscribeDraftChanged("acme/foo", "R5", fn);
    clear(k);
    expect(fn).toHaveBeenCalledOnce();
  });
});

describe("drafts.listForReview", () => {
  it("returns every draft matching (repo, reviewId, patchset) and skips others", () => {
    const a = keyForReply("acme/foo", "R5", 3, "c_a");
    const b = keyForCompose("acme/foo", "R5", 3, {
      kind: "line",
      file: "f.go",
      start_line: 1,
      end_line: 1,
      commit_sha: "s",
    });
    const c = keyForReply("acme/foo", "R5", 2, "c_old");
    const d = keyForReply("other/bar", "R5", 3, "c_x");
    save(a, replyDraft(a));
    save(b, composeDraft(b));
    save(c, replyDraft(c));
    save(d, replyDraft(d));
    vi.advanceTimersByTime(200);
    const got = listForReview("acme/foo", "R5", 3)
      .map((x) => x.key)
      .sort();
    expect(got).toEqual([a, b].sort());
  });
});

describe("drafts.listForReview index (#283)", () => {
  const k = (id: string) => keyForReply("acme/foo", "R5", 3, id);
  const draftFor = (key: string, body = "x"): Draft => ({
    ...replyDraft(key, body),
    repo: "acme/foo",
    reviewId: "R5",
    patchsetNum: 3,
  });

  it("scans storage once, then answers from memory as drafts save and clear", () => {
    // Drafts persisted by an earlier page load are found by the first scan.
    localStorage.setItem(k("old"), JSON.stringify(draftFor(k("old"), "from before")));
    expect(listForReview("acme/foo", "R5", 3).map((d) => d.body)).toEqual(["from before"]);

    const keySpy = vi.spyOn(Storage.prototype, "key");
    const getSpy = vi.spyOn(Storage.prototype, "getItem");
    save(k("new"), draftFor(k("new"), "typed"));
    vi.advanceTimersByTime(200);
    expect(
      listForReview("acme/foo", "R5", 3)
        .map((d) => d.body)
        .sort(),
    ).toEqual(["from before", "typed"]);
    clear(k("old"));
    expect(listForReview("acme/foo", "R5", 3).map((d) => d.body)).toEqual(["typed"]);
    expect(keySpy).not.toHaveBeenCalled();
    expect(getSpy).not.toHaveBeenCalled();
    keySpy.mockRestore();
    getSpy.mockRestore();
  });

  it("reports a persisted draft's newer debounced text", () => {
    save(k("a"), draftFor(k("a"), "first"));
    vi.advanceTimersByTime(200);
    save(k("a"), draftFor(k("a"), "first and more"));
    expect(listForReview("acme/foo", "R5", 3).map((d) => d.body)).toEqual(["first and more"]);
    vi.advanceTimersByTime(200);
  });

  it("mirrors another tab's writes and nudges the draft count", () => {
    expect(listForReview("acme/foo", "R5", 3)).toEqual([]);
    const fn = vi.fn();
    const off = subscribeDraftChanged("acme/foo", "R5", fn);
    const other = JSON.stringify(draftFor(k("t2"), "other tab"));
    localStorage.setItem(k("t2"), other);
    window.dispatchEvent(
      new StorageEvent("storage", { key: k("t2"), newValue: other, storageArea: localStorage }),
    );
    expect(listForReview("acme/foo", "R5", 3).map((d) => d.body)).toEqual(["other tab"]);
    expect(fn).toHaveBeenCalledOnce();

    localStorage.removeItem(k("t2"));
    window.dispatchEvent(
      new StorageEvent("storage", { key: k("t2"), newValue: null, storageArea: localStorage }),
    );
    expect(listForReview("acme/foo", "R5", 3)).toEqual([]);
    off();
  });
});
