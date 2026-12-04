import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// A boosted navigation the page cancels must leave the body class alone.
// shell.js used to put the incoming page's body class on <body> as soon as
// the response arrived, before a later htmx:beforeSwap listener could still
// cancel the swap. The page-version check does that when a deploy changed
// the page assets: it falls back to a full page load, and until that load
// replaced the page, the review sat under the next page's class. Its layout
// rules are all scoped to .page-review, so the Navigate rail flashed as a
// bare file list across the top.
//
// Runs against the in-process harness in ui/e2e/e2e_test.go, and fails
// when BASE_URL is unreachable, like the other specs.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";

test.describe("boosted navigation body class", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("keeps the review's class while a stale tab falls back to a full load", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}`, { waitUntil: "domcontentloaded" });
    await expect(page.locator("body")).toHaveClass(/\bpage-review\b/);

    // Make this tab look older than the server's build, so the boosted
    // response is refused and the page loads the URL in full instead.
    // The old page records its body class when the swap is cancelled and
    // again as it unloads, the last moment it is on screen; sessionStorage
    // carries both across the load. The beforeSwap listener runs after
    // shell.js's own, so it sees the final shouldSwap.
    await page.evaluate(() => {
      sessionStorage.removeItem("e2e-cancelled-class");
      sessionStorage.removeItem("e2e-unload-class");
      document.querySelector('meta[name="gs-page-version"]')?.setAttribute("content", "stale");
      document.addEventListener("htmx:beforeSwap", (evt) => {
        const d = (evt as CustomEvent<{ target: Element; shouldSwap: boolean }>).detail;
        if (d.target === document.body && !d.shouldSwap) {
          sessionStorage.setItem("e2e-cancelled-class", document.body.className);
        }
      });
      window.addEventListener("pagehide", () => {
        sessionStorage.setItem("e2e-unload-class", document.body.className);
      });
    });

    const repoHome = `/${REPO}`;
    await page.locator(`a[href="${repoHome}"]:visible`).first().click();
    await expect(page).toHaveURL(`${BASE}${repoHome}`);
    await expect(page.locator("body")).not.toHaveClass(/\bpage-review\b/);

    const seen = await page.evaluate(() => ({
      cancelled: sessionStorage.getItem("e2e-cancelled-class"),
      unload: sessionStorage.getItem("e2e-unload-class"),
    }));
    expect(seen.cancelled).toMatch(/\bpage-review\b/);
    expect(seen.unload).toMatch(/\bpage-review\b/);
  });
});
