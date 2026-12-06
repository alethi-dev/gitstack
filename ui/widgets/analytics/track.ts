// track records a named product event (tour_started, email_subscribed) for
// PostHog without loading it: the PostHog client is imported only once the
// page is idle (index.ts), so events wait in window.gsEvents, and
// posthog.ts sends what is waiting at init and every event after it.
// Static scripts (subscribe.js) push to window.gsEvents the same way. On a
// page without analytics, or inside the homepage's live-demo frame, nothing
// ever sends them.
export type QueuedEvent = [event: string, props?: Record<string, unknown>];

declare global {
  interface Window {
    gsEvents?: { push(e: QueuedEvent): unknown };
  }
}

export function track(event: string, props?: Record<string, unknown>): void {
  if (typeof window === "undefined") return;
  (window.gsEvents ??= [] as QueuedEvent[]).push([event, props]);
}
