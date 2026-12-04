import { test, expect, type Page, type CDPSession } from "@playwright/test";
import { readFile } from "node:fs/promises";
import { requireServer } from "./harness";

// Recovery codes end to end, with Chromium's virtual authenticator: sign up
// with a passkey, save the codes the signup shows, lose the passkey, get
// back in with a code, add a new passkey, sign in with it, and find the used
// code spent.
//
// The harness (ui/e2e/e2e_test.go) serves passkeys and passkey signup at
// PASSKEY_BASE_URL (http://localhost:<port>).

const PK = process.env.PASSKEY_BASE_URL ?? "";

type Authenticator = { cdp: CDPSession; id: string };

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

test.describe("recovery codes", () => {
  // A client of its own (harness.ts lists them), so these sign-ins spend an
  // auth-tier budget of their own.
  test.use({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.50" } });

  test.beforeAll(async ({ request }) => {
    await requireServer(request, PK, "PASSKEY_BASE_URL");
  });

  test("save at signup, recover with one, and it is spent", async ({ page, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: PK });
    const first = await addAuthenticator(page);

    // 1. Sign up with a passkey: the codes come first.
    await page.goto(`${PK}/signup`);
    await page.getByRole("textbox", { name: "Handle" }).fill("rc-e2e");
    await page.getByRole("button", { name: "Create passkey" }).click();
    await expect(page).toHaveURL(`${PK}/settings/recovery-codes?next=%2Frc-e2e`);
    await expect(page.getByRole("heading", { name: "Save your recovery codes" })).toBeVisible();
    const items = page.locator("[data-recovery-codes] [data-recovery-code]");
    await expect(items).toHaveCount(10);
    const codes = (await items.allTextContents()).map((c) => c.trim());
    for (const c of codes) expect(c).toMatch(/^[0-9A-HJKMNP-TV-Z]{4}(-[0-9A-HJKMNP-TV-Z]{4}){3}$/);

    // 2. Save them: Copy, Download, then the box opens Continue.
    await page.getByRole("button", { name: "Copy" }).click();
    await expect(page.locator("[data-copy-label]")).toHaveText("Copied");
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(codes.join("\n"));
    const [download] = await Promise.all([
      page.waitForEvent("download"),
      page.getByRole("button", { name: "Download" }).click(),
    ]);
    expect(download.suggestedFilename()).toBe("gitstack-recovery-codes-rc-e2e.txt");
    const text = await readFile((await download.path())!, "utf8");
    expect(text).toContain("GitStack recovery codes for @rc-e2e");
    for (const c of codes) expect(text).toContain(c);
    const cont = page.getByRole("button", { name: "Continue" });
    await expect(cont).toBeDisabled();
    await page.getByRole("checkbox", { name: "I saved these codes" }).check();
    await cont.click();
    await expect(page).toHaveURL(`${PK}/rc-e2e`);
    // Shown once: the page no longer has them.
    await page.goto(`${PK}/settings/recovery-codes`);
    await expect(page.locator("[data-recovery-code]")).toHaveCount(0);
    await expect(page.locator("[data-recovery-codes-status]")).toContainText("10 of 10 left");

    // 3. The passkey is lost.
    await first.cdp.send("WebAuthn.removeVirtualAuthenticator", { authenticatorId: first.id });
    await context.clearCookies();

    // 4. Use a code, typed loosely, from the sign-in page.
    await page.goto(`${PK}/login`);
    await page.getByRole("link", { name: "Use a recovery code" }).click();
    await expect(page).toHaveURL(`${PK}/login/recovery-code`);
    await page.getByRole("textbox", { name: "Handle" }).fill("rc-e2e");
    await page
      .getByRole("textbox", { name: "Recovery code" })
      .fill(codes[0].toLowerCase().replaceAll("-", " "));
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page).toHaveURL(`${PK}/settings/recover`);
    await expect(page.locator("[data-recover-account]")).toHaveText("Recovering @rc-e2e");
    await page.goto(`${PK}/dashboard`);
    await expect(page).toHaveURL(`${PK}/settings/recover`);

    // 5. Add a new passkey: the recovery completes.
    const second = await addAuthenticator(page, first.cdp);
    await page.getByRole("textbox", { name: "Passkey name" }).fill("New laptop");
    await page.getByRole("button", { name: "Add passkey" }).click();
    await expect(page).toHaveURL(`${PK}/settings#sign-in`);
    await expect(page.locator('#sign-in [data-sign-in-row="passkey"]')).toHaveCount(2);
    await expect(page.locator("#sign-in [data-recovery-codes-summary]")).toContainText(
      "9 of 10 left",
    );

    // 6. Sign in with the new passkey.
    await context.clearCookies();
    await page.goto(`${PK}/login?next=%2Fsettings`);
    await page.getByRole("button", { name: "Sign in with passkey" }).click();
    await expect(page).toHaveURL(`${PK}/settings`);
    await expect(
      page.locator('#sign-in [data-sign-in-row="passkey"]', { hasText: "New laptop" }),
    ).toContainText("last used");
    expect(second.id).toBeTruthy();

    // 7. The used code is spent.
    await context.clearCookies();
    await page.goto(`${PK}/login/recovery-code`);
    await page.getByRole("textbox", { name: "Handle" }).fill("rc-e2e");
    await page.getByRole("textbox", { name: "Recovery code" }).fill(codes[0]);
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page.locator('[data-recovery-code-error="code_invalid"]')).toHaveText(
      "That handle and code don't match an unused recovery code.",
    );
    await expect(page.getByRole("textbox", { name: "Handle" })).toHaveValue("rc-e2e");
  });
});
