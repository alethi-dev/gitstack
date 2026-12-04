// PostHog page entry. Loaded by pageHead on every SSR page when the server
// has GITSTACK_POSTHOG_API_KEY configured. It is only a loader: the PostHog
// client (posthog.ts, the heaviest script in the shell) is imported after
// the page's load event, once the browser is idle, so it never delays htmx
// init or the review page's islands. Pageviews still cover the landing page
// (PostHog captures the current URL at init) and every later hx-boost
// navigation (history changes), and exceptions are captured from init on.
const hasKey = (): boolean => document.querySelector('meta[name="posthog-key"]') !== null;

// whenIdle runs fn after the load event, in the next idle period (or after a
// short timeout where requestIdleCallback is missing, e.g. Safari).
export function whenIdle(fn: () => void): void {
  const idle = () => {
    if (typeof window.requestIdleCallback === "function") {
      window.requestIdleCallback(fn, { timeout: 3000 });
    } else {
      setTimeout(fn, 200);
    }
  };
  if (document.readyState === "complete") {
    idle();
  } else {
    window.addEventListener("load", idle, { once: true });
  }
}

// framed reports whether the page runs inside another page's frame: the
// homepage's live demo, whose page around it already counts the visit, and
// whose tour would otherwise send a pageview per step.
function framed(): boolean {
  try {
    return window.self !== window.top;
  } catch {
    return true;
  }
}

export function loadAnalytics(): void {
  if (!hasKey() || framed()) return;
  whenIdle(() => {
    void import("./posthog").then((m) => m.initAnalytics());
  });
}

// Auto-run as a page entry; skipped under vitest (tests call loadAnalytics()
// directly), matching widgets/shared/bootstrap.ts.
if (typeof document !== "undefined" && import.meta.env?.MODE !== "test") {
  loadAnalytics();
}
