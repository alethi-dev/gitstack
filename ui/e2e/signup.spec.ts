import { test, expect, type Page } from "@playwright/test";
import { requireServer } from "./harness";
import AxeBuilder from "@axe-core/playwright";

// Signup with the handle picker (/signup, then /signup/confirm after
// GitHub) in a real browser, anonymous. The harness in ui/e2e/e2e_test.go
// runs signup in open mode with the sandbox's stand-in for GitHub, whose
// authorize page the spec answers: Octo-Cat is a new person, alice a
// GitHub account whose login is already someone's handle.

const BASE = process.env.BASE_URL ?? "";

// pickGitHubAccount answers the stand-in's authorize page as login.
async function pickGitHubAccount(page: Page, login: string) {
  await expect(page.getByRole("heading", { name: "Local GitHub" })).toBeVisible();
  await page.getByRole("button", { name: `Continue as @${login}` }).click();
}

async function seriousViolations(page: Page) {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa"]).analyze();
  return results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
}

test.describe("signup", () => {
  // A client of its own (harness.ts lists them), so these sign-ups spend an
  // auth-tier budget of their own.
  test.use({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.3" } });

  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("the handle check answers as you type", async ({ page }) => {
    await page.goto(`${BASE}/signup`);
    await expect(page.getByRole("heading", { name: "Create your account" })).toBeVisible();
    const field = page.getByRole("textbox", { name: "Handle" });
    const state = page.locator("#gs-signup-handle-state [data-handle-state]");
    // The tag sits beside the label; the hint under the field arrives out of
    // band with it.
    const hint = page.locator("#gs-signup-handle-hint");

    for (const [typed, want, text, hintText] of [
      ["new-person", "free", "Available", ""],
      ["alice", "taken", "Taken", ""],
      ["admin", "reserved", "Reserved", ""],
      ["bad_name", "invalid", "Invalid", "Lowercase letters"],
      ["new-person-2", "free", "Available", ""],
    ] as const) {
      await field.fill(typed);
      await expect(state).toHaveAttribute("data-handle-state", want);
      await expect(state).toContainText(text);
      if (hintText) {
        await expect(hint).toContainText(hintText);
      } else {
        await expect(hint).toBeEmpty();
      }
    }
    expect(await seriousViolations(page)).toEqual([]);
  });

  test("a new GitHub account picks a handle, then the account exists", async ({
    page,
    context,
  }) => {
    await page.goto(`${BASE}/signup`);
    await page.getByRole("textbox", { name: "Handle" }).fill("octo-picked");
    await page.getByRole("button", { name: "Continue with GitHub" }).click();
    await pickGitHubAccount(page, "Octo-Cat");

    // Back from GitHub: the picker starts from the handle typed before.
    await expect(page).toHaveURL(`${BASE}/signup/confirm`);
    await expect(page.locator("[data-signup-confirm]")).toHaveAttribute(
      "data-signup-confirm",
      "pick",
    );
    await expect(page.locator("[data-signup-github-login]")).toContainText("Octo-Cat");
    await expect(page.getByRole("textbox", { name: "Handle" })).toHaveValue("octo-picked");
    await expect(page.locator("#gs-signup-handle-state [data-handle-state]")).toHaveAttribute(
      "data-handle-state",
      "free",
    );
    expect(await seriousViolations(page)).toEqual([]);

    await page.getByRole("button", { name: "Create account" }).click();
    await page.waitForURL(`${BASE}/octo-picked`);
    const cookies = await context.cookies(BASE);
    expect(cookies.some((c) => c.name === "gs_session" && c.value !== "")).toBeTruthy();

    // The signup is spent: the picker now says it expired.
    await page.goto(`${BASE}/signup/confirm`);
    await expect(page.locator("[data-signup-confirm]")).toHaveAttribute(
      "data-signup-confirm",
      "expired",
    );
  });

  test("a GitHub login someone holds asks for another handle", async ({ page }) => {
    await page.goto(`${BASE}/login`);
    await page.getByRole("link", { name: "Sign in with GitHub" }).click();
    await pickGitHubAccount(page, "alice");

    await expect(page).toHaveURL(`${BASE}/signup/confirm`);
    await expect(page.getByRole("textbox", { name: "Handle" })).toHaveValue("");
    await expect(page.locator("[data-signup-notice]")).toHaveText(
      "alice is taken. Pick another handle.",
    );

    // Submitting the taken handle anyway keeps the signup and says why.
    await page.getByRole("textbox", { name: "Handle" }).fill("alice");
    await page.getByRole("button", { name: "Create account" }).click();
    await expect(page.locator("#gs-signup-handle-state [data-handle-state]")).toHaveAttribute(
      "data-handle-state",
      "taken",
    );

    await page.getByRole("textbox", { name: "Handle" }).fill("alice-gh");
    await page.getByRole("button", { name: "Create account" }).click();
    await page.waitForURL(`${BASE}/alice-gh`);
  });

  test("the login page offers Create account", async ({ page }) => {
    await page.goto(`${BASE}/login`);
    await page.getByRole("link", { name: "Create account" }).click();
    await expect(page).toHaveURL(/\/signup\?next=/);
  });
});
