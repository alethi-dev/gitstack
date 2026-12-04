import { test, expect } from "@playwright/test";
import { requireServer, signIn } from "./harness";

// The gs login confirm page (/login/cli) in a real browser: the page shows
// what is asking, Approve takes the code gs printed, Approve and Deny post
// through htmx (which carries the session's CSRF token), and a decided
// login cannot be decided again.
//
// The harness in ui/e2e/e2e_test.go begins three handshakes and exports
// their ids: TEST_CLI_APPROVE and TEST_CLI_DENY from this machine's
// address, TEST_CLI_ELSEWHERE from another one. TEST_CLI_APPROVE_CODE is
// the code gs would print for TEST_CLI_APPROVE.

const BASE = process.env.BASE_URL ?? "";

test.describe("gs login confirm page", () => {
  // A client of its own (harness.ts lists them); the harness begins the
  // Approve and Deny handshakes from this address, so they read as this
  // machine's.
  test.use({ extraHTTPHeaders: { "X-Forwarded-For": "198.51.100.1" } });

  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test.beforeEach(async ({ context }) => {
    await signIn(context, BASE);
  });

  test("approve takes the terminal's code and signs gs in, once", async ({ page }) => {
    const id = process.env.TEST_CLI_APPROVE;
    const code = process.env.TEST_CLI_APPROVE_CODE ?? "";
    expect(id && code, "the harness did not begin a handshake").toBeTruthy();
    // A link carrying a code does not fill the field in.
    await page.goto(`${BASE}/login/cli?h=${id}&code=${code}`);
    const card = page.locator("[data-cli-login]");
    await expect(card).toHaveAttribute("data-cli-login", "confirm");
    await expect(page.locator("[data-cli-device]")).toHaveText("e2e-laptop");
    await expect(page.locator("[data-cli-other-network]")).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Approve" })).toHaveClass(/gs-btn-primary/);
    await expect(page.getByRole("button", { name: "Deny" })).toHaveClass(/gs-btn-secondary/);
    const field = page.getByRole("textbox", { name: "Code from your terminal" });
    await expect(field).toHaveValue("");
    await expect(field).toBeFocused();

    // A wrong code approves nothing and asks again.
    await field.fill(code.startsWith("B") ? "C" + code.slice(1) : "B" + code.slice(1));
    await page.getByRole("button", { name: "Approve" }).click();
    await expect(page.locator("[data-cli-code-error]")).toHaveText("That code does not match.");
    await expect(card).toHaveAttribute("data-cli-login", "confirm");

    // Typed in lower case without the hyphen, the right code approves.
    await page
      .getByRole("textbox", { name: "Code from your terminal" })
      .fill(code.replace("-", "").toLowerCase());
    await page.getByRole("button", { name: "Approve" }).click();
    await expect(card).toHaveAttribute("data-cli-login", "approved");
    await expect(page.getByRole("heading", { name: "Return to your terminal" })).toBeVisible();

    // The address bar shows the confirm page, so a reload says the login
    // is spent instead of re-posting.
    await expect(page).toHaveURL(`${BASE}/login/cli?h=${id}`);
    await page.reload();
    await expect(page.locator("[data-cli-login]")).toHaveAttribute("data-cli-login", "gone");
  });

  test("deny keeps gs signed out", async ({ page }) => {
    const id = process.env.TEST_CLI_DENY;
    expect(id, "the harness did not begin a handshake").toBeTruthy();
    await page.goto(`${BASE}/login/cli?h=${id}`);
    await page.getByRole("button", { name: "Deny" }).click();
    const card = page.locator("[data-cli-login]");
    await expect(card).toHaveAttribute("data-cli-login", "denied");

    await page.reload();
    await expect(page.locator("[data-cli-login]")).toHaveAttribute("data-cli-login", "gone");
  });

  test("a login from another network carries a warning", async ({ page }) => {
    const id = process.env.TEST_CLI_ELSEWHERE;
    expect(id, "the harness did not begin a handshake").toBeTruthy();
    await page.goto(`${BASE}/login/cli?h=${id}`);
    const warning = page.locator("[data-cli-other-network]");
    await expect(warning).toBeVisible();
    await expect(warning).toContainText("different network");
    await expect(page.locator("[data-cli-ip]")).toHaveText("203.0.113.9");
    // The safe choice leads: Deny is primary, Approve secondary.
    await expect(page.getByRole("button", { name: "Deny" })).toHaveClass(/gs-btn-primary/);
    await expect(page.getByRole("button", { name: "Approve" })).toHaveClass(/gs-btn-secondary/);
  });
});
