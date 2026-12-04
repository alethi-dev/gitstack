import { describe, expect, it } from "vitest";
import { render } from "@solidjs/testing-library";
import { HighlightedCode, syntaxTokens } from "./syntax";

describe("HighlightedCode long-line guard", () => {
  it("renders overlong lines as plain text even when server html is present", () => {
    const long = "x".repeat(5000);
    const { container } = render(() => (
      <HighlightedCode path="app.css" content={long} html={`<span class="ts-p">${long}</span>`} />
    ));
    expect(container.querySelector(".diff-hl")).toBeNull();
    expect(container.querySelectorAll("span")).toHaveLength(0);
    expect(container.textContent).toBe(long);
  });

  it("still injects server html for normal lines", () => {
    const { container } = render(() => (
      <HighlightedCode path="app.css" content="a { b: c }" html={'<span class="ts-p">a</span>'} />
    ));
    expect(container.querySelector(".diff-hl")).not.toBeNull();
  });
});

describe("syntaxTokens long-line guard", () => {
  it("returns a single plain token for overlong lines", () => {
    const long = `const x = "${"y".repeat(5000)}";`;
    expect(syntaxTokens("foo.ts", long)).toEqual([{ text: long }]);
  });

  it("still tokenizes normal lines", () => {
    const tokens = syntaxTokens("foo.ts", "const x = 1;");
    expect(tokens.some((t) => t.kind === "keyword")).toBe(true);
  });
});
