import { test, expect, type Page } from "@playwright/test";
import {
  CLOSED_PASSKEYS,
  CLOSED_PASSKEYS_INVITE,
  HOSTED,
  SAFETY_INVITES,
  addAuthenticator,
  asClient,
  pickGitHubAccount,
  setAccountEmail,
  setAppAccount,
  signInToGitHubAs,
  signUpWithInvite,
  staleSignIn,
} from "./signin-helpers";
import { requireServer } from "./harness";

// How GitHub gets onto an account that signs in with a passkey, on the
// servers TestSignInE2E (signin_e2e_test.go) starts: Connect GitHub (the
// GitHub App, which then adds GitHub sign-in), "Add this GitHub to it" on
// the signup picker, and the emails a link stores. The harness checks the
// audit rows and the account email after these run. Each test signs up its
// own account from an invite.

const githubRow = (page: Page) => page.locator('#sign-in [data-sign-in-row="github"]');

// expectGitHubSignIn checks Settings lists login as a GitHub sign-in.
async function expectGitHubSignIn(page: Page, base: string, login: string) {
  await page.goto(`${base}/settings#sign-in`);
  await expect(githubRow(page).locator("[data-sign-in-name]")).toHaveText(`@${login}`);
}

// signOut drops the browser's cookies; the authenticator keeps its passkey.
async function signOut(page: Page) {
  await page.context().clearCookies();
}

// startGitHub clicks the login page's GitHub button.
async function startGitHub(page: Page, base: string) {
  await page.goto(`${base}/login`);
  await page.getByRole("link", { name: "Sign in with GitHub" }).click();
}

// chooseLink picks "Add this GitHub to it" on the picker and lands on the
// link's sign-in, which offers no GitHub.
async function chooseLink(page: Page, base: string, login: string) {
  await expect(page).toHaveURL(`${base}/signup/confirm`);
  await page.getByRole("button", { name: "Add this GitHub to it" }).click();
  await expectLinkSignIn(page, base, login);
}

// expectLinkSignIn checks the link's sign-in names the GitHub account.
async function expectLinkSignIn(page: Page, base: string, login: string) {
  await expect(page).toHaveURL(`${base}/signup/link`);
  await expect(page.getByRole("heading", { name: "Sign in to add GitHub" })).toBeVisible();
  await expect(page.locator("[data-signup-github-login]")).toContainText(login);
  await expect(page.getByRole("link", { name: "Sign in with GitHub" })).toHaveCount(0);
}

// signInWithPasskey signs in on the link's sign-in and lands on the page
// that names both accounts.
async function signInWithPasskey(page: Page, base: string, login: string, handle: string) {
  await page.getByRole("button", { name: "Sign in with passkey" }).click();
  await expect(page).toHaveURL(`${base}/signup/link`);
  await expect(page.getByRole("heading", { name: `Add @${login} to @${handle}?` })).toBeVisible();
}

test.describe("Connect GitHub on a passkey account", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, HOSTED, "SIGNIN_HOSTED_URL");
    expect(
      SAFETY_INVITES.length,
      "the harness did not export eight invites",
    ).toBeGreaterThanOrEqual(8);
  });

  test("a stale sign-in signs in again with the passkey, then the connect adds GitHub", async ({
    page,
  }) => {
    await asClient(page, "198.51.100.61");
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, SAFETY_INVITES[0], "conn-a");
    await setAppAccount(page, HOSTED, {
      id: 9101,
      login: "gh-app-a",
      emails: ["conn-a@work.example"],
    });

    await staleSignIn(page, HOSTED);
    await page.goto(`${HOSTED}/settings#account`);
    await page.getByRole("link", { name: "Connect GitHub", exact: true }).click();
    await expect(page).toHaveURL(/\/login\/reauth\?next=%2Fgithub%2Fapp%2Fuser%2Fstart/);
    await expect(page.getByRole("heading", { name: "Sign in again as conn-a" })).toBeVisible();
    await page.getByRole("button", { name: "Continue with passkey" }).click();
    // Back to the start, through the App, and on to Settings.
    await expect(page).toHaveURL(`${HOSTED}/settings`);
    await expectGitHubSignIn(page, HOSTED, "gh-app-a");
  });

  test("a fresh sign-in connects with no second sign-in", async ({ page }) => {
    await asClient(page, "198.51.100.62");
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, SAFETY_INVITES[1], "conn-b");
    await setAppAccount(page, HOSTED, { id: 9102, login: "gh-app-b" });

    const visited: string[] = [];
    page.on("framenavigated", (f) => {
      if (f === page.mainFrame()) visited.push(f.url());
    });
    await page.goto(`${HOSTED}/settings#account`);
    await page.getByRole("link", { name: "Connect GitHub", exact: true }).click();
    await expect(page).toHaveURL(`${HOSTED}/settings`);
    expect(
      visited.some((u) => u.includes("/login/reauth")),
      visited.join("\n"),
    ).toBeFalsy();
    await expectGitHubSignIn(page, HOSTED, "gh-app-b");
  });
});

test.describe("adding a signup's GitHub to an account someone has", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, HOSTED, "SIGNIN_HOSTED_URL");
    await requireServer(request, CLOSED_PASSKEYS, "SIGNIN_CLOSED_PASSKEYS_URL");
  });

  test("an unknown GitHub account goes to the passkey account, and then signs in", async ({
    page,
  }) => {
    await asClient(page, "198.51.100.63");
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, SAFETY_INVITES[2], "own-a");
    await signOut(page);

    await startGitHub(page, HOSTED);
    await signInToGitHubAs(page, { login: "gh-own-a", id: 9201 });
    await chooseLink(page, HOSTED, "gh-own-a");
    await signInWithPasskey(page, HOSTED, "gh-own-a", "own-a");
    await page.getByRole("button", { name: "Add GitHub" }).click();
    await expect(page).toHaveURL(`${HOSTED}/settings#sign-in`);
    await expect(githubRow(page).locator("[data-sign-in-name]")).toHaveText("@gh-own-a");
    // The harness checks that no account gh-own-a was made.

    // GitHub alone now signs in to own-a.
    await signOut(page);
    await startGitHub(page, HOSTED);
    await pickGitHubAccount(page, "gh-own-a");
    await expect(page).toHaveURL(`${HOSTED}/own-a`);
  });

  test("an account with another GitHub account is refused", async ({ page }) => {
    await asClient(page, "198.51.100.64");
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, SAFETY_INVITES[3], "own-b");
    await page.goto(`${HOSTED}/settings#sign-in`);
    await page.getByRole("button", { name: "Add GitHub" }).click();
    await signInToGitHubAs(page, { login: "gh-own-b1", id: 9202 });
    await expect(page).toHaveURL(`${HOSTED}/settings#sign-in`);
    await signOut(page);

    await startGitHub(page, HOSTED);
    await signInToGitHubAs(page, { login: "gh-own-b2", id: 9203 });
    await chooseLink(page, HOSTED, "gh-own-b2");
    await signInWithPasskey(page, HOSTED, "gh-own-b2", "own-b");
    // Refused at once: the message, and no Add GitHub to click.
    await expect(page.locator("[data-signup-link-error]")).toHaveText(
      "This account already has a GitHub account, @gh-own-b1.",
    );
    await expect(page.getByRole("button", { name: "Add GitHub" })).toHaveCount(0);
    await expectGitHubSignIn(page, HOSTED, "gh-own-b1");
  });

  test("Not you? signs out and back in before the link", async ({ page }) => {
    await asClient(page, "198.51.100.65");
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, SAFETY_INVITES[4], "own-c");

    // Still signed in from the signup: the page names that account.
    await page.goto(`${HOSTED}/auth/github/start`);
    await signInToGitHubAs(page, { login: "gh-own-c", id: 9204 });
    await expect(page).toHaveURL(`${HOSTED}/signup/confirm`);
    await page.getByRole("button", { name: "Add this GitHub to it" }).click();
    await expect(page.getByRole("heading", { name: "Add @gh-own-c to @own-c?" })).toBeVisible();

    await page.getByRole("button", { name: "Sign in as someone else" }).click();
    await expectLinkSignIn(page, HOSTED, "gh-own-c");
    const cookies = await page.context().cookies(HOSTED);
    expect(cookies.some((c) => c.name === "gs_session" && c.value !== "")).toBeFalsy();

    await signInWithPasskey(page, HOSTED, "gh-own-c", "own-c");
    await page.getByRole("button", { name: "Add GitHub" }).click();
    await expect(page).toHaveURL(`${HOSTED}/settings#sign-in`);
    await expect(githubRow(page).locator("[data-sign-in-name]")).toHaveText("@gh-own-c");
  });

  test("closed mode with no invite still adds GitHub to an account someone has", async ({
    page,
  }) => {
    await asClient(page, "198.51.100.66");
    await addAuthenticator(page);
    await signUpWithInvite(page, CLOSED_PASSKEYS, CLOSED_PASSKEYS_INVITE, "closed-own");
    await signOut(page);

    await startGitHub(page, CLOSED_PASSKEYS);
    await signInToGitHubAs(page, { login: "gh-closed-own", id: 9301 });
    // No account can be made: the login page's refusal and waitlist come
    // first, with the link under them.
    await expect(page).toHaveURL(`${CLOSED_PASSKEYS}/login?err=signup_closed&link=1`);
    await expect(page.getByText("This server is not accepting new signups.")).toBeVisible();
    await expect(page.getByRole("button", { name: "Join waitlist" })).toBeVisible();
    await expect(page.locator("[data-login-link-github]")).toHaveText(
      "Already have an account? Add this GitHub to it",
    );
    await page.getByRole("link", { name: "Add this GitHub to it" }).click();
    await expectLinkSignIn(page, CLOSED_PASSKEYS, "gh-closed-own");
    await expect(page.locator("[data-signup-link-refused]")).toHaveText(
      "This server is not accepting new signups.",
    );
    await expect(page.getByRole("link", { name: "Back to sign in" })).toHaveAttribute(
      "href",
      "/login?err=signup_closed&link=1",
    );
    await signInWithPasskey(page, CLOSED_PASSKEYS, "gh-closed-own", "closed-own");
    await page.getByRole("button", { name: "Add GitHub" }).click();
    await expect(page).toHaveURL(`${CLOSED_PASSKEYS}/settings#sign-in`);
    await expect(githubRow(page).locator("[data-sign-in-name]")).toHaveText("@gh-closed-own");
  });
});

test.describe("the emails a link stores", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, HOSTED, "SIGNIN_HOSTED_URL");
  });

  test("the verified ones are commit emails, the unverified one is not", async ({ page }) => {
    await asClient(page, "198.51.100.67");
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, SAFETY_INVITES[5], "mail-a");
    // An account email the link must leave alone (the harness checks it).
    await setAccountEmail(page, HOSTED, "own@example.com");

    await page.goto(`${HOSTED}/settings#sign-in`);
    await page.getByRole("button", { name: "Add GitHub" }).click();
    await signInToGitHubAs(page, {
      login: "gh-mail-a",
      id: 9401,
      emails: ["mail-a@example.com", "mail-b@example.com"],
      unverified: ["mail-c@example.com"],
    });
    await expect(page).toHaveURL(`${HOSTED}/settings#sign-in`);

    await page.goto(`${HOSTED}/settings#commit-identity`);
    const options = page.locator("#commit-identity select option");
    const values = await options.evaluateAll((els) =>
      els.map((e) => (e as HTMLOptionElement).value),
    );
    expect(values).toContain("mail-a@example.com");
    expect(values).toContain("mail-b@example.com");
    expect(values).not.toContain("mail-c@example.com");
  });
});
