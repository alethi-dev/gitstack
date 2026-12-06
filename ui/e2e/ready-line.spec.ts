import { test, expect, type Page } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// The ready line from the review page's status popover: the harness's R1
// starts as a draft. "Ready through R1" makes it ready; Back to draft moves
// the line down at once with an Undo toast, and Undo moves it back up. The
// spec leaves R1 a draft, as it found it. (The stack overview's rows and the
// stack rail carry the same button; ui/views tests pin their markup.)

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "tester/demo";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";

async function openStatus(page: Page) {
  const popover = page.getByTestId("status-popover");
  if (!(await popover.isVisible())) await page.getByTestId("status-trigger").click();
  await expect(popover).toBeVisible();
  return popover;
}

test.describe("Ready line", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("move the line up, back down, undo, and down again", async ({ page }) => {
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    page.on("console", (m) => {
      if (m.type() === "error" && !m.text().includes("favicon")) errors.push(m.text());
    });

    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}`, { waitUntil: "domcontentloaded" });
    let pop = await openStatus(page);
    const row = pop.getByTestId("ready-line-row");
    await expect(row.locator(".rv-sp-name")).toHaveText("Draft");
    await row.getByTestId("ready-move").click();
    await expect(page.locator("[data-ready-toast]")).toHaveCount(0);

    // Ready now: the row offers Back to draft, which moves down at once.
    pop = await openStatus(page);
    const back = pop.getByTestId("ready-line-row").getByTestId("ready-move");
    await expect(back).toHaveText("Back to draft");
    await back.click();
    const toast = page.locator("[data-ready-toast]");
    await expect(toast).toContainText(`${REVIEW} back to draft.`);
    pop = await openStatus(page);
    await expect(pop.getByTestId("ready-line-row").locator(".rv-sp-name")).toHaveText("Draft");

    // Undo moves the line back up to where it was.
    await toast.locator("[data-ready-undo]").click();
    await expect(toast).toHaveCount(0);
    pop = await openStatus(page);
    const again = pop.getByTestId("ready-line-row").getByTestId("ready-move");
    await expect(again).toHaveText("Back to draft");

    // Leave it a draft.
    await again.click();
    await expect(page.locator("[data-ready-toast]")).toContainText(`${REVIEW} back to draft.`);

    expect(errors).toEqual([]);
  });
});
