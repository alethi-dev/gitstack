import { test, expect } from "@playwright/test";
import { requireEnv, requireServer } from "./harness";

// The Commit identity section of /settings: the author line follows the
// form as it changes, Save stores it, and a new email from a session whose
// sign-in is old signs in again first and comes back to the form as sent.
//
// The harness in ui/e2e/e2e_test.go exports TEST_COMMIT_SESSION (carol,
// GitHub-connected with two verified emails, just signed in) and
// TEST_COMMIT_STALE_SESSION (carol, signed in an hour ago). The server has
// no public URL, so GitStack's noreply host is localhost.

const BASE = process.env.BASE_URL ?? "";
const GITHUB_NOREPLY = "7301+carol-gh@users.noreply.github.com";
const GITSTACK_NOREPLY = "carol@users.noreply.localhost";

test.describe("commit identity", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("choosing a name and an email, with the author line in step", async ({ page, context }) => {
    const sid = requireEnv("TEST_COMMIT_SESSION");
    await context.addCookies([{ name: "gs_session", value: sid, url: BASE }]);

    await page.goto(`${BASE}/settings#commit-identity`);
    const section = page.locator("#commit-identity");
    const name = section.getByRole("textbox", { name: "Name" });
    const email = section.getByRole("combobox", { name: "Email" });
    const preview = section.locator("[data-commit-preview]");
    const kind = section.locator("[data-commit-kind]");
    const rail = page.locator("#settings-rail-commit-identity [data-settings-rail-text]");

    await expect(name).toHaveAttribute("placeholder", "Carol");
    await expect(email).toHaveValue(GITHUB_NOREPLY);
    await expect(preview).toHaveText(`Carol <${GITHUB_NOREPLY}>`);
    await expect(kind).toHaveText("GitHub noreply");
    await expect(rail).toHaveText("GitHub noreply");
    await expect(email.locator("option")).toHaveText([
      GITHUB_NOREPLY,
      GITSTACK_NOREPLY,
      "carol@home.example",
      "carol@work.example",
    ]);

    await name.fill("Carol C");
    await expect(preview).toHaveText(`Carol C <${GITHUB_NOREPLY}>`);
    await email.selectOption(GITSTACK_NOREPLY);
    await expect(preview).toHaveText(`Carol C <${GITSTACK_NOREPLY}>`);
    await expect(kind).toHaveText("GitStack noreply");

    await section.getByRole("button", { name: "Save" }).click();
    await expect(section.locator("[data-commit-saved]")).toHaveText("Saved");
    await expect(rail).toHaveText("GitStack noreply");

    // Editing again takes the "Saved" away until the next save.
    await name.fill("Carol Q");
    await expect(section.locator("[data-commit-saved]")).toHaveCount(0);

    await page.reload();
    await expect(name).toHaveValue("Carol C");
    await expect(email).toHaveValue(GITSTACK_NOREPLY);
    await expect(preview).toHaveText(`Carol C <${GITSTACK_NOREPLY}>`);

    // The API's /me names the same author.
    const me = await page.request.get(`${BASE}/api/v1/me`);
    expect(me.ok()).toBeTruthy();
    const body = await me.json();
    expect(body.commit_name).toBe("Carol C");
    expect(body.commit_email).toBe(GITSTACK_NOREPLY);

    // Nothing on the page scrolls sideways on a phone.
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`${BASE}/settings#commit-identity`);
    await expect(preview).toBeVisible();
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
  });

  test("a new email signs in again first and comes back to the form", async ({ page, context }) => {
    const stale = requireEnv("TEST_COMMIT_STALE_SESSION");
    await context.addCookies([{ name: "gs_session", value: stale, url: BASE }]);

    await page.goto(`${BASE}/settings#commit-identity`);
    const section = page.locator("#commit-identity");
    const email = section.getByRole("combobox", { name: "Email" });
    await email.selectOption("carol@work.example");
    await section.getByRole("button", { name: "Save" }).click();

    await expect(page).toHaveURL(/\/login\/reauth\?next=/);
    await expect(page.getByRole("heading", { name: "Sign in again as carol" })).toBeVisible();
    await page.getByRole("textbox", { name: "Local dev" }).fill("carol");
    await page.getByRole("button", { name: "Sign in" }).click();

    await expect(page).toHaveURL(
      /\/settings\?.*commit_email=carol%40work\.example.*#commit-identity$/,
    );
    await expect(email).toHaveValue("carol@work.example");
    await expect(section.locator("[data-commit-preview]")).toHaveText(/ <carol@work\.example>$/);
    await section.getByRole("button", { name: "Save" }).click();
    await expect(section.locator("[data-commit-saved]")).toHaveText("Saved");
    await expect(
      page.locator("#settings-rail-commit-identity [data-settings-rail-text]"),
    ).toHaveText("Verified email");
  });
});
