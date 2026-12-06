// PostHog client setup, dynamically imported by the analytics page entry
// (index.ts) once the page has loaded and the browser is idle. The meta
// tags it reads are rendered by ui/views/analytics.go + layout.templ.
// Events go to the first-party /_ingest proxy so ad blockers don't eat
// them.
import posthog from "posthog-js";

import { scrubEvent } from "./scrub";
import { rememberRoute, tagRoute, trackTimings } from "./timing";
import type { QueuedEvent } from "./track";

const meta = (name: string): string | null =>
  document.querySelector(`meta[name="${name}"]`)?.getAttribute("content") ?? null;

export function initAnalytics(): void {
  const key = meta("posthog-key");
  if (!key) return;

  // The public site (posthog-site, from SiteHead) and every page an
  // anonymous visitor sees (the demo, public repos, /signup) are cookieless
  // on purpose: memory persistence stores nothing in the browser, so they
  // need no consent banner; referrer and utm_* attribution still ride every
  // event. Memory alone mints a new visitor per page load, so anonymous
  // visitors use PostHog's cookieless mode, where PostHog's servers derive a
  // daily visitor id from a salted hash of IP and user agent (the project
  // setting must be on, or PostHog drops these events). That one id across
  // the site, a public repo and the demo is what lets a funnel follow a
  // visitor from the homepage to /signup. Signed-in visitors are identified
  // instead. Session replay and dead-click capture lazy-load scripts whose
  // names ad blockers filter, and are worth little on anonymous pages, so
  // these pages turn them off.
  const site = meta("posthog-site") === "true";
  const ulid = meta("posthog-user");
  const cookieless = site || !ulid;
  rememberRoute(location.href, meta("posthog-route"));
  posthog.init(key, {
    api_host: "/_ingest",
    ui_host: "https://us.posthog.com",
    defaults: "2025-05-24",
    capture_exceptions: true,
    // Copy buttons hold the value they copy, a CI secret among them, in
    // data-copy-text: autocapture leaves that attribute out, and scrubEvent
    // (last, so nothing runs after it) takes secrets out of what remains.
    // Recordings mask every input, and block ph-no-capture elements.
    autocapture: { element_attribute_ignorelist: ["data-copy-text"] },
    session_recording: { maskAllInputs: true },
    before_send: [tagRoute, scrubEvent],
    ...(cookieless
      ? ({
          persistence: "memory",
          disable_session_recording: true,
          capture_dead_clicks: false,
          ...(ulid ? {} : { cookieless_mode: "always" }),
        } as const)
      : {}),
  });
  trackTimings(posthog);

  // Every event names the server build the page came from, so an error or
  // a funnel drop can be tied to a deploy.
  const build = meta("posthog-build");
  if (build) {
    posthog.register({ app_build: build });
  }

  // PostHog drops a cookieless event's IP before its GeoIP lookup, so the
  // server names the visitor's country (from Cloudflare) and it rides in
  // the property PostHog's own country breakdowns read.
  const country = meta("posthog-country");
  if (!ulid && country) {
    posthog.register({ $geoip_country_code: country });
  }

  const handle = meta("posthog-handle");
  if (ulid) {
    posthog.identify(ulid, handle ? { handle } : undefined);
  }

  // Send the events track() queued before PostHog loaded, then every later
  // one as it happens.
  const queued = Array.isArray(window.gsEvents) ? (window.gsEvents as QueuedEvent[]) : [];
  window.gsEvents = { push: ([event, props]: QueuedEvent) => posthog.capture(event, props) };
  for (const e of queued) window.gsEvents.push(e);

  // Logout is a full-page form POST; unlink the device from the user
  // before the session dies. Delegated so it survives hx-boost swaps.
  document.addEventListener("submit", (e) => {
    const form = e.target;
    if (form instanceof HTMLFormElement && form.getAttribute("action") === "/logout") {
      posthog.reset();
    }
  });
}
