import { test, expect, type Page, type Route } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// policy.star's checks on the review page, drawn from the review's answers:
// the spec layers a policy.star review's check state onto the harness's R1
// (its aggregate, in the page's props and from the API, and its findings
// list), then drives the status popover (Waiting on triage with Needs now
// and an always need, errored checks with Rerun, a lower review's through
// that review, an advisory check in amber, the first findings) and the
// findings on the diff (under their line, at their file's head, Not in
// diff; Dismiss refused in place, then done; Restore). The server side of each answer has its own tests
// (httpapi findings and rerun, aggregate verdicts); this proves the page
// draws and posts them.

const BASE = process.env.BASE_URL ?? "";
const REPO = process.env.TEST_REPO ?? "tester/demo";
const REVIEW = process.env.TEST_REVIEW_ID ?? "R1";

type Finding = Record<string, unknown>;

const blocking: Finding = {
  check: "triage",
  builder: "triage-bot",
  key: "magic:a.go",
  severity: "high",
  path: "a.go",
  line: 3,
  message: "Magic number returned",
  detail: "A returns 2 with no name for it.",
  blocking: true,
};
const renamed: Finding = {
  check: "triage",
  builder: "triage-bot",
  key: "old:new.go",
  severity: "low",
  path: "new.go",
  line: 3,
  message: "Old has no doc comment",
};
const outside: Finding = {
  check: "triage",
  builder: "triage-bot",
  key: "foo:src/foo.go",
  severity: "medium",
  path: "src/foo.go",
  line: 3,
  message: "Foo returns a literal",
};

// layer adds the policy.star state to an aggregate.
function layer(agg: Record<string, unknown>, findings: Finding[]) {
  const approval = (agg.approval ?? {}) as Record<string, unknown>;
  return {
    ...agg,
    provisional: true,
    verdict: "Waiting on triage",
    approval: {
      ...approval,
      approved: false,
      pending: ["triage"],
      needs: [
        { text: "needs a person's LGTM", name: "Needs a person's LGTM", always: true },
        { text: "Magic number returned", name: "Magic number returned", key: "a.go", block: true },
      ],
    },
    checks: {
      state: "failure",
      errored: 2,
      required: [
        { name: "triage (R9)", state: "errored", builder: "triage-bot", review: "R9" },
        { name: "e2e", state: "errored", builder: "buildkite", summary: "Buildkite answered 502" },
        { name: "lint", state: "passing", builder: "gha", always: true },
      ],
      optional: [],
      advisory: [{ name: "secrets-scan", state: "failing", builder: "gha", advisory: true }],
    },
    findings: { top: findings.slice(0, 1), total: findings.length },
  };
}

// fresh fetches route without its conditional header (a 304 has no body to
// layer) and answers without the original encoding headers (the body is
// rewritten).
async function fresh(route: Route) {
  const headers = { ...route.request().headers() };
  delete headers["if-none-match"];
  const res = await route.fetch({ headers });
  const out = { ...res.headers() };
  for (const h of ["content-encoding", "content-length", "etag"]) delete out[h];
  return { res, headers: out };
}

async function openStatus(page: Page) {
  const popover = page.getByTestId("status-popover");
  if (!(await popover.isVisible())) await page.getByTestId("status-trigger").click();
  await expect(popover).toBeVisible();
  return popover;
}

test.describe("policy.star checks on the review page", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("popover states, findings on the diff, dismiss and restore", async ({ page }) => {
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    page.on("console", (m) => {
      const t = m.text();
      // The refused dismiss answers 409 on purpose.
      if (m.type() === "error" && !t.includes("favicon") && !t.includes("409")) errors.push(t);
    });

    let list: Finding[] = [blocking, renamed, outside];
    const posts: { url: string; body: Record<string, unknown> }[] = [];

    // The page's props: each island's initial aggregate gets the state.
    await page.route(`${BASE}/${REPO}/reviews/${REVIEW}`, async (route: Route) => {
      const { res, headers } = await fresh(route);
      const html = (await res.text()).replace(
        /(<script id="props-[^"]+" type="application\/json">)([\s\S]*?)(<\/script>)/g,
        (_m, open: string, body: string, close: string) => {
          const props = JSON.parse(body);
          if (props.initialAggregate) props.initialAggregate = layer(props.initialAggregate, list);
          return open + JSON.stringify(props).replace(/</g, "\\u003c") + close;
        },
      );
      await route.fulfill({ status: res.status(), headers, body: html });
    });
    // The aggregate from the API.
    await page.route(
      new RegExp(`/api/v1/repos/${REPO}/reviews/${REVIEW}(\\?.*)?$`),
      async (route: Route) => {
        if (route.request().method() !== "GET") return route.continue();
        const { res, headers } = await fresh(route);
        await route.fulfill({ status: res.status(), headers, json: layer(await res.json(), list) });
      },
    );
    await page.route(new RegExp(`/reviews/${REVIEW}/findings(/.*)?$`), async (route: Route) => {
      const req = route.request();
      if (req.method() === "GET")
        return route.fulfill({ json: { review_id: REVIEW, findings: list } });
      const body = req.postDataJSON() as Record<string, unknown>;
      posts.push({ url: req.url(), body });
      if (req.url().endsWith("/dismiss")) {
        // The first try finds the finding gone from the latest report.
        if (posts.length === 1) {
          return route.fulfill({
            status: 409,
            json: {
              error: {
                code: "finding_gone",
                message: "the latest report of triage no longer has this finding",
              },
            },
          });
        }
        list = list.map((f) =>
          f.key === body.key
            ? {
                ...f,
                dismissed: true,
                blocking: false,
                dismissed_by: "bob",
                dismissed_as: body.as,
                dismissed_reason: body.reason,
              }
            : f,
        );
        return route.fulfill({ json: { review_id: REVIEW, dismissal: {} } });
      }
      list = list.map((f) =>
        f.key === body.key
          ? {
              ...f,
              dismissed: false,
              blocking: f.key === blocking.key,
              dismissed_by: "",
              dismissed_as: "",
              dismissed_reason: "",
            }
          : f,
      );
      return route.fulfill({ status: 204, body: "" });
    });
    let reran = "";
    await page.route(/\/reviews\/R\d+\/checks\/.*rerun$/, async (route: Route) => {
      reran = new URL(route.request().url()).pathname;
      await route.fulfill({ status: 202, json: { review_id: REVIEW, reruns: [] } });
    });

    await page.goto(`${BASE}/${REPO}/reviews/${REVIEW}`, { waitUntil: "domcontentloaded" });

    // The bar and the popover.
    await expect(page.getByTestId("status-headline")).toHaveText("Waiting on triage");
    // The header chip says the bar's words.
    await expect(page.locator("#rv-header [data-review-chip] [data-chip-word]")).toHaveText(
      "Waiting on triage",
    );
    const pop = await openStatus(page);
    await expect(pop.getByTestId("status-verdict")).toHaveText("Waiting on triage");
    await expect(pop.getByTestId("needs-now")).toBeVisible();
    await expect(pop.getByTestId("policy-needs").locator(".rv-tag").first()).toHaveText("always");
    await expect(
      pop.getByTestId("advisory-checks").locator('[data-check="secrets-scan"]'),
    ).toHaveClass(/is-wait/);
    await expect(pop.getByTestId("status-findings")).toContainText("Magic number returned");
    await expect(pop.getByTestId("findings-more")).toHaveText("2 more in the diff");
    await pop.getByTestId("gate-checks").locator(".rv-sp-row").click();
    await pop.locator('[data-check="e2e"]').locator("xpath=..").getByText("Rerun").click();
    await expect.poll(() => reran).toBe(`/api/v1/repos/${REPO}/reviews/${REVIEW}/checks/e2e/rerun`);
    // A lower review's per-review check reruns through that review.
    await pop.locator('[data-check="triage (R9)"]').locator("xpath=..").getByText("Rerun").click();
    await expect.poll(() => reran).toBe(`/api/v1/repos/${REPO}/reviews/R9/checks/triage/rerun`);
    await page.keyboard.press("Escape");

    // On the diff: the blocking finding open under a.go's line 3, new.go's
    // at its file's head, src/foo.go's under Not in diff.
    const a = page.locator('.diff-file[data-path="a.go"]');
    const blockRow = a.locator('[data-finding="magic:a.go"]');
    await expect(blockRow).toBeVisible();
    await expect(blockRow.locator(".df-detail")).toHaveText("A returns 2 with no name for it.");
    await expect(
      page.locator('.diff-file[data-path="new.go"] [data-testid="findings-head"]'),
    ).toContainText("Old has no doc comment");
    const outsideList = page.getByTestId("findings-not-in-diff");
    await expect(outsideList.locator(".df-file-path")).toHaveText("src/foo.go");

    // Dismiss: refused in place, then done with a preset and a reason.
    await blockRow.getByTestId("finding-dismiss").click();
    await blockRow.locator('[data-preset="false_positive"]').click();
    await blockRow.getByTestId("finding-dismiss-submit").click();
    await expect(blockRow.getByTestId("finding-error")).toHaveText(
      "the latest report of triage no longer has this finding",
    );
    await blockRow.locator(".df-reason").fill("2 is the version");
    await blockRow.getByTestId("finding-dismiss-submit").click();
    await expect(blockRow.getByTestId("finding-dismissed")).toHaveText("bob: False positive");
    await expect(blockRow).toHaveClass(/is-dismissed/);
    expect(posts[1].body).toMatchObject({
      builder: "triage-bot",
      check: "triage",
      key: "magic:a.go",
      as: "false_positive",
      reason: "2 is the version",
    });

    // Restore, from the open row.
    await blockRow.locator(".df-dismissed").getByTestId("finding-restore").click();
    await expect(blockRow).not.toHaveClass(/is-dismissed/);
    await expect(blockRow.getByTestId("finding-dismiss")).toBeVisible();
    expect(posts[2].url).toMatch(/\/findings\/undismiss$/);

    expect(errors).toEqual([]);
    await page.unrouteAll({ behavior: "ignoreErrors" });
  });
});
