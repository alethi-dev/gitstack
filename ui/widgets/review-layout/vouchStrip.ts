// The vouch strip under a lane review's title (ui/views/review_vouch.templ).
// Its Vouch control and its menu's Denounce open that action's reason form
// inside the strip; Cancel and Escape close it. Each control is also a link
// to the page with ?vouch=<form>, which the server renders open, so this
// only saves the reload. One delegated listener on the document, as the
// popover controller has, so no inline script rides in the page.

const OPEN = "[data-vouch-open]";
const CANCEL = "[data-vouch-cancel]";

function setOpen(strip: HTMLElement, form: string | null): void {
  if (form) {
    strip.dataset.open = form;
    strip
      .querySelector<HTMLInputElement>(`[data-vouch-form="${form}"] input[name="reason"]`)
      ?.focus();
  } else {
    delete strip.dataset.open;
  }
}

export function installVouchStrip(root: Document = document): () => void {
  const onClick = (ev: MouseEvent) => {
    const target = ev.target as Element | null;
    const control = target?.closest?.<HTMLElement>(`${OPEN}, ${CANCEL}`);
    const strip = control?.closest<HTMLElement>("[data-vouch-strip]");
    if (!control || !strip) return;
    ev.preventDefault();
    setOpen(strip, control.getAttribute("data-vouch-open"));
  };
  const onKey = (ev: KeyboardEvent) => {
    if (ev.key !== "Escape") return;
    const strip = (ev.target as Element | null)?.closest?.<HTMLElement>(
      "[data-vouch-strip][data-open]",
    );
    if (!strip) return;
    ev.stopPropagation();
    setOpen(strip, null);
  };
  root.addEventListener("click", onClick);
  root.addEventListener("keydown", onKey);
  return () => {
    root.removeEventListener("click", onClick);
    root.removeEventListener("keydown", onKey);
  };
}
