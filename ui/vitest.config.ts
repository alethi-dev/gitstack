import { defineConfig } from "vitest/config";
import solid from "vite-plugin-solid";

// jsdom for component tests; globals so describe/it/expect need no import
// in plain (non-tsx) specs. Solid plugin compiles the .tsx widgets.
export default defineConfig({
  plugins: [solid()],
  test: {
    environment: "jsdom",
    globals: true,
    // Unit/component specs are *.test.{ts,tsx}. Playwright e2e specs are
    // *.spec.ts under e2e/ and must NOT be collected by vitest (they import
    // @playwright/test, which throws at vitest collection time).
    include: ["**/*.test.{ts,tsx}"],
    // CSS imports are empty in tests, except the stylesheets a test reads
    // as text (?raw) to check selectors against the DOM.
    css: { include: [/styles\/contrib\.css/] },
  },
});
