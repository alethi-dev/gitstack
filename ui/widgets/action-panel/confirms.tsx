// Confirmation panels for the destructive/mutating actions: PR merge, PR
// close, native land, and abandon. Prop-driven: the ActionPanel owns every
// signal and mutation and renders these inside the panel it anchors above the
// review bar; these components render the confirm step's strategy picker,
// message/reason input, and confirm/cancel pair with the exact DOM
// (data-action / data-testid attributes) the tests and e2e flows target.
import { For, Show, onMount } from "solid-js";
import {
  MergeStrategyPicker,
  SingleStrategyNote,
  landStrategies,
  prMergeStrategies,
  type LandMergeKind,
} from "./strategies";

// The confirm panel opens above the bar, away from the button that opened
// it, so move focus into it as soon as it mounts: the first radio or text
// field, else the confirm button. Keyboard users land in the step they just
// asked for, and Escape (handled by the panel) cancels back out.
function focusConfirm(el: HTMLDivElement) {
  onMount(() => {
    const first = el.querySelector<HTMLElement>(
      "input:checked, input:not([type=hidden]), textarea, button",
    );
    first?.focus({ preventScroll: true });
  });
}

export function MergePRConfirm(props: {
  busy: boolean;
  methods: string[];
  selected: string;
  base: string;
  defaultMessage: string;
  messageRef: (el: HTMLTextAreaElement) => void;
  onSelect: (method: string) => void;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  return (
    <div
      ref={focusConfirm}
      class="action-panel-confirm action-panel-merge"
      data-testid="merge-pr-confirm"
    >
      <span class="action-panel-field-label">Merge strategy</span>
      <Show
        when={props.methods.length > 1}
        fallback={
          <SingleStrategyNote option={prMergeStrategies([props.selected], props.base)[0]} />
        }
      >
        <MergeStrategyPicker
          name="pr-merge-method"
          ariaLabel="Merge method"
          options={prMergeStrategies(props.methods, props.base)}
          selected={props.selected}
          disabled={props.busy}
          onSelect={props.onSelect}
        />
      </Show>
      <Show when={props.selected !== "rebase"}>
        <span class="action-panel-field-label">Commit message</span>
        <textarea
          ref={(el) => props.messageRef(el)}
          data-testid="merge-pr-message"
          rows={5}
          value={props.defaultMessage}
          aria-label="Commit message"
          placeholder="Commit message"
          disabled={props.busy}
        />
      </Show>
      <div class="action-panel-confirm-actions">
        <button
          type="button"
          class="gs-btn gs-btn-land"
          data-action="merge-pr-confirm"
          disabled={props.busy}
          onClick={props.onConfirm}
        >
          Merge PR
        </button>
        <button
          type="button"
          class="gs-btn gs-btn-secondary"
          data-action="merge-pr-cancel"
          disabled={props.busy}
          onClick={props.onCancel}
        >
          Cancel
        </button>
      </div>
    </div>
  );
}

export function ClosePRConfirm(props: {
  busy: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  return (
    <div ref={focusConfirm} class="action-panel-confirm" data-testid="close-pr-confirm">
      <p class="action-panel-confirm-prompt">Close this PR without merging?</p>
      <div class="action-panel-confirm-actions">
        <button
          type="button"
          class="gs-btn gs-btn-danger"
          data-action="close-pr-confirm"
          disabled={props.busy}
          onClick={props.onConfirm}
        >
          Close PR
        </button>
        <button
          type="button"
          class="gs-btn gs-btn-secondary"
          data-action="close-pr-cancel"
          disabled={props.busy}
          onClick={props.onCancel}
        >
          Cancel
        </button>
      </div>
    </div>
  );
}

// RequestChangesConfirm asks what needs to change before it requests
// changes on the pull request: GitHub needs that comment, so the confirm
// stays off until there is one.
export function RequestChangesConfirm(props: {
  busy: boolean;
  bodyRef: (el: HTMLTextAreaElement) => void;
  hasBody: boolean;
  onBody: (text: string) => void;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  return (
    <div ref={focusConfirm} class="action-panel-confirm" data-testid="request-changes-confirm">
      <span class="action-panel-field-label">What needs to change</span>
      <textarea
        ref={(el) => props.bodyRef(el)}
        data-testid="request-changes-body"
        rows={4}
        aria-label="What needs to change"
        disabled={props.busy}
        onInput={(e) => props.onBody(e.currentTarget.value)}
      />
      <div class="action-panel-confirm-actions">
        <button
          type="button"
          class="gs-btn gs-btn-primary"
          data-action="request-changes-confirm"
          disabled={props.busy || !props.hasBody}
          onClick={props.onConfirm}
        >
          Request changes
        </button>
        <button
          type="button"
          class="gs-btn gs-btn-secondary"
          data-action="request-changes-cancel"
          disabled={props.busy}
          onClick={props.onCancel}
        >
          Cancel
        </button>
      </div>
    </div>
  );
}

export function LandConfirm(props: {
  busy: boolean;
  // landing: the land request is in flight. The step stays readable (not
  // dimmed like a merely disabled one) and the confirm button's spinner says
  // it is working.
  landing: boolean;
  base: string;
  selected: LandMergeKind;
  label: string;
  defaultMessage: string;
  messageRef: (el: HTMLTextAreaElement) => void;
  // branch is offered for deletion when the land takes the whole stack; ""
  // hides the option.
  branch: string;
  deleteBranch: boolean;
  onDeleteBranch: (on: boolean) => void;
  onSelect: (kind: LandMergeKind) => void;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  return (
    <div
      ref={focusConfirm}
      class="action-panel-confirm action-panel-land"
      classList={{ "is-working": props.landing }}
      data-testid="land-confirm"
      aria-busy={props.landing}
    >
      <span class="action-panel-field-label">Merge strategy</span>
      <MergeStrategyPicker
        name="land-merge-kind"
        ariaLabel="Land strategy"
        options={landStrategies(props.base)}
        selected={props.selected}
        disabled={props.busy}
        onSelect={(v) => props.onSelect(v as LandMergeKind)}
      />
      {/* A rebase land keeps each commit's own message. */}
      <Show when={props.selected === "squash"}>
        <span class="action-panel-field-label">Commit message</span>
        <textarea
          ref={(el) => props.messageRef(el)}
          data-testid="land-message"
          rows={5}
          value={props.defaultMessage}
          aria-label="Commit message"
          placeholder="Commit message"
          disabled={props.busy}
        />
      </Show>
      <Show when={props.branch}>
        <label class="action-panel-check">
          <input
            type="checkbox"
            data-testid="land-delete-branch"
            checked={props.deleteBranch}
            disabled={props.busy}
            onChange={(e) => props.onDeleteBranch(e.currentTarget.checked)}
          />
          <span>
            Delete branch <code>{props.branch}</code>
            <small>After the land, here and on GitHub if the repo mirrors there</small>
          </span>
        </label>
      </Show>
      <div class="action-panel-confirm-actions">
        {/* Both faces sit in one grid cell, so the button keeps the width
            of the wider one and Cancel stays put when the land starts. */}
        <button
          type="button"
          class="gs-btn gs-btn-land action-panel-swap"
          data-action="land-confirm"
          disabled={props.busy}
          onClick={props.onConfirm}
        >
          <span class="action-panel-swap-face" aria-hidden={props.landing}>
            {props.label}
          </span>
          <span
            class="action-panel-swap-face"
            data-testid="land-confirm-busy"
            aria-hidden={!props.landing}
          >
            <span class="action-panel-spinner" aria-hidden="true" />
            Landing...
          </span>
        </button>
        <button
          type="button"
          class="gs-btn gs-btn-secondary"
          data-action="land-cancel"
          disabled={props.busy}
          onClick={props.onCancel}
        >
          Cancel
        </button>
      </div>
    </div>
  );
}

export function AbandonConfirm(props: {
  busy: boolean;
  // label names what goes: "Abandon review" or "Abandon 3 reviews".
  label: string;
  // consequence says what happens to a lone review's commits, "" for none.
  consequence: string;
  reasonRef: (el: HTMLTextAreaElement) => void;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  return (
    <div
      ref={focusConfirm}
      class="action-panel-confirm action-panel-abandon"
      data-testid="abandon-confirm"
    >
      <Show when={props.consequence}>
        <p class="rv-consequence" data-testid="abandon-consequence">
          {props.consequence}
        </p>
      </Show>
      <span class="action-panel-field-label">Reason</span>
      <textarea
        ref={(el) => props.reasonRef(el)}
        data-testid="abandon-reason"
        rows={3}
        aria-label="Reason"
        placeholder="Optional"
        disabled={props.busy}
      />
      <div class="action-panel-confirm-actions">
        <button
          type="button"
          class="gs-btn gs-btn-danger"
          data-action="abandon-confirm"
          disabled={props.busy}
          onClick={props.onConfirm}
        >
          {props.label}
        </button>
        <button
          type="button"
          class="gs-btn gs-btn-secondary"
          data-action="abandon-cancel"
          disabled={props.busy}
          onClick={props.onCancel}
        >
          Cancel
        </button>
      </div>
    </div>
  );
}

// A review of the landed stack the Revert step offers as the top of the
// revert ("Revert up to"); stack runs base first.
export interface RevertChoice {
  review_id: string;
  title: string;
}

// revertsWords lists what reverting up to index i takes: that review and
// every review below it, base first ("Reverts R22, R23 and R24").
export function revertsWords(stack: RevertChoice[], i: number): string {
  const ids = stack.slice(0, i + 1).map((r) => r.review_id);
  const list = ids.length <= 1 ? ids.join("") : `${ids.slice(0, -1).join(", ")} and ${ids.at(-1)}`;
  return `Reverts ${list}`;
}

export function RevertConfirm(props: {
  busy: boolean;
  // stack is the landed stack, base first; undefined while it loads.
  stack: RevertChoice[] | undefined;
  reviewId: string;
  selected: string;
  branch: string;
  onSelect: (reviewId: string) => void;
  onBranch: (name: string) => void;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  // Top of the stack first, as the stack rail lists it.
  const choices = () => [...(props.stack ?? [])].reverse();
  const indexOf = (id: string) => (props.stack ?? []).findIndex((r) => r.review_id === id);
  return (
    <div ref={focusConfirm} class="action-panel-confirm" data-testid="revert-confirm">
      <span class="action-panel-field-label">Revert up to</span>
      <div class="action-panel-strategies" role="radiogroup" aria-label="Top review of the revert">
        <For each={choices()}>
          {(r) => (
            <label
              class="action-panel-strategy"
              classList={{ "is-selected": props.selected === r.review_id }}
            >
              <input
                type="radio"
                name="revert-top"
                value={r.review_id}
                checked={props.selected === r.review_id}
                disabled={props.busy}
                onChange={() => props.onSelect(r.review_id)}
              />
              <span class="action-panel-strategy-control" aria-hidden="true"></span>
              <span class="action-panel-strategy-text">
                <span class="action-panel-strategy-label">
                  {r.review_id}
                  <Show when={r.review_id === props.reviewId}>
                    <span class="dim"> · this review</span>
                  </Show>
                </span>
                <span class="action-panel-strategy-desc">
                  {revertsWords(props.stack ?? [], indexOf(r.review_id))}
                </span>
              </span>
            </label>
          )}
        </For>
      </div>
      <span class="action-panel-field-label">New branch</span>
      <input
        class="rv-input"
        type="text"
        data-testid="revert-branch"
        aria-label="New branch"
        value={props.branch}
        disabled={props.busy}
        onInput={(e) => props.onBranch(e.currentTarget.value)}
      />
      <div class="action-panel-confirm-actions">
        <button
          type="button"
          class="gs-btn gs-btn-primary"
          data-action="revert-confirm"
          disabled={props.busy || !props.stack || props.branch.trim() === ""}
          onClick={props.onConfirm}
        >
          Open revert stack
        </button>
        <button
          type="button"
          class="gs-btn gs-btn-secondary"
          data-action="revert-cancel"
          disabled={props.busy}
          onClick={props.onCancel}
        >
          Cancel
        </button>
      </div>
    </div>
  );
}
