import { test, expect, type Page } from "@playwright/test";
import {
  ALLOWLIST,
  CLOSED,
  CLOSED_INVITE,
  HOSTED,
  asClient,
  pickGitHubAccount,
  signInToGitHubAs,
} from "./signin-helpers";
import { requireServer } from "./harness";

// GitHub sign-in through the sandbox's stand-in for GitHub, under each
// signup mode (TestSignInE2E's servers): an account that exists signs in,
// and a GitHub account with none signs up through /signup/confirm when the
// mode, or an invite, admits it.

// startGitHub clicks the login page's GitHub button.
async function startGitHub(page: Page, base: string) {
  await page.goto(`${base}/login`);
  await page.getByRole("link", { name: "Sign in with GitHub" }).click();
}

// confirmSignup checks the handle picker names login and prefills its
// handle from it, then creates the account and lands on its profile.
async function confirmSignup(page: Page, base: string, login: string) {
  await expect(page).toHaveURL(`${base}/signup/confirm`);
  await expect(page.locator("[data-signup-confirm]")).toHaveAttribute(
    "data-signup-confirm",
    "pick",
  );
  await expect(page.locator("[data-signup-github-login]")).toContainText(login);
  await expect(page.getByRole("textbox", { name: "Handle" })).toHaveValue(login);
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page).toHaveURL(`${base}/${login}`);
  const cookies = await page.context().cookies(base);
  expect(cookies.some((c) => c.name === "gs_session" && c.value !== "")).toBeTruthy();
}

test.describe("GitHub sign-in, open mode (hosted)", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, HOSTED, "SIGNIN_HOSTED_URL");
  });

  test("an existing GitHub user signs in", async ({ page }) => {
    await asClient(page, "198.51.100.40");
    await startGitHub(page, HOSTED);
    await pickGitHubAccount(page, "gh-known");
    await expect(page).toHaveURL(`${HOSTED}/known`);
    await page.goto(`${HOSTED}/settings#sign-in`);
    const row = page.locator('#sign-in [data-sign-in-row="github"]');
    await expect(row.locator("[data-sign-in-name]")).toHaveText("@gh-known");
    await expect(row).toContainText("last used");
  });

  test("an unknown GitHub user signs up", async ({ page }) => {
    await asClient(page, "198.51.100.41");
    await startGitHub(page, HOSTED);
    await signInToGitHubAs(page, { login: "gh-open-new", emails: ["open-new@example.com"] });
    await confirmSignup(page, HOSTED, "gh-open-new");
  });

  test("cancelling on GitHub comes back to the login page", async ({ page }) => {
    await asClient(page, "198.51.100.42");
    await startGitHub(page, HOSTED);
    await expect(page.getByRole("heading", { name: "Local GitHub" })).toBeVisible();
    await page.getByRole("button", { name: "Cancel" }).click();
    await expect(page).toHaveURL(/\/login\?err=cancelled/);
    await expect(page.getByText("Sign-in was cancelled.")).toBeVisible();
  });
});

test.describe("GitHub sign-in, allowlist mode", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, ALLOWLIST, "SIGNIN_ALLOWLIST_URL");
  });

  test("a login on the allowlist signs up", async ({ page }) => {
    await asClient(page, "198.51.100.43");
    await startGitHub(page, ALLOWLIST);
    await signInToGitHubAs(page, { login: "gh-listed" });
    await confirmSignup(page, ALLOWLIST, "gh-listed");
  });

  test("a login off it is refused", async ({ page }) => {
    await asClient(page, "198.51.100.44");
    await startGitHub(page, ALLOWLIST);
    await signInToGitHubAs(page, { login: "gh-unlisted" });
    await expect(page).toHaveURL(/\/login\?err=not_allowed/);
    await expect(
      page.getByText("Your GitHub account is not on this server's allowlist."),
    ).toBeVisible();
  });
});

test.describe("GitHub sign-in, closed mode", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, CLOSED, "SIGNIN_CLOSED_URL");
  });

  test("a GitHub user without an invite is refused", async ({ page }) => {
    await asClient(page, "198.51.100.45");
    await startGitHub(page, CLOSED);
    await signInToGitHubAs(page, { login: "gh-uninvited" });
    await expect(page).toHaveURL(/\/login\?err=signup_closed/);
    await expect(page.getByText("This server is not accepting new signups.")).toBeVisible();
  });

  test("an invite admits a GitHub signup", async ({ page }) => {
    expect(CLOSED_INVITE, "the harness did not export SIGNIN_CLOSED_INVITE").not.toBe("");
    await asClient(page, "198.51.100.46");
    await page.goto(`${CLOSED}${CLOSED_INVITE}`);
    await page.getByRole("link", { name: "Continue with GitHub" }).click();
    await signInToGitHubAs(page, { login: "gh-invited" });
    await confirmSignup(page, CLOSED, "gh-invited");
  });
});
