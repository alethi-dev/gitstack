import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Composer } from "./composer";
import { emitDraftsPublished } from "../shared/draftBus";

const baseProps = () => ({
  ctx: { repo: "acme/foo", reviewId: "R5", patchset: 1 },
  patchsetNum: 3,
  anchor: {
    kind: "line" as const,
    file: "foo.go",
    start_line: 10,
    end_line: 10,
    commit_sha: "abc",
  },
  // Stands in for the viewer's store.mutate: runs send() and passes back
  // what would be saved.
  mutate: vi.fn((send: () => Promise<unknown>) => send()),
  onClose: vi.fn(),
});

const KEY = "gs:draft:v1:acme/foo:R5:3:compose:abc:foo.go:10-10";

beforeEach(() => {
  localStorage.clear();
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("Composer draft persistence", () => {
  it("debounce-saves the draft to localStorage as the user types", () => {
    vi.useFakeTimers();
    render(() => <Composer {...baseProps()} />);
    fireEvent.input(screen.getByTestId("composer-body"), {
      target: { value: "hello world" },
    });
    vi.advanceTimersByTime(200);
    expect(JSON.parse(localStorage.getItem(KEY)!).body).toBe("hello world");
    vi.useRealTimers();
  });

  it("loads an existing draft into the textarea on mount", () => {
    localStorage.setItem(
      KEY,
      JSON.stringify({
        key: KEY,
        kind: "compose",
        repo: "acme/foo",
        reviewId: "R5",
        patchsetNum: 3,
        anchor: baseProps().anchor,
        body: "from previous session",
        savedAt: 0,
      }),
    );
    render(() => <Composer {...baseProps()} />);
    expect((screen.getByTestId("composer-body") as HTMLTextAreaElement).value).toBe(
      "from previous session",
    );
  });
});

describe("Composer submit success (pessimistic)", () => {
  it("uses non-submit buttons so surrounding forms cannot navigate", () => {
    render(() => <Composer {...baseProps()} />);
    expect(screen.getByTestId("composer-cancel")).toHaveAttribute("type", "button");
    expect(screen.getByTestId("composer-submit")).toHaveAttribute("type", "button");
  });

  it("saves the server's aggregate, clears the draft, closes", async () => {
    const props = baseProps();
    const agg = { review_id: "R5", comments: [{ comment_id: "c_new", body: "hi" }] };
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(JSON.stringify(agg), {
            status: 200,
            headers: { ETag: "v3", "content-type": "application/json" },
          }),
      ),
    );

    render(() => <Composer {...props} />);
    fireEvent.input(screen.getByTestId("composer-body"), {
      target: { value: "submit me" },
    });
    fireEvent.click(screen.getByTestId("composer-submit"));

    await waitFor(() => expect(props.onClose).toHaveBeenCalled());
    await expect(props.mutate.mock.results[0].value).resolves.toEqual({ body: agg, etag: "v3" });
    expect(localStorage.getItem(KEY)).toBeNull();
  });
});

describe("Composer publish-all", () => {
  it("closes itself when its draft is published in a batch", () => {
    const props = baseProps();
    render(() => <Composer {...props} />);
    emitDraftsPublished("acme/foo", "R5", [KEY]);
    expect(props.onClose).toHaveBeenCalled();
  });

  it("stays open when a batch publishes a different draft", () => {
    const props = baseProps();
    render(() => <Composer {...props} />);
    emitDraftsPublished("acme/foo", "R5", ["gs:draft:v1:acme/foo:R5:3:compose:zzz:other.go:1-1"]);
    expect(props.onClose).not.toHaveBeenCalled();
  });
});

describe("Composer submit failure", () => {
  it("preserves the draft, surfaces the error message, does not close", async () => {
    const props = baseProps();
    localStorage.setItem(
      KEY,
      JSON.stringify({
        key: KEY,
        kind: "compose",
        repo: "acme/foo",
        reviewId: "R5",
        patchsetNum: 3,
        anchor: props.anchor,
        body: "will fail",
        savedAt: 0,
      }),
    );
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(JSON.stringify({ error: { code: "forbidden", message: "no write perm" } }), {
            status: 403,
            headers: { "content-type": "application/json" },
          }),
      ),
    );

    render(() => <Composer {...props} />);
    fireEvent.click(screen.getByTestId("composer-submit"));

    await screen.findByText(/no write perm/);
    expect(localStorage.getItem(KEY)).not.toBeNull();
    expect(props.onClose).not.toHaveBeenCalled();
    await expect(props.mutate.mock.results[0].value).rejects.toMatchObject({ status: 403 });
  });
});
