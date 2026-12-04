import { test, expect, type Page, type CDPSession } from "@playwright/test";
import { requireServer } from "./harness";

// Passkeys end to end, with Chromium's virtual authenticator (CDP
// WebAuthn): add one in Settings, sign out and back in with it,
// re-authenticate with it, rename one, remove one, and sign up with one.
//
// A relying party must be a domain, so the harness (ui/e2e/e2e_test.go)
// serves the same server at PASSKEY_BASE_URL, http://localhost:<port>, and
// the other specs stay on 127.0.0.1 (a separate cookie jar). Dev login's
// endpoint is on there, so the spec signs a fresh account in without
// GitHub.

const PK = process.env.PASSKEY_BASE_URL ?? "";

type Authenticator = { cdp: CDPSession; id: string };

// addAuthenticator plugs a platform authenticator into the page that holds
// discoverable credentials and verifies the user without a prompt.
async function addAuthenticator(page: Page, cdp?: CDPSession): Promise<Authenticator> {
  const session = cdp ?? (await page.context().newCDPSession(page));
  await session.send("WebAuthn.enable");
  const { authenticatorId } = await session.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  });
  return { cdp: session, id: authenticatorId };
}

// devSignIn signs a fresh account in through dev login's endpoint (the
// harness's login page keeps its GitHub-only form); the page's request
// context shares the browser's cookies.
async function devSignIn(page: Page, handle: string) {
  const res = await page.request.post(`${PK}/auth/dev/login`, { data: { handle } });
  expect(res.ok()).toBeTruthy();
}

test.describe("passkeys", () => {
  // A client of its own (harness.ts lists them), so these sign-ins spend an
  // auth-tier budget of their own.
  test.use({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.4" } });

  test.beforeAll(async ({ request }) => {
    await requireServer(request, PK, "PASSKEY_BASE_URL");
  });

  test("add, sign in, re-authenticate, rename and remove", async ({ page, context }) => {
    const first = await addAuthenticator(page);
    await devSignIn(page, "pk-e2e");

    // Add a passkey: the only working method, so it cannot be removed.
    await page.goto(`${PK}/settings#sign-in`);
    const section = page.locator("#sign-in");
    const add = section.locator("form[data-passkey-add]");
    await add.getByRole("textbox", { name: "Passkey name" }).fill("Laptop");
    await add.getByRole("button", { name: "Add passkey" }).click();
    const rows = section.locator('[data-sign-in-row="passkey"]');
    await expect(rows).toHaveCount(1);
    await expect(rows.first().locator("[data-sign-in-name]")).toHaveText("Laptop");
    await expect(rows.first().locator("[data-sign-in-only]")).toHaveText("Only method");
    await expect(
      rows.first().getByRole("button", { name: "Remove Passkey sign-in" }),
    ).toBeDisabled();

    // Sign out, then back in with the passkey.
    await context.clearCookies();
    await page.goto(`${PK}/login?next=%2Fsettings`);
    await page.getByRole("button", { name: "Sign in with passkey" }).click();
    await expect(page).toHaveURL(`${PK}/settings`);
    await expect(section.locator('[data-sign-in-row="passkey"] [data-sign-in-name]')).toHaveText(
      "Laptop",
    );
    await expect(section.locator('[data-sign-in-row="passkey"]')).toContainText("last used");

    // Re-authenticate with it: back to next with a new session.
    const before = (await context.cookies(PK)).find((c) => c.name === "gs_session")?.value;
    await page.goto(`${PK}/login/reauth?next=%2Fsettings`);
    await expect(page.getByRole("heading", { name: "Sign in again as pk-e2e" })).toBeVisible();
    await page.getByRole("button", { name: "Continue with passkey" }).click();
    await expect(page).toHaveURL(`${PK}/settings`);
    const after = (await context.cookies(PK)).find((c) => c.name === "gs_session")?.value;
    expect(after).toBeTruthy();
    expect(after).not.toBe(before);

    // A second passkey on another authenticator.
    await first.cdp.send("WebAuthn.removeVirtualAuthenticator", { authenticatorId: first.id });
    await addAuthenticator(page, first.cdp);
    await page.goto(`${PK}/settings#sign-in`);
    await add.getByRole("textbox", { name: "Passkey name" }).fill("Phone");
    await add.getByRole("button", { name: "Add passkey" }).click();
    await expect(rows).toHaveCount(2);
    await expect(section.locator("[data-sign-in-only]")).toHaveCount(0);

    // Rename the phone.
    const phone = rows.filter({ hasText: "Phone" });
    await phone.getByRole("button", { name: "Rename passkey Phone" }).click();
    const rename = phone.locator("form[data-passkey-rename]");
    await rename.getByRole("textbox", { name: "Passkey name" }).fill("Work phone");
    await rename.getByRole("button", { name: "Save" }).click();
    await expect(section.locator("[data-sign-in-name]", { hasText: "Work phone" })).toBeVisible();

    // Remove the laptop; the phone is then the only method.
    const laptop = rows.filter({ hasText: "Laptop" });
    await laptop.getByRole("button", { name: "Remove Passkey sign-in" }).click();
    await laptop.getByRole("button", { name: "Remove method" }).click();
    await expect(rows).toHaveCount(1);
    await expect(rows.first().locator("[data-sign-in-name]")).toHaveText("Work phone");
    await expect(rows.first().locator("[data-sign-in-only]")).toHaveText("Only method");
  });

  test("sign up with a passkey", async ({ page }) => {
    await addAuthenticator(page);
    await page.goto(`${PK}/signup`);
    await page.getByRole("textbox", { name: "Handle" }).fill("pk-signup");
    await page.getByRole("button", { name: "Create passkey" }).click();
    // The new account's recovery codes come first (recovery-codes.spec.ts).
    await expect(page.getByRole("heading", { name: "Save your recovery codes" })).toBeVisible();
    await page.getByRole("checkbox", { name: "I saved these codes" }).check();
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page).toHaveURL(`${PK}/pk-signup`);
    await page.goto(`${PK}/settings#sign-in`);
    await expect(page.locator('#sign-in [data-sign-in-row="passkey"]')).toHaveCount(1);
  });
});
