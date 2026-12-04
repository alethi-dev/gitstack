import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// Happy-path E2E for the review viewer + ActionPanel.
//
// Runs under the Go harness in e2e_test.go, which boots an in-process
// gitstack server against a seeded bare repo (review R1) and exports
// BASE_URL, TEST_REPO, TEST_REVIEW_ID, and TEST_SESSION before invoking
// playwright. When BASE_URL is unreachable the tests fail.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";

// Every island on this page renders over server-rendered fallback markup that
// already looks like the "before" state: the status button's tiles, the main pane
// has no has-lgtm class, and the rail's maximize button ships
// aria-pressed="false". So an assertion made before hydration proves nothing,
// and a click made before hydration is swallowed. The bootstrap driver stamps
// data-widget-mounted on a mount element once its widget is live; wait on that
// first.
function mounted(page: import("@playwright/test").Page, widget: string) {
  return page.locator(`[data-widget="${widget}"][data-widget-mounted]`);
}

test.describe("review viewer + ActionPanel", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  // Authenticate the browser with the seeded session cookie (the Go
  // harness mints it and passes the id via TEST_SESSION).
  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("/reviews/:id shows the latest patchset without redirecting", async ({ page }) => {
    const res = await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}`, {
      waitUntil: "domcontentloaded",
    });
    expect(res?.status()).toBe(200);
    expect(page.url()).toMatch(new RegExp(`/${REPO}/reviews/${REVIEW}$`));
    await expect(page.getByTestId("review-latest-link")).toHaveCount(0);
  });

  test("renders file list and mounts ActionPanel", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`);
    await expect(page.getByTestId("file-list")).toBeVisible();
    await expect(page.getByTestId("action-panel")).toBeVisible();
  });

  test("LGTM → Withdraw LGTM round-trip updates the status popover and the pane", async ({
    page,
  }) => {
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`);
    // Both islands must be live before anything below is meaningful: the
    // pre-state assertions are all satisfied by the SSR fallback, and the
    // route installed after them must not be able to abort the store's own
    // first load.
    await expect(mounted(page, "action-panel")).toBeAttached();
    await expect(mounted(page, "review-signals")).toBeAttached();

    const lgtm = page.locator('[data-action="lgtm"]');
    await expect(lgtm).toBeVisible();
    // The status popover lists the LGTM holders from the shared snapshot
    // store the mutations save to (issue #157): the mutation's prime must
    // update it with no reload and no SSE round-trip dependence. The SSE
    // revalidation path is blocked below to prove it.
    const lgtmRows = page.locator('[data-testid="status-popover"] .rv-person[data-state="lgtm"]');
    await expect(lgtmRows).toHaveCount(0);
    // `.c__rv-main.has-lgtm` is the pane's LGTM state class; the
    // ReviewSignals island drives the class from the same store snapshot,
    // so it must flip with no reload (and, below, with SSE revalidation
    // GETs aborted — the mutation-response prime alone carries it).
    const mainPane = page.locator(".c__rv-main");
    await expect(mainPane).not.toHaveClass(/\bhas-lgtm\b/);
    // The header's status chip names the state the status button does
    // (headerChip.ts); it leaves "needs an LGTM" with the LGTM and comes
    // back to where it was with the withdrawal.
    const chip = page.getByTestId("review-chip");
    await expect(chip).toHaveAttribute("data-state", /^(need|neutral)$/);
    const chipBefore = await chip.getAttribute("data-state");

    // Make the cross-island pin bite: from here on, abort every aggregate
    // GET. The count flips below can then only come from the mutation
    // response primed on the shared URL key — the SSE echo's revalidation
    // (which would mask a key drift by refetching) is cut off; the store's
    // revalidate() swallows the abort. Safe to install here only because the
    // islands are already mounted above; installed any earlier it could abort
    // the store's initial load rather than just the echo.
    await page.route(
      (url) => url.pathname.includes(`/reviews/${REVIEW}`) && url.searchParams.has("view_patchset"),
      (route) => (route.request().method() === "GET" ? route.abort() : route.fallback()),
    );

    // Await the real mutation round-trips (not just the optimistic flip),
    // so this verifies the server accepted the LGTM and the withdrawal.
    const submit = page.waitForResponse(
      (r) => r.url().includes("/submit") && r.request().method() === "POST",
    );
    await lgtm.click();
    expect((await submit).status()).toBe(200);
    // The viewer is a repo owner and their LGTM was the only one needed, so
    // the review can land and the primary becomes Land; withdrawing sits on
    // the viewer's own row in the status popover.
    await expect(page.locator('[data-action="land"]')).toBeVisible();
    await expect(lgtmRows).toHaveCount(1);
    await expect(mainPane).toHaveClass(/\bhas-lgtm\b/);
    await expect(chip).not.toHaveAttribute("data-state", "need");

    const withdraw = page.waitForResponse(
      (r) => r.url().includes("/lgtms/withdraw") && r.request().method() === "POST",
    );
    await page.getByTestId("status-trigger").click();
    await expect(page.getByTestId("status-popover")).toBeVisible();
    await page.locator('[data-action="withdraw-lgtm"]').click();
    expect((await withdraw).status()).toBe(200);
    await expect(page.locator('[data-action="lgtm"]')).toBeVisible();
    await expect(lgtmRows).toHaveCount(0);
    await expect(mainPane).not.toHaveClass(/\bhas-lgtm\b/);
    await expect(chip).toHaveAttribute("data-state", chipBefore ?? "");
  });

  test("rail maximize control widens the rail on click and the M shortcut, and restores", async ({
    page,
  }) => {
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`);
    const maximizeBtn = page.getByTestId("review-rail-maximize");
    await expect(maximizeBtn).toBeVisible();
    // aria-pressed="false" is baked into review.templ, so asserting it says
    // nothing about whether review-layout has wired the button yet, and a
    // click landing before that is simply dropped. Wait for the island.
    await expect(mounted(page, "review-layout")).toBeAttached();
    await expect(maximizeBtn).toHaveAttribute("aria-pressed", "false");

    const grid = page.locator(".c__rv");
    const railWidth = () =>
      grid.evaluate((el) => getComputedStyle(el).getPropertyValue("--rv-rail-w"));

    // Click toggles into the wide preset...
    await maximizeBtn.click();
    await expect(maximizeBtn).toHaveAttribute("aria-pressed", "true");
    await expect(maximizeBtn).toHaveAttribute("title", "Restore the rail width (M)");
    expect(await railWidth()).toBe("560px");

    // ...and it is a sibling of the Navigate row's <summary>, not nested
    // inside it (the fix for the nested-interactive a11y violation): clicking
    // it must not also collapse the rail it sits in.
    await expect(page.locator("details.c__rv-rail")).toHaveJSProperty("open", true);

    // ...and click again restores the prior width.
    await maximizeBtn.click();
    await expect(maximizeBtn).toHaveAttribute("aria-pressed", "false");
    expect(await railWidth()).toBe("284px");

    // The "M" keyboard shortcut toggles the same state.
    await page.keyboard.press("m");
    await expect(maximizeBtn).toHaveAttribute("aria-pressed", "true");
    expect(await railWidth()).toBe("560px");
    await page.keyboard.press("m");
    await expect(maximizeBtn).toHaveAttribute("aria-pressed", "false");
    expect(await railWidth()).toBe("284px");
  });

  // Live updates share one stream per page (#273). This harness serves plain
  // HTTP/1.1, where Chromium allows six connections per host: with a stream
  // per topic, three review tabs held all six and a fourth never loaded.
  test("a review page opens exactly one live-update stream", async ({ page }) => {
    const streams: string[] = [];
    page.on("request", (r) => {
      if (r.url().includes("/events?")) streams.push(r.url());
    });
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`);
    for (const w of ["action-panel", "review-signals", "diff-viewer", "live-patchsets"]) {
      await expect(mounted(page, w)).toBeAttached();
    }
    // Past the bus's reconnect debounce, so a late topic change would show.
    await page.waitForTimeout(500);
    expect(streams).toHaveLength(1);
    const q = new URL(streams[0]).searchParams;
    expect(q.getAll("review")).toEqual([REVIEW]);
    expect(q.getAll("branch")).toHaveLength(1);
  });

  test("five review tabs all load over HTTP/1.1", async ({ context }) => {
    const pages = [];
    for (let i = 0; i < 5; i++) {
      const page = await context.newPage();
      pages.push(page);
      await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`, { timeout: 10_000 });
      await expect(mounted(page, "action-panel")).toBeAttached({ timeout: 10_000 });
    }
    // With every tab's stream open, an API call still goes through.
    const status = await pages[4].evaluate(
      async (url) => (await fetch(url)).status,
      `${BASE}/api/v1/repos/${REPO}/reviews/${REVIEW}`,
    );
    expect(status).toBe(200);
    for (const page of pages) await page.close();
  });
});
