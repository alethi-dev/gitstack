import { test, expect, type Page } from "@playwright/test";
import { requireServer } from "./harness";

// OIDC sign-in end to end against oidctest's fake provider (ui/e2e/e2e_test.go
// runs it on 127.0.0.1 as "Test SSO"): sign up and pick a handle, sign out
// and back in, re-authenticate, link the provider to an account that signs
// in another way, and remove a method. The provider's authorization page is
// a real form the spec fills in.

const BASE = process.env.BASE_URL ?? "";

// approve answers the provider's authorization page as subject.
async function approve(page: Page, subject: string, username = "") {
  await expect(page.getByRole("heading", { name: "Test provider" })).toBeVisible();
  await page.getByLabel("Subject").fill(subject);
  await page.getByLabel("Username").fill(username);
  await page.getByRole("button", { name: "Approve" }).click();
}

test.describe("oidc", () => {
  // A client of its own (harness.ts lists them), so these sign-ins spend an
  // auth-tier budget of their own.
  test.use({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.11" } });

  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("sign up, sign in, re-authenticate", async ({ page, context }) => {
    // Sign up: the handle typed here comes back to the picker.
    await page.goto(`${BASE}/signup`);
    await page.getByRole("textbox", { name: "Handle" }).fill("sso-e2e");
    await page.getByRole("button", { name: "Continue with Test SSO" }).click();
    await approve(page, "sub-e2e", "sso.person");
    await expect(page).toHaveURL(`${BASE}/signup/confirm`);
    await expect(page.locator("[data-signup-oidc-account]")).toContainText("sso.person");
    await expect(page.locator("[data-signup-oidc-account]")).toContainText("Test SSO");
    await expect(page.getByRole("textbox", { name: "Handle" })).toHaveValue("sso-e2e");
    await page.getByRole("button", { name: "Create account" }).click();
    await page.waitForURL(`${BASE}/sso-e2e`);

    // Settings lists the provider, the only method.
    await page.goto(`${BASE}/settings#sign-in`);
    const row = page.locator('#sign-in [data-sign-in-row="oidc"]');
    await expect(row).toHaveCount(1);
    await expect(row.locator("[data-sign-in-name]")).toHaveText("sso.person");
    await expect(row.locator("[data-sign-in-only]")).toHaveText("Only method");
    await expect(page.locator('[data-add-sign-in="oidc"]')).toHaveCount(0);

    // Sign out, then back in through the login page.
    await context.clearCookies();
    await page.goto(`${BASE}/login?next=%2Fsettings`);
    await page.getByRole("link", { name: "Sign in with Test SSO" }).click();
    await approve(page, "sub-e2e");
    await expect(page).toHaveURL(`${BASE}/settings`);
    await expect(row).toContainText("last used");

    // Re-authenticate: the provider is asked to sign in again, and the
    // session is a new one.
    const before = (await context.cookies(BASE)).find((c) => c.name === "gs_session")?.value;
    await page.goto(`${BASE}/login/reauth?next=%2Fsettings`);
    await expect(page.getByRole("heading", { name: "Sign in again as sso-e2e" })).toBeVisible();
    await page.getByRole("button", { name: "Continue with Test SSO" }).click();
    await expect(page.getByText("Sign in again to continue.")).toBeVisible();
    await approve(page, "sub-e2e");
    await expect(page).toHaveURL(`${BASE}/settings`);
    const after = (await context.cookies(BASE)).find((c) => c.name === "gs_session")?.value;
    expect(after).toBeTruthy();
    expect(after).not.toBe(before);

    // A provider that signs in silently does not re-authenticate.
    await page.goto(`${BASE}/login/reauth?next=%2Fsettings`);
    await page.getByRole("button", { name: "Continue with Test SSO" }).click();
    await page.getByLabel("Subject").fill("sub-e2e");
    await page.getByLabel("Signed in an hour ago").check();
    await page.getByRole("button", { name: "Approve" }).click();
    await expect(page.locator('[data-reauth-error="oidc_reauth_stale"]')).toHaveText(
      "Test SSO did not ask you to sign in again. Use another method.",
    );
  });

  test("link from settings, then remove the other method", async ({ page }) => {
    // An account that signs in with dev login only (no identity).
    const res = await page.request.post(`${BASE}/auth/dev/login`, { data: { handle: "sso-link" } });
    expect(res.ok()).toBeTruthy();
    await page.goto(`${BASE}/settings#sign-in`);
    await page.getByRole("button", { name: "Add Test SSO" }).click();
    await approve(page, "sub-link", "linker");
    await expect(page).toHaveURL(`${BASE}/settings#sign-in`);
    const row = page.locator('#sign-in [data-sign-in-row="oidc"]');
    await expect(row.locator("[data-sign-in-name]")).toHaveText("linker");
    await expect(page.locator('[data-add-sign-in="oidc"]')).toHaveCount(0);

    // Linking the account another user signs in with is refused.
    const other = await page
      .context()
      .browser()!
      .newContext({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.12" } });
    const p2 = await other.newPage();
    const r2 = await p2.request.post(`${BASE}/auth/dev/login`, { data: { handle: "sso-link-2" } });
    expect(r2.ok()).toBeTruthy();
    await p2.goto(`${BASE}/settings#sign-in`);
    await p2.getByRole("button", { name: "Add Test SSO" }).click();
    await approve(p2, "sub-link");
    await expect(p2.locator("[data-sign-in-error]")).toHaveText(
      "That Test SSO account is a sign-in method for another GitStack account.",
    );
    await other.close();

    // The only working method cannot go.
    await expect(row.getByRole("button", { name: "Remove Test SSO sign-in" })).toBeDisabled();
  });
});
