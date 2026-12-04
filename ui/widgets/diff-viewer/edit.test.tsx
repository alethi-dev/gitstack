import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EditDelete } from "./edit";
import { createThreadUIState } from "./threadState";
import type { CommentForEdit } from "./edit";
import type { Capabilities } from "../shared/api-types";
import type { MutationResult, SaveMutation } from "./mutations";

const ctx = { repo: "acme/foo", reviewId: "R5", patchset: 1 };
const comment = { comment_id: "01MINE", body: "original" };
const fullCaps = { editable_comment_ids: ["01MINE"], deletable_comment_ids: ["01MINE"] };
const noCaps = { editable_comment_ids: [], deletable_comment_ids: [] };

function okResp(body: unknown, etag: string) {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { ETag: etag, "content-type": "application/json" },
  });
}
function errResp(status: number, code: string, message: string) {
  return new Response(JSON.stringify({ error: { code, message } }), {
    status,
    headers: { "content-type": "application/json" },
  });
}

beforeEach(() => {});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

// EditDelete is controlled: the DiffViewer owns which comment is being edited
// and the in-progress text. Edit pairs it with its own state instance so these
// tests read as the single-comment case they are.
// Stands in for the viewer's store.mutate: runs send() and passes back what
// would be saved.
const save = () =>
  vi.fn((send: () => Promise<MutationResult> | Promise<unknown>, _result?: "refresh") =>
    send(),
  ) as unknown as SaveMutation & ReturnType<typeof vi.fn>;

function Edit(props: {
  ctx: { repo: string; reviewId: string; patchset: number };
  comment: CommentForEdit;
  caps: Partial<Capabilities>;
  mutate: SaveMutation;
}) {
  const ui = createThreadUIState(() => []);
  return (
    <EditDelete
      ctx={props.ctx}
      comment={props.comment}
      caps={props.caps}
      ui={ui}
      mutate={props.mutate}
    />
  );
}

describe("EditDelete capability gating", () => {
  it("renders edit button only when editable", () => {
    render(() => <Edit ctx={ctx} comment={comment} caps={fullCaps} mutate={save()} />);
    expect(screen.queryByTestId("comment-edit")).toBeTruthy();
    cleanup();
    render(() => <Edit ctx={ctx} comment={comment} caps={noCaps} mutate={save()} />);
    expect(screen.queryByTestId("comment-edit")).toBeNull();
  });

  it("renders delete button only when deletable", () => {
    render(() => <Edit ctx={ctx} comment={comment} caps={fullCaps} mutate={save()} />);
    expect(screen.queryByTestId("comment-delete")).toBeTruthy();
    cleanup();
    render(() => <Edit ctx={ctx} comment={comment} caps={noCaps} mutate={save()} />);
    expect(screen.queryByTestId("comment-delete")).toBeNull();
  });
});

describe("EditDelete edit flow", () => {
  it("prefills from raw body, submits, saves the aggregate, closes the form", async () => {
    const mutate = save();
    const agg = { review_id: "R5", comments: [{ comment_id: "01MINE", body: "edited" }] };
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => okResp(agg, "v5")),
    );

    render(() => <Edit ctx={ctx} comment={comment} caps={fullCaps} mutate={mutate} />);
    fireEvent.click(screen.getByTestId("comment-edit"));
    expect((screen.getByTestId("edit-body") as HTMLTextAreaElement).value).toBe("original");
    fireEvent.input(screen.getByTestId("edit-body"), { target: { value: "edited" } });
    fireEvent.click(screen.getByTestId("edit-submit"));

    await waitFor(() => expect(mutate).toHaveBeenCalled());
    await expect(mutate.mock.results[0].value).resolves.toEqual({ body: agg, etag: "v5" });
    expect(screen.queryByTestId("edit-body")).toBeNull();
  });

  it("surfaces the error and keeps the edit form open on failure", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => errResp(403, "forbidden", "not your comment")),
    );
    render(() => <Edit ctx={ctx} comment={comment} caps={fullCaps} mutate={save()} />);
    fireEvent.click(screen.getByTestId("comment-edit"));
    fireEvent.input(screen.getByTestId("edit-body"), { target: { value: "bad" } });
    fireEvent.click(screen.getByTestId("edit-submit"));
    await screen.findByText(/not your comment/);
    expect(screen.queryByTestId("edit-body")).toBeTruthy();
  });
});

describe("EditDelete delete flow", () => {
  it("submits delete after confirm and saves the aggregate", async () => {
    const mutate = save();
    const agg = { review_id: "R5", comments: [] };
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => okResp(agg, "v6")),
    );
    vi.stubGlobal(
      "gsConfirm",
      vi.fn(async () => true),
    );

    render(() => <Edit ctx={ctx} comment={comment} caps={fullCaps} mutate={mutate} />);
    fireEvent.click(screen.getByTestId("comment-delete"));
    await waitFor(() => expect(mutate).toHaveBeenCalled());
    await expect(mutate.mock.results[0].value).resolves.toEqual({ body: agg, etag: "v6" });
  });

  it("does nothing when confirm is cancelled", async () => {
    const f = vi.fn();
    vi.stubGlobal("fetch", f);
    vi.stubGlobal(
      "gsConfirm",
      vi.fn(async () => false),
    );
    render(() => <Edit ctx={ctx} comment={comment} caps={fullCaps} mutate={save()} />);
    fireEvent.click(screen.getByTestId("comment-delete"));
    await new Promise((r) => setTimeout(r, 0));
    expect(f).not.toHaveBeenCalled();
  });

  it("surfaces the error on delete failure", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => errResp(500, "internal_error", "boom")),
    );
    vi.stubGlobal(
      "gsConfirm",
      vi.fn(async () => true),
    );
    render(() => <Edit ctx={ctx} comment={comment} caps={fullCaps} mutate={save()} />);
    fireEvent.click(screen.getByTestId("comment-delete"));
    await screen.findByText(/boom/);
  });
});

describe("EditDelete moderation", () => {
  const theirs = {
    comment_id: "01THEIRS",
    body: "spam",
    author: { ulid: "U-MAL", handle: "mallory" },
  };

  it("a maintainer hides someone else's comment, and shows a hidden one again", async () => {
    const fetchMock = vi.fn(async (_url: string, _init?: RequestInit) =>
      okResp({ review_id: "R5" }, '"e1"'),
    );
    vi.stubGlobal("fetch", fetchMock);
    const caps = { ...noCaps, can_hide_comments: true };
    const { unmount } = render(() => (
      <Edit ctx={ctx} comment={theirs} caps={caps} mutate={save()} />
    ));
    fireEvent.click(screen.getByTestId("comment-hide"));
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(String(fetchMock.mock.calls[0][0])).toContain("/comments/01THEIRS/hide?review_id=R5");
    unmount();
    render(() => (
      <Edit ctx={ctx} comment={{ ...theirs, hidden: true }} caps={caps} mutate={save()} />
    ));
    expect(screen.getByTestId("comment-hide").textContent).toBe("Unhide");
  });

  it("offers no Hide on the maintainer's own comment, nor to anyone else", () => {
    render(() => (
      <Edit
        ctx={ctx}
        comment={comment}
        caps={{ ...fullCaps, can_hide_comments: true }}
        mutate={save()}
      />
    ));
    expect(screen.queryByTestId("comment-hide")).toBeNull();
    cleanup();
    render(() => <Edit ctx={ctx} comment={theirs} caps={noCaps} mutate={save()} />);
    expect(screen.queryByTestId("comment-hide")).toBeNull();
    expect(screen.queryByTestId("comment-block")).toBeNull();
  });

  it("an owner blocks a blockable author after confirming, and the review refreshes", async () => {
    const fetchMock = vi.fn(async (_url: string, _init?: RequestInit) =>
      okResp({ review_id: "R5" }, '"e2"'),
    );
    vi.stubGlobal("fetch", fetchMock);
    (window as unknown as { gsConfirm: () => Promise<boolean> }).gsConfirm = () =>
      Promise.resolve(true);
    const mutate = save();
    render(() => (
      <Edit
        ctx={ctx}
        comment={theirs}
        caps={{ ...noCaps, blockable_authors: ["U-MAL"] }}
        mutate={mutate}
      />
    ));
    fireEvent.click(screen.getByTestId("comment-block"));
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/api/v1/repos/acme/foo/blocks");
    expect(init?.body).toBe(JSON.stringify({ user: "U-MAL" }));
    expect(mutate).toHaveBeenCalledWith(expect.any(Function), "refresh");
  });

  it("a blocked author's comment offers Unblock and no Hide", () => {
    render(() => (
      <Edit
        ctx={ctx}
        comment={{ ...theirs, hidden: true }}
        caps={{ ...noCaps, can_hide_comments: true, blocked_authors: ["U-MAL"] }}
        mutate={save()}
      />
    ));
    expect(screen.queryByTestId("comment-unblock")).not.toBeNull();
    expect(screen.queryByTestId("comment-hide")).toBeNull();
  });
});
