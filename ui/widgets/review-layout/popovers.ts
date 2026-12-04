// Popover controller for the review bar. One delegated set of listeners on
// the document drives every bar popover and menu, whether its markup is
// server-rendered (the compare control, checks) or rendered by a Solid island
// (the LGTM chip, the actions menu). No inline script is needed, so the page
// CSP holds.
//
// Contract, all plain markup:
//   - a trigger is a <button data-popover-trigger aria-controls="<id>"
//     aria-expanded="false">;
//   - its panel is the element with that id, rendered with `hidden`;
//   - a panel with role="menu" gets arrow-key navigation over its
//     [role^="menuitem"] items and focuses the selected (or first) item when
//     opened from the keyboard.
//
// Behavior: clicking a trigger toggles its panel and closes any other; a click
// outside every open panel (and its trigger) closes them; activating a menu
// item closes its menu (a menuitemcheckbox toggle leaves it open); Escape closes the open panel and returns focus to its
// trigger (and is swallowed, so focus mode's Escape doesn't also fire); focus
// leaving a panel and its trigger closes it.

const TRIGGER = "[data-popover-trigger]";
const ITEM = '[role^="menuitem"]:not([disabled]):not([aria-disabled="true"])';
const CLOSES = '[role="menuitem"], [role="menuitemradio"]';

function panelFor(trigger: Element): HTMLElement | null {
  const id = trigger.getAttribute("aria-controls");
  return id ? document.getElementById(id) : null;
}

function triggerFor(panel: HTMLElement): HTMLElement | null {
  return document.querySelector<HTMLElement>(`${TRIGGER}[aria-controls="${CSS.escape(panel.id)}"]`);
}

function openPanels(): HTMLElement[] {
  return Array.from(document.querySelectorAll<HTMLElement>(`${TRIGGER}[aria-expanded="true"]`))
    .map(panelFor)
    .filter((p): p is HTMLElement => p !== null);
}

function items(panel: HTMLElement): HTMLElement[] {
  return Array.from(panel.querySelectorAll<HTMLElement>(ITEM));
}

export function closePopover(panel: HTMLElement, restoreFocus = false): void {
  panel.hidden = true;
  const trigger = triggerFor(panel);
  if (!trigger) return;
  trigger.setAttribute("aria-expanded", "false");
  if (restoreFocus) trigger.focus();
}

export function closeAllPopovers(except?: HTMLElement): void {
  for (const panel of openPanels()) {
    if (panel !== except) closePopover(panel);
  }
}

function openPopover(trigger: HTMLElement, panel: HTMLElement, fromKeyboard: boolean): void {
  closeAllPopovers(panel);
  panel.hidden = false;
  trigger.setAttribute("aria-expanded", "true");
  if (fromKeyboard && panel.getAttribute("role") === "menu") {
    const list = items(panel);
    const current = list.find(
      (el) => el.getAttribute("aria-current") != null || el.getAttribute("aria-checked") === "true",
    );
    (current ?? list[0])?.focus();
  }
}

// installPopovers wires the delegated listeners and returns their disposer.
export function installPopovers(root: Document = document): () => void {
  const onClick = (ev: MouseEvent) => {
    const target = ev.target as Element | null;
    if (!target?.closest) return;
    const trigger = target.closest<HTMLElement>(TRIGGER);
    if (trigger) {
      const panel = panelFor(trigger);
      if (!panel) return;
      if (trigger.getAttribute("aria-expanded") === "true") {
        closePopover(panel);
      } else {
        // detail === 0 means the click came from the keyboard (Enter/Space).
        openPopover(trigger, panel, ev.detail === 0);
      }
      return;
    }
    for (const panel of openPanels()) {
      if (panel.contains(target)) {
        // Activating an item finishes the menu; other clicks inside (a
        // checkbox item such as the auto-merge toggle, a text field) keep it
        // open.
        if (target.closest(`${CLOSES}, [data-popover-close]`)) closePopover(panel);
        continue;
      }
      closePopover(panel);
    }
  };

  const onKeydown = (ev: KeyboardEvent) => {
    const open = openPanels();
    if (open.length === 0) return;
    if (ev.key === "Escape") {
      ev.stopPropagation();
      ev.preventDefault();
      for (const panel of open) closePopover(panel, true);
      return;
    }
    const target = ev.target as Element | null;
    const panel = open.find((p) => p.contains(target) || triggerFor(p) === target);
    if (!panel || panel.getAttribute("role") !== "menu") return;
    const list = items(panel);
    if (list.length === 0) return;
    const at = list.indexOf(target as HTMLElement);
    let next = -1;
    switch (ev.key) {
      case "ArrowDown":
        next = at < 0 ? 0 : (at + 1) % list.length;
        break;
      case "ArrowUp":
        next = at < 0 ? list.length - 1 : (at - 1 + list.length) % list.length;
        break;
      case "Home":
        next = 0;
        break;
      case "End":
        next = list.length - 1;
        break;
      default:
        return;
    }
    ev.preventDefault();
    list[next]?.focus();
  };

  const onFocusIn = (ev: FocusEvent) => {
    const target = ev.target as Node | null;
    for (const panel of openPanels()) {
      if (panel.contains(target) || triggerFor(panel)?.contains(target)) continue;
      closePopover(panel);
    }
  };

  root.addEventListener("click", onClick);
  // Capture phase so an open menu consumes Escape before any window-level
  // shortcut handler (focus mode) sees it.
  root.addEventListener("keydown", onKeydown, true);
  root.addEventListener("focusin", onFocusIn);
  return () => {
    root.removeEventListener("click", onClick);
    root.removeEventListener("keydown", onKeydown, true);
    root.removeEventListener("focusin", onFocusIn);
  };
}
