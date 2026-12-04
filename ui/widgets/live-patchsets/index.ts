import { createComponent } from "solid-js";
import { render } from "solid-js/web";
import { LivePatchsets, type LivePatchsetsProps } from "./LivePatchsets";
import { sse } from "../shared/runtime";

export function mount(el: HTMLElement, props: LivePatchsetsProps) {
  // render() appends; clear anything already in the root so a remount
  // replaces the list instead of duplicating it.
  el.replaceChildren();
  return render(() => createComponent(LivePatchsets, { ...props, sse }), el);
}
