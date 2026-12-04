import { test, expect } from "@playwright/test";
import { requireServer } from "./harness";

// Re-authentication before an action that needs a recent sign-in, here a
// gs login's Approve: a session whose sign-in is old goes to the
// re-authentication page, signs in again with one of the account's own
// methods (dev login, which the harness turns on), and comes back to the
// confirm page with a new session.
//
// The harness in ui/e2e/e2e_test.go exports TEST_STALE_SESSION (the repo
// owner, bob, signed in an hour ago) and TEST_CLI_REAUTH (a handshake
// begun from this machine's address).

const BASE = process.env.BASE_URL ?? "";

test.describe("re-authentication", () => {
  // A client of its own (harness.ts lists them), so the re-authentication
  // spends an auth-tier budget of its own; the harness begins the handshake
  // from this address.
  test.use({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.2" } });

  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("approving a gs login signs in again first, as the same account", async ({
    page,
    context,
  }) => {
    const id = process.env.TEST_CLI_REAUTH;
    const stale = process.env.TEST_STALE_SESSION;
    expect(id && stale, "the harness did not export a stale session and a handshake").toBeTruthy();
    await context.addCookies([{ name: "gs_session", value: stale!, url: BASE }]);

    await page.goto(`${BASE}/login/cli?h=${id}`);
    await expect(page).toHaveURL(/\/login\/reauth\?next=/);
    await expect(page.getByRole("heading", { name: "Sign in again as bob" })).toBeVisible();
    const handle = page.getByRole("textbox", { name: "Local dev" });

    // Signing in as someone else does not count.
    await handle.fill("alice");
    await page.getByRole("button", { name: "Sign in" }).click();
    await expect(page).toHaveURL(/err=reauth_wrong_account/);
    await expect(page.locator('[data-reauth-error="reauth_wrong_account"]')).toHaveText(
      "That sign-in was for another account.",
    );

    await page.getByRole("textbox", { name: "Local dev" }).fill("bob");
    await page.getByRole("button", { name: "Sign in" }).click();
    await expect(page).toHaveURL(`${BASE}/login/cli?h=${id}`);
    const card = page.locator("[data-cli-login]");
    await expect(card).toHaveAttribute("data-cli-login", "confirm");

    // The re-authentication rotated the session.
    const cookies = await context.cookies(BASE);
    const now = cookies.find((c) => c.name === "gs_session");
    expect(now?.value).toBeTruthy();
    expect(now?.value).not.toBe(stale);

    await page
      .getByRole("textbox", { name: "Code from your terminal" })
      .fill(process.env.TEST_CLI_REAUTH_CODE ?? "");
    await page.getByRole("button", { name: "Approve" }).click();
    await expect(card).toHaveAttribute("data-cli-login", "approved");
  });
});
