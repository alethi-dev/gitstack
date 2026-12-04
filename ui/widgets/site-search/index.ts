// site-search widget entry: the public site's search popup, mounted on the
// docs, blog and changelog pages (views.SiteIslands). Exports the
// mount(el, props) the shared bootstrap calls. JSX-free .ts so the
// bundle-budget manifest key stays widgets/site-search/index.ts.
import { createComponent } from "solid-js";
import { render } from "solid-js/web";
import { SearchPopup, type SearchPopupProps } from "./SearchPopup";

export function mount(el: HTMLElement, props: SearchPopupProps) {
  return render(() => createComponent(SearchPopup, props), el);
}
