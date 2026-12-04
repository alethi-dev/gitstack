import { createMemo, createSignal, onCleanup, onMount } from "solid-js";
import { mutations, type SaveMutation } from "./mutations";
import { subscribeDraftsPublished } from "../shared/draftBus";
import { refusalText } from "../shared/refusals";
import { clear, keyForReply, load, save } from "../shared/drafts";
import type { ReviewCtx } from "./lib/urls";
import { useCaret, type CaretMemory } from "./caretMemory";
import { MarkdownField, MarkdownHint, forgetMarkdownField } from "./markdownField";

export interface ReplyProps {
  ctx: ReviewCtx;
  patchsetNum: number;
  rootCommentId: string; // root ULID; server rejects replies-to-replies
  mutate: SaveMutation;
  onClose: () => void;
  // Carries focus and caret across the remounts the overlay forces on us.
  caret?: CaretMemory;
  // When set, replaces the native replyToThread mutation with a caller-owned
  // submit (PR-synced reviews write the reply back to GitHub and reload).
  // Receives the trimmed-nonempty body; should throw on failure.
  onSubmitOverride?: (body: string) => Promise<void>;
}

// Reply to an existing thread. Pessimistic, same as Composer.
export function Reply(props: ReplyProps) {
  const key = createMemo(() =>
    keyForReply(props.ctx.repo, props.ctx.reviewId, props.patchsetNum, props.rootCommentId),
  );
  const caretRef = useCaret(
    () => props.caret,
    () => `reply:${props.rootCommentId}`,
  );
  const [body, setBody] = createSignal("");
  const [pending, setPending] = createSignal(false);
  const [err, setErr] = createSignal<string | null>(null);
  const [refused, setRefused] = createSignal(false);

  onMount(() => {
    const existing = load(key());
    if (existing !== null) setBody(existing.body);
  });

  // Close when "publish all drafts" posts this reply: the reply lands via the
  // viewer's refresh, so the editor should disappear just like a single submit.
  onCleanup(
    subscribeDraftsPublished(props.ctx.repo, props.ctx.reviewId, (keys) => {
      if (keys.has(key())) close();
    }),
  );

  // Closing for good (sent, cancelled, published) forgets the editor's tab.
  const close = () => {
    forgetMarkdownField(key());
    props.onClose();
  };

  const onInput = (e: InputEvent & { currentTarget: HTMLTextAreaElement }) => {
    const v = e.currentTarget.value;
    setBody(v);
    if (v.trim() === "") {
      clear(key());
    } else {
      save(key(), {
        key: key(),
        kind: "reply",
        repo: props.ctx.repo,
        reviewId: props.ctx.reviewId,
        patchsetNum: props.patchsetNum,
        replyToCommentId: props.rootCommentId,
        body: v,
        savedAt: Date.now(),
      });
    }
  };

  const onSubmit = async () => {
    if (body().trim() === "") return;
    setPending(true);
    setErr(null);
    try {
      if (props.onSubmitOverride) {
        await props.onSubmitOverride(body());
      } else {
        await props.mutate(() => mutations.replyToThread(props.ctx, props.rootCommentId, body()));
      }
      clear(key());
      close();
    } catch (e) {
      // A refusal of the viewer will not pass on a retry, so no draft is
      // left waiting to be published; the text stays in the box.
      const refused = refusalText(e);
      if (refused) clear(key());
      setRefused(refused !== null);
      setErr(refused ?? (e as { message?: string })?.message ?? "reply failed");
    } finally {
      setPending(false);
    }
  };

  const onCancel = () => {
    clear(key());
    setBody("");
    close();
  };

  return (
    <div data-testid="reply" class="comment-reply">
      <MarkdownField
        testid="reply-body"
        stateKey={key()}
        textareaRef={caretRef}
        value={body()}
        onInput={onInput}
        rows={2}
        placeholder="Reply…"
      />
      {err() !== null && (
        <div
          data-testid="reply-error"
          class="reply-error"
          classList={{ "is-refusal": refused() }}
          role="alert"
        >
          {err()}
        </div>
      )}
      <div class="reply-actions">
        <MarkdownHint />
        <button
          type="button"
          class="gs-btn gs-btn-sm gs-btn-secondary"
          data-testid="reply-cancel"
          onClick={onCancel}
        >
          Cancel
        </button>
        <button
          type="button"
          class="gs-btn gs-btn-sm gs-btn-primary"
          data-testid="reply-submit"
          onClick={onSubmit}
          disabled={body().trim() === "" || pending()}
        >
          {pending() ? "Sending…" : "Send"}
        </button>
      </div>
    </div>
  );
}
