import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, waitFor } from "@solidjs/testing-library";

import { StackCards } from "./StackCards";
import { createStore } from "../shared/store";
import type { SSEBus } from "../shared/sse";

const stubSSE: SSEBus = { subscribe: () => () => {}, connectionCount: () => 0 };

// The server rows (views.stackOverviewRow), reduced to what the island
// reads: the list, each row's chip and its empty card slot.
function serverRows() {
  document.body.innerHTML = `
    <ol data-testid="stack-overview-reviews">
      ${["R1", "R2"]
        .map(
          (id) => `<li data-review-id="${id}">
            <span class="c__rv-chip" data-review-chip="${id}" data-state="need" aria-label="${id}, Needs LGTM"><span data-chip-word>Needs LGTM</span></span>
            <div data-so-card="${id}"></div>
          </li>`,
        )
        .join("")}
    </ol>`;
  return document.querySelector<HTMLElement>("[data-testid='stack-overview-reviews']")!;
}

// R1 holds an LGTM and passes; R2 still needs one.
function aggregateFor(url: string) {
  const id = url.includes("/reviews/R1") ? "R1" : "R2";
  const body = {
    review_id: id,
    status: "open",
    capabilities: {},
    checks: { state: "disabled", required: [], optional: [] },
    approval:
      id === "R1"
        ? { approved: true, lgtms: 1, lgtms_needed: 1, waiting_on: [] }
        : { approved: false, lgtms: 0, lgtms_needed: 1, waiting_on: [] },
    reviewers: [],
    lgtms:
      id === "R1"
        ? [{ reviewer: { handle: "eve" }, status: "active", withdrawn: false, patchset: 1 }]
        : [],
  };
  return new Response(JSON.stringify(body), { status: 200, headers: { ETag: `"${id}"` } });
}

describe("StackCards", () => {
  afterEach(() => {
    cleanup();
    document.body.innerHTML = "";
  });

  it("loads nothing until the pointer reaches the list, then fills each card and restamps its chip", async () => {
    const list = serverRows();
    const fetcher = vi.fn((url: string) => Promise.resolve(aggregateFor(url)));
    const store = createStore({ fetcher, sse: stubSSE });
    render(() => (
      <StackCards
        repo="joel/gs"
        branch="add-auth"
        reviews={[
          { review_id: "R1", patchset: 1 },
          { review_id: "R2", patchset: 1 },
        ]}
        store={store}
      />
    ));
    expect(fetcher).not.toHaveBeenCalled();

    list.dispatchEvent(new Event("pointerenter"));
    await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    for (const id of ["R1", "R2"]) {
      const card = document.querySelector(`[data-so-card="${id}"]`)!;
      await waitFor(() =>
        expect(card.querySelector('[data-testid="gate-approvals"]')).not.toBeNull(),
      );
    }
    // Each row's chip follows its own review's status, not the page's.
    const chip = (id: string) => document.querySelector<HTMLElement>(`[data-review-chip="${id}"]`)!;
    await waitFor(() => expect(chip("R1").dataset.state).not.toBe(chip("R2").dataset.state));
    expect(chip("R2").dataset.state).toBe("need");
    expect(chip("R1").getAttribute("aria-label")).toBe(
      `R1, ${chip("R1").querySelector("[data-chip-word]")!.textContent}`,
    );
  });

  it("arms on keyboard focus too", async () => {
    const list = serverRows();
    const fetcher = vi.fn((url: string) => Promise.resolve(aggregateFor(url)));
    render(() => (
      <StackCards
        repo="joel/gs"
        branch="add-auth"
        reviews={[{ review_id: "R2", patchset: 1 }]}
        store={createStore({ fetcher, sse: stubSSE })}
      />
    ));
    list.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
    await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(1));
  });
});
