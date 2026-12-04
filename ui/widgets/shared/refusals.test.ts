import { describe, expect, it } from "vitest";
import { refusalText } from "./refusals";

describe("refusalText", () => {
  it("names where the viewer was denounced, with no code", () => {
    expect(
      refusalText({ code: "vouch_denounced", details: { source: ".github/VOUCHED.td" } }),
    ).toBe("You are denounced in .github/VOUCHED.td");
    expect(refusalText({ code: "vouch_denounced", details: { source: "dev/shared-trust" } })).toBe(
      "You are denounced in dev/shared-trust",
    );
    expect(refusalText({ code: "vouch_denounced" })).toBe(
      "You are denounced in this repository's trust list",
    );
  });

  it("leaves every other error to its caller", () => {
    expect(refusalText({ code: "stale_tip", message: "x" })).toBeNull();
    expect(refusalText(new Error("boom"))).toBeNull();
    expect(refusalText(undefined)).toBeNull();
  });
});
