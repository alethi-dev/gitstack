import { For, Show, createSignal, onCleanup, onMount } from "solid-js";
import type { Draft } from "../shared/api-types";
import { emitDraftsPublished, subscribeDraftChanged } from "../shared/draftBus";
import { clear, listForReview } from "../shared/drafts";
import { publishAll } from "../shared/publishAll";
import { mutations } from "../diff-viewer/mutations";
import type { ReviewCtx } from "../diff-viewer/lib/urls";

export interface PublishAllIndicatorProps {
  ctx: ReviewCtx;
  patchsetNum: number;
}

interface FailureRow {
  label: string;
  message: string;
}

// Counts pending drafts for this review (owned by the DiffViewer, surfaced via
// draftBus) and submits them all in one batch. The DiffViewer picks up the
// new comments from the submits' SSE echoes (see submitOne).
export function PublishAllIndicator(props: PublishAllIndicatorProps) {
  const [drafts, setDrafts] = createSignal<Draft[]>([]);
  const [pending, setPending] = createSignal(false);
  const [failures, setFailures] = createSignal<FailureRow[]>([]);

  const rescan = () =>
    setDrafts(listForReview(props.ctx.repo, props.ctx.reviewId, props.patchsetNum));

  onMount(() => {
    rescan();
    onCleanup(subscribeDraftChanged(props.ctx.repo, props.ctx.reviewId, rescan));
  });

  // Note: we deliberately do NOT save the responses to the shared store here.
  // Saving with a post-mutation etag would make the DiffViewer's SSE-echo
  // conditional GET return 304 and suppress the cross-widget refresh. Letting
  // the echo do a real GET is what propagates the published comments into
  // the viewer.
  const submitOne = async (d: Draft): Promise<void> => {
    if (d.kind === "reply" && d.replyToCommentId !== undefined) {
      await mutations.replyToThread(props.ctx, d.replyToCommentId, d.body);
    } else if (d.kind === "compose" && d.anchor !== undefined) {
      await mutations.composeComment(props.ctx, d.anchor, d.body);
    } else {
      throw { code: "malformed_draft", message: "draft missing target", status: 0 };
    }
  };

  const onClick = async () => {
    setPending(true);
    setFailures([]);
    const snapshot = drafts();
    try {
      const res = await publishAll(snapshot, submitOne);
      for (const d of res.succeeded) clear(d.key);
      // Tell the still-mounted compose/reply editors whose drafts just posted to
      // close themselves — clearing localStorage alone leaves their local body
      // signal (and thus the visible textarea) untouched.
      if (res.succeeded.length > 0) {
        emitDraftsPublished(
          props.ctx.repo,
          props.ctx.reviewId,
          res.succeeded.map((d) => d.key),
        );
      }
      setFailures(
        res.failed.map((f) => ({
          label: draftLabel(f.draft),
          message:
            (f.err as { message?: string })?.message ??
            (f.err as { code?: string })?.code ??
            "submit failed",
        })),
      );
    } finally {
      setPending(false);
      rescan();
    }
  };

  // The review bar's width steps (review-bar.css "Shrink steps") pick the
  // label: "2 pending · Publish all drafts" when the bar is wide, one
  // "Publish 2" button once it is not, so a draft never squeezes the
  // compare control or the actions. The full wording stays in the tooltip
  // and accessible name.
  const fullLabel = () =>
    `Publish all ${drafts().length} pending ${drafts().length === 1 ? "draft" : "drafts"}`;
  return (
    <Show when={drafts().length > 0}>
      <div data-testid="publish-all" class="publish-all">
        <div class="publish-all-row">
          <span data-testid="publish-all-count" class="bw-wide">
            {drafts().length} pending
          </span>
          <button
            type="button"
            class="gs-btn gs-btn-sm gs-btn-secondary"
            data-testid="publish-all-button"
            onClick={onClick}
            disabled={pending()}
            aria-label={pending() ? "Publishing drafts" : fullLabel()}
            title={fullLabel()}
          >
            <Show when={!pending()} fallback="Publishing…">
              <span class="bw-wide">Publish all drafts</span>
              <span class="bw-compact">Publish {drafts().length}</span>
            </Show>
          </button>
        </div>
        <Show when={failures().length > 0}>
          <ul data-testid="publish-all-failures" class="publish-all-failures">
            <For each={failures()}>
              {(f) => (
                <li>
                  {f.label}: {f.message}
                </li>
              )}
            </For>
          </ul>
        </Show>
      </div>
    </Show>
  );
}

function draftLabel(draft: Draft): string {
  if (draft.kind === "reply") return "Reply draft";
  if (draft.anchor?.kind === "review" || draft.anchor?.kind === "change") {
    return "Review comment draft";
  }
  if (draft.anchor?.file) return `Comment draft on ${draft.anchor.file}`;
  return "Comment draft";
}
