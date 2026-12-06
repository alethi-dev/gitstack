// Tour — the Solid component that drives the in-page ui-tour experience.
//
// A step with a target outlines that element in place and puts the
// coachmark card next to it. A step without one ("" target) shows the card
// in the middle of the page over a dimmed backdrop: the opening and
// closing cards. The card is a console surface: chapter label, title, a
// line or two of body, links out of the tour, a segmented progress bar and
// Back / Next.
//
// No iframe. Element rects are already in page coordinates.

import { createSignal, createEffect, onCleanup, on, Show, For } from "solid-js";
import { makeDriver } from "./driver";
import { centerInScroller, inFrame, waitForTarget } from "./dom";
import { coachmarkPosition, spotPadded, type Viewport } from "./overlay";
import type { TourStep } from "./types";

// Coachmark width; its height is measured once it renders (TIP_H until then).
const TIP_W = 320;
const TIP_H = 180;

// Spotlight padding around the target element.
const SPOT_PAD = 6;

// Wait timeout for finding the target in the DOM.
const WAIT_FOR_TARGET_MS = 8000;

// Scroll settle delay before measuring.
const SCROLL_SETTLE_MS = 80;

// Below this viewport width the card docks to the bottom of the screen and
// the target scrolls to the top, rather than the card covering it.
const NARROW_PX = 640;

// Z-index layer for the coachmark card and the centered card's backdrop.
const Z_COACH = 99991;

export interface TourProps {
  steps: TourStep[];
  // chapters names the steps' chapters (TourStep.chapter indexes it).
  chapters?: string[];
  // onClose gets the step the card showed when the visitor closed it, and
  // whether that was the last one (the tour_closed event, index.ts).
  onClose: (at: { step: number; finished: boolean }) => void;
  startAt?: number;
  tourId: string;
}

export function Tour(props: TourProps) {
  const { steps } = props;

  const { index, next, back } = makeDriver(steps.length, props.startAt ?? 0);
  // shown is the step the card shows, and ready whether it is on screen.
  // Next and Back move index at once, but the card hides there and comes
  // back with the new step only once the page has moved to its target, so
  // its words never run ahead of the view.
  const [shown, setShown] = createSignal(-1);
  const [ready, setReady] = createSignal(false);
  // centered is true while the current step is a middle-of-the-page card.
  const [centered, setCentered] = createSignal(false);
  const [coachPos, setCoachPos] = createSignal<{ left: number; top: number }>({
    left: 0,
    top: 0,
  });

  let card: HTMLDivElement | undefined;
  const narrow = () => window.innerWidth < NARROW_PX;
  let remeasureCleanup: (() => void) | null = null;

  function getViewport(): Viewport {
    return { width: window.innerWidth, height: window.innerHeight };
  }

  function remeasure(el: Element) {
    const raw = el.getBoundingClientRect();
    const padded = spotPadded(
      { left: raw.left, top: raw.top, width: raw.width, height: raw.height },
      SPOT_PAD,
    );
    const step = steps[shown()];
    if (!step) return;
    const cp = coachmarkPosition(
      padded,
      step.placement ?? "auto",
      { width: TIP_W, height: card?.offsetHeight || TIP_H },
      getViewport(),
    );
    setCoachPos(cp);
  }

  function detachRemeasure() {
    if (remeasureCleanup) {
      remeasureCleanup();
      remeasureCleanup = null;
    }
  }

  function attachRemeasure(el: Element) {
    detachRemeasure();

    // Scroll fires many times a frame; measure at most once per frame.
    let frame = 0;
    const schedule = () => {
      if (frame) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        remeasure(el);
      });
    };

    const ro = new ResizeObserver(schedule);
    ro.observe(el);

    window.addEventListener("scroll", schedule, { passive: true, capture: true });
    window.addEventListener("resize", schedule);

    remeasureCleanup = () => {
      ro.disconnect();
      window.removeEventListener("scroll", schedule, { capture: true });
      window.removeEventListener("resize", schedule);
      if (frame) cancelAnimationFrame(frame);
      frame = 0;
    };
  }

  // Highlight the target by outlining the element itself rather than a fixed
  // dimming overlay. An inline outline is painted by the browser in sync with
  // the content, so it scrolls naturally with the page (no jitter, no scrim).
  let highlightedEl: HTMLElement | null = null;
  function applyHighlight(el: Element) {
    if (highlightedEl && highlightedEl !== el) clearHighlight();
    highlightedEl = el as HTMLElement;
    highlightedEl.style.outline = "2px solid var(--color-console-blue)";
    highlightedEl.style.outlineOffset = "3px";
    // Leave room when scrollIntoView centers the target under fixed chrome.
    highlightedEl.style.scrollMarginBlock = "80px";
  }
  function clearHighlight() {
    if (!highlightedEl) return;
    highlightedEl.style.outline = "";
    highlightedEl.style.outlineOffset = "";
    highlightedEl.style.scrollMarginBlock = "";
    highlightedEl = null;
  }

  // Per-step reactive effect with stale-index cancellation pattern.
  createEffect(
    on(index, (i) => {
      let cancelled = false;
      onCleanup(() => {
        cancelled = true;
      });

      setReady(false);
      clearHighlight();
      detachRemeasure();
      // reveal shows step i's card once the frame has painted it hidden in
      // its new place, so it fades in there rather than gliding over.
      const reveal = () =>
        requestAnimationFrame(() => {
          if (!cancelled) setReady(true);
        });

      void (async () => {
        const step = steps[i];
        if (!step) return;

        // Cross-page hop: if this step declares a route and we're on a
        // different page, navigate there and let the new page re-mount the tour
        // at this step index via ?tour=<id>&step=<i>.
        if (step.route) {
          const target = new URL(step.route, location.href);
          if (target.pathname !== location.pathname) {
            const url = `${target.pathname}?tour=${encodeURIComponent(props.tourId)}&step=${i}`;
            // In a frame the hop replaces the frame's entry, so the
            // embedding page's Back button leaves that page rather than
            // stepping the tour back.
            if (inFrame()) location.replace(url);
            else location.assign(url);
            return; // stop; the new page takes over after reload
          }
        }

        // A card with no target sits in the middle of the page.
        if (!step.target) {
          setCentered(true);
          setShown(i);
          reveal();
          return;
        }

        // Wait for the target element in the page DOM.
        let el: Element;
        try {
          el = await waitForTarget(document, step.target, WAIT_FOR_TARGET_MS);
        } catch (err) {
          console.warn("[ui-tour] waitForTarget failed:", step.target, err);
          if (!cancelled) {
            // Skip to next step or close if last.
            if (i < steps.length - 1) {
              next();
            } else {
              close();
            }
          }
          return;
        }
        if (cancelled) return;

        if (step.open) {
          const control = el.querySelector<HTMLElement>(step.open);
          if (control?.getAttribute("aria-expanded") === "false") {
            control.click();
            await new Promise<void>((resolve) => setTimeout(resolve, SCROLL_SETTLE_MS));
            if (cancelled) return;
          }
        }

        // Scroll the target into view smoothly. In a frame, only this
        // document scrolls: the embedding page stays where its reader is.
        if (inFrame()) centerInScroller(el);
        else el.scrollIntoView({ block: narrow() ? "start" : "center", behavior: "smooth" });

        // Wait for scroll to settle before measuring.
        await new Promise<void>((resolve) => setTimeout(resolve, SCROLL_SETTLE_MS));
        if (cancelled) return;

        setCentered(false);
        setShown(i);
        applyHighlight(el);
        remeasure(el);
        attachRemeasure(el);
        reveal();
      })();
    }),
  );

  onCleanup(() => {
    detachRemeasure();
    clearHighlight();
  });

  const isLast = () => shown() === steps.length - 1;
  const isFirst = () => shown() === 0;
  const close = () => props.onClose({ step: Math.max(shown(), 0), finished: isLast() });
  const advance = () => {
    if (!ready()) return;
    if (isLast()) close();
    else next();
  };
  const retreat = () => {
    if (ready()) back();
  };

  // Keyboard navigation.
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      close();
    } else if (e.key === "ArrowRight") {
      advance();
    } else if (e.key === "ArrowLeft") {
      retreat();
    }
  };
  window.addEventListener("keydown", onKeyDown);
  onCleanup(() => window.removeEventListener("keydown", onKeyDown));

  const step = () => steps[shown()];
  const chapter = () => {
    const c = step()?.chapter;
    return c == null ? "" : (props.chapters?.[c] ?? "");
  };

  const cardStyle = () =>
    !centered() && narrow()
      ? {
          left: "12px",
          right: "12px",
          bottom: "12px",
          transform: ready() ? "translateY(0)" : "translateY(6px)",
        }
      : centered()
        ? {
            left: "50%",
            top: "50%",
            width: `min(420px, calc(100vw - 32px))`,
            transform: `translate(-50%, ${ready() ? "-50%" : "calc(-50% + 6px)"})`,
          }
        : {
            left: `${coachPos().left}px`,
            top: `${coachPos().top}px`,
            width: `min(${TIP_W}px, calc(100vw - 24px))`,
            transform: ready() ? "translateY(0)" : "translateY(4px)",
          };

  return (
    <>
      <Show when={centered() && shown() >= 0}>
        <div
          class="fixed inset-0 bg-black/55 transition-opacity duration-200"
          style={{ "z-index": String(Z_COACH - 1), opacity: ready() ? "1" : "0" }}
          onClick={close}
          aria-hidden="true"
        />
      </Show>
      <Show when={shown() >= 0}>
        <div
          ref={card}
          role="dialog"
          aria-label={step()?.title ?? "Tour"}
          data-tour-card
          class="fixed flex flex-col gap-3 box-border px-4 pt-[14px] pb-[14px] border border-console-line-strong rounded-[6px] bg-console-bg-2 text-console-ink-80 shadow-[0_16px_48px_rgba(0,0,0,0.45),0_2px_8px_rgba(0,0,0,0.3)]"
          style={{
            ...cardStyle(),
            "z-index": String(Z_COACH),
            opacity: ready() ? "1" : "0",
            "pointer-events": ready() ? "auto" : "none",
            // Only a shown card animates: a hidden one jumps to its next
            // place and fades in there.
            transition: ready() ? "opacity 0.2s ease, transform 0.2s ease" : "none",
          }}
        >
          <div class="flex items-center gap-2 min-h-5">
            <span class="flex-1 min-w-0 truncate font-console-mono text-[10.5px] font-semibold tracking-[0.12em] uppercase text-console-blue">
              {chapter() || "Tour"}
              <span class="text-console-ink-50 font-normal tracking-normal normal-case">
                {` · ${shown() + 1} of ${steps.length}`}
              </span>
            </span>
            <button
              type="button"
              class="gs-btn gs-btn-ghost gs-btn-sm -mr-2 px-2"
              onClick={close}
              title="Close tour (Esc)"
              aria-label="Close tour"
            >
              <svg
                width="12"
                height="12"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                stroke-width="2.4"
                stroke-linecap="round"
                aria-hidden="true"
              >
                <path d="M6 6l12 12M18 6L6 18" />
              </svg>
            </button>
          </div>

          <Show when={step()?.title}>
            <div
              class={`m-0 text-console-ink-95 font-medium leading-[1.3] ${centered() ? "text-[19px]" : "text-[15px]"}`}
            >
              {step()?.title}
            </div>
          </Show>

          <div class="text-[13px] leading-[1.55] text-console-ink-65">{step()?.body}</div>

          <Show when={step()?.links?.length}>
            <div class="flex flex-wrap gap-2">
              <For each={step()?.links}>
                {(l) => (
                  <a
                    class={`gs-btn ${l.primary ? "gs-btn-primary" : "gs-btn-secondary"}`}
                    href={l.href}
                    hx-boost="false"
                  >
                    {l.label}
                  </a>
                )}
              </For>
            </div>
          </Show>

          <div class="flex gap-[3px] pt-1" aria-hidden="true">
            <For each={steps}>
              {(_, j) => (
                <span
                  class={`flex-1 h-[3px] rounded-[2px] transition-colors duration-200 ${j() <= shown() ? "bg-console-blue" : "bg-console-line-strong"}`}
                />
              )}
            </For>
          </div>

          {/* The last card's way out is Done, on the right where Next was;
              Back drops to the quiet slot Skip held. The card's own links
              keep the one primary button. */}
          <div class="flex items-center gap-2">
            <button
              type="button"
              class="gs-btn gs-btn-ghost gs-btn-sm -ml-2 px-2 text-console-ink-50"
              onClick={isLast() ? retreat : close}
            >
              {isLast() ? "Back" : "Skip tour"}
            </button>
            <span class="flex-1" />
            <Show
              when={!isLast()}
              fallback={
                <button type="button" class="gs-btn gs-btn-secondary gs-btn-sm" onClick={close}>
                  Done
                </button>
              }
            >
              <Show when={!isFirst()}>
                <button type="button" class="gs-btn gs-btn-secondary gs-btn-sm" onClick={retreat}>
                  Back
                </button>
              </Show>
              <button type="button" class="gs-btn gs-btn-primary gs-btn-sm" onClick={advance}>
                {isFirst() ? "Start" : "Next"}
              </button>
            </Show>
          </div>
        </div>
      </Show>
    </>
  );
}
