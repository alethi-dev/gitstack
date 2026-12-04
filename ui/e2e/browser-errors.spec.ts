import { test, expect } from "@playwright/test";
import { requireEnv, requireServer } from "./harness";

// A browser never lands on a raw JSON error. A native form post the CSRF
// check refuses (what the GitHub create card's retry used to send) gets the
// site's HTML error page with a way back, while the same refusal to an htmx
// request stays the JSON envelope htmx and the page scripts read.
//
// The harness in ui/e2e/e2e_test.go exports TEST_SESSION (bob, signed in).

const BASE = process.env.BASE_URL ?? "";

test.describe("browser errors", () => {
  test.beforeAll(async ({ request }) => {
    await requireServer(request, BASE, "BASE_URL");
  });

  test("a native post without its CSRF token gets the HTML page", async ({ page, context }) => {
    const sid = requireEnv("TEST_SESSION");
    await context.addCookies([{ name: "gs_session", value: sid, url: BASE }]);

    await page.goto(`${BASE}/settings`);
    const response = page.waitForResponse((r) => r.url().endsWith("/api/v1/me/time-zone"));
    await page.evaluate(() => {
      const form = document.createElement("form");
      form.method = "post";
      form.action = "/api/v1/me/time-zone";
      const field = document.createElement("input");
      field.name = "time_zone";
      field.value = "UTC";
      form.appendChild(field);
      document.body.appendChild(form);
      HTMLFormElement.prototype.submit.call(form);
    });
    const res = await response;
    expect(res.status()).toBe(403);
    expect(res.headers()["content-type"]).toContain("text/html");

    await expect(page.getByRole("heading", { name: "This form has expired" })).toBeVisible();
    await expect(page.locator("body")).not.toContainText("csrf_invalid");
    await expect(page.locator("body")).not.toContainText('"error"');
    const back = page.getByRole("link", { name: "Go back" });
    await expect(back).toHaveAttribute("href", "/settings");
    await back.click();
    await expect(page).toHaveURL(`${BASE}/settings`);
  });

  test("an htmx request keeps the JSON envelope", async ({ page, context }) => {
    const sid = requireEnv("TEST_SESSION");
    await context.addCookies([{ name: "gs_session", value: sid, url: BASE }]);

    await page.goto(`${BASE}/settings`);
    const got = await page.evaluate(async () => {
      const res = await fetch("/api/v1/me/time-zone", {
        method: "POST",
        headers: { "HX-Request": "true", Accept: "text/html, */*" },
        body: "time_zone=UTC",
      });
      return { status: res.status, type: res.headers.get("content-type"), body: await res.json() };
    });
    expect(got.status).toBe(403);
    expect(got.type).toContain("application/json");
    expect(got.body.error.code).toBe("csrf_invalid");
  });
});
