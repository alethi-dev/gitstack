// Public API for the ui-tour in-page highlight framework.
//
// Maintains a singleton host <div> appended to document.body with a Solid
// dispose handle. startTour / highlight (re)render the Tour component into it.
// stopTour disposes and removes the host.
//
// Also exposed on window.gsTour for easy console/devtool access.

import { createComponent } from "solid-js";
import { render } from "solid-js/web";
import { Tour } from "./view";
import { getTour } from "./registry";
import { createAutoplay } from "./autoplay";
import { track } from "../analytics/track";
import type { TourStep, Placement, Tour as TourDef } from "./types";

// Importing the tour catalog runs its registerTour() side effects, so any tour
// referenced by ?tour=<id> (or window.gsTour.start) is available the moment this
// entry loads.
import "./tours";

type Dispose = () => void;

let host: HTMLDivElement | null = null;
let dispose: Dispose | null = null;

function ensureHost(): HTMLDivElement {
  if (!host || !host.isConnected) {
    host = document.createElement("div");
    host.setAttribute("data-ui-tour-host", "");
    document.body.appendChild(host);
  }
  return host;
}

function teardown() {
  if (dispose) {
    try {
      dispose();
    } catch {
      // ignore teardown errors
    }
    dispose = null;
  }
  if (host && host.isConnected) {
    host.remove();
  }
  host = null;
}

function mountTour(steps: TourStep[], startAt = 0, tourId = "") {
  teardown();
  const el = ensureHost();
  const def = tourId ? getTour(tourId) : undefined;
  if (def?.autoplay) {
    const player = createAutoplay(def, startAt, el);
    dispose = () => player.stop();
    return;
  }
  // Pass the full steps array and the actual starting index so step numbers
  // and "N of M" stay correct across the whole tour, and Back across pages works.
  dispose = render(
    () =>
      createComponent(Tour, {
        steps,
        chapters: def?.chapters,
        startAt,
        tourId,
        onClose: (at) => {
          if (tourId) {
            track("tour_closed", {
              tour: tourId,
              step: at.step,
              steps: steps.length,
              finished: at.finished,
            });
          }
          closeTour();
        },
      }),
    el,
  );
}

// closeTour ends a coachmark tour the visitor closed, and drops the tour
// from the address so a reload or a shared link does not start it again.
function closeTour() {
  stopTour();
  try {
    const url = new URL(window.location.href);
    if (!url.searchParams.has("tour")) return;
    url.searchParams.delete("tour");
    url.searchParams.delete("step");
    window.history.replaceState(window.history.state, "", url.pathname + url.search + url.hash);
  } catch {
    // leave the address as it is
  }
}

// defaultStartStep picks the first step whose route matches the current page,
// so launching the tour from a page partway through (e.g. the review page) starts
// there instead of jumping back to the beginning. Falls back to step 0.
function defaultStartStep(steps: TourStep[]): number {
  if (typeof location === "undefined") return 0;
  const path = location.pathname;
  const i = steps.findIndex((s) => s.route && new URL(s.route, location.href).pathname === path);
  return i >= 0 ? i : 0;
}

export function startTour(id: string, opts?: { startAt?: number }): void {
  const tour = getTour(id);
  if (!tour) {
    console.warn("[ui-tour] unknown tour id:", id);
    return;
  }
  const startAt = opts?.startAt ?? defaultStartStep(tour.steps);
  mountTour(tour.steps, startAt, id);
}

// chapterStartStep is the first step of an autoplay tour's chapter, for a
// page that asks to start there (?chapter=<n>).
export function chapterStartStep(tour: TourDef, chapter: number): number {
  const i = tour.steps.findIndex((s) => (s.chapter ?? 0) >= chapter);
  return i >= 0 ? i : 0;
}

export function highlight(
  target: string,
  content: { title?: string; body: string; placement?: Placement },
): void {
  const steps: TourStep[] = [
    {
      target,
      title: content.title,
      body: content.body,
      placement: content.placement,
    },
  ];
  mountTour(steps);
}

export function stopTour(): void {
  teardown();
}

// Expose on window for console/devtool access.
if (typeof window !== "undefined") {
  (window as unknown as Record<string, unknown>).gsTour = {
    start: startTour,
    highlight,
    stop: stopTour,
  };

  // A boosted navigation swaps <body>'s children, host included, without
  // running Solid's cleanup, which would leave the tour's window listeners
  // and ResizeObserver live on the next page. Dispose once the host is gone.
  document.addEventListener("htmx:afterSwap", () => {
    if (host && !host.isConnected) teardown();
  });

  // Auto-start when the page URL carries ?tour=<id>. The server injects this
  // entry on pages that may run a tour; when no ?tour= is present this is a
  // cheap no-op, and window.gsTour stays available for programmatic callers.
  // Cross-page hops also append ?step=<n> so the tour resumes at the right step.
  const params = new URLSearchParams(window.location.search);
  const tourId = params.get("tour");
  if (tourId) {
    const rawStep = params.get("step");
    const rawChapter = params.get("chapter");
    const def = getTour(tourId);
    // With an explicit ?step= (cross-page hop) use it; ?chapter= starts an
    // autoplay tour's chapter; otherwise let startTour pick the step
    // matching the current page (NaN-guard via || 0).
    let opts: { startAt: number } | undefined;
    if (rawStep != null) {
      opts = { startAt: Math.max(0, parseInt(rawStep, 10) || 0) };
    } else if (rawChapter != null && def?.autoplay) {
      opts = { startAt: chapterStartStep(def, Math.max(0, parseInt(rawChapter, 10) || 0)) };
    }
    const launch = () => {
      // A tour that hops pages reloads with ?step=; only the first page
      // counts as a start.
      if (rawStep == null && def) track("tour_started", { tour: tourId });
      startTour(tourId, opts);
    };
    if (document.readyState === "loading") {
      document.addEventListener("DOMContentLoaded", launch, { once: true });
    } else {
      launch();
    }
  }
}
