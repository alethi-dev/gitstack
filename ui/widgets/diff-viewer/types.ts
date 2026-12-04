// Mirrors ui/server/types_diff.go (snake_case wire shape). Keep in sync —
// ui/server/contract_diff_test.go asserts field-name parity.

export type FileStatus = "added" | "modified" | "deleted" | "renamed";
export type LineKind = "context" | "add" | "del";

export interface DiffLine {
  kind: LineKind;
  content: string;
  old_num: number | null; // null on "add" lines (no old side)
  new_num: number | null; // null on "del" lines (no new side)
  // html is content rendered by the server's tree-sitter highlighter (same
  // engine as the blob view). Absent when the language is unsupported or the
  // blob is too large; the renderer falls back to the client tokenizer.
  html?: string;
}

export interface DiffHunk {
  old_start: number;
  old_lines: number;
  new_start: number;
  new_lines: number;
  lines: DiffLine[];
}

export interface FileDiff {
  path: string;
  old_path: string | null; // non-null only for renames
  status: FileStatus;
  binary: boolean;
  too_large: boolean;
  hunks: DiffHunk[] | null; // null when binary || too_large
  // True when either side is an image the raw blob endpoint serves inline
  // (png/jpg/jpeg/gif/webp/svg); the renderer shows a preview panel built
  // from tip_sha/base_sha. Independent of binary: a PNG is still binary with
  // null hunks, an SVG keeps its text hunks. Absent when false (omitempty).
  image?: boolean;
  tip_sha: string;
  base_sha: string;
  base_tree_sha: string;
  // Line count of the file's blob at tip_sha; drives the below-last-hunk
  // context expander. Absent/0 when unknown (deleted files, oversized blobs).
  new_blob_lines?: number;
}

export interface DiffFileSummary {
  added_lines?: number;
  modified_lines?: number;
  removed_lines?: number;
  auto_collapse_reason?: string;
  binary?: boolean;
}
