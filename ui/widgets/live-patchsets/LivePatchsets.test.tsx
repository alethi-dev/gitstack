import { cleanup, fireEvent, render, screen } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";
import { afterEach, describe, expect, it } from "vitest";

import { LivePatchsets } from "./LivePatchsets";
import type { SSEBus, SSEMessage } from "../shared/sse";

function captureSSE(): { sse: SSEBus; fire: (m: SSEMessage) => void } {
  let handler: ((m: SSEMessage) => void) | undefined;
  return {
    sse: {
      subscribe: (_r, _t, h) => {
        handler = h;
        return () => {};
      },
      connectionCount: () => 0,
    },
    fire: (m) => handler?.(m),
  };
}

afterEach(() => {
  cleanup();
});

describe("LivePatchsets", () => {
  it("shows future patchset events as new patchset rows", () => {
    const { sse, fire } = captureSSE();
    render(() => (
      <LivePatchsets
        repo="dev/sandbox"
        reviewId="R2"
        currentPatchset={3}
        base="branch"
        existingPatchsets={[1, 2, 3]}
        sse={sse}
      />
    ));

    fire({ event: "review.updated", data: { review_id: "R2", patchset: 3, kind: "fast_forward" } });
    fire({ event: "review.updated", data: { review_id: "R2", patchset: 4, kind: "force_push" } });

    const row = screen.getByTestId("live-patchset-4");
    expect(row).toHaveAttribute("href", "/dev/sandbox/reviews/R2/4?base=branch");
    expect(row.querySelector(".num")!.textContent).toContain("4");
    expect(row.textContent).not.toContain("patch");
    expect(row.textContent).toContain("new");
    expect(row.textContent).toContain("revised");
    expect(row.textContent).toContain("available");
    expect(row.textContent).not.toContain("force_push");
  });

  it("does not show patchsets already present in SSR rows", () => {
    const { sse, fire } = captureSSE();
    render(() => (
      <LivePatchsets
        repo="dev/sandbox"
        reviewId="R2"
        currentPatchset={3}
        existingPatchsets={[1, 2, 3, 4]}
        sse={sse}
      />
    ));

    fire({ event: "review.updated", data: { review_id: "R2", patchset: 4 } });
    expect(screen.queryByTestId("live-patchset-4")).toBeNull();
  });

  it("keeps a live row visible while the patchset link is clicked", () => {
    const { sse, fire } = captureSSE();
    render(() => (
      <LivePatchsets
        repo="dev/sandbox"
        reviewId="R2"
        currentPatchset={3}
        existingPatchsets={[1, 2, 3]}
        sse={sse}
      />
    ));

    fire({ event: "review.updated", data: { review_id: "R2", patchset: 4 } });
    const row = screen.getByTestId("live-patchset-4");
    row.addEventListener("click", (event) => event.preventDefault());
    fireEvent.click(row);
    expect(screen.getByTestId("live-patchset-4")).toBeInTheDocument();
  });

  it("replaces a new chip a previous mount left in the badge slot", () => {
    const slot = document.createElement("span");
    slot.setAttribute("data-live-patchset-badge", "");
    // A restored page snapshot keeps the old island's portal output.
    slot.innerHTML = '<div><span data-testid="live-patchset-badge">new</span></div>';
    document.body.append(slot);
    try {
      const { sse, fire } = captureSSE();
      render(() => (
        <LivePatchsets
          repo="dev/sandbox"
          reviewId="R2"
          currentPatchset={3}
          existingPatchsets={[1, 2, 3]}
          sse={sse}
        />
      ));
      expect(slot.querySelector('[data-testid="live-patchset-badge"]')).toBeNull();
      fire({ event: "review.updated", data: { review_id: "R2", patchset: 4 } });
      expect(slot.querySelectorAll('[data-testid="live-patchset-badge"]')).toHaveLength(1);
    } finally {
      slot.remove();
    }
  });
});
