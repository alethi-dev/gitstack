import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";

import { ActionPanel } from "./ActionPanel";
import { createStore, inspectStore, type Store } from "../shared/store";
import type { AggregateReview, Capabilities } from "../shared/api-types";
import type { SSEBus } from "../shared/sse";
import capsReviewerCanLgtm from "../shared/fixtures/caps-reviewer-can-lgtm.json";
import capsAuthorCanLand from "../shared/fixtures/caps-author-can-land.json";
import capsLanded from "../shared/fixtures/caps-landed.json";
import aggregate from "../shared/fixtures/aggregate.json";

const reviewURL = "/api/v1/repos/joel/gs/reviews/R5?view_patchset=1";

const stubSSE: SSEBus = {
  subscribe: () => () => {},
  connectionCount: () => 0,
};

function renderPanel(
  caps: Capabilities = capsReviewerCanLgtm as Capabilities,
  navigate?: (url: string) => void,
  // No injected fetcher: the store's GETs go through the stubbed global
  // fetch, like the mutation POSTs.
  store: Store = createStore({ sse: stubSSE }),
  viewerIsAuthor = !caps.can_lgtm,
) {
  render(() => (
    <ActionPanel
      reviewId="R5"
      repo="joel/gs"
      patchset={1}
      capabilities={caps}
      reReviewEligibleAddressees={[]}
      viewerIsAuthor={viewerIsAuthor}
      store={store}
      sse={stubSSE}
      navigate={navigate}
    />
  ));
  return store;
}

const action = (name: string) => document.querySelector<HTMLElement>(`[data-action="${name}"]`);
// Opening a confirm step awaits its lazily loaded chunk (see ActionPanel).
const settle = async () => {
  await import("./confirms");
  await new Promise((r) => setTimeout(r, 0));
};

describe("ActionPanel — optimistic LGTM", () => {
  beforeEach(() => {
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({
              ...aggregate,
              capabilities: { ...capsReviewerCanLgtm, can_lgtm: false, can_withdraw_lgtm: true },
            }),
            {
              status: 200,
              headers: { ETag: "etag-after-lgtm", "content-type": "application/json" },
            },
          ),
      ),
    );
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("hides LGTM immediately on click, shows You gave LGTM, then saves to the store", async () => {
    const store = renderPanel();
    fireEvent.click(action("lgtm")!);
    // Optimistic: button switches before fetch resolves.
    expect(action("lgtm")).toBeNull();
    expect(screen.getByTestId("lgtm-given")).toBeInTheDocument();
    await waitFor(() => {
      expect(inspectStore(store).peek<AggregateReview>(reviewURL)?.etag).toBe("etag-after-lgtm");
    });
    // The mutation settled: the base snapshot (not a lingering overlay)
    // carries the flipped capabilities.
    expect(
      inspectStore(store).peek<AggregateReview>(reviewURL)?.body.capabilities.can_withdraw_lgtm,
    ).toBe(true);
    expect(screen.getByTestId("lgtm-given")).toBeInTheDocument();
    // The response is saved under the viewed patchset's URL, so the request
    // asks for that patchset's aggregate.
    expect(fetch).toHaveBeenCalledWith(
      "/api/v1/repos/joel/gs/reviews/R5/submit?view_patchset=1",
      expect.objectContaining({ method: "POST" }),
    );
  });

  it("rolls back when the server returns an error envelope", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({
              error: { code: "forbidden", message: "nope" },
            }),
            { status: 403, headers: { "content-type": "application/json" } },
          ),
      ),
    );
    renderPanel();
    fireEvent.click(action("lgtm")!);
    await waitFor(() => {
      expect(action("lgtm")).toBeInTheDocument();
      expect(screen.getByTestId("action-panel-error").textContent).toMatch(/forbidden/);
    });
  });

  it("refreshes the aggregate when land returns a land result", async () => {
    const navigate = vi.fn();
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            landed: [{ review_id: "R5", landed_commit_sha: "abc123" }],
            restacked: [],
            needs_rebase: [],
          }),
          {
            status: 200,
            headers: { "content-type": "application/json" },
          },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            ...aggregate,
            status: "landed",
            capabilities: capsLanded,
          }),
          {
            status: 200,
            headers: { ETag: "etag-after-land", "content-type": "application/json" },
          },
        ),
      );
    vi.stubGlobal("fetch", fetchMock);
    const store = renderPanel(capsAuthorCanLand, navigate);
    fireEvent.click(action("land")!);
    await settle();
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => {
      expect(screen.getByTestId("status-headline")).toHaveTextContent(/^Landed( in \S+)?$/);
      const entry = inspectStore(store).peek<AggregateReview>(reviewURL);
      expect(entry?.body).toEqual(expect.objectContaining({ status: "landed" }));
      expect(entry?.etag).toBe("etag-after-land");
    });
    // A land keeps the viewer on the review.
    expect(navigate).not.toHaveBeenCalled();
    expect(fetchMock).toHaveBeenNthCalledWith(
      1,
      "/api/v1/repos/joel/gs/reviews/R5/land",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({ merge_kind: "squash", message: "R5" }),
      }),
    );
    expect(screen.queryByTestId("action-panel-error")).toBeNull();
  });
});

describe("ActionPanel — stack LGTM and withdraw from the LGTM menu", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });
  const respond = (body: unknown, etag: string) =>
    new Response(JSON.stringify(body), {
      status: 200,
      headers: { ETag: etag, "content-type": "application/json" },
    });

  it("LGTMs the stack, flips this review at once, and saves the aggregate without the result", async () => {
    const after = { ...capsReviewerCanLgtm, can_lgtm: false, can_withdraw_lgtm: true };
    let finish!: (r: Response) => void;
    const fetchMock = vi.fn(() => new Promise<Response>((r) => (finish = r)));
    vi.stubGlobal("fetch", fetchMock);
    const store = renderPanel({
      ...(capsReviewerCanLgtm as Capabilities),
      stack_lgtm_ids: ["R4", "R5"],
    });
    fireEvent.click(action("lgtm-stack")!);
    // Optimistic: this review reads as approved before the server answers.
    expect(action("lgtm")).toBeNull();
    expect(screen.getByTestId("lgtm-given")).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/repos/joel/gs/reviews/R5/lgtm_stack?view_patchset=1",
      expect.objectContaining({ method: "POST" }),
    );
    finish(
      respond(
        {
          ...aggregate,
          capabilities: { ...after, stack_lgtm_ids: [] },
          lgtm_stack: { given: ["R4", "R5"], failed: [] },
        },
        "etag-after-stack",
      ),
    );
    await waitFor(() => {
      expect(inspectStore(store).peek<AggregateReview>(reviewURL)?.etag).toBe("etag-after-stack");
    });
    expect(inspectStore(store).peek<AggregateReview>(reviewURL)?.body).not.toHaveProperty(
      "lgtm_stack",
    );
    expect(screen.queryByTestId("action-panel-error")).toBeNull();
  });

  it("names the reviews it could not LGTM", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        respond(
          {
            ...aggregate,
            capabilities: { ...capsReviewerCanLgtm, can_lgtm: false, can_withdraw_lgtm: true },
            lgtm_stack: {
              given: ["R5"],
              failed: [{ review_id: "R4", code: "not_open", message: "review is not open" }],
            },
          },
          "etag",
        ),
      ),
    );
    renderPanel({ ...(capsReviewerCanLgtm as Capabilities), stack_lgtm_ids: ["R4", "R5"] });
    fireEvent.click(action("lgtm-stack")!);
    await waitFor(() => {
      expect(screen.getByTestId("action-panel-error")).toHaveTextContent(
        "Could not LGTM R4: review is not open",
      );
    });
  });

  it("withdraws from You gave LGTM's menu", async () => {
    const fetchMock = vi.fn(async () =>
      respond({ ...aggregate, capabilities: capsReviewerCanLgtm }, "etag-after-withdraw"),
    );
    vi.stubGlobal("fetch", fetchMock);
    renderPanel(
      { ...(capsReviewerCanLgtm as Capabilities), can_lgtm: false, can_withdraw_lgtm: true },
      undefined,
      undefined,
      false,
    );
    fireEvent.click(action("lgtm-withdraw")!);
    expect(action("lgtm")).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/repos/joel/gs/lgtms/withdraw?view_patchset=1",
      expect.objectContaining({ method: "POST", body: JSON.stringify({ review_id: "R5" }) }),
    );
    await waitFor(() => expect(action("lgtm")).toBeInTheDocument());
  });
});
