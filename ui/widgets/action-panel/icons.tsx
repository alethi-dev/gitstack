// The review bar's SVG icons. Stroke, caps and joins come from .rv-i in
// review-bar.css, so the markup carries only the geometry and each icon takes
// its color from the element around it.
import type { JSX } from "solid-js";
import type { Gate } from "./status";

function Icon(props: { class?: string; children: JSX.Element }) {
  return (
    <svg
      class={props.class ? `rv-i ${props.class}` : "rv-i"}
      viewBox="0 0 16 16"
      aria-hidden="true"
    >
      {props.children}
    </svg>
  );
}

// GateIcon names a gate: a person for approvals, a pulse for checks, layers
// for the stack. views.icoGate* draw the same paths for the placeholder.
export function GateIcon(props: { gate: Gate }) {
  switch (props.gate) {
    case "approvals":
      return (
        <Icon>
          <circle cx="8" cy="5.25" r="2.5" />
          <path d="M3.25 13.5c.5-2.75 2.4-4.25 4.75-4.25s4.25 1.5 4.75 4.25" />
        </Icon>
      );
    case "checks":
      return (
        <Icon>
          <path d="M1.75 8.5h2.75l1.75-4.5 3 8.5 1.75-4h3.25" />
        </Icon>
      );
    default:
      return (
        <Icon>
          <path d="M8 2.75l5.25 2.75L8 8.25 2.75 5.5z" />
          <path d="M2.75 9.25L8 12l5.25-2.75" />
        </Icon>
      );
  }
}

// NoneIcon marks a gate that asks nothing ("No approvals necessary").
export function NoneIcon() {
  return (
    <Icon class="rv-none-ico">
      <circle cx="8" cy="8" r="5.75" />
      <path d="M5.25 8h5.5" />
    </Icon>
  );
}

export function CheckIcon(props: { heavy?: boolean }) {
  return (
    <Icon class={props.heavy ? "is-heavy" : undefined}>
      <path d="M3 8.5l3 3 7-7" />
    </Icon>
  );
}

// CheckAllIcon is a double check: LGTM every review of the stack.
export function CheckAllIcon() {
  return (
    <Icon>
      <path d="M1.5 8.5l3 3 6-6.5" />
      <path d="M7.5 10.5l1 1 6-6.5" />
    </Icon>
  );
}

// DashedCircleIcon marks something not run yet (an untested Land target).
export function DashedCircleIcon() {
  return (
    <Icon>
      <circle class="rv-dash" cx="8" cy="8" r="5.5" />
    </Icon>
  );
}

export function CrossIcon() {
  return (
    <Icon>
      <path d="M4.5 4.5l7 7M11.5 4.5l-7 7" />
    </Icon>
  );
}

// MergeIcon is the git-merge glyph: auto-merge, and a landed review.
export function MergeIcon(props: { class?: string }) {
  return (
    <Icon class={props.class ? `rv-merge ${props.class}` : "rv-merge"}>
      <circle cx="4" cy="3.5" r="1.75" />
      <circle cx="4" cy="12.5" r="1.75" />
      <circle cx="12" cy="10" r="1.75" />
      <path d="M4 5.25v5.5M4 5.25c0 2.75 2.75 4.75 6.25 4.75" />
    </Icon>
  );
}

export function RevertIcon() {
  return (
    <Icon class="rv-rev">
      <path d="M6 3.5L3 6.5l3 3" />
      <path d="M3 6.5h6.25a3.75 3.75 0 0 1 0 7.5H7" />
    </Icon>
  );
}

export function ExternalIcon() {
  return (
    <svg class="rv-ext" viewBox="0 0 16 16" aria-hidden="true">
      <path d="M5.5 10.5l5-5M6.5 5.5h4v4" />
    </svg>
  );
}

// CaretIcon is a popover trigger's chevron; CSS flips it while open. The
// status button's uses .rv-caret (dropped at medium width); a split
// button's uses .rv-land-caret, which never hides.
export function CaretIcon(props: { split?: boolean }) {
  return (
    <svg class={props.split ? "rv-land-caret" : "rv-caret"} viewBox="0 0 16 16" aria-hidden="true">
      <path d="M4 6l4 4 4-4" />
    </svg>
  );
}

// SkipIcon marks a gate the owner bypass skips.
export function SkipIcon() {
  return (
    <Icon class="rv-skip">
      <path d="M3.5 4.5L8 8l-4.5 3.5" />
      <path d="M8.5 4.5L13 8l-4.5 3.5" />
    </Icon>
  );
}

// ChangesIcon is a page with a change marked on it: request changes on a
// pull request.
export function ChangesIcon() {
  return (
    <Icon class="rv-changes-ico">
      <path d="M4 2.5h5.25L12 5.25v8.25H4z" />
      <path d="M8 5.75v3M6.5 7.25h3M6.5 10.75h3" />
    </Icon>
  );
}

// AbandonIcon is an archive box: the destructive "abandon" menu items.
export function AbandonIcon() {
  return (
    <Icon class="rv-abandon-ico">
      <path d="M2.5 3.5h11v2.75h-11z" />
      <path d="M3.5 6.25v6.25h9V6.25" />
      <path d="M6.5 8.75h3" />
    </Icon>
  );
}

// WarnIcon is a warning triangle: Approve CI when the review changes the
// CI it would run, and the first line of its hover card.
export function WarnIcon() {
  return (
    <Icon class="rv-warn-ico">
      <path d="M8 2.25l6.25 11.25H1.75z" />
      <path d="M8 6.5v3" />
      <path d="M8 11.75v.01" />
    </Icon>
  );
}

// StopIcon is a stop square: Cancel CI.
export function StopIcon() {
  return (
    <Icon class="rv-stop-ico">
      <rect x="4.5" y="4.5" width="7" height="7" rx="1" />
    </Icon>
  );
}

// FileIcon is a page: a file row.
export function FileIcon() {
  return (
    <Icon class="rv-file-ico">
      <path d="M4 2.5h5.25L12 5.25v8.25H4z" />
      <path d="M9.25 2.5v2.75H12" />
    </Icon>
  );
}

// FileXIcon is "policy broken": the policy file, crossed. views.icoFileX
// draws the same paths.
export function FileXIcon() {
  return (
    <Icon>
      <path d="M4.25 1.75h5l3 3v9.5h-8z" />
      <path d="M9.25 1.75v3h3M6.5 8.25l3 3M9.5 8.25l-3 3" />
    </Icon>
  );
}
