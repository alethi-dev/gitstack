import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Reply } from "./reply";
import { emitDraftsPublished } from "../shared/draftBus";

const baseProps = () => ({
  ctx: { repo: "acme/foo", reviewId: "R5", patchset: 1 },
  patchsetNum: 3,
  rootCommentId: "01ROOT",
  mutate: vi.fn((send: () => Promise<unknown>) => send()),
  onClose: vi.fn(),
});

const KEY = "gs:draft:v1:acme/foo:R5:3:reply:01ROOT";

beforeEach(() => {
  localStorage.clear();
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("Reply publish-all", () => {
  it("closes itself when its draft is published in a batch", () => {
    const props = baseProps();
    render(() => <Reply {...props} />);
    emitDraftsPublished("acme/foo", "R5", [KEY]);
    expect(props.onClose).toHaveBeenCalled();
  });

  it("stays open when a batch publishes a different draft", () => {
    const props = baseProps();
    render(() => <Reply {...props} />);
    emitDraftsPublished("acme/foo", "R5", ["gs:draft:v1:acme/foo:R5:3:reply:01OTHER"]);
    expect(props.onClose).not.toHaveBeenCalled();
  });
});

describe("Reply draft persistence", () => {
  it("debounce-saves the draft as the user types", () => {
    vi.useFakeTimers();
    render(() => <Reply {...baseProps()} />);
    fireEvent.input(screen.getByTestId("reply-body"), { target: { value: "thanks" } });
    vi.advanceTimersByTime(200);
    expect(JSON.parse(localStorage.getItem(KEY)!).body).toBe("thanks");
    vi.useRealTimers();
  });

  it("hydrates an existing draft on mount", () => {
    localStorage.setItem(
      KEY,
      JSON.stringify({
        key: KEY,
        kind: "reply",
        repo: "acme/foo",
        reviewId: "R5",
        patchsetNum: 3,
        replyToCommentId: "01ROOT",
        body: "earlier",
        savedAt: 0,
      }),
    );
    render(() => <Reply {...baseProps()} />);
    expect((screen.getByTestId("reply-body") as HTMLTextAreaElement).value).toBe("earlier");
  });
});

describe("Reply submit success", () => {
  it("uses non-submit buttons so surrounding forms cannot navigate", () => {
    render(() => <Reply {...baseProps()} />);
    expect(screen.getByTestId("reply-cancel")).toHaveAttribute("type", "button");
    expect(screen.getByTestId("reply-submit")).toHaveAttribute("type", "button");
  });

  it("saves the server's aggregate, clears the draft, closes", async () => {
    const props = baseProps();
    const agg = { review_id: "R5", comments: [] };
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(JSON.stringify(agg), {
            status: 200,
            headers: { ETag: "v4", "content-type": "application/json" },
          }),
      ),
    );
    render(() => <Reply {...props} />);
    fireEvent.input(screen.getByTestId("reply-body"), { target: { value: "ok" } });
    fireEvent.click(screen.getByTestId("reply-submit"));

    await waitFor(() => expect(props.onClose).toHaveBeenCalled());
    await expect(props.mutate.mock.results[0].value).resolves.toEqual({ body: agg, etag: "v4" });
    expect(localStorage.getItem(KEY)).toBeNull();
  });
});

describe("Reply cancel", () => {
  it("clears the local draft and closes", () => {
    const props = baseProps();
    localStorage.setItem(
      KEY,
      JSON.stringify({
        key: KEY,
        kind: "reply",
        repo: "acme/foo",
        reviewId: "R5",
        patchsetNum: 3,
        replyToCommentId: "01ROOT",
        body: "never mind",
        savedAt: 0,
      }),
    );
    render(() => <Reply {...props} />);
    fireEvent.click(screen.getByTestId("reply-cancel"));
    expect(localStorage.getItem(KEY)).toBeNull();
    expect(props.onClose).toHaveBeenCalled();
  });
});

describe("Reply submit override (PR-synced)", () => {
  it("calls onSubmitOverride with the body and skips the native mutation", async () => {
    const spy = vi.fn().mockResolvedValue(undefined);
    const onClose = vi.fn();
    render(() => <Reply {...baseProps()} onSubmitOverride={spy} onClose={onClose} />);
    fireEvent.input(screen.getByTestId("reply-body"), { target: { value: "on it" } });
    fireEvent.click(screen.getByTestId("reply-submit"));
    await waitFor(() => expect(spy).toHaveBeenCalledWith("on it"));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });
});

describe("Reply submit failure", () => {
  it("preserves the draft and shows the error", async () => {
    const props = baseProps();
    localStorage.setItem(
      KEY,
      JSON.stringify({
        key: KEY,
        kind: "reply",
        repo: "acme/foo",
        reviewId: "R5",
        patchsetNum: 3,
        replyToCommentId: "01ROOT",
        body: "fail",
        savedAt: 0,
      }),
    );
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({ error: { code: "thread_locked", message: "thread is locked" } }),
            {
              status: 409,
              headers: { "content-type": "application/json" },
            },
          ),
      ),
    );
    render(() => <Reply {...props} />);
    fireEvent.click(screen.getByTestId("reply-submit"));

    await screen.findByText(/thread is locked/);
    expect(localStorage.getItem(KEY)).not.toBeNull();
    expect(props.onClose).not.toHaveBeenCalled();
  });
});

describe("Reply Write / Preview tabs", () => {
  it("previews through the preview endpoint and submits from the Preview tab", async () => {
    const fetchMock = vi.fn(async (url: string) =>
      url === "/api/v1/markdown/preview"
        ? new Response(JSON.stringify({ html: "<p><code>x</code></p>" }), { status: 200 })
        : new Response(JSON.stringify({ review_id: "R5", comments: [] }), { status: 200 }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const props = baseProps();
    render(() => <Reply {...props} />);
    fireEvent.input(screen.getByTestId("reply-body"), { target: { value: "`x`" } });
    fireEvent.click(screen.getByTestId("md-tab-preview"));
    await waitFor(() =>
      expect(screen.getByTestId("md-preview").querySelector("code")?.textContent).toBe("x"),
    );
    const previewCall = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(JSON.parse(previewCall[1].body as string)).toEqual({ body: "`x`" });
    expect(screen.getByText("Markdown supported")).toBeTruthy();

    fireEvent.click(screen.getByTestId("reply-submit"));
    await waitFor(() => expect(props.onClose).toHaveBeenCalled());
    const replyCall = fetchMock.mock.calls[1] as unknown as [string, RequestInit];
    expect(replyCall[0]).toContain("/threads/01ROOT/reply");
    expect(JSON.parse(replyCall[1].body as string).body).toBe("`x`");
  });
});
