// contribution-chart widget entry: the daily contribution chart with its
// streak and pattern cards. Exports a named mount(el, props) the shared
// bootstrap calls after reading the props script. JSX-free .ts so the
// bundle-budget manifest key stays widgets/contribution-chart/index.ts.
import { createComponent } from "solid-js";
import { render } from "solid-js/web";
import { ContributionChart, type ChartProps } from "./ContributionChart";
import { syncTimeZone } from "./timezone";

export function mount(el: HTMLElement, props: ChartProps) {
  // The server-rendered skeleton gives way to the island. Its width, read
  // while layout is still clean, sizes the chart's first render.
  const width = el.getBoundingClientRect().width;
  el.replaceChildren();
  const dispose = render(
    () => createComponent(ContributionChart, { data: { ...props, width } }),
    el,
  );
  // Reporting the owner's zone can wait until the page is idle.
  const later =
    typeof requestIdleCallback === "function"
      ? requestIdleCallback
      : (f: () => void) => setTimeout(f, 1);
  later(() => syncTimeZone(props));
  return dispose;
}
