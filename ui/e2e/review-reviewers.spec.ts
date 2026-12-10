import { test, expect, type Page } from "@playwright/test";
import { requireEnv, requireServer, signIn } from "./harness";

// The reviewer picker in the review page's meta row. The harness's
// acme/people solo review was written by wren, who co-owns the repo, and
// asks rhea, a writer, to review it; pia owns the repo and rory may only
// read it. wren adds pia from the keyboard, each toggle saving at once,
// then removes her, undoes that and removes her again; the meta row
// catches up when the picker closes, with no reload. rhea may add but not
// remove; rory sees the row read-only and the API refuses her. On the
// repo's two-review stack wren asks pia and the repo's owners on the top
// review only, sees them tagged and counted, and resets them. The spec
// leaves every review's reviewers as it found them.

const BASE = process.env.BASE_URL ?? "";

function reviewURL(id = requireEnv("TEST_PEOPLE_REVIEW")) {
  return `${BASE}/${requireEnv("TEST_PEOPLE_REPO")}/reviews/${id}`;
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

    // The repo's owners are offered as a group.
    await expect(panel.getByRole("option", { name: /^owners,/ })).toHaveCount(1);

    // Keyboard: down to pia, Space asks her at once, Escape closes.
    const saved = page.waitForResponse(
      (r) => r.url().endsWith("/reviewers") && r.request().method() === "POST",
    );
    await page.keyboard.press("ArrowDown");
    await expect(list).toHaveAttribute(
      "aria-activedescendant",
      (await rhea.getAttribute("id")) ?? "",
    );
    const piaID = (await pia.getAttribute("id")) ?? "";
    for (let i = 0; i < 6 && (await list.getAttribute("aria-activedescendant")) !== piaID; i++) {
      await page.keyboard.press("ArrowDown");
    }
    await expect(list).toHaveAttribute("aria-activedescendant", piaID);
    await page.keyboard.press(" ");
    await expect(pia).toHaveAttribute("aria-selected", "true");
    const res = await saved;
    expect(res.status()).toBe(200);
    // A one-review stack has no scope switch: the change goes to the stack.
    expect(res.request().postDataJSON()).toEqual({
      reviewer: piaID.replace("rv-rp-opt-", ""),
      scope: "stack",
    });
    await expect(panel.locator("[data-rv-reviewers-scope]")).toHaveCount(0);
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
      "Only the author or a repo admin can remove a reviewer",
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
        body: JSON.stringify({ reviewer: "pia", scope: "review" }),
      });
      return r.status;
    }, api);
    expect(status).toBe(403);
  });

  test("on a stack, This review tags its own changes and Reset drops them", async ({
    page,
    context,
  }) => {
    await signIn(context, BASE, "TEST_PEOPLE_AUTHOR_SESSION");
    const errors = watchErrors(page);
    const id = requireEnv("TEST_PEOPLE_STACK_REVIEW");
    await page.goto(reviewURL(id), { waitUntil: "load" });
    const row = page.getByTestId("review-reviewers");
    await row.getByRole("button", { name: "Edit reviewers" }).click();
    const panel = page.locator("#rv-reviewers-panel");
    const scope = panel.getByRole("radiogroup", { name: "Apply to" });
    await expect(scope.getByRole("radio", { name: "Whole stack" })).toBeChecked();
    // The harness keeps no per-user settings, so remembering the scope
    // is answered here; the request is what the spec checks.
    const scopes: string[] = [];
    await page.route("**/api/v1/me/reviewer-scope", async (route) => {
      scopes.push(route.request().postDataJSON().scope);
      await route.fulfill({ status: 200, json: { reviewer_scope: scopes.at(-1) } });
    });
    await scope.getByText("This review").click();
    await expect.poll(() => scopes).toEqual(["review"]);

    // pia and the owners, on this review only.
    const pia = panel.getByRole("option", { name: /^pia,/ });
    const owners = panel.getByRole("option", { name: /^owners,/ });
    for (const opt of [pia, owners]) {
      const saved = page.waitForResponse(
        (r) => r.url().endsWith("/reviewers") && r.request().method() === "POST",
      );
      await opt.click();
      const res = await saved;
      expect(res.status()).toBe(200);
      expect(res.request().postDataJSON().scope).toBe("review");
      await expect(opt).toHaveAttribute("aria-selected", "true");
      await expect(opt.locator(".rv-tag")).toHaveText("only here");
    }
    await expect(owners.locator(".avatar.is-group svg")).toHaveCount(1);
    await expect(panel.locator("[data-rv-reviewers-changes]")).toHaveText(
      new RegExp(`2 changes on ${id} only`),
    );
    await page.locator("h1").click();
    await expect(panel).toBeHidden();
    await expect(row.locator('[data-rv-person="owners"] .avatar.is-group')).toHaveCount(1);

    // The tags come back from the server; Reset drops both.
    await page.reload({ waitUntil: "load" });
    await row.getByRole("button", { name: "Edit reviewers" }).click();
    await expect(panel.getByRole("option", { name: /^pia,/ }).locator(".rv-tag")).toHaveText(
      "only here",
    );
    const reset = page.waitForResponse(
      (r) => r.url().endsWith("/reviewer-overrides") && r.request().method() === "DELETE",
    );
    await panel.getByRole("button", { name: "Reset" }).click();
    expect((await reset).status()).toBe(200);
    await expect(panel.getByRole("option", { name: /^pia,/ })).toHaveAttribute(
      "aria-selected",
      "false",
    );
    await expect(panel.locator("[data-rv-reviewers-changes]")).toBeHidden();

    await page.keyboard.press("Escape");
    await page.reload({ waitUntil: "load" });
    await expect(row.locator('[data-rv-person="pia"], [data-rv-person="owners"]')).toHaveCount(0);
    expect(errors).toEqual([]);
  });
});
