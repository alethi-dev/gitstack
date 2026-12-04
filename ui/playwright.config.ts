import { defineConfig, devices } from "@playwright/test";

// Rooted in ui/ so the runner + @playwright/test resolve from
// ui/node_modules; specs live alongside in ui/e2e (testDir "e2e"). The
// server + seeded review are provided by the Go-driven harness in
// ui/e2e (run `mage ui e2e`), which seeds, boots the server, exports
// BASE_URL / TEST_REPO / TEST_REVIEW_ID / the session cookie, then
// invokes `bunx playwright test`.
//
// Artifacts are captured on failure only (passing runs stay fast and
// leave nothing): a screenshot + video of the failing test and a trace
// (open with `bunx playwright show-trace <file>`). The html report
// (`bunx playwright show-report`) links them per failure. Output lands in
// ui/test-results and ui/playwright-report (both gitignored).
export default defineConfig({
  testDir: "e2e",
  fullyParallel: false,
  forbidOnly: !!process.env.CI,
  retries: 0,
  reporter: [["list"], ["html", { open: "never" }]],
  use: {
    baseURL: process.env.BASE_URL ?? "http://127.0.0.1:8080",
    screenshot: "only-on-failure",
    video: "retain-on-failure",
    trace: "retain-on-failure",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
});
