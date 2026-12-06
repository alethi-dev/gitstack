// The review header's status chip (views.reviewChip) is server HTML beside
// the title, and the header (and the sticky strip that repeats it) swaps
// itself on every page refresh. The bar's status button is the live truth,
// so the island stamps every chip's state and word from the same Status
// (status.ts) now, whenever it changes, and after each swap: the chip
// never disagrees with the bar. The server draws the first paint from the
// same chain (ui/server/review_chip.go).
import type { ChipState } from "./status";

// The chip's word per state. Mirrors views.reviewChipWords.
export const CHIP_WORDS: Record<ChipState, string> = {
  ready: "Approved",
  need: "Needs LGTM",
  cla: "Needs CLA",
  approval: "Needs approval",
  syncing: "Syncing",
  running: "CI running",
  failing: "CI failing",
  errored: "Checks errored",
  broken: "Policy broken",
  provisional: "Waiting on checks",
  rebase: "Needs rebase",
  blocked: "Blocked",
  landed: "Landed",
  reverted: "Reverted",
  abandoned: "Abandoned",
  neutral: "No checks",
};

// stampChip sets each chip's state and word: word when given (the bar's
// headline, for the states that name a count or a check), else the
// state's. The uncovered page's chip is not a review's and stays as
// drawn, and a landed review the server knows was reverted keeps saying
// so: the aggregate cannot tell.
export function stampChip(root: ParentNode, state: ChipState, word = ""): void {
  for (const el of root.querySelectorAll<HTMLElement>("[data-review-chip]")) {
    const was = el.dataset.state;
    if (was === "uncovered" || (was === "reverted" && state === "landed")) continue;
    if (was !== state) el.dataset.state = state;
    const words = word || CHIP_WORDS[state];
    const wordEl = el.querySelector<HTMLElement>("[data-chip-word]");
    if (wordEl && wordEl.textContent !== words) wordEl.textContent = words;
    const label = `${el.dataset.reviewChip}, ${words}`;
    if (el.getAttribute("aria-label") !== label) el.setAttribute("aria-label", label);
  }
}

// followHeaderChip re-stamps the chips after htmx swaps them in (the
// header's page refresh, and the sticky strip out of band); returns the
// unsubscribe.
export function followHeaderChip(
  state: () => ChipState,
  word: () => string = () => "",
): () => void {
  const apply = () => stampChip(document, state(), word());
  const events = ["htmx:afterSwap", "htmx:oobAfterSwap"];
  for (const e of events) document.body.addEventListener(e, apply);
  return () => {
    for (const e of events) document.body.removeEventListener(e, apply);
  };
}
