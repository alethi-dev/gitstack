import { afterEach, describe, expect, it, vi } from "vitest";
import type { Store } from "../shared/store";
import { createPRSync } from "./prSync";

const store = { refresh: () => Promise.resolve() } as unknown as Store;
const sync = () => createPRSync({ repo: "ns/name", reviewId: "R1", store });

function respond(res: () => Response) {
  vi.stubGlobal(
    "fetch",
    vi.fn(() => Promise.resolve(res())),
  );
}

describe("createPRSync write-back errors", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("rejects with the server's ApiError, not the raw JSON body", async () => {
    respond(
      () =>
        new Response(
          JSON.stringify({
            error: {
              code: "github_user_auth_required",
              message: "Connect GitHub",
              details: { auth_url: "/auth/github" },
            },
          }),
          { status: 403, headers: { "content-type": "application/json" } },
        ),
    );
    const want = { code: "github_user_auth_required", message: "Connect GitHub", status: 403 };
    const s = sync();
    await expect(s.prCommentSubmit("hi")).rejects.toMatchObject(want);
    await expect(s.prReplySubmit("c1", "hi")).rejects.toMatchObject(want);
    await expect(s.prInlineCommentSubmit("a.go", 3, "hi")).rejects.toMatchObject(want);
  });

  it("falls back to http_<status> for a body that is not JSON", async () => {
    respond(() => new Response("bad gateway", { status: 502 }));
    await expect(sync().prCommentSubmit("hi")).rejects.toMatchObject({
      code: "http_502",
      status: 502,
    });
  });
});
