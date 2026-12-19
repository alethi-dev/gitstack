// DiffViewer Solid component. Composes the pure renderer (renderer.tsx), the
// per-file fetcher (fetcher.ts), the IntersectionObserver virtualizer
// (virtualize.ts), the display-keyed comment overlay (comments.ts +
// overlay.tsx), and the sibling view modules: per-file sections
// (fileSection.tsx), presentation controls (layoutControls.tsx), focus mode
// (focusMode.ts), persisted preferences (prefs.ts), comment navigation
// (commentNav.ts), and the PR write-back bridge (prSync.ts). The JSX-free
// entry (index.ts) wires the shared runtime singletons and exports mount().
import {
  For,
  Show,
  createEffect,
  createMemo,
  createSelector,
  createSignal,
  getOwner,
  onCleanup,
  runWithOwner,
  untrack,
} from "solid-js";
import { Portal } from "solid-js/web";
import type { Store } from "../shared/store";
import { aggregate, prComments } from "../shared/resources";
import type { SSEBus } from "../shared/sse";
import type {
  AggregateReview,
  Anchor,
  AnchorSide,
  Capabilities,
  Comment,
} from "../shared/api-types";
import {
  clear as clearDraft,
  keyForCompose,
  load as loadDraft,
  save as saveDraft,
} from "../shared/drafts";
import type { FileDiff, FileStatus } from "./types";
import {
  markdownPreviewURL,
  type DiffView,
  type LineSpans,
  type MarkdownPreviewLoader,
} from "./renderer";
import {
  contextURL,
  expandRequests,
  mergeContextLines,
  type ContextLinesResponse,
  type DiffGap,
  type ExpandKind,
} from "./gaps";
import { createDiffFetcher } from "./fetcher";
import type { MutationResult, SaveMutation } from "./mutations";
import type { ReviewCtx } from "./lib/urls";
import { createVirtualizer, scrollRoot } from "./virtualize";
import { saveDataRequested, startBackgroundPrefetch, type IdleScheduler } from "./prefetch";
import { createKeyedIndex, sameItems } from "./keyedIndex";
import {
  filesWithOpenThreads,
  groupThreads,
  lineKey,
  placeThreads,
  reuseThreads,
  spanMarks,
  threadLine,
  threadSpans,
  type CommentThread,
  type SpanMark,
} from "./comments";
import { createRangeDrag, orderedSpan, type LineSpan } from "./rangeSelect";
import {
  CommentThreadView,
  OutdatedBucket,
  plainText,
  type ThreadInteractionProps,
} from "./overlay";
import { createThreadUIState } from "./threadState";
import { createCaretMemory, focusSoon, openedNow } from "./caretMemory";
import { Composer } from "./composer";
import { FileSection } from "./fileSection";
import { FocusToggle, LayoutToggle } from "./layoutControls";
import { createFocusMode } from "./focusMode";
import { createCommentNav } from "./commentNav";
import { ThreadNav, openThreadOrder } from "./threadNav";
import { createPRSync } from "./prSync";
import type { Findings } from "./findings";
import {
  loadCollapsedFiles,
  loadDiffView,
  loadReviewCommentsCollapsed,
  saveCollapsedFiles,
  saveDiffView,
  saveReviewCommentsCollapsed,
} from "./prefs";

export interface DiffViewerFile {
  path: string;
  old_path: string | null;
  status: FileStatus;
  binary: boolean;
  added_lines?: number;
  modified_lines?: number;
  removed_lines?: number;
  comment_count?: number;
  discounted_for_summary?: boolean;
  auto_collapse?: boolean;
  auto_collapse_reason?: string;
}

export interface DiffViewerProps {
  reviewId: string;
  patchsetNum: number;
  repo: string; // "ns/name"
  branch?: string; // the review's branch: its events refresh the aggregate too
  tipSha?: string; // patchset tip the viewer loaded (per-file race detection)
  base?: string; // compare base key selected by the SSR review page
  // The base commit when the page shows the patchset's default base, the one
  // old-side comments are placed on (ui/views DiffViewerProps.OldSideBase).
  // Unset: old-side threads wait in the outdated bucket and removed lines
  // take no new comment.
  oldSideBase?: string;
  // The commit the selected base resolved to and the server's diff render
  // version. With tipSha they pin each per-file diff URL to its content,
  // which the browser then keeps for good (diffURL).
  baseSha?: string;
  diffVersion?: string;
  diffUrl?: string; // custom per-file diff endpoint for non-review diffs
  commentsDisabled?: boolean; // true for non-review diffs such as uncovered commits
  files: DiffViewerFile[];
  comments: Comment[];
  // externalComments are static, read-only comments injected by the SSR page
  // (e.g. mirrored GitHub PR comments). They are merged into placement but are
  // NOT part of the `comments` signal, so they survive the SSE refetch of
  // native comments. No edit/reply affordances apply — capabilities gate those.
  externalComments?: Comment[];
  capabilities?: Capabilities; // gates the per-item interaction controls
  view?: DiffView; // default "unified"
}

export interface DiffViewerDeps {
  store: Store;
  sse: SSEBus;
  io?: typeof IntersectionObserver; // injectable for tests
  prefetch?: number; // first N files fetch on mount (spec: ~3)
  // When the background prefetch may take its next step (prefetch.ts
  // whenIdle by default). Tests pass one that never fires to keep it off.
  idle?: IdleScheduler;
}

// The commits a review diff is computed from and the server's render
// version. A URL that carries them is answered as cacheable for good when
// they match what the server resolves.
export interface DiffPin {
  tip?: string;
  baseSha?: string;
  version?: string;
}

export function diffURL(
  repo: string,
  reviewId: string,
  patchset: number,
  file: string,
  base?: string,
  pin: DiffPin = {},
): string {
  const params = new URLSearchParams({ file, patchset: String(patchset) });
  if (base) params.set("base", base);
  if (pin.tip && pin.baseSha && pin.version) {
    params.set("tip", pin.tip);
    params.set("base_sha", pin.baseSha);
    params.set("rv", pin.version);
  }
  return `/api/v1/repos/${repo}/reviews/${reviewId}/diff?${params.toString()}`;
}

function customDiffURL(baseURL: string, file: string): string {
  const sep = baseURL.includes("?") ? "&" : "?";
  return `${baseURL}${sep}${new URLSearchParams({ file }).toString()}`;
}

export function DiffViewer(props: DiffViewerProps & DiffViewerDeps) {
  // Deps are static for the island's life. Captured once so a JSX prop
  // expression (compiled to a getter) can't hand out a different instance
  // per access.
  const store = props.store;
  const prefetch = props.prefetch ?? 3;
  // The active diff layout is a reactive, globally-persisted preference (not a
  // per-review one) seeded from localStorage with the SSR-provided default as
  // fallback. The renderer reads props.view reactively, so switching re-renders
  // the already-fetched hunks without a refetch.
  const [view, setView] = createSignal<DiffView>(loadDiffView(props.view ?? "unified"));
  const selectView = (v: DiffView) => {
    setView(v);
    saveDiffView(v);
  };

  // Focus mode reshapes the SSR grid around the island; see focusMode.ts.
  let rootEl: HTMLDivElement | undefined;
  const { hasGrid, focus, drawerOpen, setDrawerOpen, toggleFocus, toggleDrawer } = createFocusMode(
    () => rootEl,
  );
  // The review page exposes a slot in the always-visible top bar that the focus
  // toggle portals into (focusSlot, reachable even in focus mode). It is absent
  // on non-review diff surfaces (commit detail), where the toggle falls back to
  // rendering inline in the diff toolbar. Resolved at setup (the SSR chrome is
  // already in the DOM when the island mounts) so the first render portals
  // straight into the slot with no flip. The layout-mode toggle always renders
  // in the diff toolbar, with the other diff controls.
  const query = (sel: string): HTMLElement | null =>
    typeof document !== "undefined" ? document.querySelector<HTMLElement>(sel) : null;
  const focusSlot = query("[data-diff-tools-slot]");
  // Portals append into their mount, so drop anything a previous mount left.
  focusSlot?.replaceChildren();
  // The review bar's open-thread jump. The slot carries a server-rendered
  // placeholder (the open-thread count); the live control replaces it.
  const threadNavSlot = props.commentsDisabled ? null : query("[data-thread-nav-slot]");
  threadNavSlot?.replaceChildren();
  const collapsedStorageKey = () =>
    `gs:diff-collapsed:v1:${props.repo}:${props.reviewId}:${props.patchsetNum}:${props.base ?? ""}`;
  const reviewCommentsCollapsedKey = () =>
    `gs:rv-comments-collapsed:v1:${props.repo}:${props.reviewId}`;

  // Comments + capabilities derive from the shared aggregate: mutations save
  // it and the store refetches it on review and branch events (the same
  // resource ActionPanel and ReviewSignals read), so any change re-renders
  // the threads. SSR props fill in until it has data. placed() recomputes on
  // change. A non-review diff (commentsDisabled) has no aggregate to read.
  const review = aggregate(props.repo, props.reviewId, props.patchsetNum, props.branch);
  const agg: () => AggregateReview | undefined = props.commentsDisabled
    ? () => undefined
    : store.use(review);
  const comments = (): Comment[] => agg()?.comments ?? props.comments;
  const caps = (): Partial<Capabilities> => agg()?.capabilities ?? props.capabilities ?? {};
  // Whether this review mirrors a GitHub PR. Synced-ness is fixed for the life of
  // a review, so it's read once from the initial capabilities (not the empty-able
  // externalComments array). Used to decide whether SSE events should also refresh
  // the mirrored GitHub comments, which live outside the native aggregate.
  const isPRSynced = props.capabilities?.is_pr_synced === true;
  // The mirrored GitHub comments are a store resource too: the SSR list seeds
  // it (no ETag, so the first refetch is unconditional), and write-backs and
  // comment events refresh it. Elsewhere they are static SSR props.
  const syncedComments =
    !props.commentsDisabled && isPRSynced
      ? store.use(prComments(props.repo, props.reviewId), {
          seed: { data: props.externalComments ?? [], etag: "" },
        })
      : undefined;
  const externalComments = (): Comment[] =>
    (syncedComments ? syncedComments() : props.externalComments) ?? [];
  // Findings on the diff, with their chunk, only for a review whose checks
  // found something, and only on its latest patchset against its default
  // base: the list is of the latest tip's checks. It reloads when the
  // aggregate's findings change, and goes when they do.
  const [findings, setFindings] = createSignal<Findings | null>(null);
  const owner = getOwner();
  let findingsLoad: Promise<Findings> | undefined;
  const findingsShown = () => {
    const ps = agg()?.patchsets ?? [];
    return (
      (agg()?.findings?.total ?? 0) > 0 &&
      !!props.oldSideBase &&
      ps.length > 0 &&
      ps[ps.length - 1].num === props.patchsetNum
    );
  };
  createEffect(() => {
    if (!findingsShown()) {
      setFindings(null);
      return;
    }
    JSON.stringify(agg()?.findings);
    agg()?.patchsets?.length;
    void (findingsLoad ??= import("./findings").then(
      (m) =>
        runWithOwner(owner, () =>
          m.createFindings({
            repo: props.repo,
            reviewId: props.reviewId,
            canWrite: () => caps().can_write === true,
            changed: () => void store.refresh(review),
          }),
        )!,
    )).then(async (fx) => {
      await fx.load();
      // A load that answers after the findings went shows nothing.
      if (untrack(findingsShown)) setFindings(fx);
    });
  });
  const [collapsedFiles, setCollapsedFiles] = createSignal<Set<string>>(
    loadCollapsedFiles(collapsedStorageKey(), props.files),
  );
  const [reviewComposerOpen, setReviewComposerOpen] = createSignal(false);
  const [reviewCommentsCollapsed, setReviewCommentsCollapsed] = createSignal(
    loadReviewCommentsCollapsed(reviewCommentsCollapsedKey()),
  );
  const toggleReviewCommentsCollapsed = () => {
    const next = !reviewCommentsCollapsed();
    setReviewCommentsCollapsed(next);
    saveReviewCommentsCollapsed(reviewCommentsCollapsedKey(), next);
  };
  // placeThreads splits threads into the inline line-map, the review-wide
  // section list, and the outdated bucket. Defined before the comment-nav
  // helpers because handleCommentTarget() looks threads up here to tell whether
  // a rail shortcut points at an inline thread or a review-wide one.
  const threads = createMemo<CommentThread[]>(
    (prev) =>
      reuseThreads(
        prev,
        groupThreads([...comments(), ...externalComments()], { oldSide: !!props.oldSideBase }),
      ),
    [],
  );
  const placed = createMemo(() => placeThreads(threads()));
  // Collapse / reply-editor state for every thread, held here rather than in
  // CommentThreadView so an aggregate notification cannot reset it (see
  // threadState.ts), exactly like composeAt and expandedMarkers below.
  const threadUI = createThreadUIState(threads);
  // One memory for the whole viewer: at most one editor can hold focus, so a
  // single slot is the accurate model and makes a cross-editor steal
  // impossible by construction.
  const caret = createCaretMemory();
  const threadById = (rootId: string): CommentThread | undefined => {
    const p = placed();
    for (const t of p.review) if (t.rootId === rootId) return t;
    for (const arr of p.inline.values()) for (const t of arr) if (t.rootId === rootId) return t;
    for (const t of p.outdated) if (t.rootId === rootId) return t;
    return undefined;
  };
  const expandReviewComments = () => {
    setReviewCommentsCollapsed(false);
    saveReviewCommentsCollapsed(reviewCommentsCollapsedKey(), false);
  };
  // diffShown holds the previewable files (Markdown, SVG) the reader is looking
  // at as a diff. The rest open rendered, except a file that carries an open
  // inline thread when the page loads: it opens on its diff, so the thread
  // is in view. The choice lives here rather than in FileSection so a thread
  // jump can switch a previewed file back to its diff.
  const [diffShown, setDiffShown] = createSignal<Set<string>>(
    untrack(() => filesWithOpenThreads(placed())),
  );
  const setPreview = (file: string, preview: boolean) => {
    setDiffShown((prev) => {
      if (prev.has(file) !== preview) return prev;
      const next = new Set(prev);
      if (preview) next.delete(file);
      else next.add(file);
      return next;
    });
  };
  const expandFile = (file: string) => {
    setCollapsedFiles((prev) => {
      if (!prev.has(file)) return prev;
      const next = new Set(prev);
      next.delete(file);
      saveCollapsedFiles(collapsedStorageKey(), next);
      return next;
    });
  };
  // Which inline threads are expanded in focus mode. Focus mode collapses inline
  // comments to a per-line marker (no vertical row); the overlay row only renders
  // for lines the reader has expanded. Keyed by lineKey(file, newNum). Ignored
  // outside focus mode, where threads always render as overlay rows.
  const [expandedMarkers, setExpandedMarkers] = createSignal<Set<string>>(new Set());
  const toggleMarker = (key: string) => {
    setExpandedMarkers((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };
  // Empty space after the diff that a thread jump can grow so the last
  // threads still reach the jump spot near the top of the pane. It only ever
  // grows, so it never pulls content out from under the reader.
  const [jumpRoom, setJumpRoom] = createSignal(0);
  const { handleCommentTarget, revealThread } = createCommentNav({
    threadById,
    expandReviewComments,
    expandFile,
    prepareThread: (thread) => {
      if (threadUI.collapsed(thread)) threadUI.toggleCollapsed(thread);
      if (thread.inline && thread.file) setPreview(thread.file, false);
      const line = threadLine(thread);
      if (thread.inline && thread.file && line != null) {
        const key = lineKey(thread.file, line, thread.side);
        setExpandedMarkers((prev) => (prev.has(key) ? prev : new Set(prev).add(key)));
      }
    },
    growRoom: (px) => setJumpRoom((room) => room + px),
  });
  // The "Start a new comment..." field swaps itself for the review Composer;
  // focus follows once, on open.
  const openReviewComposer = () => {
    setReviewComposerOpen(true);
    focusSoon(() =>
      document.querySelector<HTMLTextAreaElement>('#review-comments [data-testid="composer-body"]'),
    );
  };
  // The review-comments header's counts and the minimized strip's preview.
  const reviewCounts = createMemo(() => {
    let open = 0;
    let resolved = 0;
    for (const t of placed().review) {
      if (t.comments[0]?.thread?.resolved) resolved++;
      else open++;
    }
    return { open, resolved };
  });
  const newestReviewComment = createMemo(() => {
    let newest: Comment | undefined;
    for (const t of placed().review) {
      for (const c of t.comments) {
        if (c.hidden) continue;
        if (!newest || c.created_at > newest.created_at) newest = c;
      }
    }
    if (!newest) return "";
    const text = plainText(newest.body ?? "");
    return newest.author.handle ? `${newest.author.handle}: ${text}` : text;
  });
  const openThreads = createMemo(() =>
    openThreadOrder(
      placed(),
      props.files.map((f) => f.path),
    ),
  );
  const handleLocationHash = () => {
    if (typeof location !== "undefined") handleCommentTarget(location.hash);
  };
  handleLocationHash();
  if (typeof window !== "undefined") {
    window.addEventListener("hashchange", handleLocationHash);
    onCleanup(() => window.removeEventListener("hashchange", handleLocationHash));
  }
  // hashchange doesn't fire when a rail link is re-clicked with the hash already
  // set, so also handle a direct click of any comment shortcut.
  if (typeof document !== "undefined") {
    const onRailClick = (e: MouseEvent) => {
      const target = e.target as Element | null;
      const link = target?.closest?.(
        "a[href^='#comment-'], a[href='#review-comments']",
      ) as HTMLAnchorElement | null;
      if (link) handleCommentTarget(link.hash);
      // In focus mode the rail is a slide-in overlay. Dismiss it when the user
      // navigates from it, or clicks outside it (backdrop) — but not when
      // clicking the toggle itself (that button owns the open/close).
      if (drawerOpen()) {
        const insideRail = target?.closest?.(".c__rv-rail");
        const onToggle = target?.closest?.(".rv-drawer-toggle");
        if (target?.closest?.(".c__rv-rail a") || (!insideRail && !onToggle)) {
          setDrawerOpen(false);
        }
      }
    };
    document.addEventListener("click", onRailClick);
    onCleanup(() => document.removeEventListener("click", onRailClick));
  }
  const commentsDisabled = () => props.commentsDisabled === true;
  const canComment = () => !commentsDisabled() && caps().can_comment === true;
  // PR-synced reviews can't use native comment ops. A review-wide comment writes
  // back via /pr/comment; inline replies and new inline comments write back via
  // /pr/reply and /pr/inline-comment, gated on can_comment_pr_inline.
  const canPRComment = () => !commentsDisabled() && caps().can_comment_pr === true;
  const canPRInline = () => !commentsDisabled() && caps().can_comment_pr_inline === true;
  const canReviewComment = () => canComment() || canPRComment();

  const { prCommentSubmit, prReplySubmit, prInlineCommentSubmit } = createPRSync({
    repo: props.repo,
    reviewId: props.reviewId,
    tipSha: props.tipSha,
    store,
  });

  // The span the open composer comments on: new-side lines start..end of one
  // file (start == end for a single line), plus the line the selection began
  // on, which a shift-click extends from. The composer sits under the span's
  // last line, where its posted thread will render (threadLine). Keyed by
  // new-side lines, so it survives a layout switch: unified, split, and "new"
  // all place it the same.
  // An old-side composer (side "old") sits on a removed line, numbered by its
  // old-side line, and is always a single line.
  const [composeAt, setComposeAt] = createSignal<
    (LineSpan & { from: number; side?: AnchorSide }) | null
  >(null);
  // The live span of a drag in progress; it paints over composeAt until the
  // drag commits or is abandoned.
  const [dragSpan, setDragSpan] = createSignal<LineSpan | null>(null);
  // The inline thread the reader last clicked into (or jumped to: a jump
  // focuses the card's header). Its lines get the selection tint, so a thread
  // shows which code it is about. Held by root id and resolved against the
  // live thread list, so it follows a refresh and drops when the thread
  // leaves the diff. A press anywhere outside a thread card clears it.
  const [activeThreadId, setActiveThreadId] = createSignal<string | null>(null);
  const activeSpan = createMemo<LineSpan | null>(() => {
    const id = activeThreadId();
    if (!id) return null;
    const t = threads().find((x) => x.rootId === id);
    // Span tints mark new-side lines; an old-side thread has none to tint.
    if (!t?.inline || !t.file || t.startLine == null || t.side === "old") return null;
    return {
      file: t.file,
      start: t.startLine,
      end: Math.max(t.endLine ?? t.startLine, t.startLine),
    };
  });
  {
    const clearActive = (e: PointerEvent) => {
      if (!(e.target as Element | null)?.closest?.(".comment-thread")) setActiveThreadId(null);
    };
    document.addEventListener("pointerdown", clearActive);
    onCleanup(() => document.removeEventListener("pointerdown", clearActive));
  }
  // Per-line views of composeAt and the inline thread map. Every rendered line
  // reads them, so each line subscribes to its own key only: opening a
  // composer notifies the two lines it moves between, and an aggregate refresh
  // notifies just the lines whose threads changed, instead of every line.
  const isComposing = createSelector(() => {
    const at = composeAt();
    return at ? lineKey(at.file, at.end, at.side) : null;
  });
  const threadsAt = createKeyedIndex(() => placed().inline, sameItems);
  // Span highlights, keyed per line the same way, so a drag growing by a line
  // repaints that line rather than every row. The selection is the drag in
  // progress, else the thread the reader clicked into (the last thing they
  // touched: a press in the composer clears it), else the open composer's
  // span; thread spans are the open range comments.
  const selectedMarks = createKeyedIndex<SpanMark>(() => {
    const at = composeAt();
    const sel = dragSpan() ?? activeSpan() ?? (at?.side === "old" ? null : at);
    return sel ? spanMarks([sel]) : new Map();
  });
  const threadMarks = createKeyedIndex<SpanMark>(
    createMemo(() => spanMarks(threadSpans(threads()))),
  );
  const spansFor = (file: string): LineSpans => ({
    selected: (n) => selectedMarks(lineKey(file, n)),
    thread: (n) => threadMarks(lineKey(file, n)),
  });

  // markerFor returns the on-line badge descriptor for a commented line, but only
  // in focus mode (normal mode shows full overlay rows, so no marker is needed).
  const markerFor = (file: string, num: number, side: AnchorSide = "new") => {
    if (!focus()) return null;
    const key = lineKey(file, num, side);
    const threads = threadsAt(key);
    if (!threads || threads.length === 0) return null;
    return {
      count: threads.length,
      expanded: expandedMarkers().has(key),
      onToggle: () => toggleMarker(key),
    };
  };

  // The single save site: a comment mutation's response aggregate becomes
  // the shared aggregate's data, which re-renders this widget (and every
  // other island reading it) directly.
  const mutate = ((send: () => Promise<MutationResult>, result?: "refresh") =>
    result === "refresh"
      ? store.mutate(review, { send, result })
      : store.mutate(review, { send })) as SaveMutation;

  createEffect(() => {
    if (!canReviewComment()) setReviewComposerOpen(false);
    if (!canComment() && !canPRInline()) setComposeAt(null);
  });

  // The mutation context: every comment mutation names the viewed patchset,
  // so its response aggregate is the one this viewer reads.
  const ctx: ReviewCtx = {
    repo: props.repo,
    reviewId: props.reviewId,
    patchset: props.patchsetNum,
  };
  // composeAnchor is the anchor a composer on `span` posts. The server's line
  // kind requires start == end and its range kind end > start
  // (internal/server/review/ops/anchor.go), the same split gs review comment
  // --line N:M makes. An old-side span's lines are lines of the diff's base,
  // so it names that base instead of the tip.
  const composeAnchor = (span: {
    file: string;
    start: number;
    end: number;
    side?: AnchorSide;
  }): Anchor =>
    span.side === "old"
      ? {
          kind: span.end > span.start ? "range" : "line",
          file: span.file,
          start_line: span.start,
          end_line: span.end,
          commit_sha: props.oldSideBase,
          side: "old",
        }
      : {
          kind: span.end > span.start ? "range" : "line",
          file: span.file,
          start_line: span.start,
          end_line: span.end,
          commit_sha: props.tipSha,
        };
  const interactions = (): ThreadInteractionProps => ({
    ctx,
    patchsetNum: props.patchsetNum,
    caps: caps(),
    mutate,
    onReplySubmitOverride: canPRInline() ? prReplySubmit : undefined,
    caret,
  });

  // loadPreview renders a markdown file at a commit for the file headers'
  // Preview switch, through the store so a revisit reuses the ETag.
  const loadPreview: MarkdownPreviewLoader = async (sha, path) =>
    (await store.get<{ html: string }>(markdownPreviewURL(props.repo, sha, path))).html;

  // expandContext reveals a gap's hidden lines: fetch the range(s) for the
  // clicked control from the immutable-by-SHA diff-context endpoint (store
  // get() → ETag reuse across files/patchsets sharing a tip) and fold them
  // into the diff. Returns the merged FileDiff for the section to swap in.
  const expandContext = async (fd: FileDiff, gap: DiffGap, kind: ExpandKind): Promise<FileDiff> => {
    let cur = fd;
    for (const req of expandRequests(gap, kind)) {
      const url = contextURL(props.repo, cur.path, cur.tip_sha, req);
      const body = await store.get<ContextLinesResponse>(url);
      if (body.lines.length > 0) {
        cur = mergeContextLines(cur, body.start, body.end, body.lines);
      }
    }
    return cur;
  };

  const fetcher = createDiffFetcher({
    store,
    urlFor: (file) =>
      props.diffUrl
        ? customDiffURL(props.diffUrl, file)
        : diffURL(props.repo, props.reviewId, props.patchsetNum, file, props.base, {
            tip: props.tipSha,
            baseSha: props.baseSha,
            version: props.diffVersion,
          }),
    expectedTip: props.tipSha,
    onTipMismatch: () => {
      // The patchset advanced under us. Refetch the aggregate (best-effort;
      // the next review event retries); Plan 6 wires the full hunk-refetch
      // restart.
      store.refresh(review).catch(() => {});
    },
  });

  // One virtualizer for the page-level pass; only needed when more files
  // exist than we eagerly prefetch (keeps tests free of IntersectionObserver).
  // It only triggers the lazy fetch, so a file is watched until it first
  // comes near the viewport and then dropped: a loaded file never needs the
  // observer again. Its root is the pane the diff scrolls in, so the
  // lookahead margin reaches past the pane's edges.
  const visibleCbs = new Map<Element, () => void>();
  const needVirt = props.files.length > prefetch;
  const virt = needVirt
    ? createVirtualizer({
        IO: props.io,
        root: () => scrollRoot(rootEl),
        onVisible: (el) => {
          const onEnter = visibleCbs.get(el);
          if (!onEnter) return;
          visibleCbs.delete(el);
          virt?.unobserve(el);
          onEnter();
        },
      })
    : null;
  onCleanup(() => {
    virt?.disconnect();
    visibleCbs.clear();
  });
  const observe = (el: Element, onEnter: () => void) => {
    if (!virt) return;
    visibleCbs.set(el, onEnter);
    virt.observe(el);
  };

  // Each file's background load, bound by its section (by index), which the
  // prefetch walks in document order once the first screen has loaded.
  const prefetchers: Array<() => Promise<void> | null> = [];
  if (needVirt) {
    const idle = props.idle;
    onCleanup(
      startBackgroundPrefetch({
        count: props.files.length,
        lines: (i) => {
          const f = props.files[i];
          if (collapsedFiles().has(f.path)) return 0;
          const modified = f.modified_lines ?? 0;
          return (f.added_lines ?? 0) + 2 * modified + (f.removed_lines ?? 0);
        },
        load: (i) => prefetchers[i]?.() ?? null,
        ready: () => fetcher.idle(),
        idle,
        saveData: saveDataRequested(),
      }),
    );
  }

  // Returns null when there's nothing to place (so the renderer emits no
  // overlay row under bare lines). The renderer calls this inside a tracked
  // scope and rebuilds whatever it returns each time that scope re-runs, so
  // the only thing tracked at this level is whether the row exists. What the
  // row shows (which threads, whether the composer is open) updates inside
  // the returned tree, leaving an open composer's draft and the thread DOM
  // in place when a thread lands or the composer closes.
  const overlayFor = (file: string, num: number, side: AnchorSide = "new") => {
    const key = lineKey(file, num, side);
    const threads = () => threadsAt(key) ?? [];
    const composing = () => isComposing(key);
    // In focus mode a thread only renders once its marker is expanded; the
    // composer (a distinct action) still opens independently on any line.
    const showThreads = () => threads().length > 0 && (!focus() || expandedMarkers().has(key));
    const found = () => side === "new" && findings()?.has(file, num) === true;
    const present = () => showThreads() || composing() || found();
    // Most lines have nothing to place: they track the raw per-line signals,
    // which only change when this line gains a thread or the composer. A line
    // with a row tracks a memo of the answer instead, so a change to what the
    // row shows never re-runs this and rebuilds it.
    if (!untrack(present)) {
      present();
      return null;
    }
    createMemo(present)();
    return untrack(() => (
      <>
        <Show when={found()}>{findings()!.at(file, num)}</Show>
        <Show when={showThreads()}>
          <For each={threads()}>
            {(t: CommentThread) => (
              <CommentThreadView
                thread={t}
                ui={threadUI}
                interactions={interactions()}
                onActivate={() => setActiveThreadId(t.rootId)}
              />
            )}
          </For>
        </Show>
        <Show when={composing()}>
          <Composer
            caret={caret}
            ctx={ctx}
            patchsetNum={props.patchsetNum}
            anchor={composeAnchor(composeAt() ?? { file, start: num, end: num, side })}
            mutate={mutate}
            onSubmitOverride={
              !canComment() && canPRInline()
                ? (body) => prInlineCommentSubmit(file, num, body, side)
                : undefined
            }
            onClose={() => setComposeAt(null)}
          />
        </Show>
      </>
    ));
  };

  // A memo, not a plain derivation: every line's compose trigger reads the
  // onCompose prop, and the memo only notifies them when the answer flips,
  // not on every aggregate refresh that hands back an equal capability set.
  const canCompose = createMemo(() => canComment() || canPRInline());
  // Ranges are native comments only: a PR-synced review writes inline
  // comments back to GitHub one line at a time (prInlineCommentSubmit), so
  // there the trigger keeps to plain single-line clicks.
  const canSelectRange = createMemo(() => canComment());
  // A removed line takes a comment only where old-side threads place too.
  const canComposeOld = createMemo(() => canCompose() && !!props.oldSideBase);

  // focusComposer puts the caret in the line composer a click or drag just
  // opened in `file`. The trigger that opened it keeps focus, so this takes it
  // outright rather than through focusSoon. Only these user actions call it;
  // the remounts an aggregate refresh forces leave focus to CaretMemory.
  const focusComposer = (file: string) =>
    openedNow(() =>
      document
        .querySelector(`.diff-file[data-path="${CSS.escape(file)}"]`)
        ?.querySelector<HTMLTextAreaElement>('.diff-overlay-row [data-testid="composer-body"]'),
    );

  // openComposer opens (or moves) the composer onto a span and puts the
  // caret in it. When a shift-click reshapes the open composer's span, its
  // draft follows under the new anchor instead of being stranded on the old
  // one.
  const openComposer = (span: LineSpan, from: number) => {
    const prev = composeAt();
    // A LineSpan is new-side, so an old-side draft stays under its own anchor.
    if (
      prev &&
      prev.side !== "old" &&
      prev.file === span.file &&
      (prev.start !== span.start || prev.end !== span.end)
    ) {
      moveComposeDraft(composeAnchor(prev), composeAnchor(span));
    }
    setComposeAt({ ...span, from });
    focusComposer(span.file);
  };
  const moveComposeDraft = (from: Anchor, to: Anchor) => {
    const fromKey = keyForCompose(props.repo, props.reviewId, props.patchsetNum, from);
    const draft = loadDraft(fromKey);
    if (!draft) return;
    const toKey = keyForCompose(props.repo, props.reviewId, props.patchsetNum, to);
    clearDraft(fromKey);
    saveDraft(toKey, { ...draft, key: toKey, anchor: to });
  };

  const drag = createRangeDrag({
    onChange: setDragSpan,
    onCommit: (span, from) => {
      setDragSpan(null);
      if (canSelectRange()) openComposer(span, from);
    },
  });
  onCleanup(() => drag.cancel());
  const onSelectStart = (file: string, newNum: number, e: PointerEvent) => {
    if (canSelectRange()) drag.start(file, newNum, e);
  };

  const onCompose = (file: string, newNum: number, e?: MouseEvent) => {
    if (drag.takeClick() || !canCompose()) return;
    // Shift-click extends the open composer's selection in the same file,
    // from the line it began on, the way shift-click extends a text selection.
    const cur = composeAt();
    if (e?.shiftKey && canSelectRange() && cur && cur.file === file && cur.side !== "old") {
      openComposer(orderedSpan(file, cur.from, newNum), cur.from);
      return;
    }
    setComposeAt({ file, start: newNum, end: newNum, from: newNum });
    focusComposer(file);
  };
  const onComposeOld = (file: string, oldNum: number) => {
    if (!canComposeOld()) return;
    setComposeAt({ file, start: oldNum, end: oldNum, from: oldNum, side: "old" });
    focusComposer(file);
  };
  const isFileCollapsed = (file: string) => collapsedFiles().has(file);
  const toggleFileCollapsed = (file: string) => {
    setCollapsedFiles((prev) => {
      const next = new Set(prev);
      if (next.has(file)) next.delete(file);
      else next.add(file);
      saveCollapsedFiles(collapsedStorageKey(), next);
      return next;
    });
  };
  const collapseAll = () => {
    const next = new Set(props.files.map((file) => file.path));
    saveCollapsedFiles(collapsedStorageKey(), next);
    setCollapsedFiles(next);
    setReviewCommentsCollapsed(true);
    saveReviewCommentsCollapsed(reviewCommentsCollapsedKey(), true);
  };
  const expandAll = () => {
    const next = new Set<string>();
    saveCollapsedFiles(collapsedStorageKey(), next);
    setCollapsedFiles(next);
    expandReviewComments();
  };

  return (
    <div class="diff-viewer" data-testid="diff-viewer" ref={rootEl}>
      <Show when={hasGrid() && focus()}>
        <button
          type="button"
          class="rv-drawer-toggle"
          data-testid="rv-drawer-toggle"
          aria-expanded={drawerOpen()}
          aria-label="Open navigation panel"
          title="Navigate"
          onClick={toggleDrawer}
        >
          ☰
        </button>
      </Show>
      <Show when={threadNavSlot}>
        <Portal mount={threadNavSlot!}>
          <ThreadNav threads={openThreads} onJump={revealThread} />
        </Portal>
      </Show>
      <Show when={focusSlot}>
        <Portal mount={focusSlot!}>
          <FocusToggle visible={hasGrid()} focus={focus()} onToggle={toggleFocus} />
        </Portal>
      </Show>
      <div id="diff-findings" class="diff-viewer-toolbar" aria-label="Diff file controls">
        <LayoutToggle view={view()} onSelect={selectView} />
        <span class="diff-viewer-toolbar-spacer" />
        <button type="button" data-testid="diff-collapse-all" onClick={collapseAll}>
          Collapse all
        </button>
        <button type="button" data-testid="diff-expand-all" onClick={expandAll}>
          Expand all
        </button>
        <Show when={!focusSlot}>
          <FocusToggle visible={hasGrid()} focus={focus()} onToggle={toggleFocus} />
        </Show>
      </div>
      <Show when={!commentsDisabled()}>
        <section
          id="review-comments"
          class="review-comments"
          classList={{ "is-minimized": reviewCommentsCollapsed() }}
          data-testid="review-comments"
        >
          {/* One header, one collapse control: the bordered Hide/Show text
              button. Minimized, the header is the whole section: label,
              counts, and a preview of the newest review-level comment. */}
          <header class="review-comments-head">
            <h3>Review comments</h3>
            <span class="review-comments-counts" data-testid="review-comments-count">
              <Show
                when={reviewCounts().open + reviewCounts().resolved > 0}
                fallback={<span class="is-none">No comments</span>}
              >
                <Show when={reviewCounts().open > 0}>
                  <span class="is-open">{reviewCounts().open} open</span>
                </Show>
                <Show when={reviewCounts().open > 0 && reviewCounts().resolved > 0}>
                  <span class="sep"> · </span>
                </Show>
                <Show when={reviewCounts().resolved > 0}>
                  <span class="is-resolved">{reviewCounts().resolved} resolved</span>
                </Show>
              </Show>
            </span>
            <Show
              when={reviewCommentsCollapsed() && newestReviewComment()}
              fallback={<span class="review-comments-spacer" />}
            >
              <span class="review-comments-preview" data-testid="review-comments-preview">
                Newest: {newestReviewComment()}
              </span>
            </Show>
            <button
              type="button"
              class="review-comments-toggle"
              classList={{ "is-collapsed": reviewCommentsCollapsed() }}
              data-testid="review-comments-toggle"
              aria-expanded={!reviewCommentsCollapsed()}
              aria-controls="review-comments-body"
              aria-label={
                reviewCommentsCollapsed() ? "Show review comments" : "Hide review comments"
              }
              onClick={toggleReviewCommentsCollapsed}
            >
              {reviewCommentsCollapsed() ? "Show" : "Hide"}
            </button>
          </header>
          <Show when={!reviewCommentsCollapsed()}>
            <div id="review-comments-body">
              <Show
                when={placed().review.length > 0}
                fallback={<p class="review-comments-empty">No review-wide comments.</p>}
              >
                <div class="review-comments-list">
                  <For each={placed().review}>
                    {(t: CommentThread) => (
                      <CommentThreadView thread={t} ui={threadUI} interactions={interactions()} />
                    )}
                  </For>
                </div>
              </Show>
              <div class="review-comments-add">
                <Show
                  when={reviewComposerOpen()}
                  fallback={
                    <button
                      type="button"
                      class="comment-field"
                      data-testid="review-comment-open"
                      disabled={!canReviewComment()}
                      onClick={openReviewComposer}
                      onFocus={openReviewComposer}
                    >
                      Start a new comment on the whole review...
                    </button>
                  }
                >
                  <Composer
                    caret={caret}
                    ctx={ctx}
                    patchsetNum={props.patchsetNum}
                    anchor={{ kind: "review" }}
                    mutate={mutate}
                    onSubmitOverride={!canComment() && canPRComment() ? prCommentSubmit : undefined}
                    onClose={() => setReviewComposerOpen(false)}
                  />
                </Show>
              </div>
            </div>
          </Show>
        </section>
      </Show>
      <For each={props.files}>
        {(file, i) => (
          <FileSection
            file={file}
            view={view()}
            repo={props.repo}
            eager={i() < prefetch}
            fetchFn={(priority) => fetcher.fetch(file.path, priority)}
            bindPrefetch={(fn) => (prefetchers[i()] = fn)}
            expandContext={expandContext}
            overlayFor={overlayFor}
            markerFor={markerFor}
            onCompose={canCompose() ? onCompose : undefined}
            oldSide={!commentsDisabled() && !!props.oldSideBase}
            onComposeOld={canComposeOld() ? onComposeOld : undefined}
            onSelectStart={canSelectRange() ? onSelectStart : undefined}
            spans={commentsDisabled() ? undefined : spansFor(file.path)}
            collapsed={isFileCollapsed(file.path)}
            onToggleCollapsed={() => toggleFileCollapsed(file.path)}
            observe={observe}
            loadPreview={loadPreview}
            preview={!diffShown().has(file.path)}
            onPreviewChange={(on) => setPreview(file.path, on)}
            head={findings() ? (fd) => findings()!.head(file.path, fd) : undefined}
          />
        )}
      </For>
      {findings()?.notInDiff(props.files.map((f) => f.path))}
      <Show when={!commentsDisabled()}>
        <OutdatedBucket threads={placed().outdated} ui={threadUI} interactions={interactions()} />
      </Show>
      <Show when={jumpRoom() > 0}>
        <div class="dv-jump-room" aria-hidden="true" style={{ height: `${jumpRoom()}px` }} />
      </Show>
    </div>
  );
}
