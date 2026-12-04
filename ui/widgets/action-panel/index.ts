// action-panel widget entry. Exports a named mount(el, props) the shared
// bootstrap calls after reading the props script. JSX-free .ts so the
// bundle-budget manifest key stays widgets/action-panel/index.ts.
import { createComponent } from "solid-js";
import { render } from "solid-js/web";
import { ActionPanel, type ActionPanelProps } from "./ActionPanel";
import { sse, store } from "../shared/runtime";

// store + sse are the process-wide singletons from shared/runtime, shared
// with every other widget on the page (e.g. Plan 5's DiffViewer) so a
// mutation here saves the aggregate they render from.

export function mount(el: HTMLElement, props: ActionPanelProps) {
  el.replaceChildren();
  return render(() => createComponent(ActionPanel, { ...props, sse, store }), el);
}
