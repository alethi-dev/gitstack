// diff-viewer widget entry. JSX-free .ts so the bundle-budget manifest key
// stays widgets/diff-viewer/index.ts (matches Server.widgetSrc). Exports the
// named mount(el, props) the shared bootstrap calls after reading the props
// script — same contract as action-panel.
import { createComponent } from "solid-js";
import { render } from "solid-js/web";
import { DiffViewer, type DiffViewerProps } from "./view";
import { sse, store } from "../shared/runtime";

export type { DiffViewerProps, DiffViewerFile } from "./view";

export function mount(el: HTMLElement, props: DiffViewerProps) {
  // Start from an empty root: render() appends, so markup already in the
  // element (a restored snapshot, a remount) would otherwise render twice.
  el.replaceChildren();
  return render(() => createComponent(DiffViewer, { ...props, sse, store }), el);
}
