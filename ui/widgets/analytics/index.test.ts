import { beforeEach, describe, expect, it, vi } from "vitest";

const { initAnalytics } = vi.hoisted(() => ({ initAnalytics: vi.fn() }));
vi.mock("./posthog", () => ({ initAnalytics }));

import { loadAnalytics } from "./index";

const signedOut = `<meta name="posthog-key" content="phc_x"/>`;
const signedIn = `${signedOut}<meta name="posthog-user" content="01H"/>`;
const settle = () => new Promise((r) => setTimeout(r, 300));

// A dispatched event is never trusted, so input is played by calling the
// listeners the loader registered.
function listenForInput(): (type: string, isTrusted?: boolean) => void {
  const listeners = new Map<string, (e: Event) => void>();
  vi.spyOn(window, "addEventListener").mockImplementation((type, fn) => {
    listeners.set(type, fn as (e: Event) => void);
  });
  return (type, isTrusted = true) => listeners.get(type)?.({ type, isTrusted } as Event);
}

describe("loadAnalytics", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    initAnalytics.mockReset();
    document.head.innerHTML = "";
  });

  it("does not load PostHog without a posthog-key meta", async () => {
    loadAnalytics();
    await new Promise((r) => setTimeout(r, 300));
    expect(initAnalytics).not.toHaveBeenCalled();
  });

  it("loads PostHog once a signed-in user's page is idle", async () => {
    document.head.innerHTML = signedIn;
    loadAnalytics();
    // Not synchronously: the client waits for load + idle.
    expect(initAnalytics).not.toHaveBeenCalled();
    await vi.waitFor(() => expect(initAnalytics).toHaveBeenCalledTimes(1));
  });

  it.each(["pointerdown", "wheel", "keydown"])(
    "counts a signed-out visitor at the first %s",
    async (type) => {
      document.head.innerHTML = signedOut;
      const input = listenForInput();
      loadAnalytics();
      await settle();
      expect(initAnalytics).not.toHaveBeenCalled();
      input(type, false);
      await settle();
      expect(initAnalytics).not.toHaveBeenCalled();
      input(type);
      await vi.waitFor(() => expect(initAnalytics).toHaveBeenCalledTimes(1));
    },
  );

  it("counts input that came before PostHog loaded", async () => {
    document.head.innerHTML = signedOut;
    const input = listenForInput();
    loadAnalytics();
    input("pointerdown");
    await vi.waitFor(() => expect(initAnalytics).toHaveBeenCalledTimes(1));
  });

  it("counts a signed-out visitor who followed a link on this site", async () => {
    document.head.innerHTML = signedOut;
    vi.spyOn(document, "referrer", "get").mockReturnValue(`${location.origin}/docs`);
    loadAnalytics();
    await vi.waitFor(() => expect(initAnalytics).toHaveBeenCalledTimes(1));
  });

  it("waits for input from a visitor another site sent", async () => {
    document.head.innerHTML = signedOut;
    vi.spyOn(document, "referrer", "get").mockReturnValue("https://www.google.com/");
    loadAnalytics();
    await settle();
    expect(initAnalytics).not.toHaveBeenCalled();
  });

  it("does not load PostHog inside a frame (the homepage's live demo)", async () => {
    document.head.innerHTML = signedIn;
    const top = vi.spyOn(window, "top", "get").mockReturnValue({} as Window);
    try {
      loadAnalytics();
      await new Promise((r) => setTimeout(r, 300));
      expect(initAnalytics).not.toHaveBeenCalled();
    } finally {
      top.mockRestore();
    }
  });
});
