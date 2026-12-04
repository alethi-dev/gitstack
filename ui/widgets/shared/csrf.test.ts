import { describe, it, expect, beforeEach } from "vitest";
import { getToken, _resetForTests } from "./csrf";

function setMeta(content: string | null) {
  document.head.innerHTML = "";
  if (content !== null) {
    const m = document.createElement("meta");
    m.name = "csrf-token";
    m.content = content;
    document.head.appendChild(m);
  }
}

describe("csrf.getToken", () => {
  beforeEach(() => _resetForTests());

  it("reads the <meta name=csrf-token> content", () => {
    setMeta("tok-123");
    expect(getToken()).toBe("tok-123");
  });

  it("returns empty string when the meta tag is absent", () => {
    setMeta(null);
    expect(getToken()).toBe("");
  });

  it("caches the first read (later DOM changes are ignored until reset)", () => {
    setMeta("first");
    expect(getToken()).toBe("first");
    setMeta("second");
    expect(getToken()).toBe("first");
    _resetForTests();
    expect(getToken()).toBe("second");
  });
});
