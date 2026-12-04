import { For, Show, createSignal, onCleanup } from "solid-js";
import { Portal } from "solid-js/web";
import type { SSEBus, SSEMessage } from "../shared/sse";

export interface LivePatchsetsProps {
  repo: string;
  reviewId: string;
  currentPatchset: number;
  base?: string;
  existingPatchsets: number[];
}

export interface LivePatchsetsDeps {
  sse: SSEBus;
}

interface LivePatchset {
  num: number;
  kind: string;
}

function displayKind(kind: unknown): string {
  switch (kind) {
    case "fast_forward":
      return "extended";
    case "force_push":
      return "revised";
    case "rebase":
      return "rebased";
    case "initial":
      return "initial";
    default:
      return "updated";
  }
}

export function LivePatchsets(props: LivePatchsetsProps & LivePatchsetsDeps) {
  const existing = new Set(props.existingPatchsets);
  const [patchsets, setPatchsets] = createSignal<LivePatchset[]>([]);

  const topic = `review:${props.repo}:${props.reviewId}`;
  const off = props.sse.subscribe(props.repo, topic, (msg: SSEMessage) => {
    if (msg.event !== "review.updated") return;
    if (typeof msg.data.review_id === "string" && msg.data.review_id !== props.reviewId) return;
    const num = Number(msg.data.patchset);
    if (!Number.isInteger(num) || num <= props.currentPatchset || existing.has(num)) return;
    const kind = displayKind(msg.data.kind);
    setPatchsets((prev) => {
      const next = prev.filter((p) => p.num !== num);
      next.push({ num, kind });
      // Newest first, matching the server-rendered patch popover below.
      next.sort((a, b) => b.num - a.num);
      return next;
    });
  });
  onCleanup(off);

  const hrefFor = (num: number) => {
    const suffix = props.base ? `?base=${encodeURIComponent(props.base)}` : "";
    return `/${props.repo}/reviews/${props.reviewId}/${num}${suffix}`;
  };

  // The compare control's patch trigger carries a slot for a "new" chip, so a
  // push that lands while the popover is closed is still noticed.
  const badgeSlot =
    typeof document !== "undefined"
      ? document.querySelector<HTMLElement>("[data-live-patchset-badge]")
      : null;
  // The Portal appends into the slot; drop a chip a previous mount left.
  badgeSlot?.replaceChildren();

  return (
    <>
      <Show when={badgeSlot && patchsets().length > 0}>
        <Portal mount={badgeSlot!}>
          <span class="c__rv-new-chip" data-testid="live-patchset-badge">
            new
          </span>
        </Portal>
      </Show>
      <For each={patchsets()}>
        {(patchset) => (
          <a
            class="rv-pop-opt rv-patch is-new"
            role="menuitem"
            data-testid={`live-patchset-${patchset.num}`}
            href={hrefFor(patchset.num)}
          >
            <span class="rv-pop-check" aria-hidden="true" />
            <span class="num">
              Patch {patchset.num}
              <span class="c__rv-new-chip">new</span>
            </span>
            <span class="meta">{patchset.kind} · available</span>
          </a>
        )}
      </For>
    </>
  );
}
