import { For, Show, createSignal } from "solid-js";
import { lineSpanTitle, type CommentThread } from "./comments";
import type { ThreadUIState } from "./threadState";
import type { Capabilities } from "../shared/api-types";
import type { ReviewCtx } from "./lib/urls";
import { EditDelete } from "./edit";
import type { SaveMutation } from "./mutations";
import { focusSoon, type CaretMemory } from "./caretMemory";
import { ThreadActions } from "./threadActions";
import { Reply } from "./reply";

// Optional interaction context. When present, CommentThreadView layers
// edit/delete (per comment), resolve (per thread), and a reply box onto the
// otherwise read-only thread. The read-only render (Slice 5) is unchanged when
// this is omitted.
export interface ThreadInteractionProps {
  ctx: ReviewCtx;
  patchsetNum: number;
  caps: Partial<Capabilities>;
  mutate: SaveMutation;
  // PR-synced reviews: write a reply back to GitHub instead of the native
  // mutation. Bound per-thread to the thread root id.
  onReplySubmitOverride?: (rootId: string, body: string) => Promise<void>;
  // Shared across every editor in the viewer, so only one caret is ever in
  // flight and a restore cannot fire into the wrong thread.
  caret: CaretMemory;
}

// CommentThreadView renders one thread as a card: a header tinted by state
// (amber while open, green once resolved) carrying the state word, where the
// thread sits, its comment count, the resolve/reopen action, and a single
// boxed chevron that collapses the card; then the comments and an
// always-visible "Reply..." field. A collapsed card keeps a one-line preview
// of its first comment in the header. Comment bodies are the server-rendered,
// sanitized body_html set via innerHTML: no client-side markdown and no
// fallback to the raw body (spec §DiffViewer / Plan 0).
//
// Collapse and reply-editor state are read from `ui`, not held here: this
// component is rebuilt whenever the aggregate notifies (see threadState.ts), so
// a local signal would be reseeded by events that have nothing to do with the
// thread the reader is working in.
export function CommentThreadView(props: {
  thread: CommentThread;
  ui: ThreadUIState;
  interactions?: ThreadInteractionProps;
  // Called when the reader presses or focuses anywhere in the card, so the
  // viewer can highlight the lines the thread is about.
  onActivate?: () => void;
}) {
  const root = () => props.thread.comments[0];
  const resolved = () => root()?.thread.resolved ?? false;
  const collapsed = () => props.ui.collapsed(props.thread);
  const replying = () => props.ui.replying(props.thread);
  // Native reviews allow replies on any thread. PR-synced inline write-back only
  // applies to mirrored review-comment threads (rootId "gh-rc-<id>"); the synced
  // conversation ("gh-conv-") and formal-review ("gh-rev-") threads have no
  // inline reply endpoint, so don't offer a Reply that can only 400.
  const canReply = () => {
    const caps = props.interactions?.caps;
    if (caps?.can_comment === true) return true;
    return caps?.can_comment_pr_inline === true && props.thread.rootId.startsWith("gh-rc-");
  };
  // A folded, resolved card is a one-line record: it shows its preview and the
  // chevron only. Everywhere else the header carries the thread's action.
  const showAction = () => !(collapsed() && resolved());
  // The "Reply..." field swaps itself for the Reply editor; focus follows once,
  // on open (never on the remounts an aggregate notification forces).
  const openReply = (e: Event) => {
    const card = (e.currentTarget as HTMLElement).closest(".comment-thread");
    props.ui.setReplying(props.thread, true);
    focusSoon(() => card?.querySelector<HTMLTextAreaElement>('[data-testid="reply-body"]'));
  };
  return (
    <div
      classList={{
        "comment-thread": true,
        "is-resolved": resolved(),
        "is-collapsed": collapsed(),
      }}
      data-root-id={props.thread.rootId}
      data-testid="comment-thread"
      data-resolved={resolved() ? "true" : "false"}
      data-tour="thread"
      onPointerDown={() => props.onActivate?.()}
      onFocusIn={() => props.onActivate?.()}
    >
      <div
        class="comment-thread-head"
        tabindex="-1"
        onClick={(e) => {
          // A press anywhere on the header folds or unfolds the thread, like
          // its chevron; the header's own controls (Resolve, the chevron)
          // keep their meaning, and a text selection is left alone.
          if ((e.target as Element).closest("button, a, input, textarea, select")) return;
          if (window.getSelection()?.toString()) return;
          props.ui.toggleCollapsed(props.thread);
        }}
      >
        <span class="comment-thread-state" data-testid="comment-thread-state">
          <Show when={resolved()} fallback="Open">
            <CheckGlyph />
            Resolved
          </Show>
        </span>
        <span class="comment-thread-title">{threadTitle(props.thread)}</span>
        <span class="comment-thread-count">{commentCountLabel(props.thread.comments.length)}</span>
        <Show when={collapsed()} fallback={<span class="comment-thread-spacer" />}>
          <span class="comment-thread-preview" data-testid="comment-thread-preview">
            {threadPreview(props.thread)}
          </span>
        </Show>
        <Show when={props.interactions && showAction()}>
          <ThreadActions
            ctx={props.interactions!.ctx}
            rootCommentId={props.thread.rootId}
            thread={root()?.thread ?? { resolved: false }}
            caps={props.interactions!.caps}
            mutate={props.interactions!.mutate}
          />
        </Show>
        <button
          type="button"
          class="comment-thread-toggle"
          data-testid="comment-thread-toggle"
          aria-expanded={collapsed() ? "false" : "true"}
          aria-label={collapsed() ? "Expand thread" : "Collapse thread"}
          title={collapsed() ? "Expand thread" : "Collapse thread"}
          onClick={() => props.ui.toggleCollapsed(props.thread)}
        >
          <ChevronGlyph open={!collapsed()} />
        </button>
      </div>
      <Show when={!collapsed()}>
        <div class="comment-thread-body">
          <For each={props.thread.comments}>
            {(c) => {
              // A hidden comment folds to one "Hidden" row. Maintainers get
              // its body (to judge it and show it again) behind Show.
              const [shown, setShown] = createSignal(false);
              const folded = () => (c.hidden ?? false) && !shown();
              const canReveal = () => (c.hidden ?? false) && (c.body ?? "") !== "";
              return (
                <div
                  class="comment"
                  classList={{ "is-hidden": c.hidden ?? false }}
                  data-comment-id={c.comment_id}
                  data-is-reply={c.parent_id ? "true" : "false"}
                  data-hidden={c.hidden ? "true" : undefined}
                >
                  <Show
                    when={!folded()}
                    fallback={
                      <div class="comment-hidden-row" data-testid="comment-hidden">
                        <EyeOffGlyph />
                        <span>Hidden</span>
                        <Show when={canReveal()}>
                          <button
                            type="button"
                            class="gs-btn gs-btn-sm gs-btn-ghost"
                            data-testid="comment-reveal"
                            onClick={() => setShown(true)}
                          >
                            Show
                          </button>
                        </Show>
                      </div>
                    }
                  >
                    <CommentAvatar handle={c.author.handle} avatarUrl={c.author.avatar_url} />
                    <div class="comment-content">
                      <div class="comment-meta">
                        <span class="comment-author">{c.author.handle}</span>
                        <Show when={c.author.bot}>
                          <span class="comment-bot-tag" data-testid="comment-bot">
                            bot
                          </span>
                        </Show>
                        <time class="comment-time" dateTime={c.created_at} title={c.created_at}>
                          {formatCommentTime(c.created_at)}
                        </time>
                        <Show when={c.edited}>
                          <span class="comment-edited">edited</span>
                        </Show>
                        <Show when={c.hidden}>
                          <span class="comment-hidden-tag">hidden</span>
                        </Show>
                      </div>
                      {/* A comment can link anywhere on the site, and htmx
                          must never boost those links (userContentAttrs in
                          ui/views). */}
                      <div
                        class="comment-body"
                        hx-boost="false"
                        hx-disable=""
                        innerHTML={c.body_html ?? ""}
                      />
                      <Show when={props.interactions}>
                        {(ix) => (
                          <EditDelete
                            ctx={ix().ctx}
                            comment={c}
                            caps={ix().caps}
                            ui={props.ui}
                            caret={ix().caret}
                            mutate={ix().mutate}
                          />
                        )}
                      </Show>
                    </div>
                  </Show>
                </div>
              );
            }}
          </For>
          <Show when={props.interactions && canReply()}>
            <Show
              when={replying()}
              fallback={
                <div class="comment-thread-reply">
                  <button
                    type="button"
                    class="comment-field"
                    data-testid="reply-open"
                    onClick={openReply}
                    onFocus={openReply}
                  >
                    Reply...
                  </button>
                </div>
              }
            >
              <Reply
                caret={props.interactions!.caret}
                ctx={props.interactions!.ctx}
                patchsetNum={props.interactions!.patchsetNum}
                rootCommentId={props.thread.rootId}
                mutate={props.interactions!.mutate}
                onSubmitOverride={
                  props.interactions!.onReplySubmitOverride
                    ? (b) => props.interactions!.onReplySubmitOverride!(props.thread.rootId, b)
                    : undefined
                }
                onClose={() => props.ui.setReplying(props.thread, false)}
              />
            </Show>
          </Show>
        </div>
      </Show>
    </div>
  );
}

function CheckGlyph() {
  return (
    <svg
      width="11"
      height="11"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      stroke-width="2.2"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <path d="M3 8.5l3 3 7-7" />
    </svg>
  );
}

function EyeOffGlyph() {
  return (
    <svg
      width="12"
      height="12"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      stroke-width="1.5"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <path d="M2 2l12 12" />
      <path d="M6.6 3.7A6.8 6.8 0 0 1 8 3.5c3.6 0 6 4.5 6 4.5a11 11 0 0 1-1.7 2.2" />
      <path d="M4.2 4.9C2.8 6 2 8 2 8s2.4 4.5 6 4.5a5.8 5.8 0 0 0 2.9-.8" />
      <path d="M6.6 6.7a2 2 0 0 0 2.7 2.7" />
    </svg>
  );
}

// ChevronGlyph points down while the card is open, right while it is folded.
function ChevronGlyph(props: { open: boolean }) {
  return (
    <svg
      width="12"
      height="12"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      stroke-width="1.8"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <path d={props.open ? "M4 6l4 4 4-4" : "M6 4l4 4-4 4"} />
    </svg>
  );
}

// threadTitle is where the thread sits: the whole review, a line or line
// range, or an outdated anchor.
export function threadTitle(thread: CommentThread): string {
  const root = thread.comments[0];
  if (!root) return "Thread";
  if (root.anchor.kind === "review" || root.anchor.kind === "change") {
    return "Whole review";
  }
  if (thread.inline && thread.startLine !== null) {
    const end = root.display?.end_line ?? thread.startLine;
    return lineSpanTitle(thread.startLine, end, thread.side === "old");
  }
  if (root.display?.status === "outdated") {
    return "Outdated thread";
  }
  if (root.anchor.file && root.anchor.start_line) {
    const where = `${root.anchor.file}:${root.anchor.start_line}`;
    return root.anchor.side === "old" ? `${where} (old)` : where;
  }
  if (root.anchor.file) {
    return root.anchor.file;
  }
  return "Thread";
}

// plainText reduces a comment's markdown source to its first non-empty line
// as plain text, for one-line previews (link text kept, list/quote/heading
// markers and emphasis marks dropped, fenced code skipped). Mirrors the rail's
// server-side commentSnippet.
export function plainText(body: string): string {
  let inFence = false;
  for (const raw of body.split("\n")) {
    const line = raw.trim();
    if (line.startsWith("```") || line.startsWith("~~~")) {
      inFence = !inFence;
      continue;
    }
    if (inFence || line === "") continue;
    const text = line
      .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1")
      .replace(/^(?:#{1,6}\s+|>\s*|[-*+]\s+|\d+[.)]\s+|\[[ xX]\]\s+)+/, "")
      .replace(/[`*_~]+/g, "")
      .trim();
    if (text !== "") return text;
  }
  return "";
}

// threadPreview is a folded card's one-line summary: "dev3: nit: ...".
export function threadPreview(thread: CommentThread): string {
  const root = thread.comments[0];
  if (!root) return "";
  if (root.hidden) return "Hidden";
  const text = plainText(root.body ?? "");
  return root.author.handle ? `${root.author.handle}: ${text}` : text;
}

function commentCountLabel(count: number): string {
  return `${count} ${count === 1 ? "comment" : "comments"}`;
}

function authorInitial(handle: string): string {
  const trimmed = handle.trim();
  return (trimmed[0] ?? "?").toUpperCase();
}

// CommentAvatar shows the author's GitHub avatar when available, falling back to
// the handle's initial when there is no avatar URL or the image fails to load.
function CommentAvatar(props: { handle: string; avatarUrl?: string }) {
  const [broken, setBroken] = createSignal(false);
  return (
    <span class="comment-avatar" aria-hidden="true">
      <Show when={props.avatarUrl && !broken()} fallback={authorInitial(props.handle)}>
        <img
          class="comment-avatar-img"
          src={props.avatarUrl}
          alt=""
          onError={() => setBroken(true)}
        />
      </Show>
    </span>
  );
}

function formatCommentTime(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "numeric",
    hour: "numeric",
    minute: "2-digit",
  }).format(date);
}

// OutdatedBucket lists threads whose anchor no longer maps to a visible line
// (resolved / orphaned / outdated). Renders nothing when empty. Interaction
// controls (edit/delete/resolve/address) still apply, so they are forwarded.
export function OutdatedBucket(props: {
  threads: CommentThread[];
  ui: ThreadUIState;
  interactions?: ThreadInteractionProps;
}) {
  return (
    <Show when={props.threads.length > 0}>
      <section class="diff-outdated" data-testid="outdated-bucket">
        <h3>Outdated comments</h3>
        <For each={props.threads}>
          {(t) => <CommentThreadView thread={t} ui={props.ui} interactions={props.interactions} />}
        </For>
      </section>
    </Show>
  );
}
