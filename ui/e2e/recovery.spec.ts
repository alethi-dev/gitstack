import { test, expect, type Page } from "@playwright/test";
import { requireEnv, requireServer } from "./harness";

// The recovery login link end to end: the link page moves its token out of
// the address bar, Continue signs in to a recovery session that reaches only
// the recovery page, adding a passkey there completes the recovery, and the
// link does not work twice.
//
// The harness (ui/e2e/e2e_test.go) mints the link to rec-e2e, an account with
// no sign-in method, and serves passkeys at PASSKEY_BASE_URL
// (http://localhost:<port>).

const PK = process.env.PASSKEY_BASE_URL ?? "";

// addAuthenticator plugs a platform authenticator into the page that verifies
// the user without a prompt.
async function addAuthenticator(page: Page) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  });
}

test.describe("recovery link", () => {
  // A client of its own (harness.ts lists them), so the recovery spends an
  // auth-tier budget of its own.
  test.use({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.5" } });

  test.beforeAll(async ({ request }) => {
    await requireServer(request, PK, "PASSKEY_BASE_URL");
  });

  test("restricted until a passkey is added, then used up", async ({ page, context }) => {
    await addAuthenticator(page);

    // The link page clears the fragment, and Continue signs in.
    await page.goto(`${PK}/login/link#${requireEnv("TEST_RECOVERY_LINK")}`);
    await expect(page.getByRole("heading", { name: "Recover your account" })).toBeVisible();
    await expect.poll(() => new URL(page.url()).hash).toBe("");
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page).toHaveURL(`${PK}/settings/recover`);
    await expect(page.getByRole("heading", { name: "Add a sign-in method" })).toBeVisible();
    await expect(page.locator("[data-recover-account]")).toHaveText("Recovering @rec-e2e");

    // Every other page comes back here; the API refuses.
    for (const path of ["/dashboard", "/settings", "/login/reauth?next=%2Fsettings"]) {
      await page.goto(`${PK}${path}`);
      await expect(page).toHaveURL(`${PK}/settings/recover`);
    }
    const api = await page.request.get(`${PK}/api/v1/me`);
    expect(api.status()).toBe(403);
    expect((await api.json()).error.code).toBe("recovery_incomplete");

    // Adding a passkey completes the recovery: Settings, with the passkey.
    const before = (await context.cookies(PK)).find((c) => c.name === "gs_session")?.value;
    await expect(page.getByRole("checkbox", { name: "Sign out every device" })).toBeChecked();
    await page.getByRole("textbox", { name: "Passkey name" }).fill("Recovered");
    await page.getByRole("button", { name: "Add passkey" }).click();
    await expect(page).toHaveURL(`${PK}/settings#sign-in`);
    const rows = page.locator('#sign-in [data-sign-in-row="passkey"]');
    await expect(rows).toHaveCount(1);
    await expect(rows.first().locator("[data-sign-in-name]")).toHaveText("Recovered");
    const after = (await context.cookies(PK)).find((c) => c.name === "gs_session")?.value;
    expect(after).toBeTruthy();
    expect(after).not.toBe(before);

    // The restriction is gone.
    await page.goto(`${PK}/settings/recover`);
    await expect(page).toHaveURL(`${PK}/settings#sign-in`);
    expect((await page.request.get(`${PK}/api/v1/me`)).status()).toBe(200);

    // The link is spent.
    await context.clearCookies();
    await page.goto(`${PK}/login/link#${requireEnv("TEST_RECOVERY_LINK")}`);
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page).toHaveURL(`${PK}/login/link?err=link_invalid`);
    await expect(page.locator('[data-login-link-error="link_invalid"]')).toBeVisible();
    await expect(page.getByRole("button", { name: "Continue" })).toHaveCount(0);
  });
});
