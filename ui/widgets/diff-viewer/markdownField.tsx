// MarkdownField: the text area every comment editor uses (review-wide and
// line Composer, Reply, Edit), with Write / Preview tabs above it. Preview
// renders the draft through the server's posted-comment markdown pipeline
// (POST /api/v1/markdown/preview) into a .comment-body, so what the author
// sees is exactly what posts.
//
// The textarea stays mounted while Preview shows (it is only hidden), so the
// draft, the caret, and the caller's caret memory all survive a round trip
// through Preview, and submitting from either tab reads the same text. The
// panel keeps the textarea's height while previewing so the editor's buttons
// never jump.
import { Match, Show, Switch, createEffect, createSignal, createUniqueId } from "solid-js";
import { getToken } from "../shared/csrf";

export type PreviewFetcher = (body: string) => Promise<string>;

// fetchPreview renders a draft on the server. Throws an Error whose message
// is short enough to show inline.
export const fetchPreview: PreviewFetcher = async (body) => {
  const res = await fetch("/api/v1/markdown/preview", {
    method: "POST",
    headers: { "content-type": "application/json", "X-CSRF-Token": getToken() },
    body: JSON.stringify({ body }),
  });
  if (!res.ok) {
    if (res.status === 413) throw new Error("Too long to preview.");
    throw new Error("Preview failed. Switch back to Write to keep editing.");
  }
  const json = (await res.json()) as { html?: string };
  return json.html ?? "";
};

type Tab = "write" | "preview";

interface FieldState {
  tab: Tab;
  shown: { body: string; html: string } | null;
  panelHeight: number;
}

// The editors are rebuilt whenever the review aggregate notifies (see
// threadState.ts), which would drop a reader back on Write mid-preview. Their
// tab, last render, and held height live here, keyed by the editor's stable
// identity (its draft key), the same way the draft and caret survive.
const fieldStates = new Map<string, FieldState>();

// forgetMarkdownField drops an editor's tab state when the editor closes for
// good (submitted or cancelled), so it reopens on Write.
export function forgetMarkdownField(key: string): void {
  fieldStates.delete(key);
}

export interface MarkdownFieldProps {
  value: string;
  onInput: (e: InputEvent & { currentTarget: HTMLTextAreaElement }) => void;
  // The caller's textarea ref (typically its caret-memory hook).
  textareaRef?: (el: HTMLTextAreaElement) => void;
  rows?: number;
  placeholder?: string;
  // data-testid for the textarea, kept from before the tabs existed.
  testid: string;
  disabled?: boolean;
  // Stable editor identity (the draft key) that keeps the tab across the
  // remounts an aggregate notification forces.
  stateKey?: string;
  // Injectable for tests.
  preview?: PreviewFetcher;
}

export function MarkdownField(props: MarkdownFieldProps) {
  const id = createUniqueId();
  const saved = props.stateKey ? fieldStates.get(props.stateKey) : undefined;
  const [tab, setTab] = createSignal<Tab>(saved?.tab ?? "write");
  // The last completed render, kept on screen while a newer one loads.
  const [shown, setShown] = createSignal<{ body: string; html: string } | null>(
    saved?.shown ?? null,
  );
  const [loading, setLoading] = createSignal(false);
  const [err, setErr] = createSignal<string | null>(null);
  const [panelHeight, setPanelHeight] = createSignal(saved?.panelHeight ?? 0);
  createEffect(() => {
    const state = { tab: tab(), shown: shown(), panelHeight: panelHeight() };
    if (props.stateKey) fieldStates.set(props.stateKey, state);
  });
  // A remount that lands on Preview re-renders if the saved render is stale.
  if (saved?.tab === "preview") queueMicrotask(() => void render(props.value));
  let textarea: HTMLTextAreaElement | undefined;
  let writeTab: HTMLButtonElement | undefined;
  let previewTab: HTMLButtonElement | undefined;
  let requested = "";

  const render = async (body: string) => {
    if (body.trim() === "") return;
    if (shown()?.body === body && !err()) return;
    requested = body;
    setLoading(true);
    setErr(null);
    try {
      const html = await (props.preview ?? fetchPreview)(body);
      if (requested === body) setShown({ body, html });
    } catch (e) {
      if (requested === body) setErr((e as Error)?.message || "Preview failed.");
    } finally {
      if (requested === body) setLoading(false);
    }
  };

  const select = (next: Tab, focusTab = false) => {
    if (next === tab()) return;
    if (next === "preview") {
      // Hold the editor's current height so the buttons below stay put.
      setPanelHeight(textarea?.offsetHeight ?? 0);
      void render(props.value);
    }
    setTab(next);
    if (focusTab) (next === "write" ? writeTab : previewTab)?.focus();
    else if (next === "write") queueMicrotask(() => textarea?.focus());
  };

  const onTabKey = (e: KeyboardEvent) => {
    if (e.key === "ArrowLeft" || e.key === "ArrowRight" || e.key === "Home" || e.key === "End") {
      e.preventDefault();
      const next: Tab =
        e.key === "Home"
          ? "write"
          : e.key === "End"
            ? "preview"
            : tab() === "write"
              ? "preview"
              : "write";
      select(next, true);
    }
  };

  const empty = () => props.value.trim() === "";

  return (
    <div class="md-field">
      <div class="md-tabs" role="tablist" aria-label="Comment editor">
        <button
          type="button"
          role="tab"
          id={`${id}-write`}
          ref={writeTab}
          class="md-tab"
          classList={{ "is-active": tab() === "write" }}
          data-testid="md-tab-write"
          aria-selected={tab() === "write"}
          aria-controls={`${id}-panel`}
          tabindex={tab() === "write" ? 0 : -1}
          onClick={() => select("write")}
          onKeyDown={onTabKey}
        >
          Write
        </button>
        <button
          type="button"
          role="tab"
          id={`${id}-preview`}
          ref={previewTab}
          class="md-tab"
          classList={{ "is-active": tab() === "preview" }}
          data-testid="md-tab-preview"
          aria-selected={tab() === "preview"}
          aria-controls={`${id}-panel`}
          tabindex={tab() === "preview" ? 0 : -1}
          onClick={() => select("preview")}
          onKeyDown={onTabKey}
        >
          Preview
        </button>
      </div>
      <div id={`${id}-panel`} class="md-panel" role="tabpanel" aria-labelledby={`${id}-${tab()}`}>
        <textarea
          data-testid={props.testid}
          ref={(el) => {
            textarea = el;
            props.textareaRef?.(el);
          }}
          value={props.value}
          onInput={props.onInput}
          rows={props.rows}
          placeholder={props.placeholder}
          disabled={props.disabled}
          hidden={tab() === "preview"}
        />
        <Show when={tab() === "preview"}>
          <div
            class="md-preview"
            data-testid="md-preview"
            style={{ "min-height": panelHeight() ? `${panelHeight()}px` : undefined }}
            aria-busy={loading()}
          >
            <Switch>
              <Match when={empty()}>
                <p class="md-preview-note">Nothing to preview</p>
              </Match>
              <Match when={err()}>
                <p class="md-preview-note is-error" data-testid="md-preview-error" role="alert">
                  {err()}
                </p>
              </Match>
              <Match when={shown()}>
                <div
                  class="comment-body"
                  classList={{ "is-stale": loading() }}
                  hx-boost="false"
                  hx-disable=""
                  innerHTML={shown()!.html}
                />
              </Match>
              <Match when={loading()}>
                <p class="md-preview-note">Rendering...</p>
              </Match>
            </Switch>
          </div>
        </Show>
      </div>
    </div>
  );
}

// MarkdownHint is the editor footer's plain-text hint.
export function MarkdownHint() {
  return <span class="md-hint">Markdown supported</span>;
}
