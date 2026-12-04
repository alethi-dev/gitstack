import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// An outside issue tracker, through the HTTP kind: the repo's owner
// connects the harness's fake adapter (ui/e2e/adapter_e2e_test.go) on the
// settings page's Issues section, checks it, sees its issues in the
// combined list with their source chip and on their own page, sees the
// list carry on when the adapter fails, and removes it.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";

async function adapter(
  request: import("@playwright/test").APIRequestContext,
  path: string,
  body: string,
) {
  const res = await request.post(`${BASE}/_e2e/adapter/${path}`, { data: body });
  expect(res.status()).toBe(204);
}

test.describe("Outside issue trackers", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("connect an adapter, list and open its issues, survive it failing, remove it", async ({
    page,
    request,
  }) => {
    page.on("dialog", (d) => void d.accept());
    await page.goto(`${BASE}/${REPO}/settings#issues`, { waitUntil: "domcontentloaded" });
    const section = page.locator("#issues-settings");
    const form = section.locator('[data-issues-connect="http"]');
    await expect(form).toBeVisible();

    // A key pattern that does not compile: the error names it, the form
    // keeps what was typed.
    await form.locator('[data-issues-field="name"]').fill("Linear");
    await form.locator('[data-issues-field="prefix"]').fill("ENG-");
    await form.locator('[data-issues-field="url"]').fill(`${BASE}/_e2e/adapter`);
    await form.locator('[data-issues-field="key_pattern"]').fill("[0-9");
    await form.locator("[data-issues-connect-submit]").click();
    await expect(section.locator('[data-issues-connect-error="key_pattern"]')).toBeVisible();
    await expect(section.locator('[data-issues-field="name"]')).toHaveValue("Linear");

    await section.locator('[data-issues-field="key_pattern"]').fill("[0-9]+");
    await section.locator("[data-issues-connect-submit]").click();
    const card = section.locator('[data-issues-tracker="http"]');
    await expect(card).toContainText("Linear");
    await expect(card).toContainText("ENG-12");

    // Before the adapter has the secret, Check says it refused GitStack.
    await section.locator("[data-issues-check]").click();
    await expect(section.locator('[data-issues-error="http"]')).toContainText("refused");

    const secret = await section
      .locator('[data-ci-value="tracker-secret"] [data-copy-text]')
      .getAttribute("data-copy-text");
    expect(secret).toBeTruthy();
    await adapter(request, "secret", secret ?? "");
    await section.locator("[data-issues-check]").click();
    await expect(section.locator("[data-issues-notice]")).toContainText("Linear answered.");

    // The combined list shows its issues with the source chip.
    await page.goto(`${BASE}/${REPO}/issues`, { waitUntil: "domcontentloaded" });
    await expect(page.getByText("Refunds round the wrong way on JPY")).toBeVisible();
    await expect(page.locator('[data-issue-source="http"]').first()).toContainText("Linear");

    // Its page shows what the adapter reports and links out.
    await page.getByText("Refunds round the wrong way on JPY").click();
    await expect(page.getByTestId("issue-elsewhere")).toContainText("Open in Linear");
    await expect(page.getByTestId("issue-source")).toContainText("ENG-101");

    // A failing adapter is one line; the list still renders.
    await adapter(request, "fail", "500");
    await page.goto(`${BASE}/${REPO}/issues`, { waitUntil: "domcontentloaded" });
    await expect(page.getByTestId("issues-unavailable")).toContainText("Linear unavailable");
    await adapter(request, "fail", "0");

    // Remove it: its card and its issues go.
    await page.goto(`${BASE}/${REPO}/settings#issues`, { waitUntil: "domcontentloaded" });
    await page.locator("[data-issues-remove]").click();
    await expect(page.locator("[data-issues-notice]")).toContainText("Removed.");
    await expect(page.locator('[data-issues-tracker="http"]')).toHaveCount(0);
  });
});
