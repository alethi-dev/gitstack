import { test, expect } from "@playwright/test";
import {
  HOSTED,
  HOSTED_INVITES,
  addAuthenticator,
  asClient,
  signUpWithInvite,
} from "./signin-helpers";
import { requireServer } from "./harness";

// Signup on a server set up as production is: GITSTACK_HOSTED and
// GITSTACK_PASSKEY_SIGNUP in open mode, with passkeys and GitHub sign-in
// and no dev login (TestSignInE2E's hosted server). Open mode admits a
// passkey or GitHub signup without an invite; an invite admits one too.

test.describe("production's sign-in shape", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, HOSTED, "SIGNIN_HOSTED_URL");
  });

  test("the login page offers GitHub and passkeys, no dev login", async ({ page }) => {
    await asClient(page, "198.51.100.20");
    await page.goto(`${HOSTED}/login`);
    await expect(page.getByRole("link", { name: "Sign in with GitHub" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Sign in with passkey" })).toBeVisible();
    await expect(page.getByRole("textbox", { name: "Local dev" })).toHaveCount(0);
  });

  test("a passkey signup needs no invite", async ({ page }) => {
    await asClient(page, "198.51.100.21");
    await addAuthenticator(page);
    await page.goto(`${HOSTED}/signup`);
    await expect(page.getByRole("heading", { name: "Create your account" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Continue with GitHub" })).toBeVisible();
    await page.getByRole("textbox", { name: "Handle" }).fill("pk-open");
    await expect(page.locator("#gs-signup-handle-state [data-handle-state]")).toHaveAttribute(
      "data-handle-state",
      "free",
    );
    await page.getByRole("button", { name: "Create passkey" }).click();
    await expect(page.getByRole("heading", { name: "Save your recovery codes" })).toBeVisible();
    await page.getByRole("checkbox", { name: "I saved these codes" }).check();
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page).toHaveURL(`${HOSTED}/pk-open`);
  });

  test("an invite signs up with a passkey, then the profile, then the dashboard", async ({
    page,
  }) => {
    expect(HOSTED_INVITES.length, "the harness did not export an invite").toBeGreaterThanOrEqual(1);
    await asClient(page, "198.51.100.22");
    await addAuthenticator(page);

    // The invite offers a passkey beside GitHub.
    await page.goto(`${HOSTED}${HOSTED_INVITES[0]}`);
    await expect(page.getByRole("link", { name: "Continue with GitHub" })).toBeVisible();
    await signUpWithInvite(page, HOSTED, HOSTED_INVITES[0], "pk-invited");
    await expect(page.getByRole("heading", { name: "pk-invited", level: 1 })).toBeVisible();

    // The profile is the account's dashboard: /dashboard comes back to it.
    await page.goto(`${HOSTED}/dashboard`);
    await expect(page).toHaveURL(`${HOSTED}/pk-invited`);
    await expect(page.getByRole("tablist", { name: "Dashboard view" })).toBeVisible();
    await expect(page.getByRole("tab", { name: /Repositories/ })).toHaveAttribute(
      "aria-selected",
      "true",
    );

    // Settings: one passkey, the only method.
    await page.goto(`${HOSTED}/settings#sign-in`);
    const rows = page.locator("#sign-in [data-sign-in-row]");
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toHaveAttribute("data-sign-in-row", "passkey");
    await expect(rows.first().locator("[data-sign-in-only]")).toHaveText("Only method");
    await expect(page.locator("#settings-rail-sign-in [data-settings-rail-text]")).toHaveText(
      "Passkey only",
    );

    // The invite is spent.
    const again = await page.context().browser()!.newContext();
    const p2 = await again.newPage();
    await p2.goto(`${HOSTED}${HOSTED_INVITES[0]}`);
    await expect(p2.locator("[data-invite-invalid]")).toBeVisible();
    await expect(p2.getByRole("link", { name: "Create account" })).toHaveCount(0);
    await again.close();
  });
});
