import { describe, it, expect, afterEach } from "vitest";
import { render, waitFor } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";

import { ReviewSignals } from "./ReviewSignals";
import { createStore, type Store, type StoreFetcher } from "../shared/store";
import { aggregate } from "../shared/resources";
import type { SSEBus, SSEMessage, Topic } from "../shared/sse";
import type { AggregateReview, Identity, LGTM, ReviewApproval } from "../shared/api-types";

function ident(handle: string): Identity {
  return { ulid: "U-" + handle.toUpperCase(), handle, name: handle, avatar_url: "" };
}

function lgtm(handle: string, patchset = 1, overrides: Partial<LGTM> = {}): LGTM {
  return {
    reviewer: ident(handle),
    status: "active",
    withdrawn: false,
    granted_at_patchset: patchset,
    latest_created_at: "2026-07-01T00:00:00Z",
    op_id: "op-" + handle,
    ...overrides,
  };
}

function verdict(approved: boolean, lgtms: number, summary: string): ReviewApproval {
  return { approved, lgtms, lgtms_needed: 2, waiting_on: [], owner_lgtm_needed: false, summary };
}

function baseAggregate(): AggregateReview {
  return {
    review_id: "R5",
    repo: "joel/gs",
    branch_name: "feat",
    reviewers: [],
    lgtms: [],
    re_review_requests: [],
    status: "open",
    comments: [],
    capabilities: {},
  } as unknown as AggregateReview;
}

// A capturing SSE bus: records handlers per topic and lets tests fire events.
function makeSSE() {
  const handlers = new Map<Topic, Array<(msg: SSEMessage) => void>>();
  const bus: SSEBus = {
    subscribe(_repo, topic, handler) {
      const arr = handlers.get(topic) ?? [];
      arr.push(handler);
      handlers.set(topic, arr);
      return () => {};
    },
    connectionCount: () => 0,
  };
  const fire = (topic: Topic, msg: SSEMessage) => {
    (handlers.get(topic) ?? []).forEach((h) => h(msg));
  };
  return { bus, fire, handlers };
}

const reviewTopic = "review:joel/gs:R5";
const branchTopic = "branch:joel/gs:feat";
const review = aggregate("joel/gs", "R5", 1);

// Another island's mutation: its response aggregate is saved to the shared
// store, which re-renders every reader.
const save = (store: Store, body: AggregateReview, etag: string) =>
  store.mutate(review, { send: async () => ({ body, etag }) });

function mountSignals(opts: {
  store: Store;
  sse?: SSEBus;
  lgtms?: LGTM[];
  branch?: string;
  approved?: boolean;
}) {
  return render(() => (
    <ReviewSignals
      reviewId="R5"
      repo="joel/gs"
      patchset={1}
      branch={opts.branch ?? "feat"}
      initialApproved={
        opts.approved ?? (opts.lgtms ?? []).some((l) => !l.withdrawn && l.status === "active")
      }
      store={opts.store}
      sse={opts.sse ?? makeSSE().bus}
    />
  ));
}

// A store wired to a capturing bus, so tests can fire SSE events and stub
// the revalidation responses.
function makeStore(fetcher: StoreFetcher, sse: SSEBus): Store {
  return createStore({ fetcher, sse });
}

describe("ReviewSignals — pane has-lgtm class (mirrors views.reviewMainClass)", () => {
  // `.c__rv-main.has-lgtm` is the pane's LGTM state class; the island
  // drives the class from the shared aggregate snapshot so it flips
  // without a reload.
  function withPane(extraClass = ""): HTMLElement {
    const pane = document.createElement("section");
    pane.className = ("c__rv-main " + extraClass).trim();
    document.body.appendChild(pane);
    return pane;
  }

  afterEach(() => {
    document.querySelectorAll(".c__rv-main").forEach((el) => el.remove());
  });

  it("toggles has-lgtm on the pane as the store's LGTM list changes, both directions", async () => {
    const pane = withPane();
    const { bus } = makeSSE();
    const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
    mountSignals({ store });
    expect(pane.classList.contains("has-lgtm")).toBe(false);

    const withLgtm = baseAggregate();
    withLgtm.lgtms = [lgtm("ana", 1)];
    await save(store, withLgtm, '"v2"');
    await waitFor(() => expect(pane.classList.contains("has-lgtm")).toBe(true));

    await save(store, baseAggregate(), '"v3"');
    await waitFor(() => expect(pane.classList.contains("has-lgtm")).toBe(false));
  });

  it("follows the approval policy verdict, not the LGTM count", async () => {
    const pane = withPane();
    const { bus } = makeSSE();
    const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
    mountSignals({ store, lgtms: [lgtm("ana", 1)], approved: false });

    // min_lgtms = 2 with one LGTM: not approved.
    const oneOfTwo = baseAggregate();
    oneOfTwo.lgtms = [lgtm("ana", 1)];
    oneOfTwo.approval = verdict(false, 1, "needs 1 more LGTM (1 of 2)");
    await save(store, oneOfTwo, '"v2"');
    await new Promise((r) => setTimeout(r, 0));
    expect(pane.classList.contains("has-lgtm")).toBe(false);

    const twoOfTwo = baseAggregate();
    twoOfTwo.lgtms = [lgtm("ana", 1), lgtm("bob", 1)];
    twoOfTwo.approval = verdict(true, 2, "");
    await save(store, twoOfTwo, '"v3"');
    await waitFor(() => expect(pane.classList.contains("has-lgtm")).toBe(true));
  });

  it("a policy that needs no LGTM does not make an unreviewed review read as LGTM'd", async () => {
    const pane = withPane();
    const { bus } = makeSSE();
    const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
    mountSignals({ store, approved: false });

    // min_lgtms = 0: the policy is met, but nobody approved.
    const unreviewed = baseAggregate();
    unreviewed.approval = { ...verdict(true, 0, ""), lgtms_needed: 0 };
    await save(store, unreviewed, '"v2"');
    await new Promise((r) => setTimeout(r, 0));
    expect(pane.classList.contains("has-lgtm")).toBe(false);

    const lgtmd = baseAggregate();
    lgtmd.lgtms = [lgtm("ana", 1)];
    lgtmd.approval = { ...verdict(true, 1, ""), lgtms_needed: 0 };
    await save(store, lgtmd, '"v3"');
    await waitFor(() => expect(pane.classList.contains("has-lgtm")).toBe(true));
  });

  it("withdrawn-only LGTMs do not count as active", async () => {
    const pane = withPane();
    const { bus } = makeSSE();
    const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
    mountSignals({ store });

    const body = baseAggregate();
    body.lgtms = [lgtm("bob", 1, { status: "withdrawn", withdrawn: true })];
    await save(store, body, '"v2"');
    await new Promise((r) => setTimeout(r, 0));
    expect(pane.classList.contains("has-lgtm")).toBe(false);
  });

  it("a non-open status never gets the class, and loses a stale one", async () => {
    const pane = withPane();
    pane.classList.add("has-lgtm"); // pretend SSR stamped it before landing
    const { bus } = makeSSE();
    const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
    mountSignals({ store });

    const landed = baseAggregate();
    landed.status = "landed";
    landed.lgtms = [lgtm("carl", 1)];
    await save(store, landed, '"v2"');
    await waitFor(() => expect(pane.classList.contains("has-lgtm")).toBe(false));
  });

  it("stamps the pane state classes from the live status", async () => {
    const pane = withPane();
    const { bus } = makeSSE();
    const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
    mountSignals({ store });

    const landed = baseAggregate();
    landed.status = "landed";
    await save(store, landed, '"v2"');
    await waitFor(() => expect(pane.classList.contains("is-landed")).toBe(true));
    expect(pane.classList.contains("is-abandoned")).toBe(false);
  });

  it("leaves is-uncovered and is-pending-publish panes alone", async () => {
    const pane = withPane("is-pending-publish");
    const { bus } = makeSSE();
    const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
    mountSignals({ store });

    const body = baseAggregate();
    body.lgtms = [lgtm("dana", 1)];
    await save(store, body, '"v2"');
    await new Promise((r) => setTimeout(r, 0));
    expect(pane.classList.contains("has-lgtm")).toBe(false);
  });

  it("no-ops when no .c__rv-main is in the document", async () => {
    const { bus } = makeSSE();
    const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
    mountSignals({ store });
    const body = baseAggregate();
    body.lgtms = [lgtm("erin", 1)];
    // Must not throw with no pane mounted.
    await save(store, body, '"v2"');
    await new Promise((r) => setTimeout(r, 0));
  });
});

describe("ReviewSignals — page refresh", () => {
  it("asks the server-rendered header and stack to refresh on stack events, not comments", async () => {
    let refreshes = 0;
    const onEvent = () => refreshes++;
    document.body.addEventListener("gs-review-page-changed", onEvent);
    try {
      const { bus, fire } = makeSSE();
      const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
      mountSignals({ store, sse: bus });
      fire(reviewTopic, { event: "comment.created", data: {} });
      await new Promise((r) => setTimeout(r, 350));
      expect(refreshes).toBe(0);

      // A sibling landing reaches this page on the branch topic.
      fire(branchTopic, { event: "review.landed", data: { review_id: "R4" } });
      await waitFor(() => expect(refreshes).toBe(1));
    } finally {
      document.body.removeEventListener("gs-review-page-changed", onEvent);
    }
  });
});

describe("ReviewSignals — rail refresh", () => {
  it("asks the server-rendered rail to refresh when the threads change, not on other changes", async () => {
    let refreshes = 0;
    const onEvent = () => refreshes++;
    document.body.addEventListener("gs-review-threads-changed", onEvent);
    try {
      const { bus } = makeSSE();
      const store = makeStore(() => Promise.reject(new Error("no fetch")), bus);
      mountSignals({ store });
      await save(store, baseAggregate(), '"v1"');
      expect(refreshes).toBe(0);

      const lgtmd = baseAggregate();
      lgtmd.lgtms = [lgtm("ana", 1)];
      await save(store, lgtmd, '"v2"');
      await new Promise((r) => setTimeout(r, 0));
      expect(refreshes).toBe(0);

      const commented = baseAggregate();
      commented.lgtms = [lgtm("ana", 1)];
      commented.comments = [
        {
          comment_id: "C1",
          review_id: "R5",
          author: ident("bob"),
          body: "nit",
          anchor: { kind: "review" },
          thread: { resolved: false },
          created_at: "2026-10-05T00:00:00Z",
          edited: false,
        },
      ];
      await save(store, commented, '"v3"');
      await waitFor(() => expect(refreshes).toBe(1));
    } finally {
      document.body.removeEventListener("gs-review-threads-changed", onEvent);
    }
  });
});
