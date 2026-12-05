// stack-overview widget entry. Exports a named mount(el, props) the shared
// bootstrap calls after reading the props script. JSX-free .ts so the
// bundle-budget manifest key stays widgets/stack-overview/index.ts.
import { createComponent } from "solid-js";
import { render } from "solid-js/web";
import { StackCards, type StackCardsProps } from "./StackCards";
import { store } from "../shared/runtime";

// store is the process-wide singleton from shared/runtime: a review's
// aggregate fetched here is the one its review page's islands read.

export function mount(el: HTMLElement, props: StackCardsProps) {
  el.replaceChildren();
  return render(() => createComponent(StackCards, { ...props, store }), el);
}
