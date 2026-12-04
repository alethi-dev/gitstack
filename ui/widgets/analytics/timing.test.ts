import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { CaptureResult } from "posthog-js";

import { rememberRoute, tagRoute, trackTimings } from "./timing";

const capture = vi.fn();

// fakeXHR stands in for the request htmx hands its events: only the fields
// timing.ts reads.
function fakeXHR(url: string, route: string | null, status = 200) {
  return {
    responseURL: url,
    status,
    getResponseHeader: (name: string) => (name === "X-GS-Route" ? route : null),
  } as unknown as XMLHttpRequest;
}

function fire(type: string, detail: object) {
  document.dispatchEvent(new CustomEvent(type, { detail }));
}

function request(detail: { xhr: XMLHttpRequest; boosted?: boolean; trigger?: object }) {
  const d = { ...detail, requestConfig: { triggeringEvent: detail.trigger } };
  fire("htmx:beforeRequest", d);
  fire("htmx:beforeSwap", d);
  fire("htmx:afterRequest", d);
}

const event = (name: string, properties: Record<string, unknown>) =>
  ({ event: name, properties }) as unknown as CaptureResult;

describe("trackTimings", () => {
  beforeAll(() => trackTimings({ capture }));
  beforeEach(() => capture.mockClear());

  it("times boosted navigations and learns the new page's route", () => {
    const xhr = fakeXHR("http://localhost/acme/web/reviews/R12", "/{ns}/{repo}/reviews/{id}");
    request({ xhr, boosted: true });
    expect(capture).toHaveBeenCalledWith(
      "ui_timing",
      expect.objectContaining({ kind: "nav", route: "/{ns}/{repo}/reviews/{id}", status: 200 }),
    );
    const tagged = tagRoute(
      event("$pageview", { $current_url: "http://localhost/acme/web/reviews/R12" }),
    );
    expect(tagged?.properties.page_route).toBe("/{ns}/{repo}/reviews/{id}");
  });

  it("times fragments a viewer asked for", () => {
    const xhr = fakeXHR("http://localhost/acme/web/blob", "/{ns}/{repo}/blob/*");
    request({ xhr, trigger: { type: "toggle", isTrusted: true } });
    expect(capture).toHaveBeenCalledWith(
      "ui_timing",
      expect.objectContaining({ kind: "fragment", route: "/{ns}/{repo}/blob/*" }),
    );
  });

  it("skips prefetches, polls and programmatic refreshes", () => {
    const xhr = () => fakeXHR("http://localhost/x", "/x");
    request({ xhr: xhr(), trigger: { type: "mouseenter", isTrusted: true } });
    request({ xhr: xhr(), trigger: { type: "click", isTrusted: false } });
    request({ xhr: xhr() });
    expect(capture).not.toHaveBeenCalled();
  });
});

describe("tagRoute", () => {
  it("names web vitals by the URL they were measured on", () => {
    rememberRoute("http://localhost/acme/web", "/{ns}/{repo}");
    rememberRoute("http://localhost/acme/web/stacks", "/{ns}/{repo}/stacks");
    const vitals = event("$web_vitals", {
      $current_url: "http://localhost/acme/web/stacks",
      $web_vitals_LCP_value: 1200,
      $web_vitals_LCP_event: { $current_url: "http://localhost/acme/web" },
    });
    expect(tagRoute(vitals)?.properties.page_route).toBe("/{ns}/{repo}");
  });

  it("leaves pages with no known route untagged", () => {
    const tagged = tagRoute(event("$pageview", { $current_url: "http://localhost/unknown" }));
    expect(tagged?.properties).not.toHaveProperty("page_route");
  });
});
