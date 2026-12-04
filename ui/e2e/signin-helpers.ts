import { expect, type Page, type CDPSession } from "@playwright/test";

// Shared steps of the signin-*.spec.ts specs, which run against the
// servers TestSignInE2E (ui/e2e/signin_e2e_test.go) starts: GitHub sign-in
// on the sandbox's stand-in for GitHub, whose authorize page these answer.

export const HOSTED = process.env.SIGNIN_HOSTED_URL ?? "";
export const ALLOWLIST = process.env.SIGNIN_ALLOWLIST_URL ?? "";
export const CLOSED = process.env.SIGNIN_CLOSED_URL ?? "";
export const HOSTED_INVITES = (process.env.SIGNIN_HOSTED_INVITES ?? "").split(",").filter(Boolean);
export const CLOSED_INVITE = process.env.SIGNIN_CLOSED_INVITE ?? "";
export const SAFETY_INVITES = (process.env.SIGNIN_SAFETY_INVITES ?? "").split(",").filter(Boolean);
export const CLOSED_PASSKEYS = process.env.SIGNIN_CLOSED_PASSKEYS_URL ?? "";
export const CLOSED_PASSKEYS_INVITE = process.env.SIGNIN_CLOSED_PASSKEYS_INVITE ?? "";

// asClient makes the test's requests come from ip (the harness trusts
// 127.0.0.1 as a proxy), so its sign-ins spend an auth-tier budget of
// their own. harness.ts lists each spec's addresses.
export async function asClient(page: Page, ip: string) {
  await page.context().setExtraHTTPHeaders({ "X-Forwarded-For": ip });
}

// addAuthenticator plugs a platform authenticator into the page that holds
// discoverable credentials and verifies the user without a prompt.
export async function addAuthenticator(page: Page): Promise<CDPSession> {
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
  return cdp;
}

// onGitHubPage waits for the stand-in's authorize page.
async function onGitHubPage(page: Page) {
  await expect(page.getByRole("heading", { name: "Local GitHub" })).toBeVisible();
}

// pickGitHubAccount answers the stand-in's page as an account it knows.
export async function pickGitHubAccount(page: Page, login: string) {
  await onGitHubPage(page);
  await page.getByRole("button", { name: `Continue as @${login}` }).click();
}

// signInToGitHubAs answers the stand-in's page as the account typed in:
// its login, user ID, and verified and unverified emails.
export async function signInToGitHubAs(
  page: Page,
  a: { login: string; id?: number; emails?: string[]; unverified?: string[] },
) {
  await onGitHubPage(page);
  await page.getByLabel("Login", { exact: true }).fill(a.login);
  await page.getByLabel("User ID", { exact: true }).fill(a.id ? String(a.id) : "");
  await page.getByLabel("Verified emails", { exact: true }).fill((a.emails ?? []).join(", "));
  await page.getByLabel("Unverified emails", { exact: true }).fill((a.unverified ?? []).join(", "));
  await page.getByRole("button", { name: "Authorize" }).click();
}

// setAppAccount names the GitHub account behind the harness's local GitHub
// App's user token, for the next Connect GitHub (a harness-only endpoint).
export async function setAppAccount(
  page: Page,
  base: string,
  a: { id: number; login: string; emails?: string[]; unverified?: string[] },
) {
  const res = await page.request.post(`${base}/_e2e/app-account`, { data: a });
  expect(res.status()).toBe(204);
}

// setAccountEmail gives the signed-in account an account email, as one
// made by GitHub has (a harness-only endpoint).
export async function setAccountEmail(page: Page, base: string, email: string) {
  const res = await page.request.post(`${base}/_e2e/account-email`, { data: { email } });
  expect(res.status()).toBe(204);
}

// signUpWithInvite opens the invite and makes the account handle with a
// passkey (the page needs an authenticator), saves the recovery codes the
// signup shows, and lands on its profile.
export async function signUpWithInvite(page: Page, base: string, invite: string, handle: string) {
  await page.goto(`${base}${invite}`);
  await expect(page.getByRole("link", { name: "Create account" })).toHaveAttribute(
    "href",
    "/signup",
  );
  // Loaded in full rather than by the link's boosted swap: a handle typed
  // before htmx has processed the swapped-in field sends no check.
  await page.goto(`${base}/signup`);
  await page.getByRole("textbox", { name: "Handle" }).fill(handle);
  await expect(page.locator("#gs-signup-handle-state [data-handle-state]")).toHaveAttribute(
    "data-handle-state",
    "free",
  );
  await page.getByRole("button", { name: "Create passkey" }).click();
  await expect(page.getByRole("heading", { name: "Save your recovery codes" })).toBeVisible();
  await page.getByRole("checkbox", { name: "I saved these codes" }).check();
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page).toHaveURL(`${base}/${handle}`);
}

// staleSignIn moves the browser's sign-in an hour back, past the
// recent-sign-in window (a harness-only endpoint).
export async function staleSignIn(page: Page, base: string) {
  const res = await page.request.post(`${base}/_e2e/stale-session`);
  expect(res.status()).toBe(204);
}
