import { expect, test, type Page } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// The full review-and-respond loop in a real browser, against the
// in-process daemon booted by e2e_test.go (review R1 on tester/demo, file
// a.go modified). The logged-in user is the repo owner (write perm) but NOT
// the review author, so any comment they compose is their own — making it
// editable/deletable and its thread resolvable per
// internal/server/review/aggregate/capabilities.go.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";

// The per-line compose trigger is visibility:hidden until its .diff-row is
// hovered (see app.css), so it has to be revealed before it can be asserted on
// or clicked. Hovering and then acting as two awaited steps is a race: anything
// that re-renders the row in between (a thread landing above it, an aggregate
// notification) drops :hover and the trigger goes invisible again, which shows
// up as an unrelated-looking actionability timeout. `expect(...).toPass` retries
// the hover together with the action, so a lost hover just costs a retry.
function composeTrigger(page: Page) {
  const trigger = page.locator('[data-testid^="compose-open-a.go-"]').first();
  const diffRow = trigger.locator("xpath=ancestor::tr[contains(@class,'diff-row')]");
  return { trigger, diffRow };
}

async function gotoReview(page: Page) {
  const diff = page.waitForResponse(
    (r) => r.url().includes("/reviews/" + REVIEW + "/diff?") && r.request().method() === "GET",
  );
  await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}/1`);
  await expect(page.getByTestId("diff-viewer")).toBeVisible();
  await diff;
  // Hunks render client-side; the per-line compose triggers come with them.
  const { trigger, diffRow } = composeTrigger(page);
  await expect(async () => {
    await diffRow.hover({ timeout: 2_000 });
    await expect(trigger).toBeVisible({ timeout: 2_000 });
  }).toPass({ timeout: 15_000 });
}

async function compose(page: Page, body: string) {
  const { trigger, diffRow } = composeTrigger(page);
  await expect(async () => {
    await diffRow.hover({ timeout: 2_000 });
    await trigger.click({ timeout: 2_000 });
  }).toPass({ timeout: 15_000 });
  // The composer opens ready to type.
  await expect(page.getByTestId("composer-body")).toBeFocused();
  await page.getByTestId("composer-body").fill(body);
  await page.getByTestId("composer-submit").click();
  await expect(page.getByText(body, { exact: false })).toBeVisible();
}

// The newest persisted reply draft's body, or null when nothing is stored yet.
// Drafts are keyed gs:draft:v1:<repo>:<review>:<patchset>:reply:<rootId>; the
// root comment id is server-assigned, so scan the prefix rather than guess it.
function storedReplyDraft(page: Page): Promise<string | null> {
  return page.evaluate(() => {
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i);
      if (k === null || !k.startsWith("gs:draft:v1:") || !k.includes(":reply:")) continue;
      const raw = localStorage.getItem(k);
      if (raw === null) continue;
      const body = (JSON.parse(raw) as { body?: unknown }).body;
      if (typeof body === "string") return body;
    }
    return null;
  });
}

function threadWith(page: Page, text: string) {
  return page.locator('[data-testid="comment-thread"]').filter({ hasText: text });
}

test.describe("DiffViewer interactions", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("compose, reply, edit, resolve on an authored comment", async ({ page }) => {
    await gotoReview(page);

    await compose(page, "loop-comment");
    const thread = threadWith(page, "loop-comment");

    // Reply to the new thread. The reply form is hidden until "Reply" is clicked.
    await thread.getByTestId("reply-open").click();
    await thread.getByTestId("reply-body").fill("loop-reply");
    await thread.getByTestId("reply-submit").click();
    await expect(page.getByText("loop-reply")).toBeVisible();

    // Edit the root comment (author-only; the owner authored it).
    await thread.getByTestId("comment-edit").first().click();
    await page.getByTestId("edit-body").fill("loop-comment-edited");
    await page.getByTestId("edit-submit").click();
    await expect(page.getByText("loop-comment-edited")).toBeVisible();

    // Resolve (optimistic toggle; committed by the aggregate). After the server
    // confirms the resolve, the thread auto-collapses — the body is hidden by
    // <Show when={!collapsed()}>, so filter({ hasText }) no longer matches.
    // Assert data-resolved="true" via an attribute-selector locator instead.
    await thread.getByTestId("thread-resolve-toggle").click();
    await expect(page.locator('[data-testid="comment-thread"][data-resolved="true"]')).toHaveCount(
      1,
    );
  });

  test("a reply draft survives a reload", async ({ page }) => {
    await gotoReview(page);
    await compose(page, "persist-seed");
    const thread = threadWith(page, "persist-seed");

    // The reply form is hidden until "Reply" is clicked.
    await thread.getByTestId("reply-open").click();
    await thread.getByTestId("reply-body").fill("survive me");
    // Wait for the thing the reload depends on — the persisted draft — rather
    // than sleeping past the 200ms debounce and hoping it fired.
    await expect.poll(() => storedReplyDraft(page)).toBe("survive me");

    // The store revalidates the review aggregate shortly after hydration, and
    // that notification rebuilds every thread view. Let it land before opening
    // the editor, so this test measures draft restoration rather than the
    // re-render race. Belt-and-braces only: the editor is expected to survive
    // the notification now, and the single click plus strict assertion below
    // would still fail if it stopped doing so.
    const aggregateSettled = page
      .waitForResponse(
        (r) =>
          r.request().method() === "GET" &&
          r.url().includes(`/reviews/${REVIEW}?`) &&
          r.url().includes("view_patchset"),
        { timeout: 2_000 },
      )
      .catch(() => null);

    await page.reload();
    // After reload, wait for the diff viewer and the thread to render.
    await expect(page.getByTestId("diff-viewer")).toBeVisible();
    const reloaded = threadWith(page, "persist-seed");
    await expect(reloaded).toBeVisible();
    await aggregateSettled;

    // The reply form must be opened to check that the draft was restored from localStorage.
    await reloaded.getByTestId("reply-open").click();
    await expect(reloaded.getByTestId("reply-body")).toHaveValue("survive me");
  });

  test("publish all drafts batches the queued replies", async ({ page }) => {
    await gotoReview(page);
    await compose(page, "batch-one");
    await compose(page, "batch-two");

    // The reply form is hidden until "Reply" is clicked for each thread.
    await threadWith(page, "batch-one").getByTestId("reply-open").click();
    await threadWith(page, "batch-one").getByTestId("reply-body").fill("reply-A");
    await threadWith(page, "batch-two").getByTestId("reply-open").click();
    await threadWith(page, "batch-two").getByTestId("reply-body").fill("reply-B");

    // The count reads persisted drafts; it converges once the debounce flushes.
    await expect(page.getByTestId("publish-all-count")).toContainText("2");

    await page.getByTestId("publish-all-button").click();
    await expect(page.getByText("reply-A")).toBeVisible();
    await expect(page.getByText("reply-B")).toBeVisible();
    await expect(page.getByTestId("publish-all")).toHaveCount(0);
  });

  test("rolls back the resolve toggle on a simulated 500", async ({ page }) => {
    await gotoReview(page);
    await compose(page, "rollback-seed");
    const thread = threadWith(page, "rollback-seed");

    // Hold the failure open for a beat. "false" is also the pre-click value of
    // data-resolved, so ending there proves nothing on its own: the run has to
    // pass through the optimistic "true" for the final "false" to mean rolled
    // back rather than never toggled.
    await page.route("**/threads/*/resolve**", async (route) => {
      await new Promise((r) => setTimeout(r, 500));
      await route.fulfill({
        status: 500,
        contentType: "application/json",
        body: JSON.stringify({ error: { code: "internal_error", message: "boom injected" } }),
      });
    });

    const toggle = thread.getByTestId("thread-resolve-toggle");
    await expect(toggle).toHaveAttribute("aria-pressed", "false");
    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-pressed", "true"); // optimistic
    await expect(page.getByText("boom injected")).toBeVisible();
    await expect(toggle).toHaveAttribute("aria-pressed", "false"); // rolled back
    await expect(thread).toHaveAttribute("data-resolved", "false");
  });

  test("drag across the gutter comments on a line range", async ({ page }) => {
    await gotoReview(page);
    // a.go's tip is five lines; drag from line 3's trigger down onto line 5.
    const row = (n: number) => page.locator(`.diff-file[data-path="a.go"] tr[data-new-num="${n}"]`);
    const trigger = page.getByTestId("compose-open-a.go-3");
    await expect(async () => {
      await row(3).hover({ timeout: 2_000 });
      await expect(trigger).toBeVisible({ timeout: 2_000 });
    }).toPass({ timeout: 15_000 });
    const from = (await trigger.boundingBox())!;
    const to = (await row(5).boundingBox())!;
    await page.mouse.move(from.x + from.width / 2, from.y + from.height / 2);
    await page.mouse.down();
    await page.mouse.move(from.x + from.width / 2, to.y + to.height / 2, { steps: 6 });
    // Painted live, before release.
    await expect(page.locator("tr.is-line-selected")).toHaveCount(3);
    await page.mouse.up();

    // The composer opens under the span's last line, the span still lit.
    const composer = row(5).locator("xpath=following-sibling::tr[1]").getByTestId("composer-body");
    await expect(composer).toBeVisible();
    await expect(page.getByTestId("composer-body")).toHaveCount(1);
    await expect(page.locator("tr.is-line-selected")).toHaveCount(3);
    await expect(composer).toBeFocused();
    await composer.fill("range-comment");
    const submit = page.waitForRequest(
      (r) => r.method() === "POST" && r.url().includes(`/reviews/${REVIEW}/submit`),
    );
    await page.getByTestId("composer-submit").click();
    const sent = (await submit).postDataJSON() as {
      ops: { anchor: Record<string, unknown> }[];
    };
    expect(sent.ops[0]!.anchor).toMatchObject({
      kind: "range",
      file: "a.go",
      start_line: 3,
      end_line: 5,
    });

    // The server took it; the selection clears with the composer. (This
    // harness's hand-seeded review places no thread inline, so where the
    // posted thread renders is covered by the unit suite and a sandbox run.)
    await expect(threadWith(page, "range-comment")).toBeVisible();
    await expect(page.getByTestId("composer-body")).toHaveCount(0);
    await expect(page.locator("tr.is-line-selected")).toHaveCount(0);
  });

  test("comments on a removed line with an old-side anchor", async ({ page }) => {
    await gotoReview(page);
    // a.go's "return 1" is old line 3, removed by the review.
    const trigger = page.getByTestId("compose-open-old-a.go-3");
    const delRow = trigger.locator("xpath=ancestor::tr[1]");
    await expect(async () => {
      await delRow.hover({ timeout: 2_000 });
      await trigger.click({ timeout: 2_000 });
    }).toPass({ timeout: 15_000 });
    await expect(page.getByText("Old line 3")).toBeVisible();
    await expect(page.getByTestId("composer-body")).toBeFocused();
    await page.getByTestId("composer-body").fill("old-side-comment");
    const submit = page.waitForRequest(
      (r) => r.method() === "POST" && r.url().includes(`/reviews/${REVIEW}/submit`),
    );
    await page.getByTestId("composer-submit").click();
    const sent = (await submit).postDataJSON() as {
      ops: { anchor: Record<string, unknown> }[];
    };
    expect(sent.ops[0]!.anchor).toMatchObject({
      kind: "line",
      file: "a.go",
      start_line: 3,
      end_line: 3,
      side: "old",
    });
    expect(sent.ops[0]!.anchor.commit_sha).toBeTruthy();
    await expect(threadWith(page, "old-side-comment")).toBeVisible();
  });
});
