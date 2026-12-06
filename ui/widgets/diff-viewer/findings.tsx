// Findings on the review's diff (docs/design/2026-12-05-policy-star-checks.md,
// UI, Findings): each finding of the review's per-review checks sits under
// its line like a review comment, with its severity (high red, medium amber,
// low grey), its message and the check that reported it, and opens to its
// detail and builder. A finding the policy blocks on starts open; the rest
// are one line. Dismiss is on the row, open or not, and dismisses in place:
// a required preset and optional text, no dialog. A dismissed finding is
// dimmed, its severity struck through, with who dismissed it and why;
// Restore is in its open row. A finding outside the diff is listed at the
// head of its file, or under "Not in diff" for a file the review does not
// change.
//
// Its own chunk: the viewer loads it only for a review with findings
// (view.tsx), so the diff viewer's bundle carries none of this.
import { For, Show, createMemo, createSignal } from "solid-js";
import type { JSX } from "solid-js";
import type { PolicyNeed, ReviewFinding } from "../shared/api-types";
import { getToken } from "../shared/csrf";
import { apiErrorFrom } from "../shared/http";
import type { FileDiff } from "./types";

export interface FindingsDeps {
  repo: string;
  reviewId: string;
  // canWrite: the viewer may dismiss and restore (any writer).
  canWrite: () => boolean;
  // needs: the review's needs, whose blocks name the findings the policy
  // blocks on (the aggregate's rule: a block with the finding's message,
  // about its path).
  needs: () => PolicyNeed[] | undefined;
  // changed runs after a dismiss or a restore: the review's verdict reads
  // its findings, so the aggregate refreshes.
  changed: () => void;
}

export interface Findings {
  load: () => Promise<void>;
  has: (file: string, line: number) => boolean;
  at: (file: string, line: number) => JSX.Element;
  head: (file: string, fd: FileDiff) => JSX.Element | null;
  notInDiff: (paths: string[]) => JSX.Element | null;
}

const PRESETS = [
  ["false_positive", "False positive"],
  ["accepted_risk", "Accepted risk"],
  ["fixed_elsewhere", "Fixed elsewhere"],
] as const;

const asWord = (as?: string) => PRESETS.find((p) => p[0] === as)?.[1] ?? as ?? "";

const idOf = (f: ReviewFinding) => `${f.builder ?? ""}\0${f.check}\0${f.key}`;
const lineOf = (file: string, line: number) => `${file}\0${line}`;

export function blocks(f: ReviewFinding, needs: PolicyNeed[] | undefined): boolean {
  if (f.dismissed) return false;
  const msg = f.message.toLowerCase();
  return (needs ?? []).some(
    (n) => n.block === true && n.key === f.path && (n.name ?? "").toLowerCase() === msg,
  );
}

export function createFindings(deps: FindingsDeps): Findings {
  const base = `/api/v1/repos/${deps.repo}/reviews/${deps.reviewId}/findings`;
  const [list, setList] = createSignal<ReviewFinding[]>([]);
  // Which rows are open, and which have their Dismiss open, by finding:
  // kept here so a reload of the list keeps them.
  const [opened, setOpened] = createSignal<Record<string, boolean>>({});
  const [dismissing, setDismissing] = createSignal<string | null>(null);
  const [errors, setErrors] = createSignal<Record<string, string>>({});
  const [busy, setBusy] = createSignal(false);

  const load = async () => {
    const res = await fetch(base, { headers: { accept: "application/json" } });
    if (res.ok) setList(((await res.json()) as { findings?: ReviewFinding[] }).findings ?? []);
  };

  const byLine = createMemo(() => {
    const m = new Map<string, ReviewFinding[]>();
    for (const f of list()) {
      if (!f.path || !f.line) continue;
      const k = lineOf(f.path, f.line);
      m.set(k, [...(m.get(k) ?? []), f]);
    }
    return m;
  });
  const byFile = createMemo(() => {
    const m = new Map<string, ReviewFinding[]>();
    for (const f of list()) m.set(f.path ?? "", [...(m.get(f.path ?? "") ?? []), f]);
    return m;
  });

  const isOpen = (f: ReviewFinding) => opened()[idOf(f)] ?? blocks(f, deps.needs());
  const setError = (f: ReviewFinding, msg: string) => setErrors((e) => ({ ...e, [idOf(f)]: msg }));

  const post = async (f: ReviewFinding, op: "dismiss" | "undismiss", extra: object) => {
    setBusy(true);
    setError(f, "");
    // The row keeps whether it is open: a dismissed finding no longer
    // blocks, which would fold a blocking one.
    setOpened((o) => ({ ...o, [idOf(f)]: isOpen(f) }));
    try {
      const res = await fetch(`${base}/${op}`, {
        method: "POST",
        headers: { "content-type": "application/json", "X-CSRF-Token": getToken() },
        body: JSON.stringify({ builder: f.builder, check: f.check, key: f.key, ...extra }),
      });
      if (!res.ok) {
        setError(f, (await apiErrorFrom(res)).message);
        return false;
      }
      await load();
      deps.changed();
      return true;
    } catch {
      setError(f, "The request did not go through. Try again.");
      return false;
    } finally {
      setBusy(false);
    }
  };

  function DismissForm(props: { f: ReviewFinding }) {
    const [as, setAs] = createSignal("");
    let reason: HTMLInputElement | undefined;
    const submit = async (e: Event) => {
      e.preventDefault();
      if (!as()) return;
      if (await post(props.f, "dismiss", { as: as(), reason: reason?.value.trim() ?? "" }))
        setDismissing(null);
    };
    return (
      <form class="df-form" data-testid="finding-dismiss-form" onSubmit={submit}>
        <div class="df-presets" role="radiogroup" aria-label="Dismiss as">
          <For each={PRESETS}>
            {([v, label]) => (
              <button
                type="button"
                role="radio"
                class="df-preset"
                aria-checked={as() === v ? "true" : "false"}
                data-preset={v}
                onClick={() => setAs(v)}
              >
                {label}
              </button>
            )}
          </For>
        </div>
        <input
          ref={reason}
          class="df-reason"
          type="text"
          maxLength={300}
          placeholder="Reason (optional)"
          aria-label="Reason"
        />
        <button
          type="submit"
          class="gs-btn gs-btn-sm gs-btn-primary"
          data-testid="finding-dismiss-submit"
          disabled={!as() || busy()}
        >
          Dismiss
        </button>
        <button
          type="button"
          class="gs-btn gs-btn-sm gs-btn-secondary"
          onClick={() => {
            setDismissing(null);
            setError(props.f, "");
          }}
        >
          Cancel
        </button>
      </form>
    );
  }

  // Row is one finding; at shows where it is, for a list away from its
  // line.
  function Row(props: { f: ReviewFinding; at?: boolean }) {
    const f = () => props.f;
    const id = () => idOf(f());
    const open = () => isOpen(f());
    const where = () => (f().line ? `${props.at ? "" : "L"}${f().line}` : "");
    return (
      <div
        class={`df-finding is-${f().severity}`}
        classList={{
          "is-dismissed": f().dismissed === true,
          "is-blocking": blocks(f(), deps.needs()),
        }}
        data-testid="finding"
        data-finding={f().key}
      >
        <div class="df-head">
          <button
            type="button"
            class="df-toggle"
            aria-expanded={open() ? "true" : "false"}
            onClick={() => setOpened((o) => ({ ...o, [id()]: !open() }))}
          >
            <span class="df-sev">{f().severity}</span>
            <Show when={props.at && where()}>
              <span class="df-at">{where()}</span>
            </Show>
            <span class="df-msg">{f().message}</span>
            <span class="df-check">{f().check}</span>
            <Show when={f().dismissed}>
              <span class="df-who" data-testid="finding-dismissed">
                {`${f().dismissed_by || "dismissed"}: ${asWord(f().dismissed_as)}`}
              </span>
            </Show>
          </button>
          <Show when={!f().dismissed && deps.canWrite() && dismissing() !== id()}>
            <button
              type="button"
              class="gs-btn gs-btn-sm gs-btn-secondary"
              data-testid="finding-dismiss"
              onClick={() => setDismissing(id())}
            >
              Dismiss
            </button>
          </Show>
        </div>
        <Show when={dismissing() === id() && !f().dismissed}>
          <DismissForm f={f()} />
        </Show>
        <Show when={errors()[id()]}>
          <p class="df-error" role="alert" data-testid="finding-error">
            {errors()[id()]}
          </p>
        </Show>
        <Show when={open()}>
          <div class="df-body">
            <Show when={f().detail}>
              <p class="df-detail">{f().detail}</p>
            </Show>
            <p class="df-meta">
              {[f().builder, f().check, f().path && f().line ? `${f().path}:${f().line}` : f().path]
                .filter(Boolean)
                .join(" · ")}
            </p>
            <Show when={f().dismissed}>
              <div class="df-dismissed">
                <span>
                  {`Dismissed by ${f().dismissed_by || "someone"} as ${asWord(f().dismissed_as).toLowerCase()}`}
                  <Show when={f().dismissed_reason}>{`: ${f().dismissed_reason}`}</Show>
                </span>
                <Show when={deps.canWrite()}>
                  <button
                    type="button"
                    class="gs-btn gs-btn-sm gs-btn-secondary"
                    data-testid="finding-restore"
                    disabled={busy()}
                    onClick={() => void post(f(), "undismiss", {})}
                  >
                    Restore
                  </button>
                </Show>
              </div>
            </Show>
          </div>
        </Show>
      </div>
    );
  }

  const rows = (fs: ReviewFinding[], at?: boolean) => (
    <For each={fs}>{(f) => <Row f={f} at={at} />}</For>
  );

  return {
    load,
    has: (file, line) => byLine().has(lineOf(file, line)),
    at: (file, line) => (
      <div class="df-line" data-testid="findings-line">
        {rows(byLine().get(lineOf(file, line)) ?? [])}
      </div>
    ),
    head: (file, fd) => {
      const shown = new Set<number>();
      for (const h of fd.hunks ?? []) for (const l of h.lines) if (l.new_num) shown.add(l.new_num);
      const out = (byFile().get(file) ?? []).filter((f) => !f.line || !shown.has(f.line));
      if (out.length === 0) return null;
      return (
        <div class="df-list" data-testid="findings-head">
          {rows(out, true)}
        </div>
      );
    },
    notInDiff: (paths) => {
      const files = [...byFile().keys()].filter((p) => !paths.includes(p)).sort();
      if (files.length === 0) return null;
      return (
        <section class="df-outside" data-testid="findings-not-in-diff">
          <h3 class="df-outside-head">Not in diff</h3>
          <For each={files}>
            {(p) => (
              <div class="df-file" id={p ? `file-${p}` : undefined}>
                <div class="df-file-path">{p || "No file"}</div>
                {rows(byFile().get(p) ?? [], true)}
              </div>
            )}
          </For>
        </section>
      );
    },
  };
}
