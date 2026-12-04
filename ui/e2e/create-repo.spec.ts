import { test, expect } from "@playwright/test";
import { requireEnv, requireServer } from "./harness";

// A user with no GitHub account (a passkey signup) creates a repository
// from the dashboard's New repository card and lands on the new repo's
// page, which shows how to make the first push. This server has no GitHub
// App, so the card offers only the GitStack-hosted create.
//
// The harness in ui/e2e/e2e_test.go exports TEST_PLAIN_SESSION (dana, no
// GitHub at all).

const BASE = process.env.BASE_URL ?? "";

test.describe("create repository without GitHub", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("the dashboard card creates a GitStack repo", async ({ page, context }) => {
    const sid = requireEnv("TEST_PLAIN_SESSION");
    await context.addCookies([{ name: "gs_session", value: sid, url: BASE }]);

    await page.goto(`${BASE}/dashboard`);
    const card = page.locator("#github-create-card");
    await card.locator("summary").click();
    await expect(card.getByLabel("GitHub account")).toHaveCount(0);
    await expect(card.getByRole("button", { name: "Create on GitHub" })).toHaveCount(0);

    // A bad name is refused in the card, which keeps the form.
    await card.getByLabel("Repository").fill("no spaces");
    await card.getByRole("button", { name: "Create", exact: true }).click();
    await expect(page.locator("#github-create-card")).toContainText(
      "Repository name can use letters, numbers, underscores, and hyphens.",
    );

    await page.locator("#github-create-card").getByLabel("Repository").fill("first-repo");
    await page
      .locator("#github-create-card")
      .getByRole("button", { name: "Create", exact: true })
      .click();
    await expect(page).toHaveURL(`${BASE}/dana/first-repo`);
    const empty = page.getByTestId("repo-empty");
    await expect(empty).toContainText("Empty repository");
    await expect(empty.getByRole("textbox", { name: "Clone (clone)" })).toHaveValue(
      "gs clone dana/first-repo",
    );
    await expect(empty.getByRole("textbox", { name: "Clone (remote)" })).toHaveValue(
      `git remote add origin ${BASE}/dana/first-repo.git`,
    );
  });
});
