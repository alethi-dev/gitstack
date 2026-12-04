import { test, expect, type Page } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// GitStack issues: the new-issue form, the issue page and its pickers.
//
// Runs against the in-process harness in ui/e2e/e2e_test.go as the repo's
// owner (TEST_SESSION), and fails when BASE_URL is unreachable, like the
// other specs.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const OWNER = "bob";

interface IssueOut {
  ref: string;
  title: string;
  labels: { name: string; color: string }[];
  assignees: string[];
}

// fileIssue files an issue through the API as the signed-in owner, with
// the CSRF token a page of theirs carries.
async function fileIssue(
  page: Page,
  body: Record<string, unknown>,
): Promise<IssueOut & { url: string }> {
  await page.goto(`${BASE}/${REPO}/issues`, { waitUntil: "domcontentloaded" });
  const csrf = await page.locator('meta[name="csrf-token"]').getAttribute("content");
  const res = await page.request.post(`${BASE}/api/v1/repos/${REPO}/issues`, {
    data: body,
    headers: { "X-CSRF-Token": csrf ?? "" },
  });
  expect(res.status()).toBe(201);
  return (await res.json()) as IssueOut & { url: string };
}

async function listIssues(page: Page): Promise<IssueOut[]> {
  const res = await page.request.get(`${BASE}/api/v1/repos/${REPO}/issues?state=all`);
  expect(res.ok()).toBe(true);
  const body = (await res.json()) as { issues: IssueOut[] };
  return body.issues;
}

test.describe("GitStack issues", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  // A boosted visit runs the page's issues.js again. Each run used to add
  // another set of document listeners, so on a second visit to the form a
  // picker's button opened its panel and closed it in the same click, and
  // File issue posted once per run: two issues for one submit.
  test("files one issue, with its labels and assignees, after a second visit to the form", async ({
    page,
  }) => {
    const posts: string[] = [];
    page.on("request", (r) => {
      if (r.method() === "POST" && r.url().endsWith(`/api/v1/repos/${REPO}/issues`)) {
        posts.push(r.url());
      }
    });

    await page.goto(`${BASE}/${REPO}/issues`, { waitUntil: "domcontentloaded" });
    await page.getByTestId("issues-new").click();
    await expect(page.getByTestId("issue-new-form")).toBeVisible();
    await page.locator(".iss-r-sub a", { hasText: "Issues" }).click();
    await expect(page.getByTestId("issues-new")).toBeVisible();
    await page.getByTestId("issues-new").click();
    await expect(page.getByTestId("issue-new-form")).toBeVisible();
    // The repo has templates; this issue starts blank.
    await page.locator('[data-issue-template=""]').click();

    const labels = page.getByTestId("issue-label-picker");
    await page.locator('[data-issue-pick-toggle="label"]').click();
    await expect(labels.locator("[data-issue-pick-panel]")).toBeVisible();
    await labels.locator("[data-issue-pick-input]").fill("flaky");
    await labels.locator("[data-issue-pick-input]").press("Enter");
    await expect(labels.locator("[data-issue-pick-shown]")).toContainText("flaky");
    await page.keyboard.press("Escape");
    await expect(labels.locator("[data-issue-pick-panel]")).toBeHidden();
    // Escape hands the focus back to the button that opened the panel.
    await expect(page.locator('[data-issue-pick-toggle="label"]')).toBeFocused();

    const people = page.getByTestId("issue-assignee-picker");
    await page.locator('[data-issue-pick-toggle="assignee"]').click();
    await expect(people.locator("[data-issue-pick-panel]")).toBeVisible();
    await people.locator(`[data-issue-pick-name="${OWNER}"] input`).check();
    await page.keyboard.press("Escape");
    await expect(people.locator("[data-issue-pick-shown]")).toContainText(OWNER);

    const title = `Filed once ${Date.now()}`;
    await page.getByTestId("issue-new-title").fill(title);
    await page.getByTestId("issue-new-body").fill("Steps to reproduce.");
    await page.getByTestId("issue-new-submit").click();
    await expect(page).toHaveURL(new RegExp(`/${REPO}/issues/I\\d+$`));
    await expect(page.locator("h1")).toHaveText(title);

    expect(posts).toHaveLength(1);
    const filed = (await listIssues(page)).filter((i) => i.title === title);
    expect(filed).toHaveLength(1);
    expect(filed[0].labels.map((l) => l.name)).toEqual(["flaky"]);
    expect(filed[0].assignees).toEqual([OWNER]);
  });

  // The rail beside the conversation stays in view as a long issue
  // scrolls, as the review page's rail does.
  test("keeps the rail in view while a long issue scrolls", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 700 });
    const long = Array.from({ length: 80 }, (_, i) => `Line ${i + 1} of a long report.`).join(
      "\n\n",
    );
    const made = await fileIssue(page, {
      title: `Long ${Date.now()}`,
      body: long,
      labels: ["bug"],
    });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    const rail = page.getByTestId("issue-rail");
    await expect(rail).toBeVisible();
    await page.locator("main").evaluate((m) => {
      m.scrollTop = m.scrollHeight;
    });
    const box = await rail.boundingBox();
    expect(box).not.toBeNull();
    expect(box!.y).toBeGreaterThanOrEqual(0);
    expect(box!.y).toBeLessThan(200);
  });

  // A composer previews its Markdown as it will post: the new-issue form's
  // description and the issue page's comment box.
  test("previews Markdown on the new-issue form and in a comment", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/issues/new?template=blank`, { waitUntil: "domcontentloaded" });
    await page.getByTestId("issue-new-body").fill("**bold** and `code`");
    await page.getByTestId("issue-md-preview-tab").click();
    const formPreview = page.getByTestId("issue-md-preview");
    await expect(formPreview.locator("strong")).toHaveText("bold");
    await expect(formPreview.locator("code")).toHaveText("code");
    await expect(page.getByTestId("issue-new-body")).toBeHidden();
    await page.getByRole("tab", { name: "Write" }).click();
    await expect(page.getByTestId("issue-new-body")).toBeVisible();
    await expect(formPreview).toBeHidden();

    const made = await fileIssue(page, { title: `Preview ${Date.now()}` });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    // The comment box's tabs; the description has an editor of its own.
    const composer = page.locator("#issue-actions");
    await composer.getByTestId("issue-md-preview-tab").click();
    await expect(composer.getByTestId("issue-md-preview")).toHaveText("Nothing to preview");
    await composer.getByRole("tab", { name: "Write" }).click();
    await page.locator("#issue-comment-body").fill("- one\n- two");
    await composer.getByTestId("issue-md-preview-tab").click();
    await expect(composer.getByTestId("issue-md-preview").locator("li")).toHaveCount(2);
  });

  // The label picker lists the repo's labels and, for a name none has, a
  // row that makes the label and puts it on the issue when the panel
  // closes.
  test("creates a label from the picker", async ({ page }) => {
    const made = await fileIssue(page, { title: `Labels ${Date.now()}`, labels: ["bug"] });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    const picker = page.getByTestId("issue-label-picker");
    await page.locator('[data-issue-pick-toggle="label"]').click();
    await expect(picker.locator('[data-issue-pick-name="bug"] input')).toBeChecked();
    const create = page.getByTestId("issue-label-create");
    await expect(create).toBeHidden();
    const input = picker.locator("[data-issue-pick-input]");
    await input.fill("bu");
    await expect(create).toBeVisible();
    await input.fill("bug");
    await expect(create).toBeHidden();
    const name = `area-${Date.now()}`;
    await input.fill(name);
    await expect(create).toContainText(name);
    await create.click();
    await expect(picker.locator("[data-issue-pick-shown]")).toContainText(name);
    // The picker saves when its panel closes.
    await page.keyboard.press("Escape");
    await expect
      .poll(async () =>
        (await listIssues(page))
          .find((i) => i.ref === made.ref)
          ?.labels.map((l) => l.name)
          .sort(),
      )
      .toEqual(["bug", name].sort());
  });

  // Closing with text in the comment box posts the text first; it used to
  // close the issue and drop the text with the reload. Close issue is a
  // menu of reasons.
  test("close keeps the comment typed in the box", async ({ page }) => {
    const made = await fileIssue(page, { title: `Close ${Date.now()}` });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    await page.locator("#issue-comment-body").fill("Fixed by the font change.");
    await page.getByTestId("issue-close").locator("summary").click();
    await page.getByRole("menuitem", { name: "Completed" }).click();
    await expect(page.getByTestId("issue-rail")).toContainText("Closed");
    await expect(page.getByTestId("issue-comment")).toContainText("Fixed by the font change.");
    await expect(page.getByRole("button", { name: "Reopen issue" })).toBeVisible();
  });

  // The quick views and filter menus live in the URL: Mine and a label
  // combine, a filter that matches nothing says what it looked for, and
  // Clear filters drops every one.
  test("filters the list by Mine and a label, kept in the URL", async ({ page }) => {
    const stamp = Date.now();
    const label = `area-${stamp}`;
    await fileIssue(page, { title: `Mine ${stamp}`, labels: [label], assignees: [OWNER] });
    await fileIssue(page, { title: `Not mine ${stamp}`, labels: [label] });
    await page.goto(`${BASE}/${REPO}/issues`, { waitUntil: "domcontentloaded" });
    await page.locator("[data-issues-quick=mine]").click();
    await expect(page).toHaveURL(new RegExp(`assignee=${OWNER}`));
    await page.locator("[data-testid=issues-filter-label] summary").click();
    await page.locator("[data-testid=issues-filter-label] [data-issue-menu-filter]").fill(label);
    await page
      .locator(`[data-testid=issues-filter-label] [data-issue-menu-name="${label}"]`)
      .click();
    await expect(page).toHaveURL(new RegExp(`label=${label}`));
    await expect(page).toHaveURL(new RegExp(`assignee=${OWNER}`));
    await expect(page.getByText(`Mine ${stamp}`)).toBeVisible();
    await expect(page.getByText(`Not mine ${stamp}`)).toHaveCount(0);

    await page.goto(`${BASE}/${REPO}/issues?assignee=nobody-${stamp}&label=${label}`, {
      waitUntil: "domcontentloaded",
    });
    await expect(page.getByTestId("issues-no-match")).toContainText(`assigned to nobody-${stamp}`);
    await page.getByTestId("issues-clear").click();
    await expect(page).toHaveURL(new RegExp(`/${REPO}/issues$`));
  });

  // One Close issue menu holds the reasons; Duplicate of searches the
  // repo's issues and closes this one as a duplicate of the one picked.
  test("closes an issue as a duplicate from the close menu", async ({ page }) => {
    const stamp = Date.now();
    const first = await fileIssue(page, { title: `Conversions drift ${stamp}` });
    const dup = await fileIssue(page, { title: `Refunds drift ${stamp}` });
    await page.goto(`${BASE}/${REPO}/issues/${dup.ref}`, { waitUntil: "domcontentloaded" });
    await page.getByTestId("issue-close").locator("summary").click();
    await expect(page.getByRole("menuitem", { name: "Completed" })).toBeVisible();
    await expect(page.getByRole("menuitem", { name: "Not planned" })).toBeVisible();
    await page.locator("[data-issue-dup-open]").click();
    await page.getByTestId("issue-dup-input").fill(first.ref);
    await page.locator(`[data-issue-dup-pick="${first.ref}"]`).click();
    await expect(page.getByTestId("issue-duplicate-of")).toContainText(first.ref);
    await expect(page.getByRole("button", { name: "Reopen issue" })).toBeVisible();
    const after = (await listIssues(page)).find((i) => i.ref === dup.ref) as IssueOut & {
      reason?: string;
      duplicate_of?: string;
    };
    expect(after?.reason).toBe("duplicate");
    expect(after?.duplicate_of).toBe(first.ref);
  });

  // Typing a new issue's title lists the issues whose titles share its
  // words, before it is filed.
  test("shows similar issues while a new issue's title is typed", async ({ page }) => {
    const stamp = Date.now();
    const word = `zebra${stamp}`;
    const like = await fileIssue(page, { title: `Checkout ${word} rounding` });
    await page.goto(`${BASE}/${REPO}/issues/new?template=blank`, { waitUntil: "domcontentloaded" });
    await page.getByTestId("issue-new-title").fill(`Rounding in ${word} checkout`);
    const similar = page.getByTestId("issue-similar");
    await expect(similar.locator(`[data-issue="${like.ref}"]`)).toBeVisible();
    await expect(similar.locator(`[data-issue="${like.ref}"] a`)).toHaveAttribute(
      "target",
      "_blank",
    );
  });

  // The title and the description change in place, and a comment's author
  // edits it there and deletes it.
  test("edits the title, the description and a comment in place", async ({ page }) => {
    const made = await fileIssue(page, { title: `Edit ${Date.now()}`, body: "first words" });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    await page.getByTestId("issue-edit-title").click();
    await page.getByTestId("issue-title-input").fill(`${made.title} again`);
    await page.getByTestId("issue-title-input").press("Enter");
    await expect(page.locator("h1")).toHaveText(`${made.title} again`);

    await page.getByTestId("issue-edit-body").click();
    await page.locator("[data-issue-edit] textarea").first().fill("**better** words");
    await page.getByTestId("issue-edit-save").first().click();
    await expect(page.locator(".iss-r-card-body strong").first()).toHaveText("better");

    await page.locator("#issue-comment-body").fill("a first try");
    await page.getByTestId("issue-comment-submit").click();
    const comment = page.getByTestId("issue-comment").filter({ hasText: "a first try" });
    await comment.getByTestId("issue-comment-edit").click();
    await comment.locator("[data-issue-edit] textarea").fill("a second try");
    await comment.getByTestId("issue-edit-save").click();
    const edited = page.getByTestId("issue-comment").filter({ hasText: "a second try" });
    await expect(edited.locator(".iss-r-card-head")).toContainText("edited");
    await edited.getByTestId("issue-comment-delete").click();
    await page.locator(".gs-confirm-panel button", { hasText: "Delete" }).click();
    await expect(page.getByTestId("issue-comment")).toHaveCount(0);
  });

  // An issue's pickers save once, when their panel closes, not on every
  // checkbox, and the rail redraws without a reload.
  test("saves the label picker once, when its panel closes", async ({ page }) => {
    const stamp = Date.now();
    await fileIssue(page, { title: `Seed ${stamp}`, labels: [`one-${stamp}`, `two-${stamp}`] });
    const made = await fileIssue(page, { title: `Pickers ${stamp}` });
    const patches: string[] = [];
    page.on("request", (r) => {
      if (r.method() === "PATCH" && r.url().endsWith(`/issues/${made.ref}`)) {
        patches.push(r.url());
      }
    });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    await page.locator('[data-issue-pick-toggle="label"]').click();
    const picker = page.getByTestId("issue-label-picker");
    await picker.locator(`[data-issue-pick-name="one-${stamp}"] input`).check();
    await picker.locator(`[data-issue-pick-name="two-${stamp}"] input`).check();
    expect(patches).toHaveLength(0);
    await page.keyboard.press("Escape");
    await expect
      .poll(async () =>
        (await listIssues(page))
          .find((i) => i.ref === made.ref)
          ?.labels.map((l) => l.name)
          .sort(),
      )
      .toEqual([`one-${stamp}`, `two-${stamp}`]);
    expect(patches).toHaveLength(1);
    await expect(
      page.getByTestId("issue-label-picker").locator("[data-issue-pick-shown]"),
    ).toContainText(`two-${stamp}`);
  });

  // A comment that fails to post says so in the card and keeps the text.
  test("keeps a comment that failed to post", async ({ page }) => {
    const made = await fileIssue(page, { title: `Post fails ${Date.now()}` });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    await page.route(`**/issues/${made.ref}/comments`, (route) =>
      route.fulfill({
        status: 502,
        contentType: "application/json",
        body: '{"error":{"code":"tracker_failed","message":"the tracker did not answer"}}',
      }),
    );
    await page.locator("#issue-comment-body").fill("this has to survive");
    await page.getByTestId("issue-comment-submit").click();
    await expect(page.locator("#issue-actions [data-testid=issue-post-error]")).toContainText(
      "Couldn't post. Your comment is still here.",
    );
    await expect(page.locator("#issue-comment-body")).toHaveValue("this has to survive");
  });

  // The chain interleaves the issue's history with its comments, one line
  // per change: labels, the assignee, the close and its reason.
  test("shows each change as a line on the timeline", async ({ page }) => {
    const stamp = Date.now();
    const made = await fileIssue(page, { title: `Timeline ${stamp}`, labels: [`tl-${stamp}`] });
    const csrf = await page.locator('meta[name="csrf-token"]').getAttribute("content");
    const api = `${BASE}/api/v1/repos/${REPO}/issues/${made.ref}`;
    const headers = { "X-CSRF-Token": csrf ?? "" };
    expect(
      (await page.request.patch(api, { data: { add_assignees: [OWNER] }, headers })).ok(),
    ).toBe(true);
    expect(
      (await page.request.post(`${api}/comments`, { data: { body: "Looking." }, headers })).ok(),
    ).toBe(true);
    expect(
      (
        await page.request.post(`${api}/state`, {
          data: { state: "closed", reason: "not_planned" },
          headers,
        })
      ).ok(),
    ).toBe(true);
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    const events = page.getByTestId("issue-event");
    await expect(events.and(page.locator('[data-kind="labeled"]'))).toContainText(`tl-${stamp}`);
    await expect(events.and(page.locator('[data-kind="assigned"]'))).toContainText("self-assigned");
    await expect(events.and(page.locator('[data-kind="closed"]'))).toContainText(
      "closed this as not planned",
    );
    // In time order: the label, the assignment, the comment, the close.
    const order = await page
      .locator('[data-testid="issue-event"], [data-testid="issue-comment"]')
      .evaluateAll((els) => els.map((e) => e.getAttribute("data-kind") ?? "comment"));
    expect(order).toEqual(["labeled", "assigned", "comment", "closed"]);
  });

  // References in the text link; typing one opens suggestions under the
  // caret, and Enter puts the reference in.
  test("links references and suggests them while a comment is typed", async ({ page }) => {
    const stamp = Date.now();
    const target = await fileIssue(page, { title: `Suggest target ${stamp}` });
    const made = await fileIssue(page, {
      title: `Refs ${stamp}`,
      body: `Same as ${target.ref}, not \`${target.ref}\`.`,
    });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    const body = page.getByTestId("issue-chain").locator(".c__rp-md").first();
    await expect(body.locator(`a.gs-ref[href="/${REPO}/issues/${target.ref}"]`)).toHaveText(
      target.ref,
    );
    await expect(body.locator("code")).toHaveText(target.ref);

    const box = page.locator("#issue-comment-body");
    await box.click();
    await box.pressSequentially(`Same as ${target.ref}`);
    const list = page.getByTestId("issue-suggest");
    await expect(list).toBeVisible();
    await expect(list.locator(`[data-issue-ac-insert="${target.ref}"]`)).toBeVisible();
    await expect(list.locator('[aria-selected="true"]')).toHaveCount(1);
    await list.locator(`[data-issue-ac-insert="${target.ref}"]`).hover();
    await page.keyboard.press("Enter");
    await expect(list).toBeHidden();
    await expect(box).toHaveValue(`Same as ${target.ref} `);
    await box.pressSequentially("thanks @");
    await expect(list.locator(`[data-issue-ac-insert="@${OWNER}"]`)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(list).toBeHidden();
    await expect(box).toHaveValue(`Same as ${target.ref} thanks @`);
  });

  // The search bar finds an issue by its title, under Issues, and offers
  // to file a new one titled with the query.
  test("finds issues in the search bar", async ({ page }) => {
    const word = `quokka${Date.now()}`;
    const made = await fileIssue(page, { title: `Search finds ${word}` });
    await page.goto(`${BASE}/${REPO}/issues`, { waitUntil: "domcontentloaded" });
    await page.keyboard.press("Control+k");
    await page.locator("[data-global-search-input]").pressSequentially(word);
    const row = page.locator('[data-search-item="issue"]');
    await expect(row).toHaveCount(1);
    await expect(row).toHaveAttribute("href", `/${REPO}/issues/${made.ref}`);
    const action = page.locator('[data-search-item="action"]');
    await expect(action).toContainText(`New issue in ${REPO}`);
    await action.click();
    await expect(page.getByTestId("issue-new-title")).toHaveValue(`Bug: ${word}`);
  });

  // A writer checks rows (shift-click checks a run) and labels or closes
  // them all with one request.
  test("labels and closes checked rows from the triage bar", async ({ page }) => {
    const stamp = Date.now();
    const label = `triaged-${stamp}`;
    const a = await fileIssue(page, { title: `Bulk A ${stamp}` });
    const b = await fileIssue(page, { title: `Bulk B ${stamp}` });
    const c = await fileIssue(page, { title: `Bulk C ${stamp}` });
    const bulk: string[] = [];
    page.on("request", (r) => {
      if (r.method() === "POST" && r.url().endsWith(`/issues/bulk`)) {
        bulk.push(r.postData() ?? "");
      }
    });
    await page.goto(`${BASE}/${REPO}/issues?q=${stamp}`, { waitUntil: "domcontentloaded" });
    const bar = page.getByTestId("issues-bulk");
    await expect(bar).toBeHidden();
    await page.locator(`[data-issue="${c.ref}"] [data-testid=issues-pick]`).click();
    await page
      .locator(`[data-issue="${a.ref}"] [data-testid=issues-pick]`)
      .click({ modifiers: ["Shift"] });
    await expect(bar).toBeVisible();
    await expect(bar).toContainText("3 selected");
    await page.getByTestId("issues-bulk-label").locator("summary").click();
    const find = page.getByTestId("issues-bulk-label").locator("[data-issue-menu-filter]");
    await find.fill(label);
    await find.press("Enter");
    await page.waitForLoadState("domcontentloaded");
    for (const ref of [a.ref, b.ref, c.ref]) {
      await expect(page.locator(`[data-issue="${ref}"]`)).toContainText(label);
    }
    expect(bulk).toHaveLength(1);

    await page.locator(`[data-issue="${a.ref}"] [data-testid=issues-pick]`).check();
    await page.locator(`[data-issue="${b.ref}"] [data-testid=issues-pick]`).check();
    await page.getByTestId("issues-bulk-close").locator("summary").click();
    await page.locator('[data-issue-bulk-close="not_planned"]').click();
    await expect(page.locator(`[data-issue="${a.ref}"]`)).toHaveCount(0);
    await expect(page.locator(`[data-issue="${b.ref}"]`)).toHaveCount(0);
    await expect(page.locator(`[data-issue="${c.ref}"]`)).toBeVisible();
    expect(bulk).toHaveLength(2);
  });

  // With templates in .gitstack/issue_templates, the form opens on the
  // first; another tab swaps in its title prefix, text and labels where
  // the draft has not changed them; the issue files with its labels.
  test("files an issue from a template", async ({ page }) => {
    await page.goto(`${BASE}/${REPO}/issues/new`, { waitUntil: "domcontentloaded" });
    const tabs = page.getByTestId("issue-templates");
    await expect(tabs.locator('[aria-selected="true"]')).toHaveText("Bug report");
    const title = page.getByTestId("issue-new-title");
    const body = page.getByTestId("issue-new-body");
    await expect(title).toHaveValue("Bug: ");
    await expect(body).toHaveValue(/\*\*Steps\*\*/);
    const shown = page.getByTestId("issue-label-picker").locator("[data-issue-pick-shown]");
    await expect(shown).toContainText("bug");
    await expect(shown).toContainText("triage");

    await tabs.getByRole("tab", { name: "Feature request" }).click();
    await expect(title).toHaveValue("");
    await expect(body).toHaveValue("What should it do, and for whom?\n");
    await expect(shown).toContainText("feature");
    await expect(shown).not.toContainText("triage");
    await tabs.getByRole("tab", { name: "Blank" }).click();
    await expect(body).toHaveValue("");

    await tabs.getByRole("tab", { name: "Bug report" }).click();
    const stamp = Date.now();
    await title.fill(`Bug: from a template ${stamp}`);
    await page.getByTestId("issue-new-submit").click();
    await expect(page).toHaveURL(new RegExp(`/${REPO}/issues/I\\d+$`));
    const filed = (await listIssues(page)).find((i) => i.title === `Bug: from a template ${stamp}`);
    expect(filed?.labels.map((l) => l.name).sort()).toEqual(["bug", "triage"]);
  });

  // Filing an issue follows it; the rail's button stops and starts that.
  test("subscribes and unsubscribes from the rail", async ({ page }) => {
    const made = await fileIssue(page, { title: `Follow ${Date.now()}` });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    const btn = page.getByTestId("issue-subscribe");
    await expect(btn).toHaveAttribute("aria-pressed", "true");
    await expect(btn).toHaveText(/Unsubscribe/);
    await btn.click();
    await expect(btn).toHaveAttribute("aria-pressed", "false");
    await expect(btn).toHaveText(/Subscribe/);
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(page.getByTestId("issue-subscribe")).toHaveAttribute("aria-pressed", "false");
  });

  // A writer sees the command that starts a branch for an open issue no
  // stack names yet.
  test("offers gs issue start in the rail", async ({ page }) => {
    const made = await fileIssue(page, { title: `Start ${Date.now()}` });
    await page.goto(`${BASE}/${REPO}/issues/${made.ref}`, { waitUntil: "domcontentloaded" });
    await expect(page.getByTestId("issue-start")).toContainText(`gs issue start ${made.ref}`);
  });
});
