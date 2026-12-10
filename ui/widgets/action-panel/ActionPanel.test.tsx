import { describe, it, expect, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";

import { createRoot } from "solid-js";
import { ActionPanel } from "./ActionPanel";
import { defaultLandMessage } from "./strategies";
import { abandonRedirectURL } from "./redirects";
import { createStore, inspectStore, type Store } from "../shared/store";
import { aggregate } from "../shared/resources";
import type { SSEBus, SSEMessage } from "../shared/sse";
import type { AggregateReview, BranchManifest, Capabilities } from "../shared/api-types";

import capsAuthorOpenNoLgtm from "../shared/fixtures/caps-author-open-no-lgtm.json";
import capsReviewerCanLgtm from "../shared/fixtures/caps-reviewer-can-lgtm.json";
import capsReviewerHasLgtm from "../shared/fixtures/caps-reviewer-has-lgtm.json";
import capsAuthorCanLand from "../shared/fixtures/caps-author-can-land.json";
import capsLanded from "../shared/fixtures/caps-landed.json";

const stubSSE: SSEBus = {
  subscribe: () => () => {},
  connectionCount: () => 0,
};

const quietStore = () =>
  createStore({ fetcher: () => Promise.reject(new Error("no fetch")), sse: stubSSE });

// mount renders the panel for a viewer: by default the author when the
// capabilities offer no LGTM (the author fixtures), else a reviewer.
function mount(
  caps: Capabilities,
  initialAggregate?: AggregateReview,
  store: Store = quietStore(),
  viewerIsAuthor = !(caps.can_lgtm || caps.can_withdraw_lgtm),
) {
  return render(() => (
    <ActionPanel
      reviewId="R5"
      repo="joel/gs"
      patchset={1}
      capabilities={caps}
      reReviewEligibleAddressees={caps.re_review_eligible_addressees}
      initialAggregate={initialAggregate}
      viewerIsAuthor={viewerIsAuthor}
      viewerUlid={viewerIsAuthor ? "U-AUTHOR" : "U-REVIEWER"}
      store={store}
      sse={stubSSE}
    />
  ));
}

// The bar renders the Land label twice (full and narrow variants, one hidden
// by a container query), so query actions by their data-action hook.
const action = (name: string) => document.querySelector<HTMLElement>(`[data-action="${name}"]`);
// Opening a confirm step awaits its lazily loaded chunk (see ActionPanel).
const settle = async () => {
  await import("./confirms");
  await new Promise((r) => setTimeout(r, 0));
};
const landMenu = () => screen.queryByTestId("land-menu");

describe("ActionPanel — capability matrix", () => {
  it("author with no lgtm: the next step is auto-merge, abandon in the Land menu", () => {
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={capsAuthorOpenNoLgtm as Capabilities}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        landStackCount={3}
        store={quietStore()}
        sse={stubSSE}
      />
    ));
    // An LGTM clears on its own, so the action arms auto-merge.
    const toggle = screen.getByTestId("automerge-toggle");
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    expect(toggle.querySelector(".bw-full")).toHaveTextContent("Auto-merge");
    expect(action("land")).toBeNull();
    expect(landMenu()).toContainElement(action("abandon"));
    expect(action("abandon")).toHaveTextContent("Abandon this review");
    expect(action("abandon")!.querySelector("svg.rv-i")).not.toBeNull();
    expect(action("lgtm")).toBeNull();
    expect(screen.queryByTestId("land-status")).toBeNull();
    expect(screen.queryByTestId("actions-menu-trigger")).toBeNull();
  });

  it("a reviewer never sees Land or auto-merge", () => {
    mount(capsAuthorOpenNoLgtm as Capabilities, undefined, quietStore(), false);
    expect(action("land")).toBeNull();
    expect(screen.queryByTestId("automerge-toggle")).toBeNull();
    expect(screen.queryByTestId("land-menu-trigger")).toBeNull();
  });

  it("reviewer who can lgtm: LGTM is the one action", () => {
    mount(capsReviewerCanLgtm as Capabilities);
    expect(action("lgtm")).toHaveTextContent("LGTM");
    expect(action("lgtm")).toHaveClass("rv-primary");
    expect(action("lgtm")!.querySelector("svg.rv-i")).not.toBeNull();
    expect(action("abandon")).toBeNull();
    expect(action("land")).toBeNull();
    expect(screen.queryByTestId("land-menu-trigger")).toBeNull();
  });

  it("reviewer with active lgtm: a You gave LGTM status, withdraw in the LGTM menu, not on a row", () => {
    const agg = {
      review_id: "R5",
      status: "open",
      comments: [],
      reviewers: [],
      re_review_requests: [],
      lgtms: [
        {
          reviewer: { ulid: "U-REVIEWER", handle: "dana", name: "", avatar_url: "" },
          status: "active",
          withdrawn: false,
          granted_at_patchset: 1,
          latest_created_at: "",
          op_id: "op",
        },
      ],
      capabilities: capsReviewerHasLgtm,
    } as unknown as AggregateReview;
    mount(capsReviewerHasLgtm as Capabilities, agg);
    expect(screen.getByTestId("lgtm-given")).toHaveTextContent("You gave LGTM");
    // The status popover's rows carry no buttons; the LGTM menu withdraws.
    expect(screen.getByTestId("status-popover").querySelector(".rv-person button")).toBeNull();
    expect(action("lgtm-withdraw")).toHaveTextContent("Withdraw LGTM");
    expect(action("lgtm")).toBeNull();
    expect(action("land")).toBeNull();
  });

  it("author who can land: Land is the action; Ask again follows an LGTM on an earlier patch", () => {
    const agg = {
      review_id: "R5",
      status: "open",
      comments: [],
      reviewers: [],
      re_review_requests: [],
      lgtms: [
        {
          reviewer: { ulid: "01H000ALICE", handle: "alice", name: "Alice", avatar_url: "" },
          status: "active",
          withdrawn: false,
          granted_at_patchset: 3,
          latest_created_at: "",
          op_id: "op",
        },
      ],
      reviewer_states: [
        {
          key: "01H000ALICE",
          kind: "person",
          person: { ulid: "01H000ALICE", handle: "alice", name: "Alice", avatar_url: "" },
          requested: false,
          state: "approved",
          lgtm_patchset: 3,
          open_threads: 0,
          source: "gitstack",
        },
      ],
      capabilities: capsAuthorCanLand,
    } as unknown as AggregateReview;
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={4}
        capabilities={capsAuthorCanLand as Capabilities}
        reReviewEligibleAddressees={capsAuthorCanLand.re_review_eligible_addressees}
        initialAggregate={agg}
        viewerIsAuthor={true}
        store={quietStore()}
        sse={stubSSE}
      />
    ));
    expect(action("land")).toBeEnabled();
    expect(action("land")).toHaveTextContent("Land");
    expect(action("land")).toHaveAttribute("title", "Lands R5");
    const row = screen.getByText("alice").closest(".rv-person")!;
    expect(row).toHaveTextContent("approved");
    expect(row).toHaveAttribute("title", "LGTM on patch 3, not requested");
    expect(row.querySelector("button")).toBeNull();
    expect(action("ask-again")).toHaveTextContent("Ask alice again");
    expect(action("ask-again")).toHaveAttribute("title", "Ask alice to review the latest patch");
    expect(screen.queryByTestId("automerge-toggle")).toBeNull();
    expect(action("lgtm")).toBeNull();
  });

  it("status popover shows a person's avatar, else their initial, and the initial when the image fails", () => {
    const lgtmBy = (ulid: string, handle: string, avatar_url: string) => ({
      reviewer: { ulid, handle, name: "", avatar_url },
      status: "active",
      withdrawn: false,
      granted_at_patchset: 1,
      latest_created_at: "",
      op_id: "op-" + handle,
    });
    const stateOf = (ulid: string, handle: string, avatar_url: string) => ({
      key: ulid,
      kind: "person",
      person: { ulid, handle, name: "", avatar_url },
      requested: false,
      state: "approved",
      lgtm_patchset: 1,
      open_threads: 0,
      source: "gitstack",
    });
    const agg = {
      review_id: "R5",
      status: "open",
      comments: [],
      reviewers: [],
      re_review_requests: [],
      lgtms: [
        lgtmBy("U-ALICE", "alice", "https://avatars.githubusercontent.com/u/1?v=4"),
        lgtmBy("U-BOB", "bob", ""),
      ],
      reviewer_states: [
        stateOf("U-ALICE", "alice", "https://avatars.githubusercontent.com/u/1?v=4"),
        stateOf("U-BOB", "bob", ""),
      ],
      capabilities: capsAuthorCanLand,
    } as unknown as AggregateReview;
    mount(capsAuthorCanLand as Capabilities, agg);
    const avatar = (handle: string) =>
      screen.getByText(handle).closest(".rv-person")!.querySelector<HTMLElement>(".avatar")!;

    const img = avatar("alice").querySelector("img")!;
    expect(img).not.toBeNull();
    expect(img).toHaveAttribute("src", "https://avatars.githubusercontent.com/u/1?v=4");
    expect(img).toHaveAttribute("alt", "");
    expect(avatar("alice")).not.toHaveTextContent("A");

    expect(avatar("bob").querySelector("img")).toBeNull();
    expect(avatar("bob")).toHaveTextContent("B");

    fireEvent.error(img);
    expect(avatar("alice").querySelector("img")).toBeNull();
    expect(avatar("alice")).toHaveTextContent("A");
  });

  it("labels stack-prefix landing with the review count", () => {
    mount({ ...capsAuthorCanLand, land_review_count: 3 } as Capabilities);
    const land = action("land")!;
    expect(land.querySelector(".bw-full")).toHaveTextContent("Land 3 reviews");
    expect(land.querySelector(".bw-short")).toHaveTextContent("Land 3");
    expect(land).toHaveAttribute("aria-label", "Lands R5 and the 2 reviews below it");
  });

  it("blockers that never clear on their own disable Land and never offer auto-merge", () => {
    for (const code of ["needs_rebase", "behind_base_branch", "checks_missing"]) {
      const { unmount } = render(() => (
        <ActionPanel
          reviewId="R5"
          repo="joel/gs"
          patchset={1}
          capabilities={
            { ...capsAuthorOpenNoLgtm, land_blocked_by: code } as unknown as Capabilities
          }
          reReviewEligibleAddressees={[]}
          initialAggregate={
            {
              review_id: "R5",
              status: "open",
              comments: [],
              approval: {
                approved: true,
                lgtms: 1,
                lgtms_needed: 1,
                waiting_on: [],
                owner_lgtm_needed: false,
                summary: "",
              },
              checks:
                code === "checks_missing"
                  ? { state: "missing", required: [{ name: "ci", state: "missing" }], optional: [] }
                  : { state: "success", required: [], optional: [] },
              capabilities: { ...capsAuthorOpenNoLgtm, land_blocked_by: code },
            } as unknown as AggregateReview
          }
          viewerIsAuthor={true}
          store={quietStore()}
          sse={stubSSE}
        />
      ));
      expect(action("land"), code).toBeDisabled();
      expect(screen.queryByTestId("automerge-toggle"), code).toBeNull();
      unmount();
    }
  });

  it("opens land controls with an explicit strategy and commit message", async () => {
    mount(
      capsAuthorCanLand as Capabilities,
      {
        review_id: "R5",
        title: "Add file list",
        branch_name: "feat/foo",
        base_branch: "main",
        default_merge_kind: "squash",
        status: "open",
        comments: [],
        capabilities: capsAuthorCanLand,
      } as unknown as AggregateReview,
    );
    fireEvent.click(action("land")!);
    await settle();
    expect(screen.getByTestId("land-confirm")).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Land" })).toBeInTheDocument();
    expect(screen.getByText("Squash and merge")).toBeInTheDocument();
    expect(screen.getByText("Rebase and merge")).toBeInTheDocument();
    expect(screen.queryByText("Merge commit")).toBeNull();
    expect(screen.getByTestId("land-message")).toHaveValue("Add file list");
  });

  it("landed review: the status says so and there is nothing to land", () => {
    mount(
      capsLanded as Capabilities,
      {
        review_id: "R5",
        status: "landed",
        base_branch: "main",
        comments: [],
        capabilities: capsLanded,
      } as unknown as AggregateReview,
    );
    expect(action("land")).toBeNull();
    expect(action("abandon")).toBeNull();
    expect(screen.queryByTestId("land-menu-trigger")).toBeNull();
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Landed in main");
  });

  it("opens an abandon confirmation panel, and Escape cancels it", async () => {
    mount(capsAuthorOpenNoLgtm as Capabilities);
    fireEvent.click(action("abandon")!);
    await settle();
    expect(screen.getByTestId("abandon-confirm")).toBeInTheDocument();
    expect(action("abandon-confirm")).toHaveTextContent("Abandon review");
    fireEvent.click(screen.getByText("Cancel"));
    expect(screen.queryByTestId("abandon-confirm")).toBeNull();

    fireEvent.click(action("abandon")!);
    await settle();
    fireEvent.keyDown(screen.getByTestId("abandon-reason"), { key: "Escape" });
    expect(screen.queryByTestId("abandon-confirm")).toBeNull();
  });

  it("says what abandoning this review does to its commits", async () => {
    const withStack = (id: string) =>
      ({
        review_id: id,
        status: "open",
        comments: [],
        manifest: {
          branch: "feat",
          branch_tip: "c",
          reviews: [
            { review_id: "R4", tip_sha: "a" },
            { review_id: "R5", tip_sha: "b" },
            { review_id: "R6", tip_sha: "c" },
          ],
        },
        stack_approved: { R4: false, R5: false, R6: false },
        capabilities: capsAuthorOpenNoLgtm,
      }) as unknown as AggregateReview;
    for (const [id, line] of [
      ["R5", "Its changes move into R6, and R6's LGTMs reset."],
      ["R6", "Its commits are dropped from the branch."],
    ]) {
      const { unmount } = render(() => (
        <ActionPanel
          reviewId={id}
          repo="joel/gs"
          patchset={1}
          capabilities={capsAuthorOpenNoLgtm as Capabilities}
          reReviewEligibleAddressees={[]}
          initialAggregate={withStack(id)}
          viewerIsAuthor={true}
          store={quietStore()}
          sse={stubSSE}
        />
      ));
      fireEvent.click(action("abandon")!);
      await settle();
      expect(screen.getByTestId("abandon-confirm-scope")).toHaveTextContent(`Abandons ${id}.`);
      expect(screen.getByTestId("abandon-consequence")).toHaveTextContent(line);
      unmount();
    }
  });

  it("abandons the whole stack from the Land menu", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          review_id: "R5",
          status: "abandoned",
          comments: [],
          capabilities: capsLanded,
        }),
        { status: 200, headers: { "content-type": "application/json", ETag: '"v9"' } },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    mount(
      { ...capsAuthorOpenNoLgtm, can_abandon_stack: true } as Capabilities,
      {
        review_id: "R5",
        status: "open",
        comments: [],
        manifest: {
          branch: "feat",
          branch_tip: "c",
          reviews: [
            { review_id: "R4", tip_sha: "b" },
            { review_id: "R5", tip_sha: "c" },
          ],
        },
        stack_approved: { R4: true, R5: false },
        capabilities: { ...capsAuthorOpenNoLgtm, can_abandon_stack: true },
      } as unknown as AggregateReview,
    );
    expect(action("abandon-stack")).toHaveTextContent("Abandon stack · 2 reviews");
    fireEvent.click(action("abandon-stack")!);
    await settle();
    expect(action("abandon-confirm")).toHaveTextContent("Abandon 2 reviews");
    fireEvent.click(action("abandon-confirm")!);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(fetchMock.mock.calls[0][0]).toBe(
      "/api/v1/repos/joel/gs/reviews/R5/abandon_stack?view_patchset=1",
    );
    await waitFor(() =>
      expect(screen.getByTestId("status-headline")).toHaveTextContent("Abandoned"),
    );
  });

  it("moves focus into the confirm panel when it opens", async () => {
    mount(capsAuthorOpenNoLgtm as Capabilities);
    fireEvent.click(action("abandon")!);
    await settle();
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId("abandon-reason")));
  });

  it("seeds the shared store from SSR props", () => {
    const store = quietStore();
    const agg = {
      review_id: "R5",
      comments: [],
      capabilities: capsLanded,
    } as unknown as AggregateReview;
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={capsLanded as Capabilities}
        reReviewEligibleAddressees={[]}
        initialAggregate={agg}
        initialAggregateEtag={'"etag-1"'}
        store={store}
        sse={stubSSE}
      />
    ));
    const entry = inspectStore(store).peek<AggregateReview>(
      "/api/v1/repos/joel/gs/reviews/R5?view_patchset=1",
    );
    expect(entry?.body).toEqual(agg);
    expect(entry?.etag).toBe('"etag-1"');
  });
});

describe("ActionPanel — automerge", () => {
  const ok = (enabled: boolean) =>
    new Response(JSON.stringify({ enabled, branch: "feat/foo" }), {
      status: 200,
      headers: { "content-type": "application/json" },
    });

  const mountAutomerge = (caps: Capabilities, viewerIsAuthor: boolean, on: boolean) =>
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={caps}
        reReviewEligibleAddressees={[]}
        automergeEnabled={on}
        viewerIsAuthor={viewerIsAuthor}
        store={quietStore()}
        sse={stubSSE}
      />
    ));

  it("arms from the author's action and shows it pressed", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(ok(true));
    vi.stubGlobal("fetch", fetchMock);
    mountAutomerge(capsAuthorOpenNoLgtm as Capabilities, true, false);
    const toggle = screen.getByTestId("automerge-toggle");
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    fireEvent.click(toggle);
    await waitFor(() =>
      expect(screen.getByTestId("automerge-toggle")).toHaveAttribute("aria-pressed", "true"),
    );
    expect(screen.getByTestId("automerge-toggle").querySelector(".bw-full")).toHaveTextContent(
      "Auto-merge on",
    );
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/repos/joel/gs/reviews/R5/automerge",
      expect.objectContaining({ method: "POST" }),
    );
    const body = JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string);
    expect(body).toEqual({ enabled: true });
  });

  it("replaces the author's Land with the armed toggle, and turning it off brings Land back", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(ok(false));
    vi.stubGlobal("fetch", fetchMock);
    mountAutomerge(capsAuthorCanLand as Capabilities, true, true);
    expect(action("land")).toBeNull();
    const toggle = screen.getByTestId("automerge-toggle");
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    // The Land menu stays on the caret.
    expect(screen.getByTestId("land-menu-trigger")).toBeInTheDocument();
    fireEvent.click(toggle);
    await waitFor(() => expect(action("land")).not.toBeNull());
    const body = JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string);
    expect(body).toEqual({ enabled: false });
  });

  it("shows a reviewer a quiet note, not a control", () => {
    mountAutomerge(capsReviewerCanLgtm as Capabilities, false, true);
    const note = screen.getByTestId("automerge-note");
    expect(note.tagName).toBe("SPAN");
    expect(note).toHaveTextContent("Auto-merge on");
    expect(screen.queryByTestId("automerge-toggle")).toBeNull();
    expect(action("lgtm")).not.toBeNull();
  });

  it("offers no toggle without can_set_automerge", () => {
    mountAutomerge(
      { ...capsAuthorOpenNoLgtm, can_set_automerge: false } as Capabilities,
      true,
      false,
    );
    expect(screen.queryByTestId("automerge-toggle")).toBeNull();
    expect(action("land")).toBeDisabled();
  });
});

describe("ActionPanel — PR merge/close", () => {
  const prCaps = {
    ...(capsLanded as Capabilities),
    is_pr_synced: true,
    can_merge_pr: true,
    can_close_pr: true,
  } as Capabilities;

  const prAgg = {
    review_id: "R5",
    title: "Add file list",
    branch_name: "feat/foo",
    base_branch: "main",
    status: "open",
    comments: [],
    capabilities: prCaps,
  } as unknown as AggregateReview;

  function mountPR(methods: string[], store: Store = quietStore()) {
    return render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={prCaps}
        reReviewEligibleAddressees={[]}
        initialAggregate={prAgg}
        mergeMethods={methods}
        store={store}
        sse={stubSSE}
      />
    ));
  }

  it("shows Merge PR as primary and Close PR on its caret for a PR-synced review (no Land)", () => {
    mountPR(["squash", "rebase"]);
    expect(action("merge-pr")).toHaveClass("rv-primary");
    expect(screen.getByTestId("pr-menu")).toContainElement(action("close-pr"));
    expect(action("close-pr")).toHaveTextContent("Close PR");
    expect(action("land")).toBeNull();
    expect(screen.queryByText("No actions available.")).toBeNull();
  });

  it("opens merge controls with method options and a prefilled message", async () => {
    mountPR(["squash", "rebase"]);
    fireEvent.click(action("merge-pr")!);
    await settle();
    expect(screen.getByTestId("merge-pr-confirm")).toBeInTheDocument();
    expect(screen.getByTestId("merge-pr-message")).toHaveValue("Add file list");
  });

  it("hides the commit message box for a rebase merge", async () => {
    mountPR(["rebase", "squash"]);
    fireEvent.click(action("merge-pr")!);
    await settle();
    expect(screen.queryByTestId("merge-pr-message")).toBeNull();
  });

  it("posts the merge with method + message and shows the merged notice", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ sha: "abc" }), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    mountPR(["squash", "rebase"]);
    fireEvent.click(action("merge-pr")!);
    await settle();
    fireEvent.click(action("merge-pr-confirm")!);
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        "/api/v1/repos/joel/gs/reviews/R5/pr/merge",
        expect.objectContaining({ method: "POST" }),
      );
    });
    const body = JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string);
    expect(body).toEqual({ merge_method: "squash", message: "Add file list" });
    await waitFor(() => expect(screen.getByText("PR merged")).toBeInTheDocument());
  });

  it("confirms then closes the PR via the close endpoint", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    mountPR(["squash"]);
    fireEvent.click(action("close-pr")!);
    await settle();
    expect(screen.getByTestId("close-pr-confirm")).toBeInTheDocument();
    fireEvent.click(action("close-pr-confirm")!);
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        "/api/v1/repos/joel/gs/reviews/R5/pr/close",
        expect.objectContaining({ method: "POST" }),
      );
    });
    await waitFor(() => expect(screen.getByText("PR closed")).toBeInTheDocument());
  });
});

describe("ActionPanel — PR review on GitHub", () => {
  const reviewCaps = {
    ...(capsLanded as Capabilities),
    is_pr_synced: true,
    can_merge_pr: true,
    can_close_pr: true,
    can_review_pr: true,
  } as Capabilities;

  const reviewAgg = {
    review_id: "R5",
    title: "Add file list",
    branch_name: "gh-pr/12",
    base_branch: "main",
    status: "open",
    comments: [],
    patchsets: [{ num: 1, tip_sha: "head111" }],
    capabilities: reviewCaps,
  } as unknown as AggregateReview;

  function mountReview(opts: { viewerPrReview?: string; navigate?: (url: string) => void } = {}) {
    return render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={reviewCaps}
        reReviewEligibleAddressees={[]}
        initialAggregate={reviewAgg}
        mergeMethods={["squash"]}
        viewerPrReview={opts.viewerPrReview}
        navigate={opts.navigate}
        store={quietStore()}
        sse={stubSSE}
      />
    ));
  }

  const jsonResponse = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });
  const postedReview = (fetchMock: ReturnType<typeof vi.fn>) => {
    const call = fetchMock.mock.calls.find((c) => String(c[0]).endsWith("/pr/review"));
    return call ? JSON.parse((call[1] as RequestInit).body as string) : undefined;
  };

  it("a reviewer who has not approved: Approve leads, the caret holds the rest", () => {
    mountReview();
    expect(action("pr-approve")).toHaveClass("rv-primary");
    expect(action("pr-approve")).toHaveTextContent("Approve");
    expect(action("pr-approve")!.querySelector("svg.rv-i")).not.toBeNull();
    const menu = screen.getByTestId("pr-menu");
    expect(menu).toContainElement(action("pr-request-changes"));
    expect(menu).toContainElement(action("merge-pr"));
    expect(menu).toContainElement(action("close-pr"));
    expect(action("merge-pr")).not.toHaveClass("rv-primary");
    expect(action("lgtm")).toBeNull();
    expect(screen.queryByTestId("pr-review-given")).toBeNull();
  });

  it("Approve posts the viewed head, then reads You approved and Merge PR leads", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValue(jsonResponse({ state: "approved", github_id: 7001 }));
    vi.stubGlobal("fetch", fetchMock);
    mountReview();
    fireEvent.click(action("pr-approve")!);
    await waitFor(() => expect(screen.getByTestId("pr-review-given")).toBeInTheDocument());
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/repos/joel/gs/reviews/R5/pr/review",
      expect.objectContaining({ method: "POST" }),
    );
    expect(postedReview(fetchMock)).toEqual({ event: "APPROVE", commit_id: "head111" });
    expect(screen.getByTestId("pr-review-given")).toHaveTextContent("You approved");
    expect(action("pr-approve")).toBeNull();
    expect(action("merge-pr")).toHaveClass("rv-primary");
    // Changes can still be requested after approving.
    expect(screen.getByTestId("pr-menu")).toContainElement(action("pr-request-changes"));
  });

  it("Request changes needs a comment, then posts it", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValue(jsonResponse({ state: "changes_requested", github_id: 7002 }));
    vi.stubGlobal("fetch", fetchMock);
    mountReview();
    fireEvent.click(action("pr-request-changes")!);
    await settle();
    expect(screen.getByTestId("request-changes-confirm")).toBeInTheDocument();
    expect(action("request-changes-confirm")).toBeDisabled();
    const box = screen.getByTestId("request-changes-body") as HTMLTextAreaElement;
    box.value = "  Rename the helper  ";
    fireEvent.input(box);
    expect(action("request-changes-confirm")).not.toBeDisabled();
    fireEvent.click(action("request-changes-confirm")!);
    await waitFor(() => expect(screen.queryByTestId("request-changes-confirm")).toBeNull());
    expect(postedReview(fetchMock)).toEqual({
      event: "REQUEST_CHANGES",
      body: "Rename the helper",
      commit_id: "head111",
    });
    expect(screen.getByTestId("pr-review-given")).toHaveTextContent("You requested changes");
    expect(screen.getByTestId("pr-review-given")).toHaveClass("is-changes");
    // Approve stays the next step.
    expect(action("pr-approve")).toHaveClass("rv-primary");
  });

  it("a viewer whose GitHub sign-in is unusable is sent to reconnect", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      jsonResponse(
        {
          error: {
            code: "github_user_auth_required",
            message: "Reconnect your GitHub account to review pull requests as yourself.",
            details: { auth_url: "/github/app/user/start?next=%2Fjoel%2Fgs%2Freviews%2FR5" },
          },
        },
        403,
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    const navigate = vi.fn();
    mountReview({ navigate });
    fireEvent.click(action("pr-approve")!);
    await waitFor(() =>
      expect(navigate).toHaveBeenCalledWith(
        "/github/app/user/start?next=%2Fjoel%2Fgs%2Freviews%2FR5",
      ),
    );
    expect(screen.queryByTestId("action-panel-error")).toBeNull();
  });

  it("a refusal shows in the bar's error banner", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        jsonResponse(
          {
            error: {
              code: "pr_head_moved",
              message: "The pull request has new commits. Review its latest patchset.",
            },
          },
          409,
        ),
      ),
    );
    mountReview();
    fireEvent.click(action("pr-approve")!);
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-error")).toHaveTextContent(
        "The pull request has new commits",
      ),
    );
    expect(action("pr-approve")).toHaveClass("rv-primary");
  });

  it("an approval from the page: You approved, Merge PR leads", () => {
    mountReview({ viewerPrReview: "approved" });
    expect(screen.getByTestId("pr-review-given")).toHaveTextContent("You approved");
    expect(action("pr-approve")).toBeNull();
    expect(action("merge-pr")).toHaveClass("rv-primary");
    const menu = screen.getByTestId("pr-menu");
    expect(menu).toContainElement(action("pr-request-changes"));
    expect(menu).toContainElement(action("close-pr"));
  });

  it("the PR's author, who cannot review it, gets Merge PR and no review controls", () => {
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={{ ...reviewCaps, can_review_pr: false }}
        reReviewEligibleAddressees={[]}
        initialAggregate={{
          ...reviewAgg,
          capabilities: { ...reviewCaps, can_review_pr: false },
        }}
        mergeMethods={["squash"]}
        store={quietStore()}
        sse={stubSSE}
      />
    ));
    expect(action("merge-pr")).toHaveClass("rv-primary");
    expect(action("pr-approve")).toBeNull();
    expect(action("pr-request-changes")).toBeNull();
    expect(screen.getByTestId("pr-menu")).toContainElement(action("close-pr"));
  });

  // A review whose landing policy still wants an LGTM this viewer can give.
  function mountShortOfLGTM(viewerPrReview?: string, store: Store = quietStore()) {
    const caps = { ...reviewCaps, can_merge_pr: false, can_lgtm: true } as Capabilities;
    const agg = {
      ...reviewAgg,
      capabilities: caps,
      approval: {
        approved: false,
        lgtms: 0,
        lgtms_needed: 1,
        waiting_on: [],
        owner_lgtm_needed: false,
        summary: "needs 1 more LGTM (0 of 1)",
      },
    } as unknown as AggregateReview;
    return render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={caps}
        reReviewEligibleAddressees={[]}
        initialAggregate={agg}
        mergeMethods={["squash"]}
        viewerPrReview={viewerPrReview}
        store={store}
        sse={stubSSE}
      />
    ));
  }

  it("a pull request short of LGTMs says how many more it needs", () => {
    mountShortOfLGTM();
    expect(screen.getByTestId("status-headline")).toHaveTextContent("1 more LGTM");
    expect(action("merge-pr")).toBeNull();
  });

  it("a GitHub approval that is not yet an LGTM leaves Approve offered", () => {
    mountShortOfLGTM("approved");
    expect(action("pr-approve")).toHaveClass("rv-primary");
    expect(screen.queryByTestId("pr-review-given")).toBeNull();
  });

  it("an approval GitHub took but whose LGTM failed shows why", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        jsonResponse({
          state: "approved",
          github_id: 7003,
          lgtm_error: "the review has a newer patchset than the one approved",
        }),
      ),
    );
    mountShortOfLGTM();
    fireEvent.click(action("pr-approve")!);
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-error")).toHaveTextContent(
        "the review has a newer patchset than the one approved",
      ),
    );
  });

  it("Approve stays busy until the review refetch answers", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(jsonResponse({ state: "approved", github_id: 7003 })),
    );
    mountShortOfLGTM(
      undefined,
      createStore({ fetcher: () => new Promise(() => {}), sse: stubSSE }),
    );
    fireEvent.click(action("pr-approve")!);
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    await new Promise((r) => setTimeout(r, 0));
    expect(action("pr-approve")).toBeDisabled();
  });

  it("Merge PR also sends a viewer who must reconnect to GitHub", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        jsonResponse(
          {
            error: {
              code: "github_user_auth_required",
              message: "Reconnect your GitHub account to post to GitHub as yourself.",
              details: { auth_url: "/github/app/user/start?next=%2Fjoel" },
            },
          },
          403,
        ),
      ),
    );
    const navigate = vi.fn();
    mountReview({ viewerPrReview: "approved", navigate });
    fireEvent.click(action("merge-pr")!);
    await settle();
    fireEvent.click(action("merge-pr-confirm")!);
    await waitFor(() =>
      expect(navigate).toHaveBeenCalledWith("/github/app/user/start?next=%2Fjoel"),
    );
  });
});

describe("ActionPanel — merge strategy selector", () => {
  const landAgg = {
    review_id: "R5",
    title: "Add file list",
    branch_name: "feat/foo",
    base_branch: "main",
    default_merge_kind: "squash",
    status: "open",
    comments: [],
    capabilities: capsAuthorCanLand,
  } as unknown as AggregateReview;

  const prCaps = {
    ...(capsLanded as Capabilities),
    is_pr_synced: true,
    can_merge_pr: true,
    can_close_pr: true,
  } as Capabilities;

  const prAgg = {
    ...landAgg,
    capabilities: prCaps,
  } as unknown as AggregateReview;

  function mountPR(methods: string[]) {
    return render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={prCaps}
        reReviewEligibleAddressees={[]}
        initialAggregate={prAgg}
        mergeMethods={methods}
        store={quietStore()}
        sse={stubSSE}
      />
    ));
  }

  it("renders land strategies as radio options with descriptions and field labels", async () => {
    mount(capsAuthorCanLand as Capabilities, landAgg);
    fireEvent.click(action("land")!);
    await settle();
    const squash = screen.getByRole("radio", { name: /Squash and merge/ }) as HTMLInputElement;
    const rebase = screen.getByRole("radio", { name: /Rebase and merge/ }) as HTMLInputElement;
    expect(squash.checked).toBe(true);
    expect(rebase.checked).toBe(false);
    expect(screen.getAllByRole("radio")).toHaveLength(2);
    expect(screen.getByText("Each review lands as one commit on main")).toBeInTheDocument();
    expect(screen.getByText("Each commit lands on main as it is")).toBeInTheDocument();
    expect(screen.getByText("Merge strategy")).toBeInTheDocument();
    expect(screen.getByText("Commit message")).toBeInTheDocument();
  });

  it("hides the commit message for a rebase land and lands without one", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ base_branch: "main" }), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    mount(capsAuthorCanLand as Capabilities, landAgg);
    fireEvent.click(action("land")!);
    await settle();
    fireEvent.click(screen.getByRole("radio", { name: /Rebase and merge/ }));
    expect(screen.queryByTestId("land-message")).toBeNull();
    fireEvent.click(screen.getByRole("radio", { name: /Squash and merge/ }));
    expect(screen.getByTestId("land-message")).toHaveValue("Add file list");
    fireEvent.click(screen.getByRole("radio", { name: /Rebase and merge/ }));
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string)).toEqual({
      merge_kind: "rebase",
    });
  });

  it("starts on rebase for a rebase review and on squash for a stored merge one", async () => {
    mount(
      capsAuthorCanLand as Capabilities,
      {
        ...landAgg,
        default_merge_kind: "rebase",
      } as AggregateReview,
    );
    fireEvent.click(action("land")!);
    await settle();
    expect(
      (screen.getByRole("radio", { name: /Rebase and merge/ }) as HTMLInputElement).checked,
    ).toBe(true);
    cleanup();
    mount(
      capsAuthorCanLand as Capabilities,
      {
        ...landAgg,
        default_merge_kind: "merge",
      } as AggregateReview,
    );
    fireEvent.click(action("land")!);
    await settle();
    expect(
      (screen.getByRole("radio", { name: /Squash and merge/ }) as HTMLInputElement).checked,
    ).toBe(true);
  });

  it("renders PR merge methods with friendly labels and descriptions", async () => {
    mountPR(["squash", "rebase"]);
    fireEvent.click(action("merge-pr")!);
    await settle();
    expect(screen.getByRole("radio", { name: /Squash and merge/ })).toBeInTheDocument();
    expect(screen.getByRole("radio", { name: /Rebase and merge/ })).toBeInTheDocument();
    expect(screen.getAllByRole("radio")).toHaveLength(2);
    expect(screen.getByText("Combine all commits into one commit on main")).toBeInTheDocument();
  });

  it("hides then restores the PR message when toggling rebase and squash", async () => {
    mountPR(["squash", "rebase"]);
    fireEvent.click(action("merge-pr")!);
    await settle();
    expect(screen.getByTestId("merge-pr-message")).toHaveValue("Add file list");
    fireEvent.click(screen.getByRole("radio", { name: /Rebase and merge/ }));
    expect(screen.queryByTestId("merge-pr-message")).toBeNull();
    fireEvent.click(screen.getByRole("radio", { name: /Squash and merge/ }));
    expect(screen.getByTestId("merge-pr-message")).toHaveValue("Add file list");
  });

  it("shows a single repo-allowed method as a note instead of a picker", async () => {
    mountPR(["squash"]);
    fireEvent.click(action("merge-pr")!);
    await settle();
    expect(screen.queryByRole("radio")).toBeNull();
    expect(screen.getByText("Squash and merge")).toBeInTheDocument();
    expect(screen.getByText("Merge strategy")).toBeInTheDocument();
  });
});

describe("ActionPanel — owner bypass", () => {
  const unapproved = (over: Partial<AggregateReview> = {}) =>
    ({
      review_id: "R5",
      status: "open",
      title: "top",
      base_branch: "main",
      default_merge_kind: "squash",
      comments: [],
      approval: {
        approved: false,
        lgtms: 0,
        lgtms_needed: 1,
        waiting_on: [],
        owner_lgtm_needed: false,
        summary: "needs an LGTM",
      },
      checks: { state: "success", required: [{ name: "build", state: "passing" }], optional: [] },
      ...over,
    }) as unknown as AggregateReview;
  // An owner the policy lets land without its LGTM: the server says can_land.
  const ownerCaps = {
    ...(capsAuthorCanLand as Capabilities),
    can_bypass_approvals: true,
    can_skip_checks: true,
  } as Capabilities;

  function mountAs(caps: Capabilities, agg: AggregateReview, author = true) {
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={caps}
        reReviewEligibleAddressees={[]}
        initialAggregate={{ ...agg, capabilities: caps } as AggregateReview}
        viewerIsAuthor={author}
        store={quietStore()}
        sse={stubSSE}
      />
    ));
  }

  it("never lands through the bypass from the action; the Land menu offers it apart", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ base_branch: "main" }), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    mountAs(ownerCaps, unapproved());
    // The action is the normal next step for a missing LGTM.
    expect(action("land")).toBeNull();
    expect(screen.getByTestId("automerge-toggle")).toBeInTheDocument();
    const section = screen.getByTestId("owner-bypass");
    // It lives on the action's caret, above Abandon, and nowhere else.
    expect(screen.getByTestId("land-menu")).toContainElement(section);
    expect(screen.getByTestId("status-popover")).not.toContainElement(section);
    const order = [...screen.getByTestId("land-menu").querySelectorAll("[data-action]")].map((el) =>
      el.getAttribute("data-action"),
    );
    expect(order.indexOf("land-bypass")).toBeLessThan(order.indexOf("abandon"));
    expect(section).toHaveTextContent("Owner bypass");
    expect(section).toHaveTextContent("Skips 1 LGTM");
    expect(action("land-bypass")).toHaveTextContent("Land anyway");
    fireEvent.click(action("land-bypass")!);
    await settle();
    await waitFor(() => expect(action("land-confirm")).toHaveTextContent("Land anyway"));
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    // LGTMs are skipped by the policy's owners_bypass: no skip_checks.
    expect(JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string)).toEqual({
      merge_kind: "squash",
      message: "top",
    });
  });

  it("lands a review policy.star blocks only through the bypass, which names the block", () => {
    mountAs(
      ownerCaps,
      unapproved({
        approval: {
          approved: false,
          lgtms: 1,
          lgtms_needed: 1,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "Schema queries changed without a migration",
          policy_blocked: true,
        },
      }),
    );
    expect(action("land")).toBeNull();
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Blocked by policy");
    expect(screen.getByTestId("owner-bypass")).toHaveTextContent("Skips the policy block");
  });

  // The owner's own policy change in a repo with no other owner: only an
  // owner's LGTM approves it, and no one can give one.
  const needsOwner = {
    approved: false,
    lgtms: 0,
    lgtms_needed: 0,
    waiting_on: [],
    owner_lgtm_needed: true,
    summary: "needs an owner's LGTM",
    unmeetable: true,
  };

  it("lands a review no one else can approve as owner, never by auto-merge", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ base_branch: "main" }), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    mountAs(ownerCaps, unapproved({ approval: needsOwner }));
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Owner approval required");
    expect(screen.queryByTestId("automerge-toggle")).toBeNull();
    expect(action("land")).toBeNull();
    // The action already lands it past its approvals, so the menu has no
    // bypass for them.
    expect(screen.queryByTestId("owner-bypass")).toBeNull();
    const btn = action("land-owner")!;
    expect(btn).toBeEnabled();
    expect(btn).toHaveClass("rv-primary");
    expect(btn.querySelector(".bw-full")).toHaveTextContent("Land as owner");
    fireEvent.click(btn);
    await settle();
    await waitFor(() => expect(action("land-confirm")).toHaveTextContent("Land as owner"));
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    // Past the approvals only: the required checks still apply.
    expect(JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string)).toEqual({
      merge_kind: "squash",
      message: "top",
    });
  });

  it("holds Land as owner while checks run, with the bypass apart", () => {
    mountAs(
      {
        ...ownerCaps,
        can_land: false,
        land_blocked_by: "checks_pending",
      } as unknown as Capabilities,
      unapproved({
        approval: needsOwner,
        checks: { state: "pending", required: [{ name: "build", state: "running" }], optional: [] },
      }),
    );
    expect(action("land-owner")).toBeDisabled();
    expect(screen.queryByTestId("automerge-toggle")).toBeNull();
    expect(screen.getByTestId("owner-bypass")).toHaveTextContent("Skips 1 running check");
  });

  it("starts the checks from Land as owner when none ran on the tip", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: {
              code: "checks_started",
              message: "required checks had not run on this commit; started them",
            },
          }),
          { status: 409, headers: { "content-type": "application/json" } },
        ),
      )
      .mockRejectedValue(new Error("no refetch in this test"));
    vi.stubGlobal("fetch", fetchMock);
    const notRun = {
      ...ownerCaps,
      can_land: false,
      land_blocked_by: "checks_missing",
      can_run_checks: true,
    } as unknown as Capabilities;
    mountAs(
      notRun,
      unapproved({
        approval: needsOwner,
        checks: { state: "missing", required: [{ name: "build", state: "missing" }], optional: [] },
      }),
    );
    // Not auto-merge, and not a Run CI detour: the land starts the checks.
    expect(screen.queryByTestId("automerge-toggle")).toBeNull();
    expect(action("bar-run-ci")).toBeNull();
    expect(action("land-owner")).toBeEnabled();
    fireEvent.click(action("land-owner")!);
    await settle();
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    // checks_started is not a failure: the step closes with no error.
    await waitFor(() => expect(action("land-confirm")).toBeNull());
    expect(screen.queryByRole("alert")).toBeNull();
    expect(document.body).not.toHaveTextContent("checks_started");
    cleanup();
    // Once started, the owner waits for them like any running checks.
    mountAs(
      { ...notRun, checks_started: true } as unknown as Capabilities,
      unapproved({
        approval: needsOwner,
        checks: { state: "missing", required: [{ name: "build", state: "missing" }], optional: [] },
      }),
    );
    expect(action("land-owner")).toBeDisabled();
    expect(screen.getByTestId("gate-checks")).toHaveTextContent("Checks started");
    expect(screen.queryByTestId("automerge-toggle")).toBeNull();
  });

  it("keeps auto-merge when someone else can still approve, and for a writer", () => {
    mountAs(ownerCaps, unapproved({ approval: { ...needsOwner, unmeetable: false } }));
    expect(action("land-owner")).toBeNull();
    expect(screen.getByTestId("automerge-toggle")).toBeInTheDocument();
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Owner approval required");
    cleanup();
    mountAs(
      {
        ...(capsAuthorOpenNoLgtm as Capabilities),
        land_blocked_by: "owners_approval_required",
      } as unknown as Capabilities,
      unapproved({ approval: needsOwner }),
    );
    expect(action("land-owner")).toBeNull();
    expect(screen.getByTestId("automerge-toggle")).toBeInTheDocument();
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Owner approval required");
  });

  it("skips failing checks with skip_checks, and names them", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({}), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const caps = {
      ...ownerCaps,
      can_land: false,
      land_blocked_by: "checks_failed",
    } as unknown as Capabilities;
    mountAs(
      caps,
      unapproved({
        checks: { state: "failure", required: [{ name: "build", state: "failing" }], optional: [] },
      }),
    );
    const section = screen.getByTestId("owner-bypass");
    expect(section).toHaveTextContent("Skips 1 LGTM");
    expect(section).toHaveTextContent("Skips 1 failing check");
    fireEvent.click(action("land-bypass")!);
    await settle();
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string).skip_checks).toBe(
      true,
    );
  });

  it("names every review of the land still waiting on LGTMs", () => {
    mountAs(
      ownerCaps,
      unapproved({
        manifest: {
          branch: "feat",
          branch_tip: "b",
          reviews: [
            { review_id: "R4", tip_sha: "a" },
            { review_id: "R5", tip_sha: "b" },
          ],
        },
        stack_approved: { R4: false, R5: false },
      } as unknown as Partial<AggregateReview>),
    );
    expect(screen.getByTestId("owner-bypass")).toHaveTextContent("Skips the LGTMs on R4 and R5");
  });

  it("lands a stack that names no issue only through the bypass, which names the issue", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ base_branch: "main" }), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const approved = {
      approved: true,
      lgtms: 1,
      lgtms_needed: 1,
      waiting_on: [],
      owner_lgtm_needed: false,
      summary: "",
    };
    mountAs(ownerCaps, unapproved({ approval: approved, issue_required: true }));
    // Every other gate is met, yet the plain Land is not offered.
    expect(action("land")).toBeNull();
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Needs a linked issue");
    const section = screen.getByTestId("owner-bypass");
    expect(section).toHaveTextContent("Skips the linked issue");
    expect(section).not.toHaveTextContent("LGTM");
    fireEvent.click(action("land-bypass")!);
    await settle();
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    // The owner bypass covers it on the server: no skip_checks.
    expect(JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string)).toEqual({
      merge_kind: "squash",
      message: "top",
    });
    cleanup();
    // Without the bypass the server blocks it and the bar offers nothing.
    mountAs(
      {
        ...ownerCaps,
        can_land: false,
        can_bypass_approvals: false,
        land_blocked_by: "issue_required",
      } as unknown as Capabilities,
      unapproved({ approval: approved, issue_required: true }),
    );
    expect(screen.queryByTestId("owner-bypass")).toBeNull();
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Needs a linked issue");
  });

  it("is not offered past a rebase, without the bypass, or once every gate is met", () => {
    mountAs(
      { ...ownerCaps, can_land: false, land_blocked_by: "needs_rebase" } as unknown as Capabilities,
      unapproved(),
    );
    expect(screen.queryByTestId("owner-bypass")).toBeNull();
    cleanup();
    mountAs(
      {
        ...ownerCaps,
        can_land: false,
        can_bypass_approvals: false,
        land_blocked_by: "no_lgtm",
      } as unknown as Capabilities,
      unapproved(),
    );
    expect(screen.queryByTestId("owner-bypass")).toBeNull();
    cleanup();
    mountAs(
      ownerCaps,
      unapproved({
        approval: {
          approved: true,
          lgtms: 1,
          lgtms_needed: 1,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "",
        },
      }),
    );
    expect(screen.queryByTestId("owner-bypass")).toBeNull();
    expect(action("land")).toBeEnabled();
  });

  it("gives a non-author who can land a review with every gate met the Land action", () => {
    mountAs(
      ownerCaps,
      unapproved({
        approval: {
          approved: true,
          lgtms: 1,
          lgtms_needed: 1,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "",
        },
      }),
      false,
    );
    expect(action("land")).toBeEnabled();
    expect(action("lgtm")).toBeNull();
  });
});

describe("defaultLandMessage", () => {
  it("uses the review title", () => {
    const aggregate = {
      review_id: "R5",
      title: "Review title",
      branch_name: "feat/foo",
      base_branch: "main",
    } as AggregateReview;

    expect(defaultLandMessage(aggregate, "R5")).toBe("Review title");
    expect(defaultLandMessage({ ...aggregate, title: "" }, "R5")).toBe("R5");
  });
});

describe("abandonRedirectURL", () => {
  it("moves to the review that absorbs an abandoned lower slice", () => {
    const aggregate = {
      status: "abandoned",
      position_in_stack: 1,
      manifest: { reviews: [{ review_id: "R2", tip_sha: "b" }] },
    } as AggregateReview;

    expect(abandonRedirectURL("joel/gs", "R1", aggregate)).toBe("/joel/gs/reviews/R2");
  });

  it("moves a mid-stack abandon to the review above it", () => {
    const aggregate = {
      status: "abandoned",
      branch_name: "feature/sandbox",
      position_in_stack: 2,
      manifest: {
        reviews: [
          { review_id: "R1", tip_sha: "a" },
          { review_id: "R3", tip_sha: "c" },
        ],
      },
    } as AggregateReview;

    expect(abandonRedirectURL("joel/gs", "R2", aggregate)).toBe("/joel/gs/reviews/R3");
  });

  it("moves a top-of-stack abandon to the repo home", () => {
    // The server moved the branch ref down to R1, so the branch has no
    // uncovered commits and its uncovered page would 404.
    const aggregate = {
      status: "abandoned",
      branch_name: "feature/sandbox",
      position_in_stack: 2,
      manifest: { reviews: [{ review_id: "R1", tip_sha: "a" }] },
    } as AggregateReview;

    expect(abandonRedirectURL("joel/gs", "R2", aggregate)).toBe("/joel/gs");
  });

  it("moves an abandon of the only review to the repo home", () => {
    const aggregate = {
      status: "abandoned",
      branch_name: "feature/sandbox",
      position_in_stack: 1,
      manifest: { reviews: [] },
    } as unknown as AggregateReview;

    expect(abandonRedirectURL("joel/gs", "R1", aggregate)).toBe("/joel/gs");
  });

  it("moves to the repo home when the branch has no manifest", () => {
    const aggregate = {
      status: "abandoned",
      branch_name: "feature/sandbox",
      position_in_stack: 1,
      manifest: null,
    } as AggregateReview;

    expect(abandonRedirectURL("joel/gs", "R1", aggregate)).toBe("/joel/gs");
  });

  it("does not redirect before the review is abandoned", () => {
    const aggregate = {
      status: "open",
      branch_name: "feature/sandbox",
      position_in_stack: 1,
      manifest: { reviews: [{ review_id: "R1", tip_sha: "a" }] },
    } as AggregateReview;

    expect(abandonRedirectURL("joel/gs", "R1", aggregate)).toBeNull();
  });

  // A web land leaves landed rows in the manifest while position_in_stack
  // counts open reviews only, so the pre-abandon manifest decides the row.
  it("moves a mid-stack abandon above a landed prefix to the review after it", () => {
    const before = {
      reviews: [
        { review_id: "R1", tip_sha: "a" },
        { review_id: "R2", tip_sha: "b" },
        { review_id: "R3", tip_sha: "c" },
      ],
    } as BranchManifest;
    const aggregate = {
      status: "abandoned",
      branch_name: "feature/sandbox",
      position_in_stack: 1,
      manifest: {
        reviews: [
          { review_id: "R1", tip_sha: "a" },
          { review_id: "R3", tip_sha: "c" },
        ],
      },
    } as AggregateReview;

    expect(abandonRedirectURL("joel/gs", "R2", aggregate, before)).toBe("/joel/gs/reviews/R3");
  });

  it("moves a top-of-stack abandon above a landed prefix to the repo home", () => {
    const before = {
      reviews: [
        { review_id: "R1", tip_sha: "a" },
        { review_id: "R2", tip_sha: "b" },
        { review_id: "R3", tip_sha: "c" },
        { review_id: "R4", tip_sha: "d" },
      ],
    } as BranchManifest;
    const aggregate = {
      status: "abandoned",
      branch_name: "feature/sandbox",
      position_in_stack: 2,
      manifest: {
        reviews: [
          { review_id: "R1", tip_sha: "a" },
          { review_id: "R2", tip_sha: "b" },
          { review_id: "R3", tip_sha: "c" },
        ],
      },
    } as AggregateReview;

    expect(abandonRedirectURL("joel/gs", "R4", aggregate, before)).toBe("/joel/gs");
  });
});

describe("ActionPanel — abandon redirect", () => {
  it("redirects from the manifest snapshot taken before the abandon call", async () => {
    const manifest = (ids: string[]) =>
      ({
        branch: "feature/sandbox",
        branch_tip: "c",
        reviews: ids.map((id) => ({ review_id: id, tip_sha: id.toLowerCase() })),
        resolves: [],
      }) as BranchManifest;
    const initial = {
      review_id: "R2",
      status: "open",
      branch_name: "feature/sandbox",
      position_in_stack: 2,
      manifest: manifest(["R1", "R2", "R3"]),
      capabilities: capsAuthorOpenNoLgtm,
    } as unknown as AggregateReview;
    const response = {
      review_id: "R2",
      status: "abandoned",
      branch_name: "feature/sandbox",
      position_in_stack: 1,
      manifest: manifest(["R1", "R3"]),
      capabilities: capsLanded,
    };
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify(response), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const navigate = vi.fn();
    render(() => (
      <ActionPanel
        reviewId="R2"
        repo="joel/gs"
        patchset={1}
        capabilities={capsAuthorOpenNoLgtm as Capabilities}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        initialAggregate={initial}
        store={quietStore()}
        sse={stubSSE}
        navigate={navigate}
      />
    ));
    fireEvent.click(action("abandon")!);
    await settle();
    fireEvent.click(action("abandon-confirm")!);
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        "/api/v1/repos/joel/gs/reviews/R2/abandon?view_patchset=1",
        expect.objectContaining({ method: "POST" }),
      );
    });
    await waitFor(() => expect(navigate).toHaveBeenCalledWith("/joel/gs/reviews/R3"));
    vi.unstubAllGlobals();
  });
});

// A capturing SSE bus so tests can fire events at subscribed handlers.
function makeCapturingSSE() {
  const handlers = new Map<string, Array<(msg: SSEMessage) => void>>();
  const bus: SSEBus = {
    subscribe(_repo, topic, handler) {
      const arr = handlers.get(topic) ?? [];
      arr.push(handler);
      handlers.set(topic, arr);
      return () => {};
    },
    connectionCount: () => 0,
  };
  const fire = (topic: string, msg: SSEMessage) => {
    (handlers.get(topic) ?? []).forEach((h) => h(msg));
  };
  return { bus, fire };
}

describe("ActionPanel — SSE revalidation", () => {
  it("renders another island's saved aggregate immediately (no SSE echo needed)", async () => {
    // Another island's mutation (e.g. a thread resolve in the diff viewer)
    // saves fresh capabilities to the shared store. Since the panel renders
    // from the store, the save itself re-renders the buttons — no
    // revalidation round-trip, no 304 special-casing.
    const { bus, fire } = makeCapturingSSE();
    const store = createStore({
      fetcher: () => Promise.resolve(new Response(null, { status: 304 })),
      sse: bus,
    });
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={capsReviewerCanLgtm as Capabilities}
        reReviewEligibleAddressees={[]}
        store={store}
        sse={bus}
      />
    ));
    expect(action("lgtm")).toBeInTheDocument();

    const saved = {
      review_id: "R5",
      status: "open",
      capabilities: capsReviewerHasLgtm as Capabilities,
    } as unknown as AggregateReview;
    await store.mutate(aggregate("joel/gs", "R5", 1), {
      send: async () => ({ body: saved, etag: '"v2"' }),
    });
    await waitFor(() => {
      expect(screen.getByTestId("lgtm-given")).toBeInTheDocument();
      expect(action("lgtm")).toBeNull();
    });

    // The SSE echo's revalidation 304s against the saved aggregate; the
    // rendered state must not move.
    fire("review:joel/gs:R5", { event: "lgtm.given", data: { review_id: "R5" } });
    await new Promise((r) => setTimeout(r, 10));
    expect(screen.getByTestId("lgtm-given")).toBeInTheDocument();
    expect(action("lgtm")).toBeNull();
  });

  it("keeps Merge PR retired through 304 revalidations until the webhook reconciles", async () => {
    // The GitHub write-back doesn't move the git-derived aggregate until the
    // webhook lands, so the post-merge revalidation (and any later SSE event)
    // 304s against the page-load snapshot whose caps still allow merge/close.
    // The retire overlay must keep shadowing those permissive base caps.
    const prCaps = {
      ...(capsLanded as Capabilities),
      is_pr_synced: true,
      can_merge_pr: true,
      can_close_pr: true,
    } as Capabilities;
    const prAgg = {
      review_id: "R5",
      title: "Add file list",
      branch_name: "feat/foo",
      base_branch: "main",
      status: "open",
      comments: [],
      capabilities: prCaps,
    } as unknown as AggregateReview;
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ sha: "abc" }), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const { bus, fire } = makeCapturingSSE();
    const store = createStore({
      fetcher: () => Promise.resolve(new Response(null, { status: 304 })),
      sse: bus,
    });
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={prCaps}
        reReviewEligibleAddressees={[]}
        initialAggregate={prAgg}
        initialAggregateEtag={'"v1"'}
        mergeMethods={["squash"]}
        store={store}
        sse={bus}
      />
    ));
    fireEvent.click(action("merge-pr")!);
    await settle();
    fireEvent.click(action("merge-pr-confirm")!);
    await waitFor(() => expect(screen.getByText("PR merged")).toBeInTheDocument());
    expect(action("merge-pr")).toBeNull();
    expect(action("close-pr")).toBeNull();

    // The retire overlay — not this component's !prNotice() render gate —
    // is the cross-island contract: every island reading this aggregate
    // sees the retired capabilities, even though the data underneath (which
    // the server keeps 304-validating) still allows merge/close.
    const review = aggregate("joel/gs", "R5", 1);
    const shared = createRoot(() => store.use(review))()?.capabilities;
    expect(shared?.can_merge_pr).toBe(false);
    expect(shared?.can_close_pr).toBe(false);
    expect(
      inspectStore(store).peek<AggregateReview>(review.url)?.body.capabilities.can_merge_pr,
    ).toBe(true);

    // A later unrelated SSE event revalidates (still 304) — the buttons must
    // stay retired.
    fire("review:joel/gs:R5", { event: "comment.created", data: { review_id: "R5" } });
    await new Promise((r) => setTimeout(r, 10));
    expect(action("merge-pr")).toBeNull();
    expect(action("close-pr")).toBeNull();
  });

  it("applies automerge.changed from the event payload (not the aggregate)", async () => {
    // The automerge flag lives outside the git-derived aggregate and its
    // ETag, so revalidation can never carry it; the event payload must drive
    // the toggle for observers and other tabs.
    const { bus, fire } = makeCapturingSSE();
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={capsAuthorOpenNoLgtm as Capabilities}
        reReviewEligibleAddressees={[]}
        automergeEnabled={false}
        viewerIsAuthor={true}
        store={quietStore()}
        sse={bus}
      />
    ));
    const pressed = () => screen.getByTestId("automerge-toggle").getAttribute("aria-pressed");
    expect(pressed()).toBe("false");

    fire("review:joel/gs:R5", {
      event: "automerge.changed",
      data: { review_id: "R5", branch: "feat", enabled: true },
    });
    await waitFor(() => expect(pressed()).toBe("true"));

    fire("review:joel/gs:R5", {
      event: "automerge.changed",
      data: { review_id: "R5", branch: "feat", enabled: false },
    });
    await waitFor(() => expect(pressed()).toBe("false"));
  });
});

describe("ActionPanel — Land menu (land a lower part of the stack)", () => {
  const blocked = {
    ...(capsAuthorOpenNoLgtm as Capabilities),
    land_targets: [
      {
        review_id: "R5",
        title: "top",
        review_count: 3,
        can_land: false,
        land_blocked_by: "checks_failed",
        checks_state: "failure",
        failing_checks: ["e2e"],
      },
      {
        review_id: "R4",
        title: "middle review",
        review_count: 2,
        can_land: true,
        land_blocked_by: null,
        checks_state: "success",
      },
      {
        review_id: "R3",
        title: "bottom review",
        review_count: 1,
        can_land: true,
        land_blocked_by: null,
        checks_state: "disabled",
      },
    ],
  } as Capabilities;

  // A three-review stack R3..R5 seen from id, whose own tip has no checks.
  const midStackAgg = (id: string, caps: Capabilities) =>
    ({
      review_id: id,
      status: "open",
      comments: [],
      manifest: {
        branch: "feat",
        branch_tip: "c",
        reviews: [
          { review_id: "R3", tip_sha: "a" },
          { review_id: "R4", tip_sha: "b" },
          { review_id: "R5", tip_sha: "c" },
        ],
      },
      stack_approved: { R3: true, R4: true, R5: true },
      checks: { state: "missing", required: [{ name: "ci", state: "missing" }], optional: [] },
      capabilities: caps,
    }) as unknown as AggregateReview;

  function mountAuthor(caps: Capabilities, navigate = vi.fn()) {
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={caps}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        landStackCount={3}
        store={quietStore()}
        sse={stubSSE}
        navigate={navigate}
      />
    ));
    return navigate;
  }

  it("lists each prefix of the stack, with its state and a Land button when landable", () => {
    mountAuthor(blocked);
    expect(screen.getByTestId("land-menu-trigger")).toHaveAttribute("aria-label", "Land options");
    const rows = [...screen.getByTestId("land-menu").querySelectorAll(".rv-land-row")];
    expect(rows.map((r) => r.getAttribute("data-review-id"))).toEqual(["R5", "R4", "R3"]);
    expect(rows[0]).toHaveTextContent("R5 · this review, 3 reviews");
    expect(rows[0]).toHaveTextContent("e2e failing");
    expect(rows[0].querySelector("button")).toBeNull();
    expect(rows[1]).toHaveTextContent("R4 · 2 reviews");
    expect(rows[1]).toHaveTextContent("Approved");
    expect(rows[2]).toHaveTextContent("R3 · 1 review");
    expect(rows[2]).toHaveTextContent("Approved");
    // Abandon follows the prefixes.
    expect(screen.getByTestId("land-menu")).toContainElement(action("abandon"));
  });

  it("on a mid-stack review CI never reached, offers landing through the top", () => {
    const midStack = {
      ...(capsAuthorOpenNoLgtm as Capabilities),
      can_land: false,
      land_blocked_by: "checks_missing",
      land_targets: [
        {
          review_id: "R5",
          title: "top",
          review_count: 3,
          can_land: true,
          land_blocked_by: null,
          checks_state: "success",
        },
        {
          review_id: "R4",
          title: "middle",
          review_count: 2,
          can_land: false,
          land_blocked_by: "checks_missing",
          checks_state: "missing",
        },
        {
          review_id: "R3",
          title: "bottom",
          review_count: 1,
          can_land: false,
          land_blocked_by: "checks_missing",
          checks_state: "missing",
        },
      ],
    } as Capabilities;
    render(() => (
      <ActionPanel
        reviewId="R4"
        repo="joel/gs"
        patchset={1}
        capabilities={midStack}
        reReviewEligibleAddressees={[]}
        initialAggregate={midStackAgg("R4", midStack)}
        viewerIsAuthor={true}
        landStackCount={2}
        store={quietStore()}
        sse={stubSSE}
        navigate={vi.fn()}
      />
    ));
    // No mirror to run CI on from here: CI runs on the top, and auto-merge
    // waits for it.
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Untested");
    expect(action("bar-run-ci")).toBeNull();
    expect(screen.getByTestId("automerge-toggle")).toBeInTheDocument();
    const r5 = screen.getByTestId("land-menu").querySelector('[data-review-id="R5"]')!;
    expect(r5).toHaveTextContent("R5 · 3 reviews");
    expect(r5).toHaveTextContent("Approved");
    expect(r5.querySelector("button")).not.toBeNull();
  });

  it("offers Run CI on an untested lower prefix and shows its checks running", async () => {
    const untested = {
      ...(capsAuthorOpenNoLgtm as Capabilities),
      can_land: false,
      land_blocked_by: "checks_missing",
      land_targets: [
        {
          review_id: "R5",
          title: "top",
          review_count: 2,
          can_land: false,
          land_blocked_by: "no_lgtm",
        },
        {
          review_id: "R4",
          title: "bottom",
          review_count: 1,
          can_land: false,
          land_blocked_by: "checks_missing",
          checks_state: "missing",
          can_run_ci: true,
        },
      ],
    } as Capabilities;
    const requested = {
      ...untested,
      land_blocked_by: "checks_pending",
      land_targets: untested.land_targets!.map((t) =>
        t.review_id === "R4"
          ? { ...t, land_blocked_by: "checks_pending", checks_state: "pending", can_run_ci: false }
          : t,
      ),
    } as Capabilities;
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(
        JSON.stringify({ review_id: "R4", tip_sha: "abc", ci_branch: "gitstack/ci/R4" }),
        {
          status: 200,
          headers: { "content-type": "application/json" },
        },
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    // The revalidation after the request returns the aggregate with the
    // requested checks running.
    const store = createStore({
      fetcher: () =>
        Promise.resolve(
          new Response(JSON.stringify({ status: "open", capabilities: requested }), {
            status: 200,
            headers: { "content-type": "application/json", ETag: '"after"' },
          }),
        ),
      sse: stubSSE,
    });
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={untested}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        landStackCount={2}
        store={store}
        sse={stubSSE}
        navigate={vi.fn()}
      />
    ));
    const row = () => screen.getByTestId("land-menu").querySelector('[data-review-id="R4"]')!;
    expect(row()).toHaveTextContent("Untested");
    const run = row().querySelector('[data-action="run-ci"]')!;
    expect(run).toHaveTextContent("Run CI");
    fireEvent.click(run);
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        "/api/v1/repos/joel/gs/reviews/R4/ci",
        expect.objectContaining({ method: "POST" }),
      );
    });
    await waitFor(() => expect(row()).toHaveTextContent("Checks running"));
    expect(row().querySelector('[data-action="run-ci"]')).toBeNull();
  });

  it("offers Run CI in the bar on an untested mid-stack review", async () => {
    const untested = {
      ...(capsAuthorOpenNoLgtm as Capabilities),
      can_land: false,
      land_blocked_by: "checks_missing",
      land_targets: [
        {
          review_id: "R5",
          title: "top",
          review_count: 2,
          can_land: false,
          land_blocked_by: "no_lgtm",
        },
        {
          review_id: "R4",
          title: "bottom",
          review_count: 1,
          can_land: false,
          land_blocked_by: "checks_missing",
          checks_state: "missing",
          can_run_ci: true,
        },
      ],
    } as Capabilities;
    const requested = {
      ...untested,
      land_blocked_by: "checks_pending",
      land_targets: untested.land_targets!.map((t) =>
        t.review_id === "R4"
          ? { ...t, land_blocked_by: "checks_pending", checks_state: "pending", can_run_ci: false }
          : t,
      ),
    } as Capabilities;
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ review_id: "R4", tip_sha: "abc", ci_branch: "gitstack/ci/R4" }),
          { status: 200, headers: { "content-type": "application/json" } },
        ),
      );
    vi.stubGlobal("fetch", fetchMock);
    const store = createStore({
      fetcher: () =>
        Promise.resolve(
          new Response(
            JSON.stringify({
              ...midStackAgg("R4", requested),
              checks: {
                state: "pending",
                required: [{ name: "ci", state: "running" }],
                optional: [],
              },
            }),
            {
              status: 200,
              headers: { "content-type": "application/json", ETag: '"after"' },
            },
          ),
        ),
      sse: stubSSE,
    });
    render(() => (
      <ActionPanel
        reviewId="R4"
        initialAggregate={midStackAgg("R4", untested)}
        repo="joel/gs"
        patchset={1}
        capabilities={untested}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        landStackCount={1}
        store={store}
        sse={stubSSE}
        navigate={vi.fn()}
      />
    ));
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Untested");
    expect(action("bar-run-ci")).toHaveTextContent("Run CI");
    fireEvent.click(action("bar-run-ci")!);
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        "/api/v1/repos/joel/gs/reviews/R4/ci",
        expect.objectContaining({ method: "POST" }),
      );
    });
    await waitFor(() =>
      expect(screen.getByTestId("status-headline")).not.toHaveTextContent("Untested"),
    );
    // Once the checks run, what is left clears on its own: auto-merge.
    expect(action("bar-run-ci")).toBeNull();
    expect(screen.getByTestId("automerge-toggle")).toBeInTheDocument();
  });

  it("shows the server's refusal when Run CI fails", async () => {
    const untested = {
      ...(capsAuthorOpenNoLgtm as Capabilities),
      land_targets: [
        {
          review_id: "R5",
          title: "top",
          review_count: 2,
          can_land: false,
          land_blocked_by: "no_lgtm",
        },
        {
          review_id: "R4",
          title: "bottom",
          review_count: 1,
          can_land: false,
          land_blocked_by: "checks_missing",
          can_run_ci: true,
        },
      ],
    } as Capabilities;
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: { code: "ci_push_failed", message: "pushing R4 to GitHub failed" },
          }),
          { status: 502, headers: { "content-type": "application/json" } },
        ),
      ),
    );
    mountAuthor(untested);
    const row = () => screen.getByTestId("land-menu").querySelector('[data-review-id="R4"]')!;
    fireEvent.click(row().querySelector('[data-action="run-ci"]')!);
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-error")).toHaveTextContent(
        "pushing R4 to GitHub failed",
      ),
    );
    expect(row()).toHaveTextContent("Untested");
  });

  it("offers Run checks in the status popover when no check ran on the top review", async () => {
    const notRun = {
      ...(capsAuthorOpenNoLgtm as Capabilities),
      can_land: false,
      land_blocked_by: "checks_missing",
      can_run_checks: true,
    } as Capabilities;
    const started = { ...notRun, checks_started: true } as Capabilities;
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ review_id: "R5", tip_sha: "c", already_started: false }), {
        status: 202,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const store = createStore({
      fetcher: () =>
        Promise.resolve(
          new Response(JSON.stringify(midStackAgg("R5", started)), {
            status: 200,
            headers: { "content-type": "application/json", ETag: '"after"' },
          }),
        ),
      sse: stubSSE,
    });
    render(() => (
      <ActionPanel
        reviewId="R5"
        initialAggregate={midStackAgg("R5", notRun)}
        repo="joel/gs"
        patchset={1}
        capabilities={notRun}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        landStackCount={3}
        store={store}
        sse={stubSSE}
        navigate={vi.fn()}
      />
    ));
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Not run");
    const run = () => screen.getByTestId("gate-checks").querySelector('[data-action="run-checks"]');
    expect(run()).toHaveTextContent("Run checks");
    fireEvent.click(run()!);
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        "/api/v1/repos/joel/gs/reviews/R5/checks/run",
        expect.objectContaining({ method: "POST" }),
      );
    });
    await waitFor(() =>
      expect(screen.getByTestId("status-headline")).toHaveTextContent("Checks started"),
    );
    expect(run()).toBeNull();
  });

  it("reruns an errored check, and every errored one, for whoever may push", async () => {
    const caps = { ...(capsAuthorOpenNoLgtm as Capabilities), can_write: true } as Capabilities;
    const errored = {
      ...midStackAgg("R5", caps),
      checks: {
        state: "failure",
        errored: 2,
        required: [
          { name: "triage (R5)", state: "errored", builder: "triage-bot", review: "R5" },
          { name: "e2e", state: "errored", builder: "buildkite" },
        ],
        optional: [],
      },
    } as unknown as AggregateReview;
    const fetchMock = vi.fn().mockImplementation(() =>
      Promise.resolve(
        new Response(JSON.stringify({ review_id: "R5", reruns: [] }), {
          status: 202,
          headers: { "content-type": "application/json" },
        }),
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    const store = createStore({
      fetcher: () =>
        Promise.resolve(
          new Response(JSON.stringify(errored), {
            status: 200,
            headers: { "content-type": "application/json", ETag: '"e"' },
          }),
        ),
      sse: stubSSE,
    });
    render(() => (
      <ActionPanel
        reviewId="R5"
        initialAggregate={errored}
        repo="joel/gs"
        patchset={1}
        capabilities={caps}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        landStackCount={3}
        store={store}
        sse={stubSSE}
        navigate={vi.fn()}
      />
    ));
    expect(screen.getByTestId("status-headline")).toHaveTextContent("2 checks errored");
    fireEvent.click(screen.getAllByText("Rerun")[0]);
    await waitFor(() =>
      expect(fetchMock).toHaveBeenCalledWith(
        "/api/v1/repos/joel/gs/reviews/R5/checks/triage/rerun",
        expect.objectContaining({ method: "POST" }),
      ),
    );
    await waitFor(() => expect(action("rerun-all")).not.toBeDisabled());
    fireEvent.click(action("rerun-all")!);
    await waitFor(() =>
      expect(fetchMock).toHaveBeenCalledWith(
        "/api/v1/repos/joel/gs/reviews/R5/checks/rerun",
        expect.objectContaining({ method: "POST" }),
      ),
    );
  });

  it("reruns a lower review's per-review check through that review", async () => {
    const caps = { ...(capsAuthorOpenNoLgtm as Capabilities), can_write: true } as Capabilities;
    const errored = {
      ...midStackAgg("R5", caps),
      checks: {
        state: "failure",
        errored: 2,
        required: [
          { name: "triage (R4)", state: "errored", builder: "triage-bot", review: "R4" },
          { name: "triage (R5)", state: "passing", builder: "triage-bot", review: "R5" },
          { name: "e2e", state: "errored", builder: "buildkite" },
        ],
        optional: [],
      },
    } as unknown as AggregateReview;
    const fetchMock = vi.fn().mockImplementation(() =>
      Promise.resolve(
        new Response(JSON.stringify({ review_id: "R5", reruns: [] }), {
          status: 202,
          headers: { "content-type": "application/json" },
        }),
      ),
    );
    vi.stubGlobal("fetch", fetchMock);
    const store = createStore({
      fetcher: () =>
        Promise.resolve(
          new Response(JSON.stringify(errored), {
            status: 200,
            headers: { "content-type": "application/json", ETag: '"e"' },
          }),
        ),
      sse: stubSSE,
    });
    render(() => (
      <ActionPanel
        reviewId="R5"
        initialAggregate={errored}
        repo="joel/gs"
        patchset={1}
        capabilities={caps}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        landStackCount={3}
        store={store}
        sse={stubSSE}
        navigate={vi.fn()}
      />
    ));
    const posted = () =>
      fetchMock.mock.calls.filter(([, init]) => init?.method === "POST").map(([url]) => url);
    fireEvent.click(screen.getAllByText("Rerun")[0]);
    await waitFor(() =>
      expect(posted()).toEqual(["/api/v1/repos/joel/gs/reviews/R4/checks/triage/rerun"]),
    );
    await waitFor(() => expect(action("rerun-all")).not.toBeDisabled());
    fetchMock.mockClear();
    fireEvent.click(action("rerun-all")!);
    await waitFor(() =>
      expect(posted().sort()).toEqual([
        "/api/v1/repos/joel/gs/reviews/R4/checks/triage/rerun",
        "/api/v1/repos/joel/gs/reviews/R5/checks/rerun",
      ]),
    );
  });

  it("offers no Run checks without the capability", () => {
    mountAuthor({
      ...(capsAuthorOpenNoLgtm as Capabilities),
      can_land: false,
      land_blocked_by: "checks_missing",
    } as Capabilities);
    expect(action("run-checks")).toBeNull();
  });

  it("lists no prefixes when this review is the whole stack, and no caret without abandon", () => {
    mountAuthor({
      ...blocked,
      can_abandon: false,
      land_targets: blocked.land_targets!.slice(0, 1),
    } as Capabilities);
    expect(screen.queryByTestId("land-menu-trigger")).toBeNull();
  });

  it("lands a lower prefix through the existing land endpoint, then reloads this review", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ review_id: "R4", status: "landed" }), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const navigate = mountAuthor(blocked);
    const r4 = screen.getByTestId("land-menu").querySelector('[data-review-id="R4"] button')!;
    fireEvent.click(r4);
    await settle();
    expect(screen.getByTestId("land-confirm-scope")).toHaveTextContent(
      "Lands R4 and the review below it.",
    );
    expect(screen.getByTestId("land-message")).toHaveValue("middle review");
    expect(action("land-confirm")).toHaveTextContent("Land 2 reviews");
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        "/api/v1/repos/joel/gs/reviews/R4/land",
        expect.objectContaining({ method: "POST" }),
      );
    });
    const body = JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string);
    expect(body).toEqual({ merge_kind: "squash", message: "middle review" });
    await waitFor(() => expect(navigate).toHaveBeenCalledWith("/joel/gs/reviews/R5"));
  });
});

describe("ActionPanel — landing stays on the review", () => {
  const top = {
    ...(capsAuthorCanLand as Capabilities),
    land_targets: [
      { review_id: "R5", title: "top", review_count: 2, can_land: true, land_blocked_by: null },
      { review_id: "R4", title: "bottom", review_count: 1, can_land: true, land_blocked_by: null },
    ],
  } as Capabilities;
  const openAgg = {
    review_id: "R5",
    title: "top",
    branch_name: "feat/foo",
    base_branch: "main",
    default_merge_kind: "squash",
    status: "open",
    comments: [],
    capabilities: top,
  } as unknown as AggregateReview;
  const landedAgg = { ...openAgg, status: "landed", capabilities: capsLanded } as AggregateReview;
  const json = (body: unknown) =>
    new Response(JSON.stringify(body), {
      status: 200,
      headers: { "content-type": "application/json", ETag: '"after"' },
    });

  function mountLand(landResponse: Promise<Response>) {
    const fetchMock = vi.fn().mockReturnValueOnce(landResponse);
    vi.stubGlobal("fetch", fetchMock);
    const store = createStore({
      fetcher: () => Promise.resolve(json(landedAgg)),
      sse: stubSSE,
    });
    const navigate = vi.fn();
    render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={top}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        initialAggregate={openAgg}
        store={store}
        sse={stubSSE}
        navigate={navigate}
      />
    ));
    const sentBody = () =>
      JSON.parse((fetchMock.mock.calls[0][1] as RequestInit).body as string) as Record<
        string,
        unknown
      >;
    return { navigate, sentBody };
  }

  it("lands the whole stack, deletes the branch, and stays put", async () => {
    const { navigate, sentBody } = mountLand(
      Promise.resolve(json({ base_branch: "main", branch_deleted: true })),
    );
    fireEvent.click(action("land")!);
    await settle();
    const box = screen.getByTestId("land-delete-branch") as HTMLInputElement;
    expect(box.checked).toBe(true);
    expect(box.closest("label")).toHaveTextContent("Delete branch feat/foo");
    fireEvent.click(action("land-confirm")!);
    await waitFor(() =>
      expect(screen.getByTestId("status-headline")).toHaveTextContent("Landed in main"),
    );
    expect(sentBody()).toEqual({ merge_kind: "squash", message: "top", delete_branch: true });
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-branch-status")).toHaveTextContent(
        "Deleted branch feat/foo",
      ),
    );
    expect(screen.queryByTestId("land-confirm")).toBeNull();
    expect(navigate).not.toHaveBeenCalled();
    vi.unstubAllGlobals();
  });

  it("keeps the branch when the box is unchecked", async () => {
    const { sentBody } = mountLand(Promise.resolve(json({ base_branch: "main" })));
    fireEvent.click(action("land")!);
    await settle();
    fireEvent.click(screen.getByTestId("land-delete-branch"));
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => expect(screen.queryByTestId("land-confirm")).toBeNull());
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Landed in main");
    expect(sentBody()).toEqual({ merge_kind: "squash", message: "top" });
    expect(screen.queryByTestId("action-panel-branch-status")).toBeNull();
    vi.unstubAllGlobals();
  });

  it("says why the server kept the branch", async () => {
    mountLand(
      Promise.resolve(
        json({ branch_deleted: false, branch_kept: "it has commits no review covers" }),
      ),
    );
    fireEvent.click(action("land")!);
    await settle();
    fireEvent.click(action("land-confirm")!);
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-branch-status")).toHaveTextContent(
        "Kept branch feat/foo: it has commits no review covers",
      ),
    );
    vi.unstubAllGlobals();
  });

  it("shows the land in progress without dimming the step", async () => {
    let finish!: (r: Response) => void;
    mountLand(new Promise<Response>((r) => (finish = r)));
    fireEvent.click(action("land")!);
    await settle();
    expect(screen.getByTestId("land-confirm-busy")).toHaveAttribute("aria-hidden", "true");
    fireEvent.click(action("land-confirm")!);
    await waitFor(() =>
      expect(screen.getByTestId("land-confirm-busy")).toHaveAttribute("aria-hidden", "false"),
    );
    expect(action("land-confirm")).toBeDisabled();
    expect(screen.getByTestId("land-confirm")).toHaveClass("is-working");
    finish(json({ branch_deleted: true }));
    await waitFor(() => expect(screen.queryByTestId("land-confirm")).toBeNull());
    vi.unstubAllGlobals();
  });

  it("offers no branch delete when the land leaves reviews open", async () => {
    mountLand(Promise.resolve(json({})));
    fireEvent.click(screen.getByTestId("land-menu").querySelector('[data-review-id="R4"] button')!);
    await settle();
    expect(screen.getByTestId("land-confirm")).toBeInTheDocument();
    expect(screen.queryByTestId("land-delete-branch")).toBeNull();
    vi.unstubAllGlobals();
  });
});

describe("ActionPanel — a land names the tips the page shows", () => {
  // R4's page in a stack R3..R5, showing R4's patchset 2 while a third,
  // pushed since, is its latest.
  const target = (review_id: string, review_count: number, tip_sha: string) => ({
    review_id,
    title: "title " + review_id,
    review_count,
    tip_sha,
    can_land: true,
    land_blocked_by: null,
  });
  const caps = {
    ...(capsAuthorCanLand as Capabilities),
    land_targets: [target("R5", 3, "r5tip"), target("R4", 2, "r4p3"), target("R3", 1, "r3tip")],
  } as Capabilities;
  const agg = {
    review_id: "R4",
    title: "title R4",
    branch_name: "feat",
    base_branch: "main",
    default_merge_kind: "squash",
    status: "open",
    comments: [],
    patchsets: [
      { num: 1, tip_sha: "r4p1" },
      { num: 2, tip_sha: "r4p2" },
      { num: 3, tip_sha: "r4p3" },
    ],
    capabilities: caps,
  } as unknown as AggregateReview;
  const respond = (status: number, body: unknown) =>
    new Response(JSON.stringify(body), {
      status,
      headers: { "content-type": "application/json" },
    });

  function mountR4(landResponse: Response) {
    const fetchMock = vi.fn().mockResolvedValueOnce(landResponse);
    vi.stubGlobal("fetch", fetchMock);
    const store = createStore({
      fetcher: () => Promise.resolve(respond(200, agg)),
      sse: stubSSE,
    });
    render(() => (
      <ActionPanel
        reviewId="R4"
        repo="joel/gs"
        patchset={2}
        capabilities={caps}
        reReviewEligibleAddressees={[]}
        viewerIsAuthor={true}
        initialAggregate={agg}
        store={store}
        sse={stubSSE}
        navigate={vi.fn()}
      />
    ));
    return () => {
      const init = fetchMock.mock.calls[0][1] as RequestInit;
      return (JSON.parse(init.body as string) as { expected_tips?: unknown }).expected_tips;
    };
  }

  it("names this review at the patchset on screen and each review below it", async () => {
    const sentTips = mountR4(respond(200, {}));
    fireEvent.click(action("land")!);
    await settle();
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    expect(sentTips()).toEqual({ R4: "r4p2", R3: "r3tip" });
    vi.unstubAllGlobals();
  });

  it("names the reviews above when the land goes through them", async () => {
    const sentTips = mountR4(respond(200, {}));
    fireEvent.click(screen.getByTestId("land-menu").querySelector('[data-review-id="R5"] button')!);
    await settle();
    fireEvent.click(action("land-confirm")!);
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    expect(sentTips()).toEqual({ R5: "r5tip", R4: "r4p2", R3: "r3tip" });
    vi.unstubAllGlobals();
  });

  it("says which review changed when the server refuses the land as stale", async () => {
    mountR4(
      respond(409, {
        error: {
          code: "stale_tip",
          message: "R4 moved",
          details: { review_id: "R4", tip: "r4p3", expected_tip: "r4p2" },
        },
      }),
    );
    fireEvent.click(action("land")!);
    await settle();
    fireEvent.click(action("land-confirm")!);
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-error")).toHaveTextContent(
        "R4 changed since this page loaded. Check the new commits, then land again.",
      ),
    );
    vi.unstubAllGlobals();
  });

  it("links a stale land to the latest patch, since reloading patch 2 stays on it", async () => {
    mountR4(
      respond(409, {
        error: {
          code: "stale_tip",
          message: "R4 moved",
          details: { review_id: "R4", tip: "r4p3", expected_tip: "r4p2" },
        },
      }),
    );
    fireEvent.click(action("land")!);
    await settle();
    fireEvent.click(action("land-confirm")!);
    const open = await screen.findByRole("link", { name: "Open patch 3" });
    expect(open).toHaveAttribute("href", "/joel/gs/reviews/R4/3");
    expect(screen.getByTestId("action-panel-error")).toContainElement(open);
    vi.unstubAllGlobals();
  });
});

describe("ActionPanel — repo owner who is not the author", () => {
  const ownerCaps = (over: Partial<Capabilities>) =>
    ({
      ...(capsReviewerCanLgtm as Capabilities),
      can_abandon: true,
      can_abandon_stack: true,
      can_set_automerge: true,
      ...over,
    }) as Capabilities;
  const stackAgg = (caps: Capabilities) =>
    ({
      review_id: "R5",
      status: "open",
      comments: [],
      manifest: {
        branch: "feat",
        branch_tip: "c",
        reviews: [
          { review_id: "R3", tip_sha: "a" },
          { review_id: "R4", tip_sha: "b" },
          { review_id: "R5", tip_sha: "c" },
        ],
      },
      stack_approved: { R3: true, R4: true, R5: false },
      capabilities: caps,
    }) as unknown as AggregateReview;

  it("lands a review whose gates are all met, with LGTM in the stack menu", () => {
    const caps = ownerCaps({ can_land: true, land_review_count: 3, land_blocked_by: null });
    mount(
      caps,
      { ...stackAgg(caps), stack_approved: { R3: true, R4: true, R5: true } },
      quietStore(),
      false,
    );
    expect(action("land")).toBeEnabled();
    expect(action("land")).toHaveTextContent("Land 3 reviews");
    expect(action("land")!.closest(".rv-land")).toHaveClass("is-split");
    expect(screen.getByTestId("stack-menu-trigger")).toHaveAttribute(
      "aria-controls",
      "rv-pop-stack",
    );
    const items = [...screen.getByTestId("stack-menu").querySelectorAll('[role^="menuitem"]')].map(
      (el) => el.getAttribute("data-action"),
    );
    expect(items).toEqual(["lgtm", "automerge", "abandon-stack"]);
    expect(screen.queryByTestId("land-menu")).toBeNull();
  });

  it("gets LGTM with a caret whose menu holds auto-merge and Abandon stack", () => {
    const caps = ownerCaps({});
    mount(caps, stackAgg(caps), quietStore(), false);
    expect(action("lgtm")).toHaveClass("rv-primary");
    expect(action("lgtm")!.closest(".rv-land")).toHaveClass("is-split");
    const trigger = screen.getByTestId("stack-menu-trigger");
    expect(trigger).toHaveAttribute("aria-controls", "rv-pop-stack");
    const menu = screen.getByTestId("stack-menu");
    expect(menu).toHaveTextContent("Stack, R3 to R5");
    const items = [...menu.querySelectorAll('[role^="menuitem"]')].map((el) =>
      el.getAttribute("data-action"),
    );
    expect(items).toEqual(["automerge", "abandon-stack"]);
    expect(action("abandon-stack")).toHaveTextContent("Abandon stack · 3 reviews");
    expect(screen.getByTestId("automerge-switch")).toHaveAttribute("aria-checked", "false");
    // No Land and no author toggle for a non-author.
    expect(action("land")).toBeNull();
    expect(screen.queryByTestId("automerge-toggle")).toBeNull();
  });

  it("offers the owner bypass in the stack menu while LGTM is the action", () => {
    // The server's can_land counts the owner's LGTM bypass.
    const caps = ownerCaps({
      can_land: true,
      land_blocked_by: null,
      can_bypass_approvals: true,
      can_skip_checks: true,
    });
    mount(
      caps,
      {
        ...stackAgg(caps),
        approval: {
          approved: false,
          lgtms: 0,
          lgtms_needed: 1,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "",
        },
      } as AggregateReview,
      quietStore(),
      false,
    );
    expect(action("lgtm")).toHaveClass("rv-primary");
    const menu = screen.getByTestId("stack-menu");
    expect(menu).toContainElement(screen.getByTestId("owner-bypass"));
    expect(screen.getByTestId("status-popover")).not.toContainElement(
      screen.getByTestId("owner-bypass"),
    );
  });

  it("after approving, You gave LGTM opens the same menu", () => {
    const caps = ownerCaps({ can_lgtm: false, can_withdraw_lgtm: true });
    mount(caps, stackAgg(caps), quietStore(), false);
    const given = screen.getByTestId("lgtm-given");
    expect(given.tagName).toBe("BUTTON");
    expect(given).toHaveAttribute("aria-controls", "rv-pop-stack");
    expect(given).toHaveAttribute("aria-label", "You gave LGTM. Stack options");
    expect(given.querySelector(".rv-land-caret")).not.toBeNull();
    expect(screen.getByTestId("stack-menu")).toContainElement(action("abandon-stack"));
  });

  it("a plain reviewer gets no caret", () => {
    mount(capsReviewerCanLgtm as Capabilities, undefined, quietStore(), false);
    expect(screen.queryByTestId("stack-menu-trigger")).toBeNull();
    expect(screen.queryByTestId("lgtm-menu-trigger")).toBeNull();
    expect(action("lgtm")!.closest(".rv-land")).not.toHaveClass("is-split");
  });

  it("after approving, the stack menu withdraws the LGTM and LGTMs the rest", () => {
    const caps = ownerCaps({ can_lgtm: false, can_withdraw_lgtm: true, stack_lgtm_ids: ["R3"] });
    mount(caps, stackAgg(caps), quietStore(), false);
    const items = [...screen.getByTestId("stack-menu").querySelectorAll('[role^="menuitem"]')].map(
      (el) => el.getAttribute("data-action"),
    );
    expect(items).toEqual(["lgtm-withdraw", "lgtm-stack", "automerge", "abandon-stack"]);
    expect(action("lgtm-withdraw")).toHaveTextContent("Withdraw LGTM");
    expect(action("lgtm-stack")).toHaveTextContent("LGTM R3");
  });

  it("offers LGTM all beside the owner's LGTM", () => {
    const caps = ownerCaps({ stack_lgtm_ids: ["R3", "R4", "R5"] });
    mount(caps, stackAgg(caps), quietStore(), false);
    const menu = screen.getByTestId("stack-menu");
    expect(menu).toContainElement(action("lgtm-stack"));
    expect(action("lgtm-stack")).toHaveTextContent("LGTM all 3 reviews");
    expect(action("lgtm-withdraw")).toBeNull();
  });
});

describe("ActionPanel — a reviewer's LGTM menu", () => {
  const reviewerCaps = (over: Partial<Capabilities>) =>
    ({ ...(capsReviewerCanLgtm as Capabilities), ...over }) as Capabilities;
  const stackAgg = (caps: Capabilities) =>
    ({
      review_id: "R5",
      status: "open",
      comments: [],
      reviewers: [],
      re_review_requests: [],
      lgtms: [],
      manifest: {
        branch: "feat",
        branch_tip: "c",
        reviews: [
          { review_id: "R3", tip_sha: "a" },
          { review_id: "R4", tip_sha: "b" },
          { review_id: "R5", tip_sha: "c" },
        ],
      },
      stack_approved: { R3: false, R4: false, R5: false },
      capabilities: caps,
    }) as unknown as AggregateReview;

  it("You gave LGTM opens a menu that withdraws it", () => {
    const caps = reviewerCaps({ can_lgtm: false, can_withdraw_lgtm: true });
    mount(caps, stackAgg(caps), quietStore(), false);
    const given = screen.getByTestId("lgtm-given");
    expect(given.tagName).toBe("BUTTON");
    expect(given).toHaveTextContent("You gave LGTM");
    expect(given).toHaveAttribute("aria-controls", "rv-pop-lgtm");
    expect(given.querySelector(".rv-land-caret")).not.toBeNull();
    const menu = screen.getByTestId("lgtm-menu");
    expect(menu).toContainElement(action("lgtm-withdraw"));
    expect(action("lgtm-withdraw")).toHaveTextContent("Withdraw LGTM");
    expect(action("lgtm-withdraw")!.querySelector("svg.rv-i")).not.toBeNull();
    expect(action("lgtm-stack")).toBeNull();
    expect(menu).not.toHaveTextContent("Stack");
    // The status popover keeps its own Withdraw on the viewer's row.
    expect(screen.queryByTestId("stack-menu")).toBeNull();
  });

  it("splits LGTM with a menu that LGTMs every review of the stack it can", () => {
    const caps = reviewerCaps({ stack_lgtm_ids: ["R3", "R4", "R5"] });
    mount(caps, stackAgg(caps), quietStore(), false);
    expect(action("lgtm")!.closest(".rv-land")).toHaveClass("is-split");
    const trigger = screen.getByTestId("lgtm-menu-trigger");
    expect(trigger).toHaveAttribute("aria-controls", "rv-pop-lgtm");
    expect(trigger).toHaveAttribute("aria-label", "LGTM options");
    const menu = screen.getByTestId("lgtm-menu");
    expect(menu).toHaveTextContent("Stack, R3 to R5");
    const items = [...menu.querySelectorAll('[role^="menuitem"]')].map((el) =>
      el.getAttribute("data-action"),
    );
    expect(items).toEqual(["lgtm-stack"]);
    expect(action("lgtm-stack")).toHaveTextContent("LGTM all 3 reviews");
    expect(action("lgtm-stack")).toHaveAttribute("title", "LGTM R3, R4 and R5");
  });

  it("offers no stack LGTM when it would take only this review", () => {
    const caps = reviewerCaps({ stack_lgtm_ids: ["R5"] });
    mount(caps, stackAgg(caps), quietStore(), false);
    expect(screen.queryByTestId("lgtm-menu-trigger")).toBeNull();
    expect(screen.queryByTestId("lgtm-menu")).toBeNull();
    expect(action("lgtm")!.closest(".rv-land")).not.toHaveClass("is-split");
  });

  it("keeps offering the rest of the stack after this review's LGTM", () => {
    const caps = reviewerCaps({
      can_lgtm: false,
      can_withdraw_lgtm: true,
      stack_lgtm_ids: ["R3", "R4"],
    });
    mount(caps, stackAgg(caps), quietStore(), false);
    const items = [...screen.getByTestId("lgtm-menu").querySelectorAll('[role^="menuitem"]')].map(
      (el) => el.getAttribute("data-action"),
    );
    expect(items).toEqual(["lgtm-withdraw", "lgtm-stack"]);
    expect(action("lgtm-stack")).toHaveTextContent("LGTM all 2 reviews");
  });

  it("offers the rest of the stack on a review only an owner may LGTM", () => {
    const caps = reviewerCaps({ can_lgtm: false, stack_lgtm_ids: ["R3"] });
    mount(caps, stackAgg(caps), quietStore(), false);
    expect(action("lgtm")).toBeNull();
    expect(screen.getByTestId("lgtm-menu-trigger")).toHaveTextContent("Stack");
    expect(action("lgtm-stack")).toHaveTextContent("LGTM R3");
  });

  it("never offers the author a stack LGTM", () => {
    const caps = reviewerCaps({ can_lgtm: false, stack_lgtm_ids: ["R3", "R4"] });
    mount(caps, stackAgg(caps), quietStore(), true);
    expect(action("lgtm-stack")).toBeNull();
    expect(screen.queryByTestId("lgtm-menu")).toBeNull();
  });
});

describe("ActionPanel — revert a landed review", () => {
  const landedCaps = { ...(capsLanded as Capabilities), can_revert: true } as Capabilities;
  const landedAgg = {
    review_id: "R24",
    status: "landed",
    base_branch: "main",
    comments: [],
    capabilities: landedCaps,
  } as unknown as AggregateReview;
  const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), {
      status,
      headers: { "content-type": "application/json" },
    });

  function mountLanded(fetchMock: ReturnType<typeof vi.fn>) {
    vi.stubGlobal("fetch", fetchMock);
    const navigate = vi.fn();
    render(() => (
      <ActionPanel
        reviewId="R24"
        repo="joel/gs"
        patchset={2}
        capabilities={landedCaps}
        reReviewEligibleAddressees={[]}
        initialAggregate={landedAgg}
        viewerIsAuthor={true}
        store={quietStore()}
        sse={stubSSE}
        navigate={navigate}
      />
    ));
    return navigate;
  }

  const plan = {
    base_branch: "main",
    stack: [
      { review_id: "R22", title: "one", merge_kind: "squash" },
      { review_id: "R23", title: "two", merge_kind: "squash" },
      { review_id: "R24", title: "three", merge_kind: "squash" },
    ],
  };

  it("picks how far down to revert, names the branch, and opens the revert stack", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(json(plan))
      .mockResolvedValueOnce(
        json({ branch: "revert-r23", review_ids: ["R30", "R31"], top_review_id: "R31" }),
      );
    const navigate = mountLanded(fetchMock);
    expect(screen.getByTestId("status-headline")).toHaveTextContent("Landed in main");
    fireEvent.click(action("revert")!);
    await settle();
    await waitFor(() => expect(screen.getByTestId("revert-confirm")).toHaveTextContent("R24"));
    const confirm = screen.getByTestId("revert-confirm");
    const labels = [...confirm.querySelectorAll(".action-panel-strategy")].map(
      (l) => l.textContent,
    );
    expect(labels).toEqual([
      "R24 · this reviewReverts R22, R23 and R24",
      "R23Reverts R22 and R23",
      "R22Reverts R22",
    ]);
    expect(screen.getByTestId("revert-branch")).toHaveValue("revert-r24");
    fireEvent.click(confirm.querySelector('input[value="R23"]')!);
    expect(screen.getByTestId("revert-branch")).toHaveValue("revert-r23");
    fireEvent.click(action("revert-confirm")!);
    await waitFor(() => expect(navigate).toHaveBeenCalledWith("/joel/gs/reviews/R31"));
    expect(fetchMock.mock.calls[1][0]).toBe("/api/v1/repos/joel/gs/reviews/R23/revert");
    expect(JSON.parse((fetchMock.mock.calls[1][1] as RequestInit).body as string)).toEqual({
      branch: "revert-r23",
    });
  });

  it("keeps an edited branch name and shows the server's refusal", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(json(plan))
      .mockResolvedValueOnce(
        json({ error: { code: "branch_exists", message: "branch undo already exists" } }, 409),
      );
    const navigate = mountLanded(fetchMock);
    fireEvent.click(action("revert")!);
    await settle();
    await waitFor(() => expect(screen.getByTestId("revert-confirm")).toHaveTextContent("R22"));
    fireEvent.input(screen.getByTestId("revert-branch"), { target: { value: "undo" } });
    fireEvent.click(screen.getByTestId("revert-confirm").querySelector('input[value="R22"]')!);
    expect(screen.getByTestId("revert-branch")).toHaveValue("undo");
    fireEvent.click(action("revert-confirm")!);
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-error")).toHaveTextContent(
        "branch undo already exists",
      ),
    );
    expect(navigate).not.toHaveBeenCalled();
  });

  it("offers no Revert without can_revert", () => {
    mount(
      capsLanded as Capabilities,
      { ...landedAgg, capabilities: capsLanded } as AggregateReview,
    );
    expect(action("revert")).toBeNull();
  });
});

describe("ActionPanel — contributor lanes", () => {
  const laneAgg = (caps: Record<string, unknown>) =>
    ({
      review_id: "R5",
      status: "open",
      branch_name: "@01HPABCDEFGHJKMNPQRSTVWXYZ/fix",
      comments: [],
      approval: {
        approved: true,
        lgtms: 0,
        lgtms_needed: 0,
        waiting_on: [],
        owner_lgtm_needed: false,
        summary: "",
      },
      checks: { state: "missing", required: [{ name: "build", state: "missing" }], optional: [] },
      capabilities: caps,
    }) as unknown as AggregateReview;
  const renderLane = (laneCaps: Record<string, unknown>, canWrite: boolean) => {
    const caps = { ...laneCaps, can_write: canWrite };
    return render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={caps as unknown as Capabilities}
        reReviewEligibleAddressees={[]}
        initialAggregate={laneAgg(caps)}
        viewerIsAuthor={!canWrite}
        store={quietStore()}
        sse={stubSSE}
      />
    ));
  };

  it("a contributor on their own lane gets no land step", () => {
    renderLane({ ...capsAuthorCanLand }, false);
    expect(action("land")).toBeNull();
    expect(action("automerge")).toBeNull();
  });

  it("a writer's Land starts a lane's checks, and the status reads Not run", () => {
    renderLane(
      {
        ...capsAuthorOpenNoLgtm,
        can_land: false,
        land_blocked_by: "checks_missing",
        lane_starts_ci: true,
      },
      true,
    );
    expect(action("land")).toBeEnabled();
    expect(action("land")).toHaveAttribute(
      "title",
      "Runs the checks on R5; land again once they pass",
    );
    expect(screen.getAllByText("Not run").length).toBeGreaterThan(0);
  });

  it("never offers to delete a lane with the land", async () => {
    renderLane({ ...capsAuthorCanLand, land_review_count: 1 }, true);
    fireEvent.click(action("land")!);
    await settle();
    expect(screen.queryByTestId("land-delete-branch")).toBeNull();
  });
});

describe("ActionPanel — a non-member's LGTM", () => {
  const renderNonMember = (memberCaps: Record<string, unknown>) => {
    const caps = { ...memberCaps, can_write: false };
    return render(() => (
      <ActionPanel
        reviewId="R5"
        repo="joel/gs"
        patchset={1}
        capabilities={caps as unknown as Capabilities}
        reReviewEligibleAddressees={[]}
        initialAggregate={
          {
            review_id: "R5",
            status: "open",
            comments: [],
            capabilities: caps,
          } as unknown as AggregateReview
        }
        viewerIsAuthor={false}
        viewerUlid="U-EVE"
        store={quietStore()}
        sse={stubSSE}
      />
    ));
  };

  it("offers LGTM as a plain button tagged not counted, never Land", () => {
    renderNonMember({ ...capsReviewerCanLgtm });
    expect(action("lgtm")).toBeEnabled();
    expect(action("lgtm")).not.toHaveClass("rv-primary");
    expect(screen.getByTestId("lgtm-uncounted")).toHaveTextContent("not counted");
    expect(action("land")).toBeNull();
  });

  it("after their LGTM, You gave LGTM stays untinted", () => {
    renderNonMember({ ...capsReviewerHasLgtm });
    expect(screen.getByTestId("lgtm-given")).toHaveClass("is-uncounted");
    expect(screen.getByTestId("lgtm-uncounted")).toBeInTheDocument();
  });
});
