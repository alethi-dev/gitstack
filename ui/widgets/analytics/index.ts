// PostHog page entry. Loaded by pageHead on every SSR page when the server
// has GITSTACK_POSTHOG_API_KEY configured. It is only a loader: the PostHog
// client (posthog.ts, the heaviest script in the shell) is imported after
// the page's load event, once the browser is idle, so it never delays htmx
// init or the review page's islands. A signed-out visitor's client then waits
// for a sign of a person (someoneHere). Pageviews still cover the landing page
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

// cameFromThisSite reports whether a link on this site led here: whoever
// followed it already counted on the page before.
function cameFromThisSite(): boolean {
  try {
    return new URL(document.referrer).origin === location.origin;
  } catch {
    return false;
  }
}

// someoneHere resolves once a person is known to be on the page: at once for a
// signed-in user or a visitor who came from another page of this site,
// otherwise at the first scroll, press or key. Crawlers that run scripts open
// one page each and touch nothing, and they far outnumber people. A scroll is
// read from the wheel or the finger, not the scroll event, which a script's
// scrollTo fires too. Nothing is stored in the browser.
function someoneHere(): Promise<void> {
  const signedIn = document.querySelector('meta[name="posthog-user"]') !== null;
  if (signedIn || cameFromThisSite()) return Promise.resolve();
  return new Promise((resolve) => {
    const inputs = ["pointerdown", "wheel", "keydown"];
    const options = { capture: true, passive: true };
    const onInput = (e: Event) => {
      if (!e.isTrusted) return;
      for (const type of inputs) window.removeEventListener(type, onInput, options);
      resolve();
    };
    for (const type of inputs) window.addEventListener(type, onInput, options);
  });
}

export function loadAnalytics(): void {
  if (!hasKey() || framed()) return;
  // Listen from the start, and have the client loaded by the first input: a
  // press on a link then sends this page's view before the click leaves it.
  const here = someoneHere();
  whenIdle(() => {
    void import("./posthog").then(async (m) => {
      await here;
      m.initAnalytics();
    });
  });
}

// Auto-run as a page entry; skipped under vitest (tests call loadAnalytics()
// directly), matching widgets/shared/bootstrap.ts.
if (typeof document !== "undefined" && import.meta.env?.MODE !== "test") {
  loadAnalytics();
}
