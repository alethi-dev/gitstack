// Per-file diff sections: the lazily-fetched file slot, its loading
// placeholder, and the header line-summary meta. FileSection owns one file's
// fetch/expand lifecycle; the DiffViewer supplies the fetcher, overlays, and
// collapse state.
import { Show, createEffect, createSignal, onMount } from "solid-js";
import type { JSX } from "solid-js";
import type { AnchorSide } from "../shared/api-types";
import type { FileDiff } from "./types";
import {
  DiffPath,
  FileDiffBody,
  LineCounts,
  type ComposeHandler,
  type DiffView,
  type LineSpans,
  type MarkdownPreviewLoader,
  type SelectStartHandler,
} from "./renderer";
import type { DiffGap, ExpandKind } from "./gaps";
import type { CommentThreadView } from "./overlay";
import type { DiffViewerFile } from "./view";
import type { FetchPriority } from "./fetcher";
import { pendingBodyHeight, pendingFileHeight } from "./pendingHeight";

export function FileSection(props: {
  file: DiffViewerFile;
  view: DiffView;
  repo?: string; // "ns/name", forwarded to the body for image previews
  eager: boolean;
  // fetchFn asks for the file's diff. Asking again at "visible" while a
  // "background" request waits moves it ahead of the background work.
  fetchFn: (priority: FetchPriority) => Promise<FileDiff>;
  // bindPrefetch hands the viewer this file's background load, which starts
  // the fetch at background priority unless it has started already (or the
  // file is collapsed) and then answers null. The background load rejects
  // when its request fails.
  bindPrefetch?: (prefetch: () => Promise<void> | null) => void;
  expandContext: (fd: FileDiff, gap: DiffGap, kind: ExpandKind) => Promise<FileDiff>;
  // side "old" asks about an old-side (removed) line, numbered by old_num.
  overlayFor: (
    file: string,
    num: number,
    side?: AnchorSide,
  ) => ReturnType<typeof CommentThreadView> | null;
  markerFor: (
    file: string,
    num: number,
    side?: AnchorSide,
  ) => { count: number; expanded: boolean; onToggle: () => void } | null;
  // Present when old-side threads place on this diff (oldOverlay/oldMarker)
  // and a removed line can take a new comment (onComposeOld).
  oldSide?: boolean;
  onComposeOld?: ComposeHandler;
  onCompose?: ComposeHandler;
  onSelectStart?: SelectStartHandler;
  spans?: LineSpans;
  collapsed: boolean;
  onToggleCollapsed: () => void;
  observe: (el: Element, onEnter: () => void) => void;
  loadPreview?: MarkdownPreviewLoader; // enables the markdown Preview switch
  // preview is the file's Diff / Preview choice, held by the viewer so a
  // thread jump can switch the file back to its diff.
  preview: boolean;
  onPreviewChange: (preview: boolean) => void;
  // head is what goes at the head of the loaded file: its findings outside
  // the diff.
  head?: (fd: FileDiff) => JSX.Element | null;
}) {
  const [diff, setDiff] = createSignal<FileDiff | null>(null);
  const [error, setError] = createSignal<string | null>(null);
  const [visible, setVisible] = createSignal(props.eager);
  const [expanding, setExpanding] = createSignal(false);
  // The priority this file was first asked for at, and whether that request
  // has answered.
  let requested: FetchPriority | null = null;
  let settled = false;
  let slot: HTMLElement | undefined;

  const load = (priority: FetchPriority): Promise<void> | null => {
    if (settled || requested === "visible") return null;
    if (requested === "background") {
      // Already asked for in the background: only raise its priority.
      if (priority === "visible") {
        requested = "visible";
        void props.fetchFn("visible").catch(() => {});
      }
      return null;
    }
    requested = priority;
    return props.fetchFn(priority).then(
      (d) => {
        settled = true;
        setDiff(d);
      },
      (e) => {
        if (requested === "visible") {
          settled = true;
          setError(String(e));
        } else requested = null; // nobody was waiting: fetch again when it scrolls into view
        if (priority === "background") throw e; // tells the prefetch to stop
      },
    );
  };
  props.bindPrefetch?.(() => (props.collapsed ? null : load("background")));

  const onExpandGap = async (gap: DiffGap, kind: ExpandKind) => {
    const cur = diff();
    if (!cur || expanding()) return;
    setExpanding(true);
    try {
      setDiff(await props.expandContext(cur, gap, kind));
    } catch {
      // Transient fetch failure: keep the gap collapsed; the expander stays.
    } finally {
      setExpanding(false);
    }
  };

  onMount(() => {
    if (!props.eager && slot) props.observe(slot, () => setVisible(true));
  });
  createEffect(() => {
    if (!props.collapsed && visible()) load("visible");
  });

  return (
    <section
      id={`file-${props.file.path}`}
      class="diff-file-slot"
      data-path={props.file.path}
      ref={slot}
      // The size an off-screen slot that never rendered is laid out at
      // (content-visibility in diff.css); once rendered, the browser keeps
      // the slot's last real size instead ("auto").
      style={{
        "contain-intrinsic-block-size": `auto ${pendingFileHeight(props.file, props.view, props.collapsed)}px`,
      }}
    >
      <Show
        when={diff()}
        fallback={
          <FilePending
            file={props.file}
            view={props.view}
            collapsed={props.collapsed}
            onToggleCollapsed={props.onToggleCollapsed}
          />
        }
      >
        <FileDiffBody
          diff={diff()!}
          view={props.view}
          repo={props.repo}
          summary={props.file}
          collapsed={props.collapsed}
          overlay={(n) => props.overlayFor(props.file.path, n)}
          marker={(n) => props.markerFor(props.file.path, n)}
          oldOverlay={
            props.oldSide ? (n) => props.overlayFor(props.file.path, n, "old") : undefined
          }
          oldMarker={props.oldSide ? (n) => props.markerFor(props.file.path, n, "old") : undefined}
          onComposeOld={props.onComposeOld}
          onToggleCollapsed={props.onToggleCollapsed}
          onCompose={props.onCompose}
          onSelectStart={props.onSelectStart}
          spans={props.spans}
          onExpandGap={onExpandGap}
          expandBusy={expanding()}
          loadPreview={props.loadPreview}
          preview={props.preview}
          onPreviewChange={props.onPreviewChange}
          head={props.head?.(diff()!)}
        />
      </Show>
      <Show when={error()}>
        <div class="diff-error" data-testid="diff-error">
          {error()}
        </div>
      </Show>
    </section>
  );
}

function FilePending(props: {
  file: DiffViewerFile;
  view: DiffView;
  collapsed: boolean;
  onToggleCollapsed: () => void;
}) {
  const bodyHeight = () => pendingBodyHeight(props.file, props.view);
  return (
    <div
      class="diff-file diff-file-loading"
      data-path={props.file.path}
      data-status={props.file.status}
      data-collapsed={props.collapsed ? "true" : "false"}
    >
      <button
        type="button"
        class="diff-file-header"
        data-testid="diff-file-header"
        aria-expanded={props.collapsed ? "false" : "true"}
        onClick={props.onToggleCollapsed}
      >
        <span class="diff-file-caret" aria-hidden="true">
          {props.collapsed ? "+" : "-"}
        </span>
        <DiffPath
          path={props.file.path}
          oldPath={props.file.status === "renamed" ? props.file.old_path : undefined}
        />
        <span class="diff-status">{props.file.status}</span>
        <FileHeaderMeta file={props.file} />
      </button>
      {/* The body reserves about the height the loaded diff will take, so
          the diff replaces it without moving the files below. */}
      <Show when={!props.collapsed && bodyHeight() > 0}>
        <div
          class="diff-loading-body"
          data-testid="diff-placeholder"
          aria-label={`Loading ${props.file.path}`}
          style={{ height: `${bodyHeight()}px` }}
        >
          <span></span>
          <span></span>
          <span></span>
        </div>
      </Show>
    </div>
  );
}

function FileHeaderMeta(props: { file: DiffViewerFile }) {
  const changed = () =>
    (props.file.added_lines ?? 0) +
    (props.file.modified_lines ?? 0) +
    (props.file.removed_lines ?? 0);
  return (
    <>
      <LineCounts
        added={props.file.added_lines}
        modified={props.file.modified_lines}
        removed={props.file.removed_lines}
      />
      <Show when={props.file.auto_collapse_reason}>
        <span class="diff-auto-reason">{props.file.auto_collapse_reason}</span>
      </Show>
      <Show when={changed() === 0 && props.file.binary}>
        <span class="diff-auto-reason">binary</span>
      </Show>
    </>
  );
}
