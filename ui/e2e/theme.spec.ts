import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";

test.describe("theme and palette switches", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("defaults to dark, toggles to light, and persists across reload", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`, { waitUntil: "domcontentloaded" });
    const html = page.locator("html");
    await expect(html).toHaveAttribute("data-theme", "dark");

    // The theme switch lives in the top bar's account menu (or the help
    // menu for a signed-out visitor); open whichever menu carries it.
    const menu = page.locator('details[data-nav-menu]:has([data-theme-set="light"])').first();
    await menu.locator("summary").click();
    await menu.locator('[data-theme-set="light"]').click();
    await expect(html).toHaveAttribute("data-theme", "light");

    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(html).toHaveAttribute("data-theme", "light"); // cookie read server-side
  });

  test("switches to the vivid palette and back, persisting across reload", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`, { waitUntil: "domcontentloaded" });
    const html = page.locator("html");
    await expect(html).not.toHaveAttribute("data-palette", /.*/);

    // The palette switch sits under the theme switch, in the same menu.
    const menu = page.locator('details[data-nav-menu]:has([data-palette-set="vivid"])').first();
    await menu.locator("summary").click();
    await menu.locator('[data-palette-set="vivid"]').click();
    await expect(html).toHaveAttribute("data-palette", "vivid");
    await expect(menu.locator('[data-palette-set="vivid"]')).toHaveAttribute(
      "aria-checked",
      "true",
    );
    const theme = await html.getAttribute("data-theme");

    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(html).toHaveAttribute("data-palette", "vivid"); // cookie read server-side
    await expect(html).toHaveAttribute("data-theme", theme ?? "dark"); // independent axis

    const menuAgain = page
      .locator('details[data-nav-menu]:has([data-palette-set="default"])')
      .first();
    await menuAgain.locator("summary").click();
    await menuAgain.locator('[data-palette-set="default"]').click();
    await expect(html).not.toHaveAttribute("data-palette", /.*/);
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(html).not.toHaveAttribute("data-palette", /.*/);
  });

  test("pressing the selected half of a switch flips it too", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`, { waitUntil: "domcontentloaded" });
    const html = page.locator("html");
    await expect(html).toHaveAttribute("data-theme", "dark");
    await expect(html).not.toHaveAttribute("data-palette", /.*/);

    const menu = page.locator('details[data-nav-menu]:has([data-theme-set="dark"])').first();
    await menu.locator("summary").click();

    // Dark and Default start selected; pressing them again switches.
    await menu.locator('[data-theme-set="dark"]').click();
    await expect(html).toHaveAttribute("data-theme", "light");
    await expect(menu.locator('[data-theme-set="light"]')).toHaveAttribute("aria-checked", "true");
    await menu.locator('[data-theme-set="light"]').click();
    await expect(html).toHaveAttribute("data-theme", "dark");

    await menu.locator('[data-palette-set="default"]').click();
    await expect(html).toHaveAttribute("data-palette", "vivid");
    await menu.locator('[data-palette-set="vivid"]').click();
    await expect(html).not.toHaveAttribute("data-palette", /.*/);
  });
});
