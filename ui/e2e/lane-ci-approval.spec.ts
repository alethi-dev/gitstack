import { test, expect, type Browser, type Page } from "@playwright/test";
import { requireServer } from "./harness";

// Approving CI on a contributor's lane (docs/design/2026-11-24-lane-ci-approval.md).
// Runs under TestLaneCIApprovalE2E (lane_ci_e2e_test.go): a public repo
// whose main requires the in-process Buildkite stand-in's check, bob (an
// owner) and alice (a contributor who cannot write it). LANE_REVIEW is
// alice's lane review of a plain file; LANE_CI_FILES_REVIEW's change
// touches a GitHub workflow, a file CI setup reads.

const BASE = process.env.LANE_BASE_URL ?? "";
const REPO = process.env.LANE_REPO ?? "tester/lanes";
const REVIEW = process.env.LANE_REVIEW ?? "R1";
const CI_FILES_REVIEW = process.env.LANE_CI_FILES_REVIEW ?? "R2";

// A browser signed in as one of the harness's sessions, on a review page
// with the action panel live (its server-rendered fallback looks like the
// before state, and a click before hydration is lost).
async function openAs(browser: Browser, session: string | undefined, review: string) {
  const context = await browser.newContext();
  if (session) await context.addCookies([{ name: "gs_session", value: session, url: BASE }]);
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  // A refused event stream (a lane's branch topic once was) shows only
  // here, and leaves the page without live updates. htmx logs a header
  // refresh that a newer one replaced (hx-sync="this:replace") as
  // sendAbort and its afterRequest; on a slow server two refreshes overlap.
  page.on("console", (m) => {
    const t = m.text();
    if (
      m.type() === "error" &&
      !t.includes("favicon") &&
      !/^htmx:(sendAbort|afterRequest)\b/.test(t)
    )
      errors.push(t);
  });
  await page.goto(`${BASE}/${REPO}/reviews/${review}`);
  await expect(page.locator('[data-widget="action-panel"][data-widget-mounted]')).toBeAttached();
  return { page, errors, close: () => context.close() };
}

const maintainer = (browser: Browser, review = REVIEW) =>
  openAs(browser, process.env.LANE_MAINTAINER_SESSION, review);
const contributor = (browser: Browser) =>
  openAs(browser, process.env.LANE_CONTRIBUTOR_SESSION, REVIEW);

const action = (page: Page, name: string) => page.locator(`[data-action="${name}"]`);
const headline = (page: Page) => page.getByTestId("status-headline");

// openStatus opens the status popover (the review layout's popover
// controller toggles it).
async function openStatus(page: Page) {
  const popover = page.getByTestId("status-popover");
  if (!(await popover.isVisible())) await page.getByTestId("status-trigger").click();
  await expect(popover).toBeVisible();
  return popover;
}

test.describe("approving CI on a contributor's lane", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "LANE_BASE_URL");
  });

  test("the contributor waits on a maintainer", async ({ browser }) => {
    const alice = await contributor(browser);
    await expect(headline(alice.page)).toHaveText("Waiting on maintainer");
    await expect(action(alice.page, "approve-ci")).toHaveCount(0);
    const popover = await openStatus(alice.page);
    await expect(popover.getByTestId("gate-checks")).toContainText("Waiting on maintainer");
    await expect(popover.locator(".rv-check-row .state").first()).toHaveText("not run");
    expect(alice.errors).toEqual([]);
    await alice.close();
  });

  test("a maintainer approves CI, then cancels it; the contributor's page follows", async ({
    browser,
  }) => {
    const alice = await contributor(browser);
    const bob = await maintainer(browser);
    await expect(headline(bob.page)).toHaveText("CI not approved");
    const approve = action(bob.page, "approve-ci");
    await expect(approve).toHaveText("Approve CI");
    await expect(approve).toHaveClass(/\brv-run-ci\b/);
    await expect(action(bob.page, "cancel-ci")).toHaveCount(0);

    // One press runs it: no confirm step.
    await approve.click();
    const cancel = action(bob.page, "cancel-ci");
    await expect(cancel).toHaveText("Cancel CI");
    await expect(approve).toHaveCount(0);
    await expect(bob.page.locator(".rv-confirm")).toHaveCount(0);
    const popover = await openStatus(bob.page);
    await expect(popover.getByTestId("ci-approval-note")).toHaveText(
      /^CI approved by bob on patch 1 \([0-9a-f]{7}\)\.$/,
    );
    // alice's open page follows the approval without a reload.
    await expect(headline(alice.page)).not.toHaveText("Waiting on maintainer");
    await expect((await openStatus(alice.page)).getByTestId("ci-approval-note")).toContainText(
      "CI approved by bob on patch 1",
    );

    await cancel.click();
    await expect(action(bob.page, "approve-ci")).toHaveText("Approve CI");
    await expect(cancel).toHaveCount(0);
    await expect(headline(bob.page)).toHaveText("CI not approved");
    const after = await openStatus(bob.page);
    await expect(after.getByTestId("ci-approval-note")).toHaveText(
      /^bob cancelled CI on patch 1 \([0-9a-f]{7}\)\.$/,
    );
    await expect(after.locator(".rv-check-row .state").first()).toHaveText("cancelled");
    await expect(headline(alice.page)).toHaveText("Waiting on maintainer");

    expect(bob.errors).toEqual([]);
    expect(alice.errors).toEqual([]);
    await bob.close();
    await alice.close();
  });

  test("Approve CI warns when the review changes CI, and its card names the files", async ({
    browser,
  }) => {
    const bob = await maintainer(browser, CI_FILES_REVIEW);
    const approve = action(bob.page, "approve-ci");
    await expect(approve).toHaveClass(/\brv-ci-warn\b/);
    await expect(approve).not.toHaveClass(/\brv-run-ci\b/);
    await expect(approve.locator("svg.rv-i")).toHaveCount(1);
    const card = bob.page.getByTestId("approve-ci-files");
    await expect(card).toBeHidden();

    await approve.hover();
    await expect(card).toBeVisible();
    await expect(card.locator(".rv-ci-files-head")).toHaveText(
      "This review changes the CI you are about to run.",
    );
    const file = card.locator('[data-ci-file=".github/workflows/ci.yml"]');
    await expect(file).toBeVisible();
    await expect(file.locator(".state")).toHaveText("+3");
    // The card sits above the button.
    const [b, c] = [await approve.boundingBox(), await card.boundingBox()];
    expect(c!.y + c!.height).toBeLessThanOrEqual(b!.y);
    // The pointer keeps the card open on its way up from the button into
    // it, across the gap between them.
    await bob.page.mouse.move(b!.x + b!.width / 2, c!.y + c!.height - 8, { steps: 5 });
    await expect(card).toBeVisible();

    // Keyboard focus opens it too.
    await bob.page.mouse.move(0, 0);
    await expect(card).toBeHidden();
    await approve.focus();
    await expect(card).toBeVisible();

    // One press confirms the files it showed and runs CI.
    await approve.click();
    await expect(action(bob.page, "cancel-ci")).toBeVisible();
    await action(bob.page, "cancel-ci").click();
    await expect(action(bob.page, "approve-ci")).toBeVisible();
    expect(bob.errors).toEqual([]);
    await bob.close();
  });

  test("Land warns when it would run the review's CI changes, and its press confirms them", async ({
    browser,
  }) => {
    const bob = await maintainer(browser, CI_FILES_REVIEW);
    const land = bob.page.locator('[data-action="land"], [data-action="land-owner"]');
    await expect(land).toHaveClass(/\brv-ci-warn\b/);
    await expect(land.locator("svg.rv-i")).toHaveCount(1);
    const card = bob.page.getByTestId("land-ci-files");
    await expect(card).toBeHidden();
    await land.hover();
    await expect(card).toBeVisible();
    await expect(card.locator(".rv-ci-files-head")).toHaveText(
      "This review changes the CI you are about to run.",
    );
    await expect(card.locator('[data-ci-file=".github/workflows/ci.yml"]')).toBeVisible();

    // The land confirms the files the page showed: it starts CI rather
    // than coming back with them.
    await land.click();
    await action(bob.page, "land-confirm").click();
    await expect(action(bob.page, "cancel-ci")).toBeVisible();
    await expect(bob.page.getByTestId("action-panel-error")).toHaveCount(0);
    await action(bob.page, "cancel-ci").click();
    await expect(land).toHaveClass(/\brv-ci-warn\b/);
    // A land that starts the checks answers 409 checks_started.
    expect(bob.errors.filter((e) => !e.includes("409"))).toEqual([]);
    await bob.close();
  });
});
