import { describe, expect, it } from "vitest";
// @ts-expect-error: a plain .mjs build script with no type declarations.
import { bareShortRoots } from "./check-css-scope.mjs";

const selectors = (css: string) =>
  (bareShortRoots(css) as { selector: string }[]).map((f) => f.selector);

describe("bareShortRoots", () => {
  it("flags the chart's bare .cc card, in every form it took", () => {
    const css = `@layer components {
  .cc { border: 1px solid; }
  [data-theme="light"] .cc { color: red; }
  .cc[data-stage="4"]::before { content: ""; }
  @media (prefers-reduced-motion: reduce) {
    .cc *,
    .cc *::after { animation: none; }
  }
}`;
    expect(selectors(css)).toEqual([
      ".cc",
      '[data-theme="light"] .cc',
      '.cc[data-stage="4"]::before',
      ".cc *",
      ".cc *::after",
    ]);
  });

  it("allows short classes under a scoping ancestor or nested in a rule", () => {
    const css = `.hm-code .cc { color: red; }
.hm-code.is-split .cc:nth-child(2) { color: red; }
.page-review .rv-sig .k { color: red; }
.hm-card { & .cl { color: red; } .k { color: red; } }`;
    expect(selectors(css)).toEqual([]);
  });

  it("allows long root classes and compounds with one long class", () => {
    const css = `.cc-card { color: red; }
.hs-hero { color: red; }
.cc.cc-collapsed { color: red; }
a:hover, body, :root { color: red; }`;
    expect(selectors(css)).toEqual([]);
  });

  it("ignores classes inside comments, :not() and attribute values", () => {
    const css = `/* .cc { } */
.hm-rp:not(.cc) { color: red; }
[class~="x.cc"] .hm-rp { color: red; }`;
    expect(selectors(css)).toEqual([]);
  });

  it("reports the line the selector starts on", () => {
    const css = `.ok-card { color: red; }

  .sp[data-anim="play"] .sp-card { color: red; }`;
    expect(bareShortRoots(css)).toEqual([{ line: 3, selector: '.sp[data-anim="play"] .sp-card' }]);
  });
});
