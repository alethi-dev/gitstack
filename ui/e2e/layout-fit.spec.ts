import { expect, test, type Page } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// Layout at the widths people actually use: nothing on the review page runs
// past the window, the review bar never cuts a control into a fragment, and
// the top bar keeps a short repo name whole. Runs against the in-process
// daemon from e2e_test.go (review R1 on tester/demo, file a.go modified;
// the logged-in user owns the repo).

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";

test.beforeAll(async ({ request }) => {
  await requireServer(request, BASE, "BASE_URL");
});

test.beforeEach(async ({ context }) => {
  await signIn(context, BASE);
});

async function gotoReview(page: Page) {
  await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`);
  await expect(page.locator(".diff-table").first()).toBeVisible();
}

// Opens the inline composer on the first commentable line of a.go. The
// trigger only shows while its row is hovered, so hover and click retry
// together (see 06-diff-interactions.spec.ts).
async function openComposer(page: Page) {
  const trigger = page.locator('[data-testid^="compose-open-a.go-"]').first();
  const row = trigger.locator("xpath=ancestor::tr[contains(@class,'diff-row')]");
  await expect(async () => {
    await row.hover({ timeout: 2_000 });
    await trigger.click({ timeout: 2_000 });
  }).toPass({ timeout: 15_000 });
  await expect(page.getByTestId("composer-body")).toBeVisible();
}

// The element's box, horizontally, in viewport coordinates.
async function span(page: Page, testId: string) {
  const box = await page.getByTestId(testId).boundingBox();
  expect(box, `${testId} has no box`).not.toBeNull();
  return { left: box!.x, right: box!.x + box!.width };
}

test.describe("narrow windows keep the diff and its composer inside", () => {
  for (const width of [600, 800]) {
    for (const layout of ["unified", "split"] as const) {
      test(`${layout} at ${width}px`, async ({ page }) => {
        await page.setViewportSize({ width, height: 900 });
        await gotoReview(page);
        if (layout === "split") {
          await page.getByRole("button", { name: "Side-by-side diff" }).click();
          await expect(page.locator(".diff-split").first()).toBeVisible();
        }
        await openComposer(page);
        await page.getByTestId("composer-body").fill("narrow window draft");

        // The card is the pane's width; the code scrolls inside it.
        const card = await page.locator(".diff-file").first().boundingBox();
        expect(card!.x + card!.width).toBeLessThanOrEqual(width);

        // Submit and Cancel are whole and on screen, also after scrolling
        // the code sideways (the composer stays pinned to the pane).
        for (const scrollLeft of [0, 10_000]) {
          await page
            .locator(".diff-file-body")
            .first()
            .evaluate((el, x) => {
              el.scrollLeft = x;
            }, scrollLeft);
          await page.getByTestId("composer-submit").scrollIntoViewIfNeeded();
          for (const id of ["composer-submit", "composer-cancel"]) {
            const b = await span(page, id);
            expect(b.left, `${id} left at scroll ${scrollLeft}`).toBeGreaterThanOrEqual(0);
            expect(b.right, `${id} right at scroll ${scrollLeft}`).toBeLessThanOrEqual(width);
          }
        }
        const docWidth = await page.evaluate(() => document.documentElement.scrollWidth);
        expect(docWidth).toBeLessThanOrEqual(width);
      });
    }
  }
});

// Whether any bar control is cut: the row or the action group narrower than
// its content, or a compare-control label ellipsized.
function barCuts(page: Page) {
  return page.evaluate(() => {
    const cut: string[] = [];
    const check = (el: Element | null, name: string) => {
      if (el && el.scrollWidth > el.clientWidth + 1) cut.push(name);
    };
    check(document.querySelector(".rv-bar-row"), "row");
    check(document.querySelector(".rv-bar-actions"), "actions");
    document.querySelectorAll(".rv-seg-btn, .rv-seg-val").forEach((el, i) => {
      check(el, `compare ${i}`);
    });
    return cut;
  });
}

test("the review bar keeps every control whole while a draft is pending", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await gotoReview(page);
  await openComposer(page);
  await page.getByTestId("composer-body").fill("still typing");
  // An open editor's draft counts as pending (drafts.ts), so the bar gains
  // the publish control while the reader types.
  await expect(page.getByTestId("publish-all")).toBeVisible();

  for (const width of [1024, 1100, 1280, 1440]) {
    await page.setViewportSize({ width, height: 800 });
    await expect.poll(() => barCuts(page), { message: `bar at ${width}px` }).toEqual([]);
    await expect(page.getByTestId("publish-all-button")).toBeVisible();
  }
});

test("the top bar never truncates a short repo name", async ({ page }) => {
  for (const width of [1024, 1100, 1200, 1440]) {
    await page.setViewportSize({ width, height: 800 });
    await gotoReview(page);
    const name = page.locator('[data-nav-switcher="repo"] [data-nav-repo] span');
    await expect(name).toHaveText(REPO.split("/")[1]);
    // An ellipsized name's text is wider than its box; compare exact widths
    // (a cut of a fraction of a pixel is enough to show "…").
    const fits = await name.evaluate((el) => {
      const range = document.createRange();
      range.selectNodeContents(el);
      return range.getBoundingClientRect().width <= el.getBoundingClientRect().width;
    });
    expect(fits, `repo name truncated at ${width}px`).toBe(true);
  }
});
