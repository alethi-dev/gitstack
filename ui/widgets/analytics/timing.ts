// Browser timings by page. Raw URLs carry ids (/acme/web/reviews/R12), so
// every event is tagged with the route pattern the server matched for its
// page (page_route: /{ns}/{repo}/reviews/{id}): the posthog-route meta tag
// names the loaded document's route, and htmx responses name theirs in the
// X-GS-Route header (internal/server/httpapi/route_header.go).
//
// Web vitals only measure full page loads, so htmx requests the viewer waits
// on are timed here as ui_timing events: hx-boost navigations (kind "nav")
// and fragments a click, submit, change or details toggle asked for (kind
// "fragment"). Hover prefetches, polls and event-driven refreshes are left
// out; nobody is waiting on them, and server time per route is already in
// the request trace spans.
import type { CaptureResult, PostHog } from "posthog-js";

// routes maps a pathname to the route pattern the server matched for it.
const routes = new Map<string, string>();

const pathOf = (url: unknown): string | undefined => {
  if (typeof url !== "string" || url === "") return undefined;
  try {
    return new URL(url, location.href).pathname;
  } catch {
    return undefined;
  }
};

export function rememberRoute(url: string, route: string | null): void {
  const path = pathOf(url);
  if (path && route) routes.set(path, route);
}

// tagRoute is the before_send hook that sets page_route. A $web_vitals event
// can be sent after a boosted navigation has changed the URL, so it is named
// by the URL its metrics were measured on, not the URL at send time.
export function tagRoute(event: CaptureResult | null): CaptureResult | null {
  if (!event) return event;
  const props = event.properties;
  let path = pathOf(props.$current_url);
  if (event.event === "$web_vitals") {
    for (const [key, value] of Object.entries(props)) {
      if (key.startsWith("$web_vitals_") && key.endsWith("_event")) {
        path = pathOf((value as { $current_url?: unknown })?.$current_url) ?? path;
        break;
      }
    }
  }
  const route = path ? routes.get(path) : undefined;
  if (route) props.page_route = route;
  return event;
}

// The triggers a viewer waits on. A trusted event is a real input, so
// programmatic triggers (load, polls, HX-Trigger refreshes) never match.
const waitedOn = new Set([
  "click",
  "submit",
  "change",
  "input",
  "keyup",
  "keydown",
  "search",
  "toggle",
]);

type HtmxDetail = {
  xhr: XMLHttpRequest;
  boosted?: boolean;
  requestConfig?: { triggeringEvent?: Event | null };
};

const detailOf = (e: Event): HtmxDetail | undefined => (e as CustomEvent<HtmxDetail>).detail;

export function trackTimings(ph: Pick<PostHog, "capture">): void {
  const pending = new WeakMap<XMLHttpRequest, { kind: "nav" | "fragment"; start: number }>();

  document.addEventListener("htmx:beforeRequest", (e) => {
    const d = detailOf(e);
    if (!d?.xhr) return;
    const trigger = d.requestConfig?.triggeringEvent;
    if (d.boosted) {
      pending.set(d.xhr, { kind: "nav", start: performance.now() });
    } else if (trigger?.isTrusted && waitedOn.has(trigger.type)) {
      pending.set(d.xhr, { kind: "fragment", start: performance.now() });
    }
  });

  // A boosted swap pushes the new URL (and PostHog sends its $pageview)
  // before htmx:afterRequest, so the new page's route is learned here.
  document.addEventListener("htmx:beforeSwap", (e) => {
    const d = detailOf(e);
    if (d?.boosted) rememberRoute(d.xhr.responseURL, d.xhr.getResponseHeader("X-GS-Route"));
  });

  // htmx fires afterRequest once the response is swapped in (and on errors
  // and timeouts), so the duration covers network, server and the swap.
  document.addEventListener("htmx:afterRequest", (e) => {
    const d = detailOf(e);
    const started = d?.xhr ? pending.get(d.xhr) : undefined;
    if (!d || !started) return;
    pending.delete(d.xhr);
    ph.capture("ui_timing", {
      kind: started.kind,
      route: d.xhr.getResponseHeader("X-GS-Route") ?? undefined,
      duration_ms: Math.round(performance.now() - started.start),
      status: d.xhr.status,
    });
  });
}
