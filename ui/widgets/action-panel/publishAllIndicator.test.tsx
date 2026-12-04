import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PublishAllIndicator } from "./publishAllIndicator";
import { flush, keyForReply, resetDraftIndex, save } from "../shared/drafts";
import { emitDraftChanged } from "../shared/draftBus";

const ctx = { repo: "acme/foo", reviewId: "R5", patchset: 3 };

function seedReply(id: string, body = "hi") {
  const key = keyForReply("acme/foo", "R5", 3, id);
  localStorage.setItem(
    key,
    JSON.stringify({
      key,
      kind: "reply",
      repo: "acme/foo",
      reviewId: "R5",
      patchsetNum: 3,
      replyToCommentId: id,
      body,
      savedAt: 0,
    }),
  );
  return key;
}

beforeEach(() => {
  localStorage.clear();
  resetDraftIndex();
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("PublishAllIndicator count", () => {
  it("hides itself when there are zero drafts", () => {
    render(() => <PublishAllIndicator ctx={ctx} patchsetNum={3} />);
    expect(screen.queryByTestId("publish-all")).toBeNull();
  });

  it("renders the draft count", () => {
    seedReply("c1");
    seedReply("c2");
    render(() => <PublishAllIndicator ctx={ctx} patchsetNum={3} />);
    expect(screen.getByTestId("publish-all-count").textContent).toContain("2");
  });

  it("carries a compact label for a crowded bar and keeps the full one accessible", () => {
    seedReply("c1");
    seedReply("c2");
    render(() => <PublishAllIndicator ctx={ctx} patchsetNum={3} />);
    const button = screen.getByTestId("publish-all-button");
    // review-bar.css shows one of these per width step: the long form when
    // the bar is wide, "Publish 2" once it is not.
    expect(button.querySelector(".bw-wide")?.textContent).toBe("Publish all drafts");
    expect(button.querySelector(".bw-compact")?.textContent).toBe("Publish 2");
    expect(screen.getByTestId("publish-all-count").classList.contains("bw-wide")).toBe(true);
    expect(button.getAttribute("aria-label")).toBe("Publish all 2 pending drafts");
    expect(button.getAttribute("title")).toBe("Publish all 2 pending drafts");
  });

  it("re-counts on a draftBus event", () => {
    render(() => <PublishAllIndicator ctx={ctx} patchsetNum={3} />);
    expect(screen.queryByTestId("publish-all")).toBeNull();
    const key = keyForReply("acme/foo", "R5", 3, "c1");
    save(key, {
      key,
      kind: "reply",
      repo: "acme/foo",
      reviewId: "R5",
      patchsetNum: 3,
      replyToCommentId: "c1",
      body: "hi",
      savedAt: 0,
    });
    flush(); // persists and emits draftChanged
    expect(screen.getByTestId("publish-all-count").textContent).toContain("1");
    emitDraftChanged("acme/foo", "R5");
    expect(screen.getByTestId("publish-all-count").textContent).toContain("1");
  });
});

describe("PublishAllIndicator click", () => {
  it("submits every reply draft and clears the successful ones", async () => {
    const k1 = seedReply("c1", "first");
    const k2 = seedReply("c2", "second");
    const fetchMock = vi.fn(
      async () =>
        new Response(JSON.stringify({ review_id: "R5", comments: [] }), {
          status: 200,
          headers: { ETag: "vP", "content-type": "application/json" },
        }),
    );
    vi.stubGlobal("fetch", fetchMock);

    render(() => <PublishAllIndicator ctx={ctx} patchsetNum={3} />);
    fireEvent.click(screen.getByTestId("publish-all-button"));

    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
    await waitFor(() => {
      expect(localStorage.getItem(k1)).toBeNull();
      expect(localStorage.getItem(k2)).toBeNull();
    });
  });

  it("keeps failed drafts and surfaces the per-draft error", async () => {
    const kOk = seedReply("c_ok", "ok");
    const kBad = seedReply("c_bad", "bad");
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        if (String(url).includes("c_bad")) {
          return new Response(
            JSON.stringify({ error: { code: "forbidden", message: "thread bad" } }),
            {
              status: 403,
              headers: { "content-type": "application/json" },
            },
          );
        }
        return new Response(JSON.stringify({ review_id: "R5", comments: [] }), {
          status: 200,
          headers: { ETag: "vP", "content-type": "application/json" },
        });
      }),
    );

    render(() => <PublishAllIndicator ctx={ctx} patchsetNum={3} />);
    fireEvent.click(screen.getByTestId("publish-all-button"));

    await screen.findByText(/thread bad/);
    expect(screen.getByTestId("publish-all-failures").textContent).toContain("Reply draft");
    expect(screen.getByTestId("publish-all-failures").textContent).not.toContain(kBad);
    expect(localStorage.getItem(kOk)).toBeNull();
    expect(localStorage.getItem(kBad)).not.toBeNull();
  });
});
