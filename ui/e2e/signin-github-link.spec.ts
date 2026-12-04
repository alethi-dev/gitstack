import { test, expect, type Page } from "@playwright/test";
import {
  HOSTED,
  HOSTED_INVITES,
  addAuthenticator,
  asClient,
  pickGitHubAccount,
  signInToGitHubAs,
  signUpWithInvite,
  staleSignIn,
} from "./signin-helpers";
import { requireServer } from "./harness";

// A passkey-only account adds GitHub in Settings, Sign-in methods, on
// production's shape (TestSignInE2E's hosted server, no dev login), with
// GitHub on the sandbox's stand-in for GitHub. Each test signs up its own
// account from an invite.

const rows = (page: Page) => page.locator("#sign-in [data-sign-in-row]");
const rail = (page: Page) => page.locator("#settings-rail-sign-in [data-settings-rail-text]");

// expectCommitEmail checks the Commit identity section's email and its kind.
async function expectCommitEmail(page: Page, email: string, kind: string) {
  await page.goto(`${HOSTED}/settings#commit-identity`);
  const section = page.locator("#commit-identity");
  await expect(section.getByRole("combobox", { name: "Email" })).toHaveValue(email);
  await expect(section.locator("[data-commit-kind]")).toHaveText(kind);
}

// addGitHub clicks Add GitHub on the section.
async function addGitHub(page: Page) {
  await page.goto(`${HOSTED}/settings#sign-in`);
  await page.getByRole("button", { name: "Add GitHub" }).click();
}

// removeMethod removes the row's method through its confirm strip.
async function removeMethod(page: Page, label: "Passkey" | "GitHub") {
  const row = page.locator(
    `#sign-in [data-sign-in-row="${label === "Passkey" ? "passkey" : "github"}"]`,
  );
  await row.getByRole("button", { name: `Remove ${label} sign-in` }).click();
  await row.getByRole("button", { name: "Remove method" }).click();
}

test.describe("linking GitHub to a passkey account", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, HOSTED, "SIGNIN_HOSTED_URL");
    expect(HOSTED_INVITES.length, "the harness did not export four invites").toBeGreaterThanOrEqual(
      4,
    );
  });

  test("a stale sign-in signs in again, GitHub links, then the passkey goes", async ({
    page,
    context,
  }) => {
    await asClient(page, "198.51.100.31");
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, HOSTED_INVITES[1], "link-a");
    await expectCommitEmail(page, "link-a@users.noreply.localhost", "GitStack noreply");

    // A sign-in from an hour ago goes to sign in again first.
    await staleSignIn(page, HOSTED);
    await addGitHub(page);
    await expect(page).toHaveURL(/\/login\/reauth\?next=/);
    await expect(page.getByRole("heading", { name: "Sign in again as link-a" })).toBeVisible();
    await page.getByRole("button", { name: "Continue with passkey" }).click();
    await expect(page).toHaveURL(/\/settings/);

    // Now the link goes through.
    await addGitHub(page);
    await signInToGitHubAs(page, { login: "gh-link-a", id: 8801, emails: ["link-a@work.example"] });
    await expect(page).toHaveURL(`${HOSTED}/settings#sign-in`);
    const github = page.locator('#sign-in [data-sign-in-row="github"]');
    await expect(github.locator("[data-sign-in-name]")).toHaveText("@gh-link-a");
    await expect(rows(page)).toHaveCount(2);
    await expect(rail(page)).toHaveText("2 methods");
    await expect(page.locator('[data-add-sign-in="github"]')).toHaveCount(0);

    // Commits now default to the GitHub noreply.
    await expectCommitEmail(page, "8801+gh-link-a@users.noreply.github.com", "GitHub noreply");

    // GitHub signs in on its own.
    await context.clearCookies();
    await page.goto(`${HOSTED}/login?next=%2Fsettings`);
    await page.getByRole("link", { name: "Sign in with GitHub" }).click();
    await pickGitHubAccount(page, "gh-link-a");
    await expect(page).toHaveURL(`${HOSTED}/settings`);

    // So the passkey can go, and GitHub is then the last method.
    await removeMethod(page, "Passkey");
    await expect(rows(page)).toHaveCount(1);
    await expect(github.locator("[data-sign-in-only]")).toHaveText("Only method");
    await expect(github.getByRole("button", { name: "Remove GitHub sign-in" })).toBeDisabled();
    await expect(rail(page)).toHaveText("GitHub only");
  });

  test("GitHub goes while a passkey remains, and the passkey cannot", async ({ page }) => {
    await asClient(page, "198.51.100.32");
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, HOSTED_INVITES[2], "link-b");

    // Just signed in: no second sign-in is asked for.
    await addGitHub(page);
    await signInToGitHubAs(page, { login: "gh-link-b", id: 8802 });
    await expect(page).toHaveURL(`${HOSTED}/settings#sign-in`);
    await expect(rows(page)).toHaveCount(2);

    await removeMethod(page, "GitHub");
    await expect(rows(page)).toHaveCount(1);
    const passkey = page.locator('#sign-in [data-sign-in-row="passkey"]');
    await expect(passkey.locator("[data-sign-in-only]")).toHaveText("Only method");
    await expect(passkey.getByRole("button", { name: "Remove Passkey sign-in" })).toBeDisabled();
    await expect(rail(page)).toHaveText("Passkey only");
    await expect(page.getByRole("button", { name: "Add GitHub" })).toBeVisible();
  });

  test("a GitHub account another user signs in with is refused", async ({ page }) => {
    await asClient(page, "198.51.100.33");
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, HOSTED_INVITES[3], "link-c");

    // @gh-known is the account `known` signs in with.
    await addGitHub(page);
    await pickGitHubAccount(page, "gh-known");
    await expect(page).toHaveURL(/sign_in_err=github_account_taken/);
    await expect(page.locator("[data-sign-in-error]")).toHaveText(
      "That GitHub account is connected to another GitStack account.",
    );
    await expect(rows(page)).toHaveCount(1);
    await expect(page.locator('#sign-in [data-sign-in-row="github"]')).toHaveCount(0);
  });
});
