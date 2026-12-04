import { Show, createSignal } from "solid-js";
import { mutations, type SaveMutation } from "./mutations";
import { canReopen, canResolve } from "./lib/capabilities";
import type { Capabilities, Thread } from "../shared/api-types";
import type { ReviewCtx } from "./lib/urls";

export interface ThreadActionsProps {
  ctx: ReviewCtx;
  rootCommentId: string;
  thread: Thread; // committed resolution state from the aggregate
  caps: Partial<Capabilities>;
  mutate: SaveMutation;
}

// Resolve / Reopen, in the thread card's header. Which one the viewer may use
// follows the committed state: resolvable_thread_ids for an open thread,
// reopenable_thread_ids for a resolved one. Optimistic: the label flips
// immediately; on error the optimistic override is dropped and the committed
// prop state shows again.
// On success the override is cleared after mutate has saved the aggregate,
// so the committed value (now equal to the optimistic one) shows through.
export function ThreadActions(props: ThreadActionsProps) {
  const [optResolved, setOptResolved] = createSignal<boolean | undefined>(undefined);
  const [pending, setPending] = createSignal(false);
  const [err, setErr] = createSignal<string | null>(null);

  const resolved = () => optResolved() ?? props.thread.resolved;

  const canRes = () =>
    props.thread.resolved
      ? canReopen(props.rootCommentId, props.caps)
      : canResolve(props.rootCommentId, props.caps);

  const onToggleResolve = async () => {
    const next = !resolved();
    setOptResolved(next);
    setPending(true);
    setErr(null);
    try {
      await props.mutate(() =>
        next
          ? mutations.resolveThread(props.ctx, props.rootCommentId)
          : mutations.unresolveThread(props.ctx, props.rootCommentId),
      );
      setOptResolved(undefined);
    } catch (e) {
      setOptResolved(undefined);
      setErr((e as { message?: string })?.message ?? "toggle failed");
    } finally {
      setPending(false);
    }
  };

  return (
    <div data-testid="thread-actions" class="thread-actions">
      <Show when={canRes()}>
        <button
          type="button"
          data-testid="thread-resolve-toggle"
          class="gs-btn gs-btn-sm"
          classList={{ "gs-btn-secondary": !resolved(), "gs-btn-ghost": resolved() }}
          aria-pressed={resolved() ? "true" : "false"}
          onClick={onToggleResolve}
          disabled={pending()}
        >
          {resolved() ? "Reopen" : "Resolve"}
        </button>
      </Show>
      <Show when={err() !== null}>
        <span data-testid="thread-error" class="thread-error">
          {err()}
        </span>
      </Show>
    </div>
  );
}
