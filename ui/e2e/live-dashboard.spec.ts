import { test, expect } from "@playwright/test";
import { requireEnv, requireServer } from "./harness";

// The dashboard's Reviews and Repositories rows follow their checks live
// (dashboard-live.js). Reviews:
// a builder reports the check "live" on olive's stack running, then passed,
// then failed. Her row's chip follows each, and the failure moves line two
// and the action too, without a reload, through row fragment requests only. wren's row in the same repo
// stays as it was. The harness's /_e2e/check records the check and
// announces it on the repo's event stream, as the server does for a
// builder's report; its policy.star requires "live".
//
// The harness in ui/e2e/e2e_test.go exports TEST_LIVE_SESSION (olive),
// TEST_LIVE_REPO (acme/live), TEST_LIVE_HOME_REPO (olive/home) and
// TEST_LIVE_GRANTED_REPO (wren/shared, which grants olive write).

const BASE = process.env.BASE_URL ?? "";

test.describe("live dashboard rows", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("a stack's row follows its checks without a reload", async ({ page, context }) => {
    const sid = requireEnv("TEST_LIVE_SESSION");
    const repo = requireEnv("TEST_LIVE_REPO");
    await context.addCookies([{ name: "gs_session", value: sid, url: BASE }]);
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const documents: string[] = [];
    const fragments: string[] = [];
    page.on("request", (r) => {
      if (r.resourceType() === "document") documents.push(r.url());
      if (r.url().includes("/-/dashboard/review-rows")) fragments.push(r.url());
    });

    const stream = page.waitForResponse((r) => r.url().endsWith("/api/v1/me/events"));
    // olive is reviewfixture.OwnerHandle; her home is her dashboard.
    await page.goto(`${BASE}/olive?view=reviews&filter=open`, { waitUntil: "domcontentloaded" });
    await stream;
    // A reload would drop this.
    await page.evaluate(() => ((window as unknown as { gsLiveMark: number }).gsLiveMark = 1));
    const loads = documents.length;

    const mine = page.locator(`[data-dashboard-review="${repo}:stack"]`);
    const theirs = page.locator(`[data-dashboard-review="${repo}:solo-1"]`);
    await expect(mine).toBeVisible();
    await expect(theirs).toBeVisible();
    const theirsBefore = await theirs.innerHTML();
    const tips = (await mine.getAttribute("data-dashboard-review-tips"))?.split(" ") ?? [];
    const sha = tips[tips.length - 1];
    expect(sha).toMatch(/^[0-9a-f]{40}$/);

    const chip = mine.getByTestId("dashboard-stack-status");
    const detail = mine.locator("[data-dashboard-review-detail]");
    const action = mine.locator("[data-dashboard-review-action]");
    const report = async (outcome: string) => {
      const res = await page.request.post(`${BASE}/_e2e/check`, { form: { repo, sha, outcome } });
      expect(res.status()).toBe(204);
    };
    // Off the table, so the redraw does not wait for the pointer.
    await page.mouse.move(2, 2);

    await report("running");
    await expect(chip).toHaveAttribute("data-ci", "running");

    await report("pass");
    await expect(chip).toHaveAttribute("data-ci", "passed");
    await expect(detail).not.toContainText("checks failed");
    await expect(action).not.toHaveText("View checks");

    // A failure on her own stack is hers to look at: line two names it and
    // the action goes to the checks.
    await report("fail");
    await expect(chip).toHaveAttribute("data-ci", "failing");
    await expect(detail).toContainText("checks failed on");
    await expect(action).toHaveText("View checks");

    // wren's row named none of the commits: never fetched, never swapped.
    expect(await theirs.innerHTML()).toBe(theirsBefore);
    expect(fragments.length).toBeGreaterThanOrEqual(3);
    for (const url of fragments) {
      expect(new URL(url).searchParams.getAll("s")).toEqual([`${repo}:stack`]);
    }
    expect(documents.length).toBe(loads);
    expect(
      await page.evaluate(() => (window as unknown as { gsLiveMark?: number }).gsLiveMark),
    ).toBe(1);
    expect(errors).toEqual([]);
  });

  // The Repositories view's rows follow their base branch's checks the
  // same way: main's CI goes running, then passed, then failed, and the
  // row's badge follows each through repo row fragment requests only. Her
  // own repo's row does, and so does the row of a repo in wren's namespace
  // that grants her write, tagged Collaborator.
  for (const [name, env] of [
    ["her own repo's row", "TEST_LIVE_HOME_REPO"],
    ["a granted repo's row", "TEST_LIVE_GRANTED_REPO"],
  ] as const) {
    test(`${name} follows its base branch's checks without a reload`, async ({ page, context }) => {
      const sid = requireEnv("TEST_LIVE_SESSION");
      const repo = requireEnv(env);
      await context.addCookies([{ name: "gs_session", value: sid, url: BASE }]);
      const errors: string[] = [];
      page.on("pageerror", (e) => errors.push(e.message));
      const documents: string[] = [];
      const fragments: string[] = [];
      page.on("request", (r) => {
        if (r.resourceType() === "document") documents.push(r.url());
        if (r.url().includes("/-/dashboard/repo-rows")) fragments.push(r.url());
      });

      const stream = page.waitForResponse((r) => r.url().endsWith("/api/v1/me/events"));
      await page.goto(`${BASE}/olive?view=repos`, { waitUntil: "domcontentloaded" });
      await stream;
      await page.evaluate(() => ((window as unknown as { gsLiveMark: number }).gsLiveMark = 1));
      const loads = documents.length;

      const row = page.locator(`[data-dashboard-repo="${repo}"]`);
      await expect(row).toBeVisible();
      await expect(row.locator("[data-dashboard-collaborator]")).toHaveCount(
        env === "TEST_LIVE_GRANTED_REPO" ? 1 : 0,
      );
      // The base branch's tip comes first.
      const sha = ((await row.getAttribute("data-dashboard-repo-tips")) ?? "").split(" ")[0];
      expect(sha).toMatch(/^[0-9a-f]{40}$/);
      const badge = row.locator("[data-dashboard-checks]");
      await expect(badge).toHaveCount(0);
      const report = async (outcome: string) => {
        const res = await page.request.post(`${BASE}/_e2e/check`, { form: { repo, sha, outcome } });
        expect(res.status()).toBe(204);
      };
      await page.mouse.move(2, 2);

      await report("running");
      await expect(badge).toHaveAttribute("data-dashboard-checks", "pending");
      await report("pass");
      await expect(badge).toHaveAttribute("data-dashboard-checks", "success");
      await report("fail");
      await expect(badge).toHaveAttribute("data-dashboard-checks", "failure");
      await expect(badge).toHaveAttribute("aria-label", /failing/);

      expect(fragments.length).toBeGreaterThanOrEqual(3);
      for (const url of fragments) {
        expect(new URL(url).searchParams.getAll("r")).toEqual([repo]);
      }
      expect(documents.length).toBe(loads);
      expect(
        await page.evaluate(() => (window as unknown as { gsLiveMark?: number }).gsLiveMark),
      ).toBe(1);
      expect(errors).toEqual([]);
    });
  }
});
