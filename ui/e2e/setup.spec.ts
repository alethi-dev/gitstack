import { test, expect } from "@playwright/test";
import { requireServer, requireEnv } from "./harness";
import { addAuthenticator } from "./signin-helpers";

// The setup wizard on a fresh self-host (ui/e2e/setup_e2e_test.go): every
// page goes to /setup, the setup token unlocks the admin step, a passkey
// makes the first account an admin, and then /setup is gone.

const BASE = process.env.SETUP_BASE_URL ?? "";

test.describe("setup wizard", () => {
  test.use({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.80" } });

  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "SETUP_BASE_URL");
  });

  test("claim the server with the token and a passkey", async ({ page }) => {
    const token = requireEnv("SETUP_TOKEN");
    await addAuthenticator(page);

    await page.goto(`${BASE}/`);
    await expect(page).toHaveURL(`${BASE}/setup`);
    await expect(page.getByRole("heading", { name: "Set up GitStack" })).toBeVisible();

    await page.getByLabel("Setup token").fill("not-the-token");
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page.locator("[data-setup-bad-token]")).toBeVisible();

    await page.getByLabel("Setup token").fill(token);
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page.getByRole("heading", { name: "Create the admin account" })).toBeVisible();

    await page.getByRole("textbox", { name: "Handle" }).fill("root");
    await page.getByRole("button", { name: "Create passkey" }).click();
    await expect(page).toHaveURL(`${BASE}/settings/recovery-codes?next=%2Fadmin%2Fserver`);
    await page.getByRole("checkbox", { name: "I saved these codes" }).check();
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page).toHaveURL(`${BASE}/admin/server`);

    // The rest of setup: who can sign up (saved on change), then Connect
    // GitHub, one click to GitHub's page (admin-server.js submits the
    // manifest form the click swaps in).
    await page.getByRole("radio", { name: "Anyone" }).check();
    await expect(page.locator("#signup [data-admin-server-saved]")).toBeVisible();

    await page.locator("#github").getByRole("button", { name: "Continue on GitHub" }).click();
    await page.getByRole("button", { name: "Create GitHub App for octo-dev" }).click();
    await expect(page.getByRole("heading", { name: "GitHub made the App" })).toBeVisible();
    await expect(page.locator('[data-admin-server-github="owner"]')).toHaveText("@octo-dev");
    await page.getByRole("button", { name: "Use this App" }).click();
    await expect(page).toHaveURL(`${BASE}/admin/server#github`);
    await expect(page.locator("#github [data-admin-server-github-connected]")).toBeVisible();

    // Claimed: the wizard is gone, and / is the dashboard.
    const gone = await page.request.get(`${BASE}/setup`);
    expect(gone.status()).toBe(404);
    await page.goto(`${BASE}/`);
    await expect(page).toHaveURL(`${BASE}/root`);
  });
});
