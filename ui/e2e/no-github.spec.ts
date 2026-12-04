import { test, expect, type Page } from "@playwright/test";
import { HOSTED, addAuthenticator, setAppAccount, signUpWithInvite } from "./signin-helpers";
import { requireEnv, requireServer } from "./harness";

// An account with no GitHub (a passkey signup) walks the pages that touch
// GitHub on TestSignInE2E's hosted server (signin_e2e_test.go), which runs
// the local GitHub App with create and import wired as production wires
// them. Each page works, or asks it to Connect GitHub and comes back,
// never says Reconnect, and links to no GitHub account with an empty
// login. Then the account connects GitHub (POST /_e2e/app-account names
// the GitHub account the App's token is for) and the same pages work.

test.use({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.70" } });

const HANDLE = "nogh-pk";
// LOGIN is GitHub account 9701, an id no other spec on this server uses:
// the hosted server is shared, and a GitHub id belongs to one account.
const LOGIN = "gh-nogh";

// expectClean checks the page as a GitHub-less account sees it: no
// GitHub link without a login, no image without a source, no Reconnect.
async function expectClean(page: Page) {
  const broken = await page.evaluate(() =>
    [...document.querySelectorAll("a[href]")]
      .map((a) => a.getAttribute("href") ?? "")
      .filter((h) => /github\.com\/*($|[?#])|github\.com\/\/|github\.com\/@/.test(h)),
  );
  expect(broken, "GitHub links with an empty login").toEqual([]);
  const blankImages = await page.locator("img:not([src]), img[src='']").count();
  expect(blankImages, "images with no source").toBe(0);
  await expect(page.locator("body")).not.toContainText("Reconnect");
}

// watchErrors records script errors and server errors on page.
function watchErrors(page: Page): string[] {
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(`script: ${e.message}`));
  page.on("response", (r) => {
    // The spec's own stubbed answers (/_e2e/) are not the server's.
    if (r.status() >= 500 && !r.url().includes("/_e2e/")) errors.push(`${r.status()} ${r.url()}`);
  });
  return errors;
}

// openCreateCard opens the dashboard's New repository popover.
async function openCreateCard(page: Page) {
  await page.goto(`${HOSTED}/${HANDLE}`);
  await page.locator("#github-create-card > summary").click();
  await expect(page.locator("#github-create-name")).toBeVisible();
}

// openOrgCreate loads the dashboard's New organization picker.
async function openOrgCreate(page: Page) {
  await page.goto(`${HOSTED}/${HANDLE}`);
  await page.locator("#org-create-slot").getByRole("button", { name: "New organization" }).click();
}

test.describe("an account with no GitHub", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, HOSTED, "SIGNIN_HOSTED_URL");
  });

  test("is asked to connect GitHub, then the same pages work once it has", async ({ page }) => {
    test.setTimeout(120_000);
    const errors = watchErrors(page);
    await addAuthenticator(page);
    await signUpWithInvite(page, HOSTED, requireEnv("NOGITHUB_INVITE"), HANDLE);

    // Profile and dashboard.
    await expect(page.locator("#github-import-link")).toHaveAttribute("href", "/-/import/github");
    await expectClean(page);

    // Import from GitHub: Connect, not Reconnect, and the later steps
    // send it back there.
    await page.goto(`${HOSTED}/-/import/github`);
    const connect = page.getByTestId("import-connect");
    await expect(connect).toBeVisible();
    await expect(connect.getByRole("link", { name: "Connect GitHub" })).toHaveAttribute(
      "href",
      "/github/app/user/start?next=%2F-%2Fimport%2Fgithub",
    );
    await expect(page.getByText("Not connected")).toBeVisible();
    await expect(page.locator("[data-import-account]")).toHaveCount(0);
    await expectClean(page);
    await page.goto(`${HOSTED}/-/import/github/choose`);
    await expect(page).toHaveURL(`${HOSTED}/-/import/github`);

    // New repository: Create on GitHub connects first. The GitHub tab it
    // opens is held, so the account stays unconnected here.
    await page.context().route("**/github/app/user/start**", (r) =>
      r.fulfill({
        status: 200,
        contentType: "text/html",
        body: "<!doctype html><title>held</title>",
      }),
    );
    await openCreateCard(page);
    await expect(page.locator("#github-create-owner")).toHaveCount(0);
    await page.locator("#github-create-name").fill("widget");
    const tab = page.context().waitForEvent("page");
    await page.getByRole("button", { name: "Create on GitHub" }).click();
    await expect(
      page.getByText(
        "Connect GitHub so GitStack can create the repository under your GitHub account.",
      ),
    ).toBeVisible();
    await (await tab).close();
    await expectClean(page);

    // New organization: Connect GitHub.
    await openOrgCreate(page);
    await expect(page.locator("[data-org-create-connect]")).toHaveAttribute(
      "href",
      `/github/app/user/start?next=%2F${HANDLE}`,
    );
    await expect(
      page.getByText("Connect your GitHub account to see the organizations you can create here."),
    ).toBeVisible();

    // A GitHub write (an issue comment's button) that answers with
    // Connect GitHub opens it in a new tab that comes back to this page,
    // and leaves this page and the typed comment as they are.
    await page.goto(`${HOSTED}/${HANDLE}`);
    const answer = (status: number, error: object) => async () => {
      await page.unroute("**/_e2e/github-write");
      await page.route("**/_e2e/github-write", (r) =>
        r.fulfill({ status, contentType: "application/json", body: JSON.stringify({ error }) }),
      );
    };
    await answer(403, {
      code: "github_user_auth_required",
      message: "Connect your GitHub account to post to GitHub as yourself.",
      details: { auth_url: `/github/app/user/start?next=%2F${HANDLE}` },
    })();
    await page.evaluate(() => {
      const draft = document.createElement("textarea");
      draft.id = "e2e-draft";
      draft.value = "half a comment";
      const b = document.createElement("button");
      b.setAttribute("data-api-post", "/_e2e/github-write");
      b.id = "e2e-github-write";
      b.textContent = "Comment";
      document.body.append(draft, b);
    });
    const toast = page.locator(".gs-toast");
    const connectTab = page.context().waitForEvent("page");
    await page.locator("#e2e-github-write").click();
    const opened = await connectTab;
    await opened.waitForLoadState();
    expect(new URL(opened.url()).pathname).toBe("/github/app/user/start");
    expect(new URL(opened.url()).searchParams.get("next")).toBe(`/${HANDLE}`);
    await opened.close();
    await expect(page).toHaveURL(`${HOSTED}/${HANDLE}`);
    await expect(page.locator("#e2e-draft")).toHaveValue("half a comment");
    await expect(toast).toContainText("Connect your GitHub account to post to GitHub as yourself.");
    await expect(toast.getByRole("link")).toHaveCount(0);

    // A blocked tab leaves the link in the toast.
    await page.evaluate(() => {
      window.open = () => null;
    });
    await page.locator("#e2e-github-write").click();
    await expect(toast.getByRole("link", { name: "Open" })).toHaveAttribute(
      "href",
      `/github/app/user/start?next=%2F${HANDLE}`,
    );
    await expect(page.locator("#e2e-draft")).toHaveValue("half a comment");

    // A server with no GitHub App says so, with nothing to connect.
    await answer(503, {
      code: "github_app_disabled",
      message: "GitHub isn't set up on this server.",
    })();
    await page.locator("#e2e-github-write").click();
    await expect(toast).toHaveText(/GitHub isn't set up on this server\./);
    await expect(toast.getByRole("link")).toHaveCount(0);
    await page.context().unroute("**/github/app/user/start**");

    // Connect GitHub from the import page; it comes back there.
    await setAppAccount(page, HOSTED, { id: 9701, login: LOGIN });
    await page.goto(`${HOSTED}/-/import/github`);
    await page.getByTestId("import-connect").getByRole("link", { name: "Connect GitHub" }).click();
    await expect(page).toHaveURL(`${HOSTED}/-/import/github`);
    await expect(page.getByTestId("import-connect")).toHaveCount(0);
    await expect(page.locator("[data-import-account]").first()).toBeVisible();
    await expectClean(page);

    // Settings names the GitHub account it connected.
    await page.goto(`${HOSTED}/settings#sign-in`);
    await expect(
      page.locator('#sign-in [data-sign-in-row="github"] [data-sign-in-name]'),
    ).toHaveText(`@${LOGIN}`);

    // New organization: no Connect step now.
    await openOrgCreate(page);
    await expect(page.locator("#org-create-slot form, #org-create-slot a").first()).toBeVisible();
    await expect(page.locator("[data-org-create-connect]")).toHaveCount(0);

    // New repository: the GitHub account is the connected one, and the
    // create makes the repository there.
    await openCreateCard(page);
    await expect(page.locator("#github-create-owner")).toHaveValue(LOGIN);
    await page.locator("#github-create-name").fill("widget");
    await expect(page.getByRole("button", { name: "Create without GitHub" })).toBeVisible();
    await page.getByRole("button", { name: "Create", exact: true }).click();
    await expect(page.locator("#github-create-card")).toContainText(`Created ${HANDLE}/widget`);
    await page.goto(`${HOSTED}/${HANDLE}/widget`);
    await expectClean(page);

    // Back on the dashboard, nothing asks to connect.
    await page.goto(`${HOSTED}/${HANDLE}`);
    await expectClean(page);

    expect(errors, "script or server errors").toEqual([]);
  });
});
