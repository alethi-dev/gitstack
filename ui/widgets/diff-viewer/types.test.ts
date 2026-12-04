import { describe, expect, it } from "vitest";
import type { DiffHunk, DiffLine, FileDiff } from "./types";

describe("FileDiff TS shape mirrors Go", () => {
  it("accepts a modified text file payload", () => {
    const fd: FileDiff = {
      path: "foo.go",
      old_path: null,
      status: "modified",
      binary: false,
      too_large: false,
      hunks: [
        {
          old_start: 1,
          old_lines: 2,
          new_start: 1,
          new_lines: 3,
          lines: [
            { kind: "context", content: "package foo", old_num: 1, new_num: 1 },
            { kind: "del", content: "old", old_num: 2, new_num: null },
            { kind: "add", content: "new", old_num: null, new_num: 2 },
          ],
        },
      ],
      tip_sha: "abc",
      base_sha: "def",
      base_tree_sha: "ghi",
    };
    expect(fd.hunks?.[0].lines[2].kind).toBe("add");
    expect(fd.hunks?.[0].lines[2].old_num).toBeNull();
  });

  it("accepts a renamed payload with a non-null old_path", () => {
    const fd: FileDiff = {
      path: "new.go",
      old_path: "old.go",
      status: "renamed",
      binary: false,
      too_large: false,
      hunks: [],
      tip_sha: "a",
      base_sha: "b",
      base_tree_sha: "c",
    };
    expect(fd.old_path).toBe("old.go");
  });

  it("accepts a binary payload with null hunks", () => {
    const fd: FileDiff = {
      path: "logo.png",
      old_path: null,
      status: "modified",
      binary: true,
      too_large: false,
      hunks: null,
      tip_sha: "a",
      base_sha: "b",
      base_tree_sha: "c",
    };
    expect(fd.binary).toBe(true);
    expect(fd.hunks).toBeNull();
  });

  it("rejects an unknown line kind at type-check time", () => {
    // @ts-expect-error — only context|add|del allowed
    const bad: DiffLine = { kind: "wat", content: "x", old_num: null, new_num: null };
    expect(bad).toBeDefined();
  });

  it("rejects an unknown status at type-check time", () => {
    const bad: FileDiff = {
      // @ts-expect-error — only added|modified|deleted|renamed allowed
      status: "wat",
      path: "x",
      old_path: null,
      binary: false,
      too_large: false,
      hunks: [],
      tip_sha: "y",
      base_sha: "z",
      base_tree_sha: "w",
    };
    expect(bad).toBeDefined();
  });

  const _exists: DiffHunk | undefined = undefined;
  void _exists;
});
