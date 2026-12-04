import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
// The page script under test is plain served JS (ui/static/debug-info.js),
// not a module: load its source and run it once against jsdom.
import src from "../../static/debug-info.js?raw";

type DebugInfo = { text: () => string; browserName: (ua: string) => string };

const debugInfo = (): DebugInfo =>
  (window as unknown as { gitstackDebugInfo: DebugInfo }).gitstackDebugInfo;

const CHROME_MAC =
  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/129.0.0.0 Safari/537.36";

describe("debug-info.js", () => {
  beforeAll(() => {
    new Function(src)();
  });

  afterEach(() => {
    vi.useRealTimers();
    document.head.innerHTML = "";
    document.body.innerHTML = "";
  });

  it("names the browser and system from the user agent", () => {
    const name = debugInfo().browserName;
    expect(name(CHROME_MAC)).toBe("Chrome 129 on macOS");
    expect(
      name("Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/129.0 Safari/537.36 Edg/129.0"),
    ).toBe("Edge 129 on Windows");
    expect(name("Mozilla/5.0 (X11; Linux x86_64; rv:131.0) Gecko/20100101 Firefox/131.0")).toBe(
      "Firefox 131 on Linux",
    );
    expect(
      name(
        "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15",
      ),
    ).toBe("Safari 18.0 on macOS");
    expect(name("curl/8.0")).toBe("Unknown browser");
  });

  it("builds the blob from the meta tags and the page", () => {
    vi.useFakeTimers({ now: new Date("2026-10-02T16:04:30Z") });
    document.head.innerHTML =
      `<meta name="gs-debug-build" content="2026.10.02-01ad601"/>` +
      `<meta name="gs-debug-account" content="grindlemire"/>` +
      `<meta name="gs-debug-gs" content="0.7.1"/>`;
    window.history.replaceState(null, "", "/grindlemire/gitstack/stacks?x=1");
    const lines = debugInfo().text().split("\n");
    expect(lines[0]).toBe("GitStack  2026.10.02-01ad601");
    expect(lines[1]).toBe("Page      /grindlemire/gitstack/stacks");
    expect(lines[2]).toMatch(/^Browser   .+ · \d+x\d+$/);
    expect(lines.slice(3)).toEqual([
      "gs        0.7.1",
      "Account   grindlemire",
      "Time      2026-10-02 16:04 UTC",
    ]);
  });

  it("omits the gs line when the version is unknown", () => {
    document.head.innerHTML = `<meta name="gs-debug-build" content="dev"/>`;
    const text = debugInfo().text();
    expect(text).not.toMatch(/^gs /m);
    expect(text.startsWith("GitStack  dev\n")).toBe(true);
  });

  it("copies on a delegated click and flashes the button", async () => {
    vi.useFakeTimers();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    document.head.innerHTML = `<meta name="gs-debug-build" content="2026.10.02-01ad601"/>`;
    // Added after the script ran, like a button in a lazily loaded fragment.
    document.body.innerHTML =
      `<button type="button" aria-label="Copy debug info" title="Copy debug info" data-copy-debug-info>` +
      `<span data-copy-icon="idle"><svg></svg></span><span data-copy-icon="done" hidden><svg></svg></span></button>`;
    const btn = document.querySelector<HTMLButtonElement>("[data-copy-debug-info]")!;
    btn.querySelector("svg")!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    await vi.waitFor(() => expect(btn.getAttribute("data-copy-state")).toBe("copied"));
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining("GitStack  2026.10.02-01ad601"));
    expect(btn.getAttribute("aria-label")).toBe("Copied");
    expect(btn.querySelector<HTMLElement>("[data-copy-icon=idle]")!.hidden).toBe(true);
    expect(btn.querySelector<HTMLElement>("[data-copy-icon=done]")!.hidden).toBe(false);
    vi.advanceTimersByTime(1500);
    expect(btn.hasAttribute("data-copy-state")).toBe(false);
    expect(btn.getAttribute("aria-label")).toBe("Copy debug info");
    expect(btn.querySelector<HTMLElement>("[data-copy-icon=idle]")!.hidden).toBe(false);
  });
});
