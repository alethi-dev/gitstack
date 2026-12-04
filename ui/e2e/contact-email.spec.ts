import { test, expect } from "@playwright/test";
import { requireEnv, requireServer } from "./harness";

// Settings, Account, Contact email: a passkey-style account with no email
// adds one, follows the link the server emailed, confirms it, and the
// address becomes its contact email. The link works once.
//
// The harness in ui/e2e/e2e_test.go exports TEST_CONTACT_SESSION (erin, no
// email, just signed in) and answers GET /_e2e/last-email with the last
// email the server sent, which carries the confirm link.

const BASE = process.env.BASE_URL ?? "";

test.describe("contact email", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("adding an address and confirming it from the emailed link", async ({
    page,
    context,
    request,
  }) => {
    const sid = requireEnv("TEST_CONTACT_SESSION");
    await context.addCookies([{ name: "gs_session", value: sid, url: BASE }]);

    await page.goto(`${BASE}/settings#account`);
    const rows = page.locator("#contact-email");
    await expect(rows.locator("[data-contact-none]")).toHaveText("None");

    await rows.getByRole("textbox", { name: "Add email" }).fill("not an address");
    await rows.getByRole("button", { name: "Send link" }).click();
    // The browser's own check stops a malformed address before it posts.
    await expect(rows.locator("[data-contact-sent]")).toHaveCount(0);

    await rows.getByRole("textbox", { name: "Add email" }).fill("Erin@Example.com");
    await rows.getByRole("button", { name: "Send link" }).click();
    await expect(rows.locator("[data-contact-sent]")).toContainText(
      "We sent a link to erin@example.com.",
    );

    const res = await request.get(`${BASE}/_e2e/last-email`);
    expect(res.ok()).toBeTruthy();
    const mail = await res.json();
    expect(mail.to).toBe("erin@example.com");
    expect(mail.subject).toBe("Confirm your email for GitStack");
    const link = /(https?:\/\/\S+\/settings\/contact-email\/confirm\?token=\S+)/.exec(
      mail.text,
    )?.[1];
    expect(link, "confirm link in the email").toBeTruthy();

    // Opening the link changes nothing until the button is pressed.
    await page.goto(link!);
    await expect(page.locator("[data-contact-confirm-address]")).toHaveText("erin@example.com");
    await page.goto(`${BASE}/settings#account`);
    await expect(rows.locator("[data-contact-none]")).toHaveText("None");

    await page.goto(link!);
    await page.getByRole("button", { name: "Confirm email" }).click();
    await expect(page).toHaveURL(/\/settings\?contact_confirmed=1#account$/);
    await expect(rows.locator("[data-contact-current]")).toHaveText("erin@example.com");
    await expect(rows.locator("[data-contact-confirmed]")).toHaveText(
      "erin@example.com is now your contact email.",
    );
    await expect(page.locator("[data-account-email]")).toContainText(["erin@example.com"]);

    // The link is spent.
    await page.goto(link!);
    await expect(page.locator("[data-contact-confirm-invalid]")).toBeVisible();
  });
});
