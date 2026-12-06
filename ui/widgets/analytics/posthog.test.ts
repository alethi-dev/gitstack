import { beforeEach, describe, expect, it, vi } from "vitest";

const { init, identify, register, reset, capture } = vi.hoisted(() => ({
  init: vi.fn(),
  identify: vi.fn(),
  register: vi.fn(),
  reset: vi.fn(),
  capture: vi.fn(),
}));
vi.mock("posthog-js", () => ({
  default: { init, identify, register, reset, capture },
}));

import { initAnalytics } from "./posthog";
import { scrubEvent } from "./scrub";
import { track } from "./track";

function setHead(html: string) {
  document.head.innerHTML = html;
  document.body.innerHTML = "";
}

describe("initAnalytics", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    delete window.gsEvents;
  });

  it("does nothing without a posthog-key meta", () => {
    setHead("");
    initAnalytics();
    expect(init).not.toHaveBeenCalled();
  });

  it("inits with the proxy api_host and identifies the user", () => {
    setHead(
      `<meta name="posthog-key" content="phc_x"/>` +
        `<meta name="posthog-user" content="01H"/>` +
        `<meta name="posthog-handle" content="joel"/>`,
    );
    initAnalytics();
    expect(init).toHaveBeenCalledWith(
      "phc_x",
      expect.objectContaining({ api_host: "/_ingest", ui_host: "https://us.posthog.com" }),
    );
    expect(identify).toHaveBeenCalledWith("01H", { handle: "joel" });
  });

  it("keeps copy-button text out of autocapture and scrubs every event last", () => {
    setHead(`<meta name="posthog-key" content="phc_x"/>`);
    initAnalytics();
    const config = init.mock.calls[0][1];
    expect(config.autocapture).toEqual({ element_attribute_ignorelist: ["data-copy-text"] });
    expect(config.session_recording).toEqual({ maskAllInputs: true });
    expect(config.before_send.at(-1)).toBe(scrubEvent);
  });

  it("keeps nothing in the browser on public site pages", () => {
    setHead(`<meta name="posthog-key" content="phc_x"/><meta name="posthog-site" content="true"/>`);
    initAnalytics();
    expect(init).toHaveBeenCalledWith(
      "phc_x",
      expect.objectContaining({
        persistence: "memory",
        disable_session_recording: true,
        capture_dead_clicks: false,
      }),
    );
  });

  it("hashes anonymous site visitors server-side instead of minting one per page", () => {
    setHead(`<meta name="posthog-key" content="phc_x"/><meta name="posthog-site" content="true"/>`);
    initAnalytics();
    expect(init.mock.calls[0][1]).toHaveProperty("cookieless_mode", "always");
  });

  it("identifies signed-in site visitors rather than hashing them", () => {
    setHead(
      `<meta name="posthog-key" content="phc_x"/><meta name="posthog-site" content="true"/>` +
        `<meta name="posthog-user" content="01H"/>`,
    );
    initAnalytics();
    expect(init.mock.calls[0][1]).not.toHaveProperty("cookieless_mode");
    expect(identify).toHaveBeenCalledWith("01H", undefined);
  });

  it("sends an anonymous site visitor's country, which cookieless events can't geolocate", () => {
    setHead(
      `<meta name="posthog-key" content="phc_x"/><meta name="posthog-site" content="true"/>` +
        `<meta name="posthog-country" content="DE"/>`,
    );
    initAnalytics();
    expect(register).toHaveBeenCalledWith({ $geoip_country_code: "DE" });
  });

  it("leaves geolocation to PostHog for signed-in visitors", () => {
    setHead(
      `<meta name="posthog-key" content="phc_x"/><meta name="posthog-site" content="true"/>` +
        `<meta name="posthog-user" content="01H"/><meta name="posthog-country" content="DE"/>`,
    );
    initAnalytics();
    expect(register).not.toHaveBeenCalledWith({ $geoip_country_code: "DE" });
  });

  it("tags events with the page's route pattern", () => {
    setHead(
      `<meta name="posthog-key" content="phc_x"/>` +
        `<meta name="posthog-route" content="/{ns}/{repo}/reviews/{id}"/>`,
    );
    initAnalytics();
    const hooks: ((e: unknown) => unknown)[] = init.mock.calls[0][1].before_send;
    const event = hooks.reduce<unknown>((e, hook) => hook(e), {
      event: "$pageview",
      properties: { $current_url: location.href },
    }) as { properties: Record<string, unknown> };
    expect(event.properties.page_route).toBe("/{ns}/{repo}/reviews/{id}");
  });

  it("uses PostHog's default persistence for signed-in visitors on console pages", () => {
    setHead(`<meta name="posthog-key" content="phc_x"/><meta name="posthog-user" content="01H"/>`);
    initAnalytics();
    expect(init.mock.calls[0][1]).not.toHaveProperty("persistence");
    expect(init.mock.calls[0][1]).not.toHaveProperty("cookieless_mode");
  });

  it("hashes anonymous visitors on console pages too, so the demo and the site are one visitor", () => {
    setHead(
      `<meta name="posthog-key" content="phc_x"/><meta name="posthog-country" content="FR"/>`,
    );
    initAnalytics();
    expect(init.mock.calls[0][1]).toMatchObject({
      persistence: "memory",
      cookieless_mode: "always",
    });
    expect(register).toHaveBeenCalledWith({ $geoip_country_code: "FR" });
  });

  it("sends events queued before PostHog loaded, then later ones as they happen", () => {
    track("tour_started", { tour: "onboarding" });
    setHead(`<meta name="posthog-key" content="phc_x"/>`);
    initAnalytics();
    expect(capture).toHaveBeenCalledWith("tour_started", { tour: "onboarding" });
    track("email_subscribed", { list: "subscribers" });
    expect(capture).toHaveBeenCalledWith("email_subscribed", { list: "subscribers" });
    expect(capture).toHaveBeenCalledTimes(2);
  });

  it("registers the server build as the app_build super property", () => {
    setHead(
      `<meta name="posthog-key" content="phc_x"/>` +
        `<meta name="posthog-build" content="2026.10.02-01ad601"/>`,
    );
    initAnalytics();
    expect(register).toHaveBeenCalledWith({ app_build: "2026.10.02-01ad601" });
  });

  it("skips identify for anonymous pages", () => {
    setHead(`<meta name="posthog-key" content="phc_x"/>`);
    initAnalytics();
    expect(init).toHaveBeenCalled();
    expect(identify).not.toHaveBeenCalled();
  });

  it("resets on logout form submit", () => {
    setHead(`<meta name="posthog-key" content="phc_x"/>`);
    document.body.innerHTML = `<form method="post" action="/logout"><button>out</button></form>`;
    initAnalytics();
    const form = document.querySelector("form")!;
    form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    expect(reset).toHaveBeenCalled();
  });
});
