// The review bar's status button: three tiles (approvals, checks, stack)
// and a headline naming the next thing, with a popover that reads each gate
// out (LandGates). The button stays neutral; only the tiles carry color
// (status.ts decides them). The popover is toggled by the review-layout
// popover controller, never by Solid, so a live re-render never stomps its
// open state.
import {
  For,
  Index,
  Show,
  createEffect,
  createMemo,
  createSignal,
  onCleanup,
  onMount,
} from "solid-js";
import type { JSX } from "solid-js";
import type { CheckRow, PolicySource } from "../shared/api-types";
import { forNeed, type SignalPerson } from "./people";
import type { ReadyState, Status, StatusRow, Tile, Tone } from "./status";
import {
  CaretIcon,
  CheckIcon,
  CrossIcon,
  DashedCircleIcon,
  ExternalIcon,
  FileXIcon,
  GateIcon,
  NoneIcon,
  WarnIcon,
} from "./icons";

export interface PersonAction {
  label: string;
  action: string;
  run: () => void;
}

// AskAgain is the line after the reviewers that asks the people holding an
// LGTM on an earlier patch to look at the latest one: its words ("Ask sam
// again", "Ask 3 again"), its title, and what it does.
export interface AskAgain {
  label: string;
  title: string;
  run: () => void;
}

export function StatusTile(props: { tile: Tile }) {
  return (
    <span
      class={`rv-tile is-${props.tile.tone}`}
      classList={{ "is-mix": props.tile.mix === true }}
      data-gate={props.tile.gate}
      data-tone={props.tile.tone}
    >
      <GateIcon gate={props.tile.gate} />
    </span>
  );
}

const DOT: Record<CheckRow["state"], string> = {
  passing: "ok",
  failing: "bad",
  errored: "bad",
  running: "wait",
  missing: "muted",
};

const STATE_WORD: Record<CheckRow["state"], string> = {
  passing: "passing",
  failing: "failing",
  errored: "errored",
  running: "running",
  missing: "not reported",
};

// missingWord, when set, is what a check that has not reported reads as
// instead ("not run", "cancelled" on a contributor's lane). Each row names
// the builder it is pinned to; an advisory check never gates, so its
// failure is amber. A landed check whose result ran on another commit (a
// lower review's batch check, run on the land's top tip) names that tip.
// rerun is an errored check's Rerun, null for none.
function CheckRows(props: {
  rows: CheckRow[];
  missingWord?: string;
  rerun?: (c: CheckRow) => PersonAction | null;
  busy?: boolean;
  // neutral: runs that count for nothing (never requested), each in
  // neutral ink whatever its state.
  neutral?: boolean;
}) {
  const word = (state: CheckRow["state"]) =>
    state === "missing" && props.missingWord ? props.missingWord : STATE_WORD[state];
  const dot = (c: CheckRow) =>
    props.neutral ? "muted" : c.advisory && c.state === "failing" ? "wait" : DOT[c.state];
  return (
    <For each={props.rows}>
      {(c) => {
        const act = () => props.rerun?.(c) ?? null;
        const inner = (
          <>
            <span class={`rv-dot is-${dot(c)}`} aria-hidden="true" />
            <span class="name">
              {c.name}
              <Show when={c.builder}>
                <span class="rv-builder">{c.builder}</span>
              </Show>
              <Show when={c.always}>
                <AlwaysTag />
              </Show>
            </span>
            <span class="state">{word(c.state)}</span>
            <Show when={c.detail}>
              <span class="detail">{c.detail}</span>
            </Show>
            <Show when={c.carried_from}>
              {(sha) => (
                <span class="carried">
                  ran on {c.carried_review ? `${c.carried_review} tip` : "tip"} {sha().slice(0, 7)}
                </span>
              )}
            </Show>
            <Show when={c.summary}>
              <span class="summary" title={c.summary}>
                {c.summary}
              </span>
            </Show>
          </>
        );
        const row = c.url ? (
          <a
            class={`rv-check-row is-${dot(c)}`}
            href={c.url}
            target="_blank"
            rel="noopener noreferrer"
            data-check={c.name}
          >
            {inner}
            <ExternalIcon />
          </a>
        ) : (
          <div class={`rv-check-row is-${dot(c)}`} data-check={c.name}>
            {inner}
          </div>
        );
        return (
          <Show when={act()} fallback={row}>
            {(a) => (
              <div class="rv-sp-head has-act">
                {row}
                <ActButton act={a()} busy={props.busy === true} />
              </div>
            )}
          </Show>
        );
      }}
    </For>
  );
}

// PersonAvatar is a popover row's avatar: the person's GitHub avatar inside
// the state ring, or their initial when there is none or it fails to load.
function PersonAvatar(props: { initial: string; avatarUrl: string; group?: boolean }) {
  const [broken, setBroken] = createSignal(false);
  if (props.group) {
    return (
      <span class="avatar is-group" aria-hidden="true">
        <GroupIcon />
      </span>
    );
  }
  return (
    <span class="avatar" aria-hidden="true">
      <Show when={props.avatarUrl && !broken()} fallback={props.initial}>
        <img src={props.avatarUrl} alt="" onError={() => setBroken(true)} />
      </Show>
    </span>
  );
}

// toneClass colors a popover count: "" leaves it the quiet default. Only a
// real failure is red; a check that has not reported is quiet.
function toneClass(t: Tone | "quiet"): string {
  if (t === "quiet" || t === "missing" || t === "idle" || t === "gone") return "";
  return `is-${t}`;
}

// RowCaret is a popover row's chevron, flipped while the row is open.
function RowCaret() {
  return (
    <svg class="rv-sp-caret" viewBox="0 0 16 16" aria-hidden="true">
      <path d="M4 6l4 4 4-4" />
    </svg>
  );
}

// AlwaysTag marks a need always(r) asked for: no check result reaches it.
function AlwaysTag() {
  return <span class="rv-tag">always</span>;
}

// PeopleRows lists the reviewers, each with one state word and the rest in
// the row's title. No row has a control: asking LGTM holders to look at the
// latest patch is one line after the list ("Ask sam again"), and the
// reviewers are changed in the picker (Edit on the need row, or Edit
// reviewers after the list when no need waits on them).
function PeopleRows(props: {
  people: SignalPerson[];
  askAgain?: AskAgain | null;
  requestOwners?: boolean;
  busy: boolean;
}) {
  return (
    <>
      <For each={props.people}>
        {(p) => (
          <div
            class="rv-person"
            data-state={p.state}
            title={p.detail}
            aria-label={`${p.label}, ${p.stateLabel}, ${p.detail}`}
          >
            <PersonAvatar initial={p.initial} avatarUrl={p.avatarUrl} group={p.group} />
            <span class="handle" classList={{ "is-struck": p.struck }}>
              {p.label}
            </span>
            <span class="state">{p.stateLabel}</span>
          </div>
        )}
      </For>
      <Show when={props.askAgain}>
        {(a) => (
          <div class="rv-ask">
            <button
              type="button"
              class="rv-quiet-act"
              data-action="ask-again"
              title={a().title}
              disabled={props.busy}
              onClick={() => a().run()}
            >
              <AskAgainIcon />
              {a().label}
            </button>
          </div>
        )}
      </Show>
      <Show when={props.requestOwners}>
        <div class="rv-ask">
          <button
            type="button"
            class="rv-quiet-act"
            data-rv-reviewers-request="owners"
            data-popover-close
            data-testid="request-owners"
            disabled={props.busy}
          >
            <GroupIcon />
            Request owners
          </button>
        </div>
      </Show>
    </>
  );
}

// GroupIcon is a reviewer group: two people, one behind the other.
function GroupIcon() {
  return (
    <svg
      class="rv-quiet-ico"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      stroke-width="1.5"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <circle cx="6" cy="5.5" r="2.25" />
      <path d="M2 13.25c.4-2.4 2-3.75 4-3.75s3.6 1.35 4 3.75" />
      <circle cx="11.25" cy="5" r="1.9" />
      <path d="M11.75 9.4c1.6.25 2.75 1.55 3 3.85" />
    </svg>
  );
}

// EditIcon is a pencil.
function EditIcon() {
  return (
    <svg
      class="rv-quiet-ico"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      stroke-width="1.5"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <path d="M11 2.5 13.5 5 6 12.5H3.5V10Z" />
      <path d="M9.5 4 12 6.5" />
    </svg>
  );
}

// AskAgainIcon is a circling arrow: look again.
function AskAgainIcon() {
  return (
    <svg
      class="rv-quiet-ico"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      stroke-width="1.5"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <path d="M13 8a5 5 0 1 1-1.46-3.54" />
      <path d="M13 3v2.5h-2.5" />
    </svg>
  );
}

function ActButton(props: { act: PersonAction; busy: boolean }) {
  return (
    <button
      type="button"
      class="gs-btn gs-btn-sm gs-btn-secondary"
      data-action={props.act.action}
      disabled={props.busy}
      onClick={() => props.act.run()}
    >
      {props.act.label}
    </button>
  );
}

// SourceLine is the policy.star line a script error points at, its number
// first and the token at the error's column marked.
export function SourceLine(props: { source: PolicySource }) {
  const parts = () => {
    const raw = props.source.text;
    const lead = raw.length - raw.trimStart().length;
    const text = raw.trimStart();
    const at = Math.max(0, props.source.col - 1 - lead);
    let tok = /^("[^"]*"|'[^']*'|\w+|\S)/.exec(text.slice(at))?.[0] ?? "";
    let from = at;
    // Starlark puts a call's error at its "(": mark the name called.
    if (tok === "(") {
      const callee = /[\w.]+$/.exec(text.slice(0, at))?.[0] ?? "";
      from -= callee.length;
      tok = callee || tok;
    }
    return { pre: text.slice(0, from), tok, post: text.slice(from + tok.length) };
  };
  return (
    <div class="rv-sp-src" data-testid="policy-source">
      <span class="rv-sp-ln">{props.source.line}</span>
      <code class="rv-sp-code">
        {parts().pre}
        <mark class="rv-sp-mark">{parts().tok}</mark>
        {parts().post}
      </code>
    </div>
  );
}

function RowIcon(props: { row: StatusRow }) {
  const k = props.row.kind;
  return (
    <span class="rv-sp-ico">
      {k === "block" ? (
        <CrossIcon />
      ) : k === "warn" ? (
        <WarnIcon />
      ) : k === "need" ? (
        <DashedCircleIcon />
      ) : k === "broken" ? (
        <FileXIcon />
      ) : k === "finding" ? (
        <span class={`rv-sev is-${props.row.sev}`} aria-hidden="true" />
      ) : null}
    </span>
  );
}

// RowHead is a row's one line: its icon, name and key, a toggle when the
// row opens to more, plain text when it does not.
function RowHead(props: {
  icon: JSX.Element;
  name: string;
  keyText: string;
  fullKey?: string;
  opens: boolean;
  open: boolean;
  toggle: () => void;
  always?: boolean;
}) {
  const inner = () => (
    <>
      {props.icon}
      <span class="rv-sp-line">
        <span class="rv-sp-name">{props.name}</span>
        <Show when={props.always}>
          <AlwaysTag />
        </Show>
        <Show when={props.keyText}>
          <span
            class="rv-sp-key"
            title={props.fullKey && props.fullKey !== props.keyText ? props.fullKey : undefined}
          >
            {props.keyText}
          </span>
        </Show>
      </span>
    </>
  );
  return (
    <Show when={props.opens} fallback={<div class="rv-sp-row is-static">{inner()}</div>}>
      <button
        type="button"
        class="rv-sp-row"
        aria-expanded={props.open ? "true" : "false"}
        onClick={() => props.toggle()}
      >
        {inner()}
        <RowCaret />
      </button>
    </Show>
  );
}

function NeedRow(props: {
  row: StatusRow;
  open: boolean;
  toggle: () => void;
  // people: the people who can LGTM, under an LGTM need.
  people?: () => JSX.Element;
  sourceURL?: (s: PolicySource) => string | null;
  // action: the row's link or button beside it (Add builder).
  action?: JSX.Element;
}) {
  const r = () => props.row;
  const href = () => {
    const src = r().source;
    return src && props.sourceURL ? props.sourceURL(src) : null;
  };
  const opens = () => !!(r().detail || r().source || props.people || r().meta);
  const head = () => (
    <RowHead
      icon={<RowIcon row={r()} />}
      name={r().name}
      keyText={r().key}
      fullKey={r().fullKey}
      opens={opens()}
      open={props.open}
      toggle={props.toggle}
      always={r().always}
    />
  );
  return (
    <li
      class={`rv-sp-li is-${r().kind}`}
      classList={{ "is-dismissed": r().dismissed === true }}
      data-testid={r().kind === "block" ? "policy-blocked" : `row-${r().kind}`}
    >
      <Show when={props.action} fallback={head()}>
        <div class="rv-sp-head has-act">
          {head()}
          {props.action}
        </div>
      </Show>
      <Show when={opens()}>
        <div class="rv-sp-detail" hidden={!props.open}>
          <Show when={r().detail}>
            <p class="rv-sp-text">{r().detail}</p>
          </Show>
          <Show when={r().meta}>
            <p class="rv-sp-meta">{r().meta}</p>
          </Show>
          <Show when={r().href}>
            <a class="rv-sp-link" href={r().href}>
              Show in diff
            </a>
          </Show>
          <Show when={r().source}>{(src) => <SourceLine source={src()} />}</Show>
          <Show when={r().source && href()}>
            <a class="rv-sp-link" href={href()!} data-testid="policy-source-link">
              {`${r().source!.path.split("/").pop()}:${r().source!.line}`}
            </a>
          </Show>
          <Show when={props.people}>{(p) => p()()}</Show>
        </div>
      </Show>
    </li>
  );
}

// ReadyRow is where the review stands against its stack's ready line, and
// for a viewer who may move the line, the button that moves it at this
// review (shell.js runs [data-ready-move]): "Ready through R14" on a
// draft, "Back to draft" on a ready review.
function ReadyRow(props: {
  ready: ReadyState;
  move: { repo: string; reviewId: string } | null;
  busy: boolean;
}) {
  const key = () => {
    const t = props.ready.through;
    if (props.ready.draft) return t ? `ready through ${t}` : "nothing ready";
    return t ? `through ${t}` : "";
  };
  return (
    <div class="rv-sp-li is-ready" data-testid="ready-line-row">
      <div class="rv-sp-head" classList={{ "has-act": props.move !== null }}>
        <div class="rv-sp-row is-static">
          <span class="rv-sp-ico">{props.ready.draft ? <DashedCircleIcon /> : <CheckIcon />}</span>
          <span class="rv-sp-line">
            <span class="rv-sp-name">{props.ready.draft ? "Draft" : "Ready"}</span>
            <Show when={key()}>
              <span class="rv-sp-key">{key()}</span>
            </Show>
          </span>
        </div>
        <Show when={props.move}>
          {(m) => (
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-secondary"
              data-ready-move
              data-ready-repo={m().repo}
              data-ready-review={m().reviewId}
              data-ready={props.ready.draft ? "true" : "false"}
              data-testid="ready-move"
              disabled={props.busy}
            >
              {props.ready.draft ? `Ready through ${m().reviewId}` : "Back to draft"}
            </button>
          )}
        </Show>
      </div>
    </div>
  );
}

// LandGatesProps is what the status button and LandGates read. The stack
// overview's cards pass no actions.
export interface LandGatesProps {
  status: Status;
  people: SignalPerson[];
  // askAgain is the line after the reviewers, null when no one would be
  // asked or the viewer may not ask.
  askAgain?: AskAgain | null;
  // editReviewers: the viewer may change the reviewers, so the row that
  // lists them carries Edit, which opens the meta row's picker
  // (/static/review-reviewers.js runs [data-rv-reviewers-open]).
  editReviewers?: boolean;
  // requestOwners offers "Request owners" after the reviewers: the policy
  // waits on an owner's LGTM and no one asked the owners
  // (/static/review-reviewers.js runs [data-rv-reviewers-request]).
  requestOwners?: boolean;
  // checksAction is the required checks row's action (Run checks), null
  // for none.
  checksAction?: PersonAction | null;
  // sourceURL is the code browser's page for a policy.star line, null for
  // none.
  sourceURL?: (s: PolicySource) => string | null;
  // readyMove: the viewer may move the stack's ready line at this review
  // (can_set_ready); the ready line's row then carries the button.
  readyMove?: { repo: string; reviewId: string } | null;
  // rerun is an errored check's Rerun, null where the viewer may not.
  rerun?: (c: CheckRow) => PersonAction | null;
  // addBuilderURL: the repo's Builders settings, for an owner while a
  // check names no builder the repo has; null otherwise.
  addBuilderURL?: string | null;
  busy: boolean;
}

export function StatusButton(props: LandGatesProps) {
  const s = () => props.status;
  return (
    <div class="rv-st-wrap">
      <button
        type="button"
        class="rv-st"
        data-testid="status-trigger"
        data-popover-trigger
        aria-haspopup="dialog"
        aria-controls="rv-pop-status"
        aria-expanded="false"
        aria-label={s().label}
        title={s().label}
      >
        <span class="rv-tiles">
          <For each={s().tiles}>{(t) => <StatusTile tile={t} />}</For>
        </span>
        <span class={`rv-st-head is-${s().headTone} bw-full`} data-testid="status-headline">
          {s().headline}
        </span>
        <Show when={s().warnings.length > 0}>
          <span class="rv-st-warn" data-testid="status-warn-count" aria-hidden="true">
            <WarnIcon />
            {s().warnings.length}
          </span>
        </Show>
        <CaretIcon />
      </button>
      <div
        id="rv-pop-status"
        class="rv-pop rv-pop-right rv-sp"
        role="dialog"
        aria-label="Land gates"
        data-testid="status-popover"
        hidden
      >
        <LandGates {...props} />
      </div>
    </div>
  );
}

// Placement is where the popover lists the reviewers: lists[i] under
// need row i (null for a row that lists no one by group), rest under the
// generic LGTM need (row generic, -1 for none: above the fine line), and
// the row (-1: with rest) that has Ask again, Request owners and Edit.
interface Placement {
  lists: (SignalPerson[] | null)[];
  rest: SignalPerson[];
  generic: number;
  askAt: number;
  ownersAt: number;
  editAt: number;
}

// place lists each LGTM need's own people under it: a need that names
// groups gets those groups and their members, and everyone else goes
// under the first LGTM need that names none (a reviewers() wait, a count
// of LGTMs anyone can give), else above the fine line. Ask again goes
// with the list holding an outdated LGTM, Request owners with the need
// that asks the owners, and Edit on the generic need, else the first
// group need.
function place(
  rows: StatusRow[],
  people: SignalPerson[],
  ask: boolean,
  owners: boolean,
): Placement {
  const isLGTM = (r: StatusRow) => r.kind === "need" && r.id !== "stack";
  const { lists, rest } = forNeed(
    people,
    rows.map((r) => (isLGTM(r) ? r.groups : undefined)),
  );
  const generic = rows.findIndex((r) => isLGTM(r) && !(r.groups && r.groups.length > 0));
  const firstGroup = lists.findIndex((l) => l !== null);
  const restAt = generic;
  const holding = (pred: (p: SignalPerson) => boolean) => {
    const i = lists.findIndex((l) => !!l && l.some(pred));
    return i >= 0 ? i : rest.some(pred) || firstGroup < 0 ? restAt : firstGroup;
  };
  return {
    lists: lists.map((l, i) => (i === generic ? rest : l)),
    rest,
    generic,
    askAt: ask ? holding((p) => p.state === "rereview") : -2,
    ownersAt: owners
      ? (() => {
          const i = rows.findIndex((r) => isLGTM(r) && !!r.groups?.includes("owners"));
          return i >= 0 ? i : restAt;
        })()
      : -2,
    editAt: generic >= 0 ? generic : firstGroup,
  };
}

// LandGates reads the land gates out: it leads with the verdict, then one
// row for each thing the land waits on (the stack's blocker, what
// policy.star blocks, the LGTMs it lacks, the required checks while they are
// not all passing), the warnings, and one quiet line for the gates that are
// fine, which opens to every gate. A row reads a short name and what it is
// about; one with more to say opens in place to its detail, the policy.star
// line a script error points at, the people who can LGTM, or the checks. The
// rows keep their place and whether they are open across a live re-render.
// The review bar's status popover holds it, and so does the stack
// overview's card for each review, which passes no actions.
export function LandGates(props: LandGatesProps) {
  const s = () => props.status;
  // A group's rows show only while something in it is not passing, or a
  // landed check's result ran on another commit, which its row names.
  const settled = (rows: CheckRow[]) => rows.every((r) => r.state === "passing" && !r.carried_from);
  // Which rows are open, by row id: kept across live re-renders.
  const [opened, setOpened] = createSignal<Record<string, boolean>>({});
  const isOpen = (id: string) => opened()[id] === true;
  const toggle = (id: string) => setOpened((o) => ({ ...o, [id]: !o[id] }));
  // Who shows where: under an LGTM need that names groups, those groups
  // and their members; everyone else under the first LGTM need that names
  // none, else above the fine line (place).
  const placed = createMemo(() =>
    place(s().rows, props.people, !!props.askAgain, !!props.requestOwners),
  );
  // Add builder shows once, on the first check no builder can run.
  const firstBroken = () => s().rows.findIndex((r) => r.kind === "broken");
  const people = (at: number) => (
    <PeopleRows
      people={at < 0 ? placed().rest : (placed().lists[at] ?? [])}
      askAgain={placed().askAt === at ? props.askAgain : null}
      requestOwners={placed().ownersAt === at && props.requestOwners}
      busy={props.busy}
    />
  );
  // A row lists people when it has some, or a line to show after them.
  const listsAt = (i: number) =>
    (placed().lists[i] ?? []).length > 0 ||
    (placed().askAt === i && !!props.askAgain) ||
    (placed().ownersAt === i && !!props.requestOwners);
  // Edit, on the row that lists the reviewers.
  const editButton = () => (
    <button
      type="button"
      class="gs-btn gs-btn-sm gs-btn-secondary"
      data-rv-reviewers-open
      data-popover-close
      data-testid="edit-reviewers"
    >
      Edit
    </button>
  );

  // Fades at the scroller's edges while there is more past them.
  let scroller: HTMLDivElement | undefined;
  const [fade, setFade] = createSignal({ top: false, bottom: false });
  const measure = () => {
    const el = scroller;
    if (!el) return;
    const top = el.scrollTop > 1;
    const bottom = el.scrollTop + el.clientHeight < el.scrollHeight - 1;
    const f = fade();
    if (f.top !== top || f.bottom !== bottom) setFade({ top, bottom });
  };
  onMount(() => {
    if (typeof ResizeObserver === "undefined" || !scroller) return;
    const ro = new ResizeObserver(measure);
    ro.observe(scroller);
    for (const c of Array.from(scroller.children)) ro.observe(c);
    onCleanup(() => ro.disconnect());
  });
  createEffect(() => {
    s();
    opened();
    queueMicrotask(measure);
  });

  const fineTokens = () => {
    const st = s();
    const out: { k: string; v: string }[] = [];
    if (!st.approvals.hidden && st.approvals.tone === "ok" && st.approvals.count) {
      out.push({ k: "Approvals", v: st.approvals.count });
    }
    if (!st.checksRow) {
      out.push({
        k: "Checks",
        v: st.checks.summary === "None" ? "none required" : st.checks.summary,
      });
    }
    if (!st.stack.hidden && st.stack.tone !== "bad" && st.stack.tone !== "wait") {
      out.push({ k: "Stack", v: st.stack.summary });
    }
    return out;
  };

  // The required checks' rows (every one, or none), a lane's CLA check
  // and its CI approval note.
  const checksGate = (rows: boolean) => (
    <>
      <Show when={rows}>
        <CheckRows
          rows={s().checks.required}
          missingWord={s().checks.missingWord}
          rerun={props.rerun}
          busy={props.busy}
        />
      </Show>
      {/* The CLA reads as a required check, though no CI run reports it. */}
      <Show when={s().claCheck}>{(c) => <CheckRows rows={[c()]} />}</Show>
      {/* A contributor's lane or a pull request: who approved its CI on which patch, or that it runs with the repo's secrets. */}
      <Show when={s().checks.note}>
        <p class="rv-pop-note rv-ci-note" data-testid="ci-approval-note">
          {s().checks.note}
        </p>
      </Show>
    </>
  );

  return (
    <>
      <p class={`rv-sp-verdict is-${s().headTone}`} data-testid="status-verdict">
        {s().verdict}
      </p>
      <div class="rv-sp-body">
        <div class="rv-sp-scroll" ref={scroller} onScroll={measure}>
          <Show when={s().ready && (s().ready!.draft || props.readyMove) ? s().ready : null}>
            {(r) => <ReadyRow ready={r()} move={props.readyMove ?? null} busy={props.busy} />}
          </Show>
          <Show when={s().rows.length > 0}>
            <Show when={s().provisional}>
              <p class="rv-sp-label" data-testid="needs-now">
                Needs now
              </p>
            </Show>
            <ul class="rv-sp-rows" aria-label="Still needed" data-testid="policy-needs">
              <Index each={s().rows}>
                {(r, i) => (
                  <NeedRow
                    row={r()}
                    open={isOpen(r().id)}
                    toggle={() => toggle(r().id)}
                    people={listsAt(i) ? () => people(i) : undefined}
                    sourceURL={props.sourceURL}
                    action={
                      r().kind === "broken" && i === firstBroken() && props.addBuilderURL ? (
                        <a
                          class="gs-btn gs-btn-sm gs-btn-secondary"
                          href={props.addBuilderURL}
                          data-testid="add-builder"
                        >
                          Add builder
                        </a>
                      ) : i === placed().editAt && props.editReviewers ? (
                        editButton()
                      ) : undefined
                    }
                  />
                )}
              </Index>
            </ul>
          </Show>
          <Show when={s().checksRow}>
            {(row) => (
              <div class={`rv-sp-li is-check is-${row().tone}`} data-testid="gate-checks">
                <div class="rv-sp-head" classList={{ "has-act": !!props.checksAction }}>
                  <RowHead
                    icon={
                      <span class="rv-sp-ico">
                        <span class={`rv-dot is-${row().tone}`} aria-hidden="true" />
                      </span>
                    }
                    name={row().name}
                    keyText={row().key}
                    opens={true}
                    open={isOpen("checks")}
                    toggle={() => toggle("checks")}
                  />
                  <Show when={props.checksAction}>
                    {(a) => <ActButton act={a()} busy={props.busy} />}
                  </Show>
                </div>
                <div class="rv-sp-detail rv-sp-checks" hidden={!isOpen("checks")}>
                  {checksGate(true)}
                </div>
              </div>
            )}
          </Show>
          <Show when={s().advisory.length > 0}>
            <div class="rv-sp-group" data-testid="advisory-checks">
              <p class="rv-sp-label">From this review's policy.star</p>
              <CheckRows rows={s().advisory} />
            </div>
          </Show>
          <Show when={s().findings.length > 0}>
            <div class="rv-sp-group" data-testid="status-findings">
              <p class="rv-sp-label">Findings</p>
              <ul class="rv-sp-rows">
                <Index each={s().findings}>
                  {(r) => <NeedRow row={r()} open={isOpen(r().id)} toggle={() => toggle(r().id)} />}
                </Index>
              </ul>
              <Show when={s().moreFindings > 0}>
                <a class="rv-sp-more" href="#diff-findings" data-testid="findings-more">
                  {`${s().moreFindings} more in the diff`}
                </a>
              </Show>
            </div>
          </Show>
          <Show
            when={
              placed().generic < 0 &&
              (placed().rest.length > 0 ||
                (placed().editAt < 0 && props.editReviewers) ||
                (placed().askAt < 0 && !!props.askAgain) ||
                (placed().ownersAt < 0 && props.requestOwners))
            }
          >
            <div class="rv-sp-people">
              {people(-1)}
              <Show when={props.editReviewers && placed().editAt < 0}>
                <div class="rv-ask">
                  <button
                    type="button"
                    class="rv-quiet-act"
                    data-rv-reviewers-open
                    data-popover-close
                    data-testid="edit-reviewers"
                  >
                    <EditIcon />
                    {placed().rest.length > 0 ? "Edit reviewers" : "Add reviewers"}
                  </button>
                </div>
              </Show>
            </div>
          </Show>
          <Show when={s().warnRows.length > 0}>
            <ul
              class="rv-sp-rows is-warns"
              aria-label="Policy warnings"
              data-testid="policy-warnings"
            >
              <Index each={s().warnRows}>
                {(r) => <NeedRow row={r()} open={isOpen(r().id)} toggle={() => toggle(r().id)} />}
              </Index>
            </ul>
          </Show>
          <div class="rv-sp-fine">
            <button
              type="button"
              class="rv-sp-row rv-sp-fine-row"
              aria-expanded={isOpen("fine") ? "true" : "false"}
              data-testid="status-fine"
              onClick={() => toggle("fine")}
            >
              <span class="rv-sp-ico">
                <CheckIcon />
              </span>
              <span class="rv-sp-line rv-sp-tokens">
                <For each={fineTokens()}>
                  {(t) => (
                    <span class="rv-sp-tok">
                      <span class="k">{t.k}</span> {t.v}
                    </span>
                  )}
                </For>
              </span>
              <RowCaret />
            </button>
            <div class="rv-gates" hidden={!isOpen("fine")}>
              <Show
                when={!s().approvals.hidden}
                fallback={
                  <div class="rv-gate is-none" data-testid="gate-approvals">
                    <span class="rv-gate-ico">
                      <NoneIcon />
                    </span>
                    <span>No approvals necessary</span>
                    <span class="n" />
                  </div>
                }
              >
                <div class="rv-gate" data-testid="gate-approvals">
                  <span class="rv-gate-ico">
                    <StatusTile tile={{ gate: "approvals", tone: s().approvals.tone }} />
                  </span>
                  <span>Approvals</span>
                  <span
                    class={`n ${toneClass(s().approvals.tone === "ok" ? "quiet" : s().approvals.tone)}`}
                  >
                    {s().approvals.detail}
                  </span>
                </div>
              </Show>
              <Show when={!s().checksRow}>
                <div
                  class="rv-gate"
                  classList={{ "has-act": !!props.checksAction }}
                  data-testid="gate-checks"
                >
                  <span class="rv-gate-ico">
                    <StatusTile
                      tile={{ gate: "checks", tone: s().checks.tone, mix: s().checks.mix }}
                    />
                  </span>
                  <span>Required checks</span>
                  <span
                    class={`n ${toneClass(s().checks.tone === "ok" ? "quiet" : s().checks.tone)}`}
                  >
                    {s().checks.summary}
                  </span>
                  <Show when={props.checksAction}>
                    {(a) => <ActButton act={a()} busy={props.busy} />}
                  </Show>
                </div>
                {checksGate(!settled(s().checks.required))}
              </Show>
              <Show when={!s().stack.hidden}>
                <div class="rv-gate" data-testid="gate-stack">
                  <span class="rv-gate-ico">
                    <StatusTile tile={{ gate: "stack", tone: s().stack.tone }} />
                  </span>
                  <span>Stack</span>
                  <span
                    class={`n ${toneClass(s().stack.tone === "ok" ? "quiet" : s().stack.tone)}`}
                  >
                    {s().stack.summary}
                  </span>
                </div>
              </Show>
            </div>
          </div>
          <Show when={s().checks.unrequested.length > 0}>
            <div class="rv-sp-unreq" data-testid="checks-unrequested">
              <button
                type="button"
                class="rv-sp-row rv-sp-fine-row is-unreq"
                aria-expanded={isOpen("unreq") ? "true" : "false"}
                onClick={() => toggle("unreq")}
              >
                <span class="rv-sp-ico">
                  <NoneIcon />
                </span>
                <span class="rv-sp-line rv-sp-tokens">
                  <span class="rv-sp-tok">
                    <span class="k">Not requested</span> {s().checks.unrequestedSummary}
                  </span>
                </span>
                <RowCaret />
              </button>
              <div class="rv-gates" hidden={!isOpen("unreq")}>
                <CheckRows rows={s().checks.unrequested} neutral />
              </div>
            </div>
          </Show>
        </div>
        <span class="rv-sp-fade is-top" classList={{ "is-on": fade().top }} aria-hidden="true" />
        <span
          class="rv-sp-fade is-bottom"
          classList={{ "is-on": fade().bottom }}
          aria-hidden="true"
        />
      </div>
    </>
  );
}
