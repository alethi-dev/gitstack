// The stack overview's status cards. Each review row carries the status
// chip its own page shows (server HTML, views.stackOverviewRow); hovering or
// focusing the chip shows a card under it that reads the review's land gates
// out, as the review bar's status popover does (LandGates). The cards load
// the first time the pointer or focus enters the reviews list, one
// aggregate per open review from the shared store, which then keeps them
// live: an event on a review refetches it, and its card and chip follow.
import { For, Show, createEffect, createSignal, onCleanup, onMount } from "solid-js";
import { Portal } from "solid-js/web";
import { LandGates } from "../action-panel/StatusButton";
import { stampChip } from "../action-panel/headerChip";
import { signalPeople } from "../action-panel/people";
import { reviewStatus } from "../action-panel/status";
import type { AggregateReview } from "../shared/api-types";
import { aggregate } from "../shared/resources";
import type { Store } from "../shared/store";

export interface StackCardsProps {
  repo: string;
  branch: string;
  reviews: { review_id: string; patchset: number }[];
}

export function StackCards(props: StackCardsProps & { store: Store }) {
  const [armed, setArmed] = createSignal(false);
  // A redraw swaps the reviews list (gs-ready-regions-swapped: shell.js
  // after a move of the ready line, stacks.js after a stack event): new
  // entries remount the cards, which then fill the new rows' slots.
  const [gen, setGen] = createSignal(0);
  const entries = () => {
    gen();
    return props.reviews.map((r) => ({ ...r }));
  };
  onMount(() => {
    const swapped = () => setGen((g) => g + 1);
    document.body.addEventListener("gs-ready-regions-swapped", swapped);
    onCleanup(() => document.body.removeEventListener("gs-ready-regions-swapped", swapped));
  });
  onMount(() => {
    const list = document.querySelector<HTMLElement>("[data-testid='stack-overview-reviews']");
    if (!list) return;
    const arm = () => setArmed(true);
    list.addEventListener("pointerenter", arm, { once: true });
    list.addEventListener("focusin", arm, { once: true });
    onCleanup(() => {
      list.removeEventListener("pointerenter", arm);
      list.removeEventListener("focusin", arm);
    });
  });
  return (
    <Show when={armed()}>
      <For each={entries()}>
        {(r) => (
          <Card
            store={props.store}
            repo={props.repo}
            branch={props.branch}
            reviewId={r.review_id}
            patchset={r.patchset}
          />
        )}
      </For>
    </Show>
  );
}

// Card fills one review's card slot and keeps its row's chip in step with
// the same status.
function Card(props: {
  store: Store;
  repo: string;
  branch: string;
  reviewId: string;
  patchset: number;
}) {
  const slot = document.querySelector<HTMLElement>(`[data-so-card="${props.reviewId}"]`);
  const row = slot?.closest<HTMLElement>("[data-review-id]");
  if (!slot) return null;
  const res = aggregate(props.repo, props.reviewId, props.patchset, props.branch);
  // use() reads and listens; refresh() loads the data the first time (or
  // revalidates what another island left in the store). A failed load
  // leaves the card empty, which hides it.
  const agg = props.store.use<AggregateReview>(res);
  props.store.refresh(res).catch(() => {});
  const status = () => {
    const a = agg();
    return a ? reviewStatus(a, a.capabilities, props.reviewId) : null;
  };
  const people = () => {
    const a = agg();
    return signalPeople(
      a?.reviewers ?? [],
      (a?.lgtms ?? []).filter((l) => l.status === "active" && !l.withdrawn),
      a?.re_review_requests ?? [],
      a?.approval?.self_approved ?? [],
    );
  };
  createEffect(() => {
    const s = status();
    if (s && row) stampChip(row, s.chip);
  });
  return (
    <Show when={status()}>
      {(s) => (
        <Portal mount={slot}>
          <LandGates status={s()} people={people()} personAction={() => null} busy={false} />
        </Portal>
      )}
    </Show>
  );
}
