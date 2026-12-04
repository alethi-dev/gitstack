import { describe, expect, it } from "vitest";
import { isTypingTarget } from "./keyboard";

function editable(): HTMLElement {
  const div = document.createElement("div");
  div.contentEditable = "true";
  // jsdom does not compute isContentEditable from the attribute.
  Object.defineProperty(div, "isContentEditable", { value: true });
  return div;
}

describe("isTypingTarget", () => {
  it.each([
    ["input", () => document.createElement("input"), true],
    ["textarea", () => document.createElement("textarea"), true],
    ["select", () => document.createElement("select"), true],
    ["contenteditable div", editable, true],
    ["button", () => document.createElement("button"), false],
    ["plain div", () => document.createElement("div"), false],
    ["null", () => null, false],
  ])("%s -> %s", (_name, make, want) => {
    expect(isTypingTarget(make())).toBe(want);
  });
});
