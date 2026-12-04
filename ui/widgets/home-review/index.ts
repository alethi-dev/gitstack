// home-review widget entry: the homepage hero's review page. Exports a named
// mount(el, props) the shared bootstrap calls after reading the props
// script. JSX-free .ts so the bundle-budget manifest key stays
// widgets/home-review/index.ts.
import { createComponent } from "solid-js";
import { render } from "solid-js/web";
import { ReviewPane, type HomeReview } from "./ReviewPane";

export function mount(el: HTMLElement, props: HomeReview[]) {
  // The server-rendered frame gives way to the island, which renders the
  // same pane; its top bar never changes, so it moves over as is.
  const top = el.querySelector(".hm-rp-top") ?? undefined;
  el.replaceChildren();
  return render(() => createComponent(ReviewPane, { reviews: props, top }), el);
}
