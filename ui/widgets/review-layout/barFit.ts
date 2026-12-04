// Review bar fit. The bar's width steps (review-bar.css "Shrink steps") pick
// its wording from the bar's width alone, but how much the bar holds varies:
// a pending draft, the open-thread jump, the status button's headline, a
// stacked review's "vs parent R802" and "Land 3 reviews" each add width. When the wording a
// step picked does not fit, the compare control (the one control that may
// shrink) ellipsized into fragments like "Patch 1 o" and "vs R…", and the
// action group overflowed past the bar's edge.
//
// installBarFit measures instead of guessing: while the bar's current
// wording overflows, it sets data-fit="tight" on the bar and the CSS swaps
// in the narrow wording ("P4 | vs R802", "‹ 1/3 ›", "Land 3"). Every check
// starts from the roomier wording, so the bar returns to it as soon as it
// fits again. Checks run once per frame at most, on a resize of the bar and
// on any change to its content (the islands in it re-render as drafts,
// threads and approvals change). The bar is a size container, so the
// measurement lays out the bar alone.

// Elements whose own overflow means a control was cut: the row itself (the
// action group or anything rigid pushed past the edge) and the compare
// control's labels, which ellipsize.
const CUT = ".rv-bar-actions, .rv-seg-btn, .rv-seg-val";

/** overflows reports whether the bar row, or a control in it that must not
 *  be cut, is narrower than its content. */
export function overflows(row: HTMLElement): boolean {
  if (row.scrollWidth > row.clientWidth + 1) return true;
  for (const el of row.querySelectorAll<HTMLElement>(CUT)) {
    if (el.scrollWidth > el.clientWidth + 1) return true;
  }
  return false;
}

/** fitBar sets or clears data-fit="tight" on bar for its current content
 *  and width. */
export function fitBar(bar: HTMLElement, row: HTMLElement): void {
  delete bar.dataset.fit;
  if (overflows(row)) bar.dataset.fit = "tight";
}

/** installBarFit keeps the review bar's wording fitted; returns a disposer.
 *  A page without the bar gets a no-op. */
export function installBarFit(root: ParentNode = document): () => void {
  const bar = root.querySelector<HTMLElement>(".c__rv-bar");
  const row = bar?.querySelector<HTMLElement>(".rv-bar-row");
  if (!bar || !row) return () => {};

  let frame = 0;
  const run = () => {
    frame = 0;
    fitBar(bar, row);
  };
  const schedule = () => {
    if (frame === 0) frame = requestAnimationFrame(run);
  };

  // data-fit lands on the bar, outside the observed row, and the bar's width
  // comes from the pane, so neither observer re-triggers on its own change.
  const resize = new ResizeObserver(schedule);
  resize.observe(bar);
  const content = new MutationObserver(schedule);
  content.observe(row, { childList: true, subtree: true, characterData: true });
  run();

  return () => {
    resize.disconnect();
    content.disconnect();
    if (frame !== 0) cancelAnimationFrame(frame);
  };
}
