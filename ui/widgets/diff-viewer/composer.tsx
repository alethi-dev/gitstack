import { Show, createMemo, createSignal, onCleanup, onMount } from "solid-js";
import { mutations, type SaveMutation } from "./mutations";
import { subscribeDraftsPublished } from "../shared/draftBus";
import { refusalText } from "../shared/refusals";
import { clear, keyForCompose, load, save } from "../shared/drafts";
import type { Anchor } from "../shared/api-types";
import { lineSpanTitle } from "./comments";
import type { ReviewCtx } from "./lib/urls";
import { useCaret, type CaretMemory } from "./caretMemory";
import { MarkdownField, MarkdownHint, forgetMarkdownField } from "./markdownField";

export interface ComposerProps {
  ctx: ReviewCtx;
  patchsetNum: number;
  anchor: Anchor;
  // Runs the comment mutation and saves its response aggregate to the shared
  // store, so the comment list re-renders from server truth.
  mutate: SaveMutation;
  // When set, replaces the native /submit + aggregate flow with a caller-owned
  // submit (used by PR-synced reviews, which write the comment back to GitHub
  // and reload rather than mutating the native aggregate). Receives the
  // trimmed-nonempty body and should throw on failure so the error shows inline.
  onSubmitOverride?: (body: string) => Promise<void>;
  onClose: () => void;
  // Optional so a standalone Composer still renders; the viewer always wires it.
  caret?: CaretMemory;
}

// composerTitle names the lines an inline composer comments on, worded like
// a posted thread's title (threadTitle) so the card reads the same before and
// after it is sent.
export function composerTitle(anchor: Anchor): string {
  const start = anchor.start_line ?? 0;
  const end = anchor.end_line ?? start;
  return lineSpanTitle(start, end, anchor.side === "old");
}

// New-comment composer anchored to a line range. Pessimistic: the comment
// appears only after the server confirms (the response is the new aggregate).
// On a diff line it renders as a card shaped like a posted thread: a header
// naming the lines, then the editor, so a draft and the thread it becomes
// look like one thing.
export function Composer(props: ComposerProps) {
  const inline = () => props.anchor.kind === "line" || props.anchor.kind === "range";
  const key = createMemo(() =>
    keyForCompose(props.ctx.repo, props.ctx.reviewId, props.patchsetNum, props.anchor),
  );
  const caretRef = useCaret(
    () => props.caret,
    () => `compose:${key()}`,
  );
  const [body, setBody] = createSignal("");
  const [pending, setPending] = createSignal(false);
  const [err, setErr] = createSignal<string | null>(null);
  const [refused, setRefused] = createSignal(false);

  onMount(() => {
    const existing = load(key());
    if (existing !== null) setBody(existing.body);
  });

  // Close when "publish all drafts" posts this draft: the comment lands via the
  // viewer's refresh, so the composer should disappear just like a single submit.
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
        kind: "compose",
        repo: props.ctx.repo,
        reviewId: props.ctx.reviewId,
        patchsetNum: props.patchsetNum,
        anchor: props.anchor,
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
        await props.mutate(() => mutations.composeComment(props.ctx, props.anchor, body()));
      }
      clear(key());
      close();
    } catch (e) {
      // A refusal of the viewer will not pass on a retry, so no draft is
      // left waiting to be published; the text stays in the box.
      const refused = refusalText(e);
      if (refused) clear(key());
      setRefused(refused !== null);
      setErr(refused ?? (e as { message?: string })?.message ?? "submit failed");
    } finally {
      setPending(false);
    }
  };

  return (
    // Escape cancels, like the Cancel button: the draft stays saved, and a
    // line composer's highlighted span clears with it.
    <div
      data-testid="composer"
      class="comment-composer"
      classList={{ "is-inline": inline() }}
      onKeyDown={(e) => {
        if (e.key !== "Escape" || pending()) return;
        e.stopPropagation();
        close();
      }}
    >
      <Show when={inline()}>
        <div class="comment-composer-head">
          <span class="comment-thread-state">New</span>
          <span class="comment-thread-title">{composerTitle(props.anchor)}</span>
        </div>
      </Show>
      <MarkdownField
        testid="composer-body"
        stateKey={key()}
        textareaRef={caretRef}
        value={body()}
        onInput={onInput}
        rows={3}
        placeholder="Leave a comment…"
      />
      {err() !== null && (
        <div
          data-testid="composer-error"
          class="composer-error"
          classList={{ "is-refusal": refused() }}
          role="alert"
        >
          {err()}
        </div>
      )}
      <div class="composer-actions">
        <MarkdownHint />
        <button
          type="button"
          class="gs-btn gs-btn-sm gs-btn-secondary"
          data-testid="composer-cancel"
          onClick={close}
        >
          Cancel
        </button>
        <button
          type="button"
          class="gs-btn gs-btn-sm gs-btn-primary"
          data-testid="composer-submit"
          onClick={onSubmit}
          disabled={body().trim() === "" || pending()}
        >
          {pending() ? "Sending…" : "Submit"}
        </button>
      </div>
    </div>
  );
}
