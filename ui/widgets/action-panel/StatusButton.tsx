// The review bar's status button: three tiles (approvals, checks, stack)
// and a headline naming the next thing, with a popover that reads each gate
// out (LandGates). The button stays neutral; only the tiles carry color
// (status.ts decides them). The popover is toggled by the review-layout
// popover controller, never by Solid, so a live re-render never stomps its
// open state.
import { For, Show, createSignal } from "solid-js";
import type { CheckRow } from "../shared/api-types";
import type { SignalPerson } from "./people";
import type { Status, Tile, Tone } from "./status";
import {
  CaretIcon,
  CrossIcon,
  DashedCircleIcon,
  ExternalIcon,
  GateIcon,
  NoneIcon,
  WarnIcon,
} from "./icons";

export interface PersonAction {
  label: string;
  action: string;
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
  running: "wait",
  missing: "muted",
};

const STATE_WORD: Record<CheckRow["state"], string> = {
  passing: "passing",
  failing: "failing",
  running: "running",
  missing: "not reported",
};

// missingWord, when set, is what a check that has not reported reads as
// instead ("not run", "cancelled" on a contributor's lane).
function CheckRows(props: { rows: CheckRow[]; missingWord?: string }) {
  const word = (state: CheckRow["state"]) =>
    state === "missing" && props.missingWord ? props.missingWord : STATE_WORD[state];
  return (
    <For each={props.rows}>
      {(c) => {
        const inner = (
          <>
            <span class={`rv-dot is-${DOT[c.state]}`} aria-hidden="true" />
            <span class="name">{c.name}</span>
            <span class="state">{word(c.state)}</span>
            <Show when={c.detail}>
              <span class="detail">{c.detail}</span>
            </Show>
            <Show when={c.summary}>
              <span class="summary" title={c.summary}>
                {c.summary}
              </span>
            </Show>
          </>
        );
        return c.url ? (
          <a
            class={`rv-check-row is-${DOT[c.state]}`}
            href={c.url}
            target="_blank"
            rel="noopener noreferrer"
            data-check={c.name}
          >
            {inner}
            <ExternalIcon />
          </a>
        ) : (
          <div class={`rv-check-row is-${DOT[c.state]}`} data-check={c.name}>
            {inner}
          </div>
        );
      }}
    </For>
  );
}

// PersonAvatar is a popover row's avatar: the person's GitHub avatar inside
// the state ring, or their initial when there is none or it fails to load.
function PersonAvatar(props: { initial: string; avatarUrl: string }) {
  const [broken, setBroken] = createSignal(false);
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

export function StatusButton(props: {
  status: Status;
  people: SignalPerson[];
  personAction: (p: SignalPerson) => PersonAction | null;
  // checksAction is the required checks row's action (Run checks), null
  // for none.
  checksAction?: PersonAction | null;
  busy: boolean;
}) {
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
        class="rv-pop rv-pop-right rv-gates"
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

// LandGates reads each land gate out: the people and their LGTMs, what the
// repo's policy.star blocks the land on or warns about, the required checks
// (and a lane's CLA check under them) and, apart, the optional ones, and the
// stack. The review bar's status popover holds it, and so does the stack
// overview's card for each review, which passes no actions.
export function LandGates(props: {
  status: Status;
  people: SignalPerson[];
  personAction: (p: SignalPerson) => PersonAction | null;
  checksAction?: PersonAction | null;
  busy: boolean;
}) {
  const s = () => props.status;
  // A group's rows show only while something in it is not passing.
  const settled = (rows: CheckRow[]) => rows.every((r) => r.state === "passing");
  return (
    <>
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
      <For each={props.people}>
        {(p) => {
          const act = () => props.personAction(p);
          return (
            <div class="rv-person" classList={{ "has-act": act() !== null }} data-state={p.state}>
              <PersonAvatar initial={p.initial} avatarUrl={p.avatarUrl} />
              <span class="handle">{p.label}</span>
              <span class="state">{p.stateLabel}</span>
              <Show when={act()}>
                {(a) => (
                  <button
                    type="button"
                    class="gs-btn gs-btn-sm gs-btn-secondary"
                    data-action={a().action}
                    disabled={props.busy}
                    onClick={() => a().run()}
                  >
                    {a().label}
                  </button>
                )}
              </Show>
            </div>
          );
        }}
      </For>
      <Show when={s().approvals.needs.length > 0}>
        <ul class="rv-policy-warns" aria-label="Still needed" data-testid="policy-needs">
          <For each={s().approvals.needs}>
            {(n) => (
              <li
                class="rv-policy-line"
                classList={{ "is-block": !!n.block, "is-need": !n.block }}
                data-testid={n.block ? "policy-blocked" : undefined}
              >
                {n.block ? <CrossIcon /> : <DashedCircleIcon />}
                <span>{n.text}</span>
              </li>
            )}
          </For>
        </ul>
      </Show>
      <Show when={s().warnings.length > 0}>
        <ul class="rv-policy-warns" aria-label="Policy warnings" data-testid="policy-warnings">
          <For each={s().warnings}>
            {(w) => (
              <li class="rv-policy-line is-warn">
                <WarnIcon />
                <span>{w}</span>
              </li>
            )}
          </For>
        </ul>
      </Show>
      <div class="rv-pop-hr" role="separator" />
      <div
        class="rv-gate"
        classList={{ "has-act": !!props.checksAction }}
        data-testid="gate-checks"
      >
        <span class="rv-gate-ico">
          <StatusTile tile={{ gate: "checks", tone: s().checks.tone, mix: s().checks.mix }} />
        </span>
        <span>Required checks</span>
        <span
          class={`n ${toneClass(s().checks.waiting ? "wait" : s().checks.tone === "ok" ? "quiet" : s().checks.tone)}`}
        >
          {s().checks.summary}
        </span>
        <Show when={props.checksAction}>
          {(a) => (
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-secondary"
              data-action={a().action}
              disabled={props.busy}
              onClick={() => a().run()}
            >
              {a().label}
            </button>
          )}
        </Show>
      </div>
      <Show when={!settled(s().checks.required)}>
        <CheckRows rows={s().checks.required} missingWord={s().checks.missingWord} />
      </Show>
      {/* The CLA reads as a required check, though no CI run reports it. */}
      <Show when={s().claCheck}>{(c) => <CheckRows rows={[c()]} />}</Show>
      {/* A contributor's lane or a pull request: who approved its CI on which patch, or that it runs with the repo's secrets. */}
      <Show when={s().checks.note}>
        <p class="rv-pop-note rv-ci-note" data-testid="ci-approval-note">
          {s().checks.note}
        </p>
      </Show>
      <div class="rv-gate is-quiet" data-testid="gate-optional">
        <span class="rv-gate-ico">
          <span
            class={`rv-dot ${s().checks.optionalTone === "quiet" ? "is-muted" : toneClass(s().checks.optionalTone)}`}
            aria-hidden="true"
          />
        </span>
        <span>Optional checks</span>
        <span
          class={`n ${toneClass(s().checks.optionalTone === "ok" ? "quiet" : s().checks.optionalTone)}`}
        >
          {s().checks.optionalSummary}
        </span>
      </div>
      <Show when={!settled(s().checks.optional)}>
        <CheckRows rows={s().checks.optional} />
      </Show>
      <Show when={!s().stack.hidden}>
        <div class="rv-pop-hr" role="separator" />
        <div class="rv-gate" data-testid="gate-stack">
          <span class="rv-gate-ico">
            <StatusTile tile={{ gate: "stack", tone: s().stack.tone }} />
          </span>
          <span>Stack</span>
          <span class={`n ${toneClass(s().stack.tone === "ok" ? "quiet" : s().stack.tone)}`}>
            {s().stack.summary}
          </span>
        </div>
      </Show>
    </>
  );
}
