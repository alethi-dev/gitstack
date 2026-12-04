// Persisted viewer preferences: the diff layout, focus mode, per-file
// collapse state, and the review-comments section collapse. All localStorage
// reads/writes are wrapped in try/catch — storage can be disabled or full,
// and the in-memory signals still work without it.
import type { DiffView } from "./renderer";
import type { DiffViewerFile } from "./view";

const DIFF_VIEW_KEY = "gs:diff-view:v1";

export function isDiffView(v: unknown): v is DiffView {
  return v === "unified" || v === "split" || v === "new" || v === "old";
}

export function loadDiffView(fallback: DiffView): DiffView {
  try {
    const raw = localStorage.getItem(DIFF_VIEW_KEY);
    return isDiffView(raw) ? raw : fallback;
  } catch {
    return fallback;
  }
}

export function saveDiffView(view: DiffView) {
  try {
    localStorage.setItem(DIFF_VIEW_KEY, view);
  } catch {
    // Storage can be disabled or full; the in-memory signal still works.
  }
}

const FOCUS_KEY = "gs:rv-focus:v1";

export function loadFocus(): boolean {
  try {
    return localStorage.getItem(FOCUS_KEY) === "1";
  } catch {
    return false;
  }
}

export function saveFocus(on: boolean) {
  try {
    localStorage.setItem(FOCUS_KEY, on ? "1" : "0");
  } catch {
    // Storage can be disabled or full; the in-memory signal still works.
  }
}

// Per-review prefs (file collapse per review/patchset/base, the review-comments
// collapse per review) mint a key for every review a reader opens, so they are
// tracked in a small LRU index and pruned past a count or age cap (#283). A
// pruned pref just falls back to its default. Keys written before the index
// existed are adopted by one scan the first time it is created.
const REVIEW_PREFS_INDEX_KEY = "gs:review-prefs-index:v1";
const REVIEW_PREF_PREFIXES = ["gs:diff-collapsed:v1:", "gs:rv-comments-collapsed:v1:"];
export const MAX_REVIEW_PREFS = 200;
export const REVIEW_PREF_MAX_AGE_MS = 90 * 24 * 60 * 60 * 1000;

// [key, last used ms] pairs, least recently used first.
type PrefIndex = Array<[string, number]>;

function readPrefIndex(now: number): PrefIndex {
  const raw = localStorage.getItem(REVIEW_PREFS_INDEX_KEY);
  if (raw !== null) {
    try {
      const parsed = JSON.parse(raw);
      if (Array.isArray(parsed)) {
        return parsed.filter(
          (e): e is [string, number] =>
            Array.isArray(e) && typeof e[0] === "string" && typeof e[1] === "number",
        );
      }
    } catch {
      /* corrupt index: rebuild it below */
    }
  }
  const adopted: PrefIndex = [];
  for (let i = 0; i < localStorage.length; i++) {
    const k = localStorage.key(i);
    if (k !== null && REVIEW_PREF_PREFIXES.some((p) => k.startsWith(p))) adopted.push([k, now]);
  }
  return adopted;
}

// Mark a per-review pref key used and prune the ones past the caps.
export function touchReviewPref(key: string, now = Date.now()) {
  try {
    const idx = readPrefIndex(now).filter(([k]) => k !== key);
    idx.push([key, now]);
    const cutoff = now - REVIEW_PREF_MAX_AGE_MS;
    let drop = Math.max(idx.length - MAX_REVIEW_PREFS, 0);
    const kept: PrefIndex = [];
    for (const entry of idx) {
      if (drop > 0 || entry[1] < cutoff) {
        if (drop > 0) drop--;
        localStorage.removeItem(entry[0]);
      } else {
        kept.push(entry);
      }
    }
    localStorage.setItem(REVIEW_PREFS_INDEX_KEY, JSON.stringify(kept));
  } catch {
    // Storage can be disabled or full; pruning waits for the next save.
  }
}

export function loadCollapsedFiles(key: string, files: DiffViewerFile[]): Set<string> {
  const valid = new Set(files.map((file) => file.path));
  const defaultCollapsed = () =>
    new Set(files.filter((file) => file.auto_collapse).map((file) => file.path));
  try {
    const raw = localStorage.getItem(key);
    if (raw === null) return defaultCollapsed();
    touchReviewPref(key);
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return defaultCollapsed();
    return new Set(
      parsed.filter((file): file is string => typeof file === "string" && valid.has(file)),
    );
  } catch {
    return defaultCollapsed();
  }
}

export function saveCollapsedFiles(key: string, files: Set<string>) {
  try {
    localStorage.setItem(key, JSON.stringify([...files]));
    touchReviewPref(key);
  } catch {
    // Storage can be disabled or full; the in-memory state still works.
  }
}

export function loadReviewCommentsCollapsed(key: string): boolean {
  try {
    const stored = localStorage.getItem(key);
    // Default to collapsed so a long review-comment list never pushes the diff
    // out of reach; an explicit user choice ("0"/"1") is honored thereafter.
    if (stored === null) return true;
    touchReviewPref(key);
    return stored === "1";
  } catch {
    return true;
  }
}

export function saveReviewCommentsCollapsed(key: string, collapsed: boolean) {
  try {
    localStorage.setItem(key, collapsed ? "1" : "0");
    touchReviewPref(key);
  } catch {
    // Storage can be disabled or full; the in-memory state still works.
  }
}
