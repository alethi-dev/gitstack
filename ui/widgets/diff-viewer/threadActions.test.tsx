import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ThreadActions } from "./threadActions";

const ctx = { repo: "acme/foo", reviewId: "R5", patchset: 1 };
const capsBoth = { resolvable_thread_ids: ["01ROOT"], reopenable_thread_ids: ["01ROOT"] };
const capsNone = { resolvable_thread_ids: [] };

function okResp(etag = "v7") {
  return new Response(JSON.stringify({ review_id: "R5", comments: [] }), {
    status: 200,
    headers: { ETag: etag, "content-type": "application/json" },
  });
}
function errResp() {
  return new Response(JSON.stringify({ error: { code: "forbidden", message: "no perm" } }), {
    status: 403,
    headers: { "content-type": "application/json" },
  });
}

type Call = [string, { body: string }];

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("ThreadActions visibility", () => {
  it("hides the resolve button when capabilities deny", () => {
    render(() => (
      <ThreadActions
        ctx={ctx}
        rootCommentId="01ROOT"
        thread={{ resolved: false }}
        caps={capsNone}
        mutate={vi.fn((send: () => Promise<unknown>) => send())}
      />
    ));
    expect(screen.queryByTestId("thread-resolve-toggle")).toBeNull();
  });

  it("shows only the resolve button when capabilities allow", () => {
    render(() => (
      <ThreadActions
        ctx={ctx}
        rootCommentId="01ROOT"
        thread={{ resolved: false }}
        caps={capsBoth}
        mutate={vi.fn((send: () => Promise<unknown>) => send())}
      />
    ));
    expect(screen.queryByTestId("thread-resolve-toggle")).toBeTruthy();
    expect(screen.queryByTestId("thread-address-toggle")).toBeNull();
  });
});

describe("ThreadActions resolve (optimistic)", () => {
  it("flips the label immediately, POSTs resolve, saves the aggregate", async () => {
    const mutate = vi.fn((send: () => Promise<unknown>) => send());
    const f = vi.fn(async () => okResp());
    vi.stubGlobal("fetch", f);
    render(() => (
      <ThreadActions
        ctx={ctx}
        rootCommentId="01ROOT"
        thread={{ resolved: false }}
        caps={capsBoth}
        mutate={mutate}
      />
    ));
    fireEvent.click(screen.getByTestId("thread-resolve-toggle"));
    // Optimistic: label flips before the fetch resolves.
    expect(screen.getByTestId("thread-resolve-toggle").textContent).toContain("Reopen");
    await waitFor(() => {
      expect((f.mock.calls[0] as unknown as Call)[0]).toBe(
        "/api/v1/repos/acme/foo/threads/01ROOT/resolve?review_id=R5&view_patchset=1",
      );
      expect(mutate).toHaveBeenCalled();
    });
  });

  it("offers Reopen on a resolved thread only when reopenable", () => {
    render(() => (
      <ThreadActions
        ctx={ctx}
        rootCommentId="01ROOT"
        thread={{ resolved: true }}
        caps={{ resolvable_thread_ids: ["01ROOT"] }}
        mutate={vi.fn((send: () => Promise<unknown>) => send())}
      />
    ));
    expect(screen.queryByTestId("thread-resolve-toggle")).toBeNull();
  });

  it("when already resolved, Reopen POSTs unresolve", async () => {
    const f = vi.fn(async () => okResp("v8"));
    vi.stubGlobal("fetch", f);
    render(() => (
      <ThreadActions
        ctx={ctx}
        rootCommentId="01ROOT"
        thread={{ resolved: true }}
        caps={capsBoth}
        mutate={vi.fn((send: () => Promise<unknown>) => send())}
      />
    ));
    expect(screen.getByTestId("thread-resolve-toggle").textContent).toBe("Reopen");
    fireEvent.click(screen.getByTestId("thread-resolve-toggle"));
    await waitFor(() => {
      expect((f.mock.calls[0] as unknown as Call)[0]).toBe(
        "/api/v1/repos/acme/foo/threads/01ROOT/unresolve?review_id=R5&view_patchset=1",
      );
    });
  });

  it("rolls back the label and shows the error on failure", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => errResp()),
    );
    render(() => (
      <ThreadActions
        ctx={ctx}
        rootCommentId="01ROOT"
        thread={{ resolved: false }}
        caps={capsBoth}
        mutate={vi.fn((send: () => Promise<unknown>) => send())}
      />
    ));
    fireEvent.click(screen.getByTestId("thread-resolve-toggle"));
    await screen.findByText(/no perm/);
    // Reverted to the original label.
    expect(screen.getByTestId("thread-resolve-toggle").textContent).toContain("Resolve");
    expect(screen.getByTestId("thread-resolve-toggle").textContent).not.toContain("Reopen");
  });
});
