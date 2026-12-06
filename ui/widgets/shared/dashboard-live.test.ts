import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
// The page script under test is plain served JS (ui/static/dashboard-live.js),
// not a module: load its source and run it once against jsdom.
import src from "../../static/dashboard-live.js?raw";

type Live = {
  matches: (name: string, data: unknown, row: Element) => boolean;
  onEvent: (name: string, e: { data: string }) => void;
  refresh: () => void;
  moveCounts: (before: Record<string, string[]>) => void;
};

const live = (): Live =>
  (window as unknown as { gitstackDashboardLive: Live }).gitstackDashboardLive;
const ajax = vi.fn();

// The Reviews region as dashboard_reviews.templ renders it, reduced to what
// the script reads: two rows of alice/pay and one of acme/web, the filter
// chips and the Reviews tab.
function renderReviews() {
  document.body.innerHTML = `
    <a data-dashboard-view-tab="Reviews"><span>Reviews</span><span class="bg-console-bg-3 text-console-ink-80">0</span></a>
    <div id="dashboard-review-filters">
      <a data-dashboard-review-filter="needs"><span>Needs you</span><span>0</span></a>
      <a data-dashboard-review-filter="mine"><span>Mine</span><span>2</span></a>
      <a data-dashboard-review-filter="waiting"><span>Waiting</span><span>2</span></a>
    </div>
    <div id="dashboard-reviews" data-dashboard-filter="open" data-dashboard-live="/api/v1/me/events"
         data-dashboard-rows-url="/-/dashboard/review-rows" data-dashboard-lead="alice/pay:auth">
      <div id="row-auth" data-dashboard-review="alice/pay:auth" data-dashboard-review-ids="R1 R2"
           data-dashboard-review-tips="aaa bbb" data-dashboard-review-in="mine waiting open"></div>
      <div id="row-docs" data-dashboard-review="alice/pay:docs" data-dashboard-review-ids="R3"
           data-dashboard-review-tips="ccc" data-dashboard-review-in="mine waiting open"></div>
      <div id="row-web" data-dashboard-review="acme/web:auth" data-dashboard-review-ids="R1"
           data-dashboard-review-tips="bbb" data-dashboard-review-in="open"></div>
    </div>`;
}

// The Repositories region as dashboard.templ renders it, reduced to what
// the script reads: alice/pay with its base tip, a carried tip and a
// chip's tip, and acme/web.
function renderRepos() {
  document.body.innerHTML = `
    <div id="dashboard-repos" data-dashboard-live="/api/v1/me/events" data-dashboard-live-kind="repo"
         data-dashboard-rows-url="/-/dashboard/repo-rows">
      <div id="repo-pay" data-dashboard-repo="alice/pay" data-dashboard-repo-tips="main1 reviewed chip1"></div>
      <div id="repo-web" data-dashboard-repo="acme/web" data-dashboard-repo-tips="main2"></div>
    </div>`;
}

const row = (id: string) => document.getElementById(id)!;

describe("dashboard-live.js", () => {
  beforeAll(() => {
    (window as unknown as { htmx: unknown }).htmx = { ajax };
    new Function(src)();
  });

  beforeEach(() => {
    ajax.mockReset();
    ajax.mockReturnValue(Promise.resolve());
    renderReviews();
  });

  it("matches a check on a row's tip in the event's repo only", () => {
    const ev = { commit_shas: ["bbb"], topics: ["repo:alice/pay"] };
    expect(live().matches("checks.updated", ev, row("row-auth"))).toBe(true);
    expect(live().matches("checks.updated", ev, row("row-docs"))).toBe(false);
    // Same commit, other repo: the event's topic says whose it is.
    expect(live().matches("checks.updated", ev, row("row-web"))).toBe(false);
  });

  it("matches a review event by review id or branch", () => {
    const lgtm = { review_id: "R3", topics: ["repo:alice/pay"] };
    expect(live().matches("lgtm.given", lgtm, row("row-docs"))).toBe(true);
    expect(live().matches("lgtm.given", lgtm, row("row-auth"))).toBe(false);
    const stack = { branch: "auth", topics: ["repo:alice/pay"] };
    expect(live().matches("review.stack_changed", stack, row("row-auth"))).toBe(true);
    expect(live().matches("review.stack_changed", stack, row("row-web"))).toBe(false);
    const ready = { newly_ready: ["R2"], topics: ["repo:alice/pay"] };
    expect(live().matches("stack.ready_line", ready, row("row-auth"))).toBe(true);
  });

  it("fetches just the matched rows, with the page's filter and lead", async () => {
    live().onEvent("checks.updated", {
      data: JSON.stringify({ commit_shas: ["bbb"], topics: ["repo:alice/pay"] }),
    });
    live().refresh();
    expect(ajax).toHaveBeenCalledTimes(1);
    const [verb, url, ctx] = ajax.mock.calls[0];
    expect(verb).toBe("GET");
    const u = new URL(url, "http://x");
    expect(u.pathname).toBe("/-/dashboard/review-rows");
    expect(u.searchParams.getAll("s")).toEqual(["alice/pay:auth"]);
    expect(u.searchParams.get("filter")).toBe("open");
    expect(u.searchParams.get("lead")).toBe("alice/pay:auth");
    expect(ctx).toMatchObject({ swap: "none" });
    // Nothing queued is fetched again.
    live().refresh();
    expect(ajax).toHaveBeenCalledTimes(1);
  });

  it("leaves the lead out when its row is not fetched", () => {
    live().onEvent("lgtm.given", {
      data: JSON.stringify({ review_id: "R3", topics: ["repo:alice/pay"] }),
    });
    live().refresh();
    const u = new URL(ajax.mock.calls[0][1], "http://x");
    expect(u.searchParams.getAll("s")).toEqual(["alice/pay:docs"]);
    expect(u.searchParams.has("lead")).toBe(false);
  });

  it("moves the chips' and the tab's counts with a redrawn row", () => {
    row("row-auth").setAttribute("data-dashboard-review-in", "needs mine open");
    live().moveCounts({ "row-auth": ["mine", "waiting", "open"] });
    const count = (k: string) =>
      document.querySelector(`[data-dashboard-review-filter="${k}"]`)!.lastElementChild!
        .textContent;
    expect(count("needs")).toBe("1");
    expect(count("mine")).toBe("2");
    expect(count("waiting")).toBe("1");
    const badge = document.querySelector('[data-dashboard-view-tab="Reviews"]')!.lastElementChild!;
    expect(badge.textContent).toBe("1");
    expect(badge.classList.contains("bg-console-blue")).toBe(true);
    expect(badge.classList.contains("bg-console-bg-3")).toBe(false);
  });

  describe("Repositories rows", () => {
    beforeEach(() => {
      // Settle any redraw an earlier test left under way.
      return Promise.resolve().then(renderRepos);
    });

    it("matches a check on a row's base, carried or chip tip in its repo only", () => {
      const ev = (sha: string, repo = "alice/pay") => ({
        commit_shas: [sha],
        topics: [`repo:${repo}`],
      });
      expect(live().matches("checks.updated", ev("main1"), row("repo-pay"))).toBe(true);
      expect(live().matches("checks.updated", ev("reviewed"), row("repo-pay"))).toBe(true);
      expect(live().matches("checks.updated", ev("chip1"), row("repo-pay"))).toBe(true);
      expect(live().matches("checks.updated", ev("other"), row("repo-pay"))).toBe(false);
      expect(live().matches("checks.updated", ev("main1", "acme/web"), row("repo-web"))).toBe(
        false,
      );
    });

    it("matches every review event of its repo", () => {
      const landed = { review_id: "R9", branch: "feat", topics: ["repo:alice/pay"] };
      expect(live().matches("review.landed", landed, row("repo-pay"))).toBe(true);
      expect(live().matches("review.landed", landed, row("repo-web"))).toBe(false);
    });

    it("fetches just the matched rows from the repo fragment", () => {
      live().onEvent("checks.updated", {
        data: JSON.stringify({ commit_shas: ["main1"], topics: ["repo:alice/pay"] }),
      });
      live().refresh();
      expect(ajax).toHaveBeenCalledTimes(1);
      const u = new URL(ajax.mock.calls[0][1], "http://x");
      expect(u.pathname).toBe("/-/dashboard/repo-rows");
      expect(u.searchParams.getAll("r")).toEqual(["alice/pay"]);
      expect(u.searchParams.has("filter")).toBe(false);
      expect(u.searchParams.has("s")).toBe(false);
    });

    it("refetches a row whose base moved while its redraw was under way", async () => {
      let finish: () => void = () => {};
      ajax.mockReturnValueOnce(new Promise<void>((r) => (finish = r)));
      live().onEvent("review.landed", {
        data: JSON.stringify({ review_id: "R9", topics: ["repo:alice/pay"] }),
      });
      live().refresh();
      expect(ajax).toHaveBeenCalledTimes(1);
      // The new base tip's first check, before the redraw names it.
      live().onEvent("checks.updated", {
        data: JSON.stringify({ commit_shas: ["main9"], topics: ["repo:alice/pay"] }),
      });
      finish();
      await Promise.resolve();
      await Promise.resolve();
      live().refresh();
      expect(ajax).toHaveBeenCalledTimes(2);
      expect(new URL(ajax.mock.calls[1][1], "http://x").searchParams.getAll("r")).toEqual([
        "alice/pay",
      ]);
      // Settled, an unknown commit matches nothing again.
      await Promise.resolve();
      await Promise.resolve();
      expect(
        live().matches(
          "checks.updated",
          { commit_shas: ["main9"], topics: ["repo:alice/pay"] },
          row("repo-pay"),
        ),
      ).toBe(false);
    });
  });
});
