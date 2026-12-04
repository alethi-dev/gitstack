import { beforeEach, describe, expect, it, vi } from "vitest";

const { initAnalytics } = vi.hoisted(() => ({ initAnalytics: vi.fn() }));
vi.mock("./posthog", () => ({ initAnalytics }));

import { loadAnalytics } from "./index";

describe("loadAnalytics", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    document.head.innerHTML = "";
  });

  it("does not load PostHog without a posthog-key meta", async () => {
    loadAnalytics();
    await new Promise((r) => setTimeout(r, 300));
    expect(initAnalytics).not.toHaveBeenCalled();
  });

  it("loads PostHog once the loaded page is idle", async () => {
    document.head.innerHTML = `<meta name="posthog-key" content="phc_x"/>`;
    loadAnalytics();
    // Not synchronously: the client waits for load + idle.
    expect(initAnalytics).not.toHaveBeenCalled();
    await vi.waitFor(() => expect(initAnalytics).toHaveBeenCalledTimes(1));
  });

  it("does not load PostHog inside a frame (the homepage's live demo)", async () => {
    document.head.innerHTML = `<meta name="posthog-key" content="phc_x"/>`;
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
