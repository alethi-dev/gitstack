import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// The repo settings page's Builders section: a repo owner adds Buildkite
// (the harness's in-process stand-in, ui/e2e/e2e_test.go) after a refused
// token, then a webhook builder, sees its signing secret and token once,
// sends it a test, and removes both. The forms post through htmx and swap
// the section in place.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "tester/demo";

test.describe("Builders settings", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("add Buildkite and a webhook, send a test, remove them", async ({ page }) => {
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    page.on("console", (m) => {
      if (m.type() === "error" && !m.text().includes("favicon")) errors.push(m.text());
    });

    await page.goto(`${BASE}/${REPO}/settings#builders`, { waitUntil: "domcontentloaded" });
    const section = page.locator("#builders-section");
    await expect(page.locator('[data-settings-rail-item="builders"]')).toContainText("Builders");
    await expect(page.locator('[data-settings-rail-item="ci-checks"]')).toHaveCount(0);

    // Add builder opens the form; Kind picks the fields and the timeout.
    await section.locator("[data-builders-add-open]").click();
    const form = section.locator("[data-builders-add-form]");
    await expect(form).toBeVisible();
    await form.getByText("Buildkite", { exact: true }).click();
    const bk = form.locator('[data-builder-kind-fields="buildkite"]');
    await expect(bk).toBeVisible();
    await expect(bk.locator("[data-builder-timeout]")).toHaveValue("90");
    await expect(form.locator('[data-builder-kind-fields="webhook"]')).toBeHidden();

    // A token Buildkite refuses: the error sits in the form, the slugs stay.
    await form.locator("[data-builder-add-name]").fill("bk");
    await bk.locator('[data-builder-field="organization"]').fill("sandbox");
    await bk.locator('[data-builder-field="pipeline"]').fill("ci");
    await bk.locator('[data-builder-field="api_token"]').fill("bkua_wrong");
    await form.locator("[data-builder-add-submit]").click();
    await expect(section.locator('[data-builder-add-error="api_token"]')).toContainText(
      "refused the API token",
    );
    const again = section.locator('[data-builder-kind-fields="buildkite"]');
    await expect(again.locator('[data-builder-field="organization"]')).toHaveValue("sandbox");
    await again.locator('[data-builder-field="api_token"]').fill("bkua_sandbox_local");
    await section.locator("[data-builder-add-submit]").click();
    await expect(section.locator('[data-builder-created="bk"]')).toBeVisible();
    await expect(
      section.locator('[data-builder-created] [data-ci-value="webhook-url"]'),
    ).toContainText("/hooks/buildkite/");
    await section.locator("[data-builder-created-done]").click();
    await expect(section.locator("[data-builder-created]")).toHaveCount(0);

    // A webhook builder delivering to the harness.
    await section.locator("[data-builders-add-open]").click();
    await section.locator("[data-builders-add-form]").getByText("Webhook", { exact: true }).click();
    const hook = section.locator('[data-builder-kind-fields="webhook"]');
    await expect(hook.locator("[data-builder-timeout]")).toHaveValue("20");
    await section.locator("[data-builder-add-name]").fill("triage-bot");
    await hook.locator('[data-builder-field="url"]').fill(`${BASE}/_e2e/builder`);
    await section.locator("[data-builder-add-submit]").click();
    const created = section.locator('[data-builder-created="triage-bot"]');
    await expect(created.locator('[data-ci-value="secret"]')).toBeVisible();
    await expect(created.locator('[data-ci-value="token"]')).toContainText("gsi_");
    await expect(created.locator('[data-ci-value="checks-api"]')).toContainText("/checks");
    const row = section.locator('[data-builder="triage-bot"]');
    await expect(row.locator('[data-builder-status="no_deliveries"]')).toHaveText("no deliveries");

    // Shown once: a reload has neither.
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(page.locator("[data-builder-created]")).toHaveCount(0);
    await expect(page.locator('[data-settings-rail-item="builders"]')).toContainText("2 builders");

    // Send test, from the builder's edit panel.
    const saved = page.locator('[data-builder="triage-bot"]');
    await saved.locator("summary").click();
    await saved.locator("[data-builder-test]").click();
    await expect(page.locator('[data-builder="triage-bot"] [data-builder-tested="ok"]')).toHaveText(
      "It answered 204.",
    );

    // Remove both; neither is asked for by a policy.star, so neither asks.
    await page.locator('[data-builder="triage-bot"] [data-builder-remove]').click();
    await expect(page.locator("[data-builders-notice]")).toContainText("Removed triage-bot.");
    await page.locator('[data-builder="bk"] summary').click();
    await page.locator('[data-builder="bk"] [data-builder-remove]').click();
    await expect(page.locator("[data-builders-notice]")).toContainText("Removed bk.");
    await expect(page.locator("[data-builder]")).toHaveCount(0);

    expect(errors).toEqual([]);
  });

  test("the landing policy shows main's script as code", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/settings#policy`, { waitUntil: "domcontentloaded" });
    const code = page.locator("[data-policy-script] [data-policy-code]");
    await expect(code).toContainText("def review(r):");
    await expect(code).toContainText("lgtms(1)");
    await expect(page.locator("[data-policy-script-open]")).toHaveAttribute(
      "href",
      `/${REPO}/blob/main/.gitstack/policy.star`,
    );
    await expect(page.locator("[data-policy-starters]")).toHaveCount(0);
  });
});
