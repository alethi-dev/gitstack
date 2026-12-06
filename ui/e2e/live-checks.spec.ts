import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// The repo home follows its checks live (stacks.js): a builder reports a
// check on main's tip running, then passed, then failed, and the ref bar's
// CI button follows each without a reload. The checks list the viewer
// opened stays open across a redraw, which waits while the pointer is on
// it. The harness's /_e2e/check records the check and announces it on the
// repo's event stream, as the server does for a builder's report.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "tester/demo";

test.describe("live checks", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("the repo home's CI button follows a check without a reload", async ({ page }) => {
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));

    const stream = page.waitForResponse((r) => r.url().includes(`/${REPO}/events?repo=1`));
    await page.goto(`${BASE}/${REPO}`, { waitUntil: "domcontentloaded" });
    await stream;
    const href = await page.locator(".c__rp-refbar-sha").getAttribute("href");
    const sha = href?.split("/commit/")[1] ?? "";
    expect(sha).toMatch(/^[0-9a-f]{40}$/);
    // A reload would drop this.
    await page.evaluate(() => ((window as unknown as { gsLiveMark: number }).gsLiveMark = 1));

    const report = async (outcome: string) => {
      const res = await page.request.post(`${BASE}/_e2e/check`, { form: { sha, outcome } });
      expect(res.status()).toBe(204);
    };
    const button = page.locator('[data-testid="repo-branch-checks"]');

    await report("running");
    await expect(button).toHaveAttribute("data-branch-checks", "pending");
    await report("pass");
    await expect(button).toHaveAttribute("data-branch-checks", "success");

    // Open the list, then report a failure while the pointer is on it:
    // the redraw waits, then keeps the list open.
    await button.locator("summary").click();
    await expect(button.locator('[data-branch-check="pass"]')).toBeVisible();
    await report("fail");
    await page.waitForTimeout(1500);
    await expect(button).toHaveAttribute("data-branch-checks", "success");
    await page.mouse.move(5, 5);
    await expect(button).toHaveAttribute("data-branch-checks", "failure");
    await expect(button).toHaveAttribute("open", "");
    await expect(button.locator('[data-branch-check="fail"]')).toBeVisible();

    expect(
      await page.evaluate(() => (window as unknown as { gsLiveMark?: number }).gsLiveMark),
    ).toBe(1);
    expect(errors).toEqual([]);
  });
});
