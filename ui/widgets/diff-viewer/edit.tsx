import { Show, createSignal } from "solid-js";
import { mutations, type SaveMutation } from "./mutations";
import { canDelete, canEdit, type CommentLike } from "./lib/capabilities";
import type { Capabilities } from "../shared/api-types";
import type { ReviewCtx } from "./lib/urls";
import type { CommentEditState } from "./threadState";
import { focusSoon, useCaret, type CaretMemory } from "./caretMemory";
import { MarkdownField, MarkdownHint, forgetMarkdownField } from "./markdownField";

export interface CommentForEdit extends CommentLike {
  body: string; // raw markdown — the edit textarea hydrates from this
  // Moderation: whether a maintainer hid it, and who wrote it (whom a repo
  // owner may block).
  hidden?: boolean;
  author?: { ulid?: string; handle?: string };
}

// shell.js (loaded on every page) installs window.gsConfirm — the in-app
// replacement for window.confirm. Typed locally since the project keeps no
// ambient window declarations. Resolves false when unavailable, so a missing
// dialog can never delete without consent.
type GsConfirmOptions = {
  title?: string;
  message: string;
  confirmLabel?: string;
  cancelLabel?: string;
  danger?: boolean;
};
function gsConfirm(opts: GsConfirmOptions): Promise<boolean> {
  const fn = (window as unknown as { gsConfirm?: (o: GsConfirmOptions) => Promise<boolean> })
    .gsConfirm;
  return fn ? fn(opts) : Promise.resolve(false);
}

export interface EditDeleteProps {
  ctx: ReviewCtx;
  comment: CommentForEdit;
  caps: Partial<Capabilities>;
  // Whether the edit form is open, and its in-progress text. Owned by the
  // DiffViewer (see threadState.ts) because this component is rebuilt whenever
  // the review aggregate notifies, and an edit draft is persisted nowhere.
  ui: CommentEditState;
  // Optional so a standalone EditDelete still renders; the viewer always wires it.
  caret?: CaretMemory;
  mutate: SaveMutation;
}

// Capability-gated edit + delete controls for one comment. Pessimistic: the
// list re-renders from the aggregate the server returns (saved via mutate).
export function EditDelete(props: EditDeleteProps) {
  const commentId = () => props.comment.comment_id;
  const caretRef = useCaret(
    () => props.caret,
    () => `edit:${commentId()}`,
  );
  const editing = () => props.ui.editing(commentId());
  const draft = () => props.ui.editDraft(commentId());
  const [pending, setPending] = createSignal(false);
  const [err, setErr] = createSignal<string | null>(null);

  // Closing the form for good forgets its Write / Preview tab.
  const closeEditor = () => {
    forgetMarkdownField(`edit:${commentId()}`);
    props.ui.closeEdit(commentId());
  };

  const editable = () => canEdit(props.comment, props.caps);
  const deletable = () => canDelete(props.comment, props.caps);
  const authorUlid = () => props.comment.author?.ulid ?? "";
  const authorBlocked = () => (props.caps.blocked_authors ?? []).includes(authorUlid());
  // A maintainer hides or shows again anyone else's comment, except one
  // hidden because its author is blocked: unblocking shows those. Their
  // own (the ones they may edit) they delete instead.
  const hideable = () => (props.caps.can_hide_comments ?? false) && !authorBlocked() && !editable();
  const blockable = () => (props.caps.blockable_authors ?? []).includes(authorUlid());

  const run = async (save: () => Promise<unknown>, what: string) => {
    setPending(true);
    setErr(null);
    try {
      await save();
    } catch (e) {
      setErr((e as { message?: string })?.message ?? `${what} failed`);
    } finally {
      setPending(false);
    }
  };
  const onHide = () =>
    run(
      () =>
        props.mutate(() => mutations.hideComment(props.ctx, commentId(), !props.comment.hidden)),
      "hide",
    );
  const onBlock = async (block: boolean) => {
    const handle = props.comment.author?.handle || "this user";
    if (block) {
      const ok = await gsConfirm({
        title: `Block @${handle}`,
        message: `Hides @${handle}'s comments on this repo, closes their lanes and refuses their pushes. You can unblock them in the repo's settings.`,
        confirmLabel: "Block",
        danger: true,
      });
      if (!ok) return;
    }
    await run(
      () => props.mutate(() => mutations.blockUser(props.ctx, authorUlid(), block), "refresh"),
      block ? "block" : "unblock",
    );
  };

  const onSubmitEdit = async () => {
    if (draft().trim() === "") return;
    setPending(true);
    setErr(null);
    try {
      await props.mutate(() => mutations.editComment(props.ctx, props.comment.comment_id, draft()));
      closeEditor();
    } catch (e) {
      setErr((e as { message?: string })?.message ?? "edit failed");
    } finally {
      setPending(false);
    }
  };

  const onDelete = async () => {
    const ok = await gsConfirm({
      title: "Delete comment",
      message: "Delete this comment?",
      confirmLabel: "Delete",
      danger: true,
    });
    if (!ok) return;
    setPending(true);
    setErr(null);
    try {
      await props.mutate(() => mutations.deleteComment(props.ctx, props.comment.comment_id));
    } catch (e) {
      setErr((e as { message?: string })?.message ?? "delete failed");
    } finally {
      setPending(false);
    }
  };

  return (
    <div data-testid="edit-delete" class="comment-controls">
      <Show when={!editing()}>
        <span class="comment-actions">
          <Show when={editable()}>
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-ghost"
              data-testid="comment-edit"
              onClick={(e) => {
                const controls = e.currentTarget.closest(".comment-controls");
                props.ui.openEdit(commentId(), props.comment.body);
                focusSoon(() =>
                  controls?.querySelector<HTMLTextAreaElement>('[data-testid="edit-body"]'),
                );
              }}
            >
              Edit
            </button>
          </Show>
          <Show when={deletable()}>
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-ghost"
              data-testid="comment-delete"
              onClick={onDelete}
              disabled={pending()}
            >
              Delete
            </button>
          </Show>
          <Show when={hideable()}>
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-ghost"
              data-testid="comment-hide"
              onClick={onHide}
              disabled={pending()}
            >
              {props.comment.hidden ? "Unhide" : "Hide"}
            </button>
          </Show>
          <Show when={blockable()}>
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-ghost"
              data-testid="comment-block"
              onClick={() => void onBlock(true)}
              disabled={pending()}
            >
              Block
            </button>
          </Show>
          <Show when={authorBlocked()}>
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-ghost"
              data-testid="comment-unblock"
              onClick={() => void onBlock(false)}
              disabled={pending()}
            >
              Unblock
            </button>
          </Show>
        </span>
      </Show>
      <Show when={editing()}>
        <div class="comment-edit-form">
          <MarkdownField
            testid="edit-body"
            stateKey={`edit:${commentId()}`}
            textareaRef={caretRef}
            value={draft()}
            onInput={(e) => props.ui.setEditDraft(commentId(), e.currentTarget.value)}
            rows={3}
          />
          <div class="comment-edit-actions">
            <MarkdownHint />
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-secondary"
              data-testid="edit-cancel"
              onClick={closeEditor}
            >
              Cancel
            </button>
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-primary"
              data-testid="edit-submit"
              onClick={onSubmitEdit}
              disabled={draft().trim() === "" || pending()}
            >
              Save
            </button>
          </div>
        </div>
      </Show>
      <Show when={err() !== null}>
        <div data-testid="edit-error" class="comment-error">
          {err()}
        </div>
      </Show>
    </div>
  );
}
