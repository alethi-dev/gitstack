import { test, expect, type Page } from "@playwright/test";
import { requireEnv, requireServer, signIn } from "./harness";

// The reviewer picker in the review page's meta row. The harness's
// acme/people solo review was written by wren, who co-owns the repo, and
// asks rhea, a writer, to review it; pia owns the repo and rory may only
// read it. wren adds pia from the keyboard, each toggle saving at once,
// then removes her, undoes that and removes her again; the meta row
// catches up when the picker closes, with no reload. rhea may add but not
// remove; rory sees the row read-only and the API refuses her. The spec
// leaves rhea the only reviewer, as it found it.

const BASE = process.env.BASE_URL ?? "";

function reviewURL() {
  return `${BASE}/${requireEnv("TEST_PEOPLE_REPO")}/reviews/${requireEnv("TEST_PEOPLE_REVIEW")}`;
}

// names reads the meta row's handles.
const names = (page: Page) =>
  page.getByTestId("review-reviewers").locator('[data-testid="review-reviewers-names"] .handle');

function watchErrors(page: Page): string[] {
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  page.on("console", (m) => {
    if (m.type() === "error" && !m.text().includes("favicon")) errors.push(m.text());
  });
  return errors;
}

test.describe.serial("Review reviewers", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("the author adds a reviewer and removes them", async ({ page, context }) => {
    await signIn(context, BASE, "TEST_PEOPLE_AUTHOR_SESSION");
    const errors = watchErrors(page);
    let loads = 0;
    page.on("load", () => loads++);
    await page.goto(reviewURL(), { waitUntil: "load" });
    const row = page.getByTestId("review-reviewers");
    await expect(names(page)).toHaveText(["rhea"]);

    const toggle = row.getByRole("button", { name: "Edit reviewers" });
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    const panel = page.locator("#rv-reviewers-panel");
    await expect(panel).toBeVisible();
    const list = panel.getByRole("listbox", { name: "Reviewers" });
    await expect(list).toBeFocused();
    // Who can approve, the author left out; rhea, already asked, selected.
    const pia = panel.getByRole("option", { name: /^pia,/ });
    const rhea = panel.getByRole("option", { name: /^rhea,/ });
    await expect(pia).toHaveAttribute("aria-selected", "false");
    await expect(rhea).toHaveAttribute("aria-selected", "true");
    await expect(panel.getByRole("option", { name: /^wren,/ })).toHaveCount(0);

    // Keyboard: down to pia, Space asks her at once, Escape closes.
    const saved = page.waitForResponse(
      (r) => r.url().endsWith("/reviewers") && r.request().method() === "POST",
    );
    await page.keyboard.press("ArrowDown");
    await expect(list).toHaveAttribute(
      "aria-activedescendant",
      (await rhea.getAttribute("id")) ?? "",
    );
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press(" ");
    await expect(pia).toHaveAttribute("aria-selected", "true");
    expect((await saved).status()).toBe(200);
    await expect(panel.locator("[data-rv-reviewers-live]")).toHaveText("pia requested");
    await page.keyboard.press("Escape");
    await expect(panel).toBeHidden();
    await expect(names(page)).toHaveText(["rhea", "pia"]);
    await expect(row.getByRole("button", { name: "Edit reviewers" })).toBeFocused();

    // Remove her, undo, remove her again, and click away.
    await row.getByRole("button", { name: "Edit reviewers" }).click();
    const again = page.locator("#rv-reviewers-panel");
    await again.getByRole("option", { name: /^pia,/ }).click();
    await expect(again.locator("[data-rv-reviewers-said]")).toHaveText("Removed pia.");
    await again.getByRole("button", { name: "Undo" }).click();
    await expect(again.getByRole("option", { name: /^pia,/ })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await expect(again.locator("[data-rv-reviewers-foot]")).toBeHidden();
    await again.getByRole("option", { name: /^pia,/ }).click();
    await expect(again.getByRole("option", { name: /^pia,/ })).toHaveAttribute(
      "aria-selected",
      "false",
    );
    await page.locator("h1").click();
    await expect(again).toBeHidden();
    await expect(names(page)).toHaveText(["rhea"]);
    expect(loads).toBe(1);

    await page.reload({ waitUntil: "load" });
    await expect(names(page)).toHaveText(["rhea"]);
    expect(errors).toEqual([]);
  });

  test("a writer may add a reviewer but not remove one", async ({ page, context }) => {
    await signIn(context, BASE, "TEST_PEOPLE_WRITER_SESSION");
    await page.goto(reviewURL(), { waitUntil: "load" });
    const row = page.getByTestId("review-reviewers");
    await row.getByRole("button", { name: "Edit reviewers" }).click();
    const panel = page.locator("#rv-reviewers-panel");
    const rhea = panel.getByRole("option", { name: /^rhea,/ });
    await expect(rhea).toHaveAttribute("aria-selected", "true");
    await expect(rhea).toHaveAttribute("aria-disabled", "true");
    await expect(rhea.locator(".rv-lock")).toHaveAttribute(
      "title",
      "Only a repo admin can remove a reviewer",
    );
    await expect(panel.getByRole("option", { name: /^pia,/ })).not.toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await page.keyboard.press("Escape");
  });

  test("a reader sees the reviewers and cannot change them", async ({ page, context }) => {
    await signIn(context, BASE, "TEST_PEOPLE_READER_SESSION");
    await page.goto(reviewURL(), { waitUntil: "load" });
    const row = page.getByTestId("review-reviewers");
    await expect(names(page)).toHaveText(["rhea"]);
    await expect(row.getByRole("button")).toHaveCount(0);
    await expect(page.locator("#rv-reviewers-panel")).toHaveCount(0);

    // The API refuses her too, with her session and its token.
    const api = `/api/v1/repos/${requireEnv("TEST_PEOPLE_REPO")}/reviews/${requireEnv("TEST_PEOPLE_REVIEW")}/reviewers`;
    const status = await page.evaluate(async (url) => {
      const token =
        document.querySelector<HTMLMetaElement>('meta[name="csrf-token"]')?.content ?? "";
      const r = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": token },
        body: JSON.stringify({ reviewer_ulid: "pia" }),
      });
      return r.status;
    }, api);
    expect(status).toBe(403);
  });
});
