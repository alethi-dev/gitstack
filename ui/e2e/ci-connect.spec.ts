import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// The repo settings page's CI checks section: a repo owner connects
// Buildkite (the harness's in-process stand-in, ui/e2e/e2e_test.go), sees
// the webhook URL to paste and the fetch token once, makes a new token,
// and disconnects. The forms post through htmx and swap the section in
// place.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "tester/demo";

test.describe("CI checks settings", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("connect Buildkite, see the fetch token once, then disconnect", async ({ page }) => {
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    page.on("console", (m) => {
      if (m.type() === "error" && !m.text().includes("favicon")) errors.push(m.text());
    });
    page.on("dialog", (d) => void d.accept());

    await page.goto(`${BASE}/${REPO}/settings#ci-checks`, { waitUntil: "domcontentloaded" });
    const section = page.locator("#ci");
    const form = section.locator('[data-ci-connect="buildkite"]');
    await expect(form).toBeVisible();
    await expect(page.locator('[data-settings-rail-item="ci-checks"]')).toBeVisible();

    // A token Buildkite refuses: the error sits in the form, the slugs stay.
    await form.locator('[data-ci-field="organization"]').fill("sandbox");
    await form.locator('[data-ci-field="pipeline"]').fill("ci");
    await form.locator('[data-ci-field="api_token"]').fill("bkua_wrong");
    await form.locator("[data-ci-connect-submit]").click();
    await expect(section.locator('[data-ci-error="api_token"]')).toContainText(
      "refused the API token",
    );
    await expect(section.locator('[data-ci-field="organization"]')).toHaveValue("sandbox");

    // The right one connects, and the answer shows what to paste.
    await section.locator('[data-ci-field="api_token"]').fill("bkua_sandbox_local");
    await section.locator("[data-ci-connect-submit]").click();
    const row = section.locator("[data-ci-integration]");
    await expect(row).toContainText("sandbox/ci");
    await expect(section.locator('[data-ci-status="waiting"]')).toBeVisible();
    await expect(section.locator('[data-ci-value="url"]')).toContainText("/hooks/buildkite/");
    await expect(section.locator('[data-ci-value="secret"]')).toBeVisible();
    const token = section.locator('[data-ci-value="fetch-token"]');
    await expect(token).toContainText("gsi_");
    const first = (await token.textContent()) ?? "";
    await expect(section.locator("[data-ci-policy-hint]")).toContainText("buildkite:ci");

    // Shown once: a reload has no token and no signing secret.
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(page.locator("[data-ci-integration]")).toBeVisible();
    await expect(page.locator('[data-ci-value="fetch-token"]')).toHaveCount(0);
    await expect(page.locator('[data-ci-value="secret"]')).toHaveCount(0);
    await expect(page.locator("[data-ci-new-secret]")).toBeVisible();
    await expect(page.locator('[data-settings-rail-item="ci-checks"]')).toContainText(
      "Buildkite connected",
    );

    // A new token replaces it.
    await page.locator("[data-ci-new-token]").click();
    const second = page.locator('[data-ci-value="fetch-token"]');
    await expect(second).toContainText("gsi_");
    expect(await second.textContent()).not.toBe(first);

    // Disconnect brings the form back.
    await page.locator("[data-ci-disconnect]").click();
    await expect(page.locator("[data-ci-notice]")).toContainText("Disconnected.");
    await expect(page.locator('[data-ci-connect="buildkite"]')).toBeVisible();
    await expect(page.locator("[data-ci-integration]")).toHaveCount(0);

    expect(errors).toEqual([]);
  });
});
