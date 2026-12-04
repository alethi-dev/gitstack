// review-signals widget entry. Exports a named mount(el, props) the shared
// bootstrap calls after reading the props script. JSX-free .ts so the
// bundle-budget manifest key stays widgets/review-signals/index.ts.
import { createComponent } from "solid-js";
import { render } from "solid-js/web";
import { ReviewSignals, type ReviewSignalsProps } from "./ReviewSignals";
import { sse, store } from "../shared/runtime";

// store and sse are the process-wide singletons from shared/runtime: a
// mutation in ActionPanel saves the aggregate this island renders from, the
// store refetches it on the review's events, and the page refresh shares the
// same stream.

export function mount(el: HTMLElement, props: ReviewSignalsProps) {
  // Drop the server-rendered fallback cards; the island re-renders them live.
  el.replaceChildren();
  return render(() => createComponent(ReviewSignals, { ...props, store, sse }), el);
}
