// How tall a file's diff will be once it loads, estimated from the line
// counts the file list already carries. A file's loading placeholder reserves
// this height, so the loaded diff replaces it without pushing the files
// below it up or down.
import { isImagePath, type DiffView } from "./renderer";
import type { DiffViewerFile } from "./view";

// Rendered sizes from diff.css: a code row is 12px text at 1.55 line height
// plus the collapsed row border; a hunk header or a collapsed-gap row is
// 11px text with 7px padding and borders; the file card's header with its
// border is 40px.
export const ROW_PX = 20.6;
// Split view wraps long lines inside its half-width code columns instead of
// scrolling, so its rows average taller.
export const SPLIT_ROW_PX = ROW_PX * 1.15;
export const HUNK_ROW_PX = 31;
export const FILE_HEADER_PX = 40;
// The "Binary file not shown" and "Diff too large to display" stubs.
export const STUB_PX = 75;
// An image preview panel. Its real height depends on the image, which only
// loads with the diff; this is a typical small asset.
export const IMAGE_PX = 220;
// A file whose estimate goes past this is either one of the few huge
// uncollapsed diffs or one the server will refuse as too large; reserving
// more than a few screens for it only moves the problem.
export const MAX_BODY_PX = 20000;

// Lines of context git shows on each side of a change.
const CONTEXT_LINES = 3;

// estimateHunks guesses how many hunks a modification has from its total of
// added and removed lines. Fitted on a few thousand modified files: one hunk
// for a small change, growing more slowly than the change, because nearby
// edits share a hunk.
export function estimateHunks(changedLines: number): number {
  return 0.75 + 0.15 * Math.pow(changedLines, 0.7);
}

// lineCounts turns the file list's counts back into what the diff holds.
// The list pairs removed and added lines as "modified" (min of the two), so
// a modified line is one removed and one added line in the diff.
function lineCounts(file: DiffViewerFile) {
  const modified = file.modified_lines ?? 0;
  return {
    added: (file.added_lines ?? 0) + modified,
    removed: (file.removed_lines ?? 0) + modified,
    // Split view pairs each removed line with an added one on a row.
    paired: (file.added_lines ?? 0) + modified + (file.removed_lines ?? 0),
  };
}

// pendingBodyHeight is the estimated height, in px, of the file's body (below
// its header) once loaded in the given layout. 0 means no body.
export function pendingBodyHeight(file: DiffViewerFile, view: DiffView): number {
  if (file.binary) {
    const image = isImagePath(file.path) || (!!file.old_path && isImagePath(file.old_path));
    return image ? IMAGE_PX : STUB_PX;
  }
  const { added, removed, paired } = lineCounts(file);
  const total = added + removed;
  if (total === 0) return 0;
  const shown =
    view === "split" ? paired : view === "new" ? added : view === "old" ? removed : total;
  let headerRows: number;
  let contextRows: number;
  if (file.status === "added" || file.status === "deleted") {
    // The whole file is one hunk with nothing around it.
    headerRows = 1;
    contextRows = 0;
  } else {
    const hunks = estimateHunks(total);
    // A hunk header per hunk, plus the expander row for the unchanged
    // lines below the last hunk.
    headerRows = hunks + 1;
    contextRows = hunks * 2 * CONTEXT_LINES;
  }
  const rowPx = view === "split" ? SPLIT_ROW_PX : ROW_PX;
  const px = headerRows * HUNK_ROW_PX + (shown + contextRows) * rowPx;
  return Math.min(MAX_BODY_PX, Math.round(px));
}

// pendingFileHeight is the whole file card: header plus body, or the header
// alone when the file is collapsed.
export function pendingFileHeight(
  file: DiffViewerFile,
  view: DiffView,
  collapsed: boolean,
): number {
  return FILE_HEADER_PX + (collapsed ? 0 : pendingBodyHeight(file, view));
}
