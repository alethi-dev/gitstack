import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { mutations } from "./mutations";
import { _resetForTests } from "../shared/csrf";

const ctx = { repo: "acme/foo", reviewId: "R5", patchset: 2 };

function ok(body: unknown, etag = "v1") {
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

// eslint-disable-next-line @typescript-eslint/no-explicit-any
type Call = [string, any];

beforeEach(() => {
  document.head.innerHTML = '<meta name="csrf-token" content="tok123">';
  _resetForTests();
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("mutations transport", () => {
  it("attaches X-CSRF-Token and returns {body, etag} on 2xx", async () => {
    const agg = { review_id: "R5", comments: [] };
    const f = vi.fn(async () => ok(agg, "v9"));
    vi.stubGlobal("fetch", f);
    const res = await mutations.resolveThread(ctx, "01ROOT");
    expect(res.body).toEqual(agg);
    expect(res.etag).toBe("v9");
    const [url, init] = f.mock.calls[0] as unknown as Call;
    expect(url).toBe("/api/v1/repos/acme/foo/threads/01ROOT/resolve?review_id=R5&view_patchset=2");
    expect(init.method).toBe("POST");
    expect(init.headers["X-CSRF-Token"]).toBe("tok123");
  });

  it("throws a flat ApiError (code/message/status) on 4xx", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => errResp(403, "forbidden", "nope")),
    );
    await expect(mutations.editComment(ctx, "01C", "x")).rejects.toMatchObject({
      code: "forbidden",
      message: "nope",
      status: 403,
    });
  });
});

describe("mutations request bodies", () => {
  it("composeComment posts a comment_created op envelope to /submit", async () => {
    const f = vi.fn(async () => ok({}, "v1"));
    vi.stubGlobal("fetch", f);
    const anchor = {
      kind: "line",
      file: "foo.go",
      start_line: 10,
      end_line: 10,
      commit_sha: "abc",
    } as const;
    await mutations.composeComment(ctx, anchor, "hello");
    const [url, init] = f.mock.calls[0] as unknown as Call;
    expect(url).toBe("/api/v1/repos/acme/foo/reviews/R5/submit?view_patchset=2");
    expect(JSON.parse(init.body)).toEqual({
      ops: [{ op: "comment_created", anchor, body: "hello" }],
    });
  });

  it("replyToThread posts {body} to the reply route", async () => {
    const f = vi.fn(async () => ok({}, "v1"));
    vi.stubGlobal("fetch", f);
    await mutations.replyToThread(ctx, "01ROOT", "thanks");
    const [url, init] = f.mock.calls[0] as unknown as Call;
    expect(url).toBe("/api/v1/repos/acme/foo/threads/01ROOT/reply?review_id=R5&view_patchset=2");
    expect(JSON.parse(init.body)).toEqual({ body: "thanks" });
  });

  it("editComment posts {body}", async () => {
    const f = vi.fn(async () => ok({}, "v1"));
    vi.stubGlobal("fetch", f);
    await mutations.editComment(ctx, "01C", "edited");
    expect(JSON.parse((f.mock.calls[0] as unknown as Call)[1].body)).toEqual({ body: "edited" });
  });

  it("deleteComment posts an empty object (server ignores body)", async () => {
    const f = vi.fn(async () => ok({}, "v1"));
    vi.stubGlobal("fetch", f);
    await mutations.deleteComment(ctx, "01C");
    const [url, init] = f.mock.calls[0] as unknown as Call;
    expect(url).toBe("/api/v1/repos/acme/foo/comments/01C/delete?review_id=R5&view_patchset=2");
    expect(JSON.parse(init.body)).toEqual({});
  });

  it("unresolveThread posts {} to the unresolve route", async () => {
    const f = vi.fn(async () => ok({}, "v1"));
    vi.stubGlobal("fetch", f);
    await mutations.unresolveThread(ctx, "01ROOT");
    const [url, init] = f.mock.calls[0] as unknown as Call;
    expect(url).toBe(
      "/api/v1/repos/acme/foo/threads/01ROOT/unresolve?review_id=R5&view_patchset=2",
    );
    expect(JSON.parse(init.body)).toEqual({});
  });
});
