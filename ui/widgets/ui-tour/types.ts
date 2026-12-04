export type Placement = "top" | "bottom" | "left" | "right" | "auto";

// TourAction is what an autoplay step does once its cursor reaches the
// target (see autoplay.ts). None of them may change data: the autoplay
// tour runs on the shared demo repo for every visitor.
export type TourAction =
  // Only move the cursor there.
  | { kind: "point" }
  // Click the target, at the middle of word when one is given (the code
  // browser finds the name under the pointer).
  | { kind: "click"; word?: string }
  // Type text into the target a character at a time, firing real input
  // events, so whatever listens to the field (the search) runs.
  | { kind: "type"; text: string }
  // Press the target link and load the page it goes to (the next step).
  | { kind: "follow" }
  // Show a press on the target without clicking it, for the controls that
  // would change data (LGTM, Land).
  | { kind: "press" };

// TourLink is a button on a coachmark that leaves the tour for another
// page (the closing card's sign up and install).
export type TourLink = {
  label: string;
  href: string;
  primary?: boolean;
};

export type TourStep = {
  // target is the element the step points at; "" shows the coachmark in
  // the middle of the page over a dimmed backdrop (an opening or closing
  // card).
  target: string;
  title?: string;
  // body is the coachmark text of an interactive tour; autoplay steps show
  // none.
  body?: string;
  placement?: Placement;
  // Optional page path this step lives on (e.g. "/demo/acme-pay/reviews/R2/1").
  // When set and the current pathname differs, the tour navigates there before
  // waiting for the target element.
  route?: string;
  // links are the coachmark's buttons out of the tour.
  links?: TourLink[];
  // open names a collapsed control in the target (a folded thread's
  // toggle) that the coachmark step clicks open before pointing at it.
  // Only a control whose aria-expanded is "false" is clicked, so going
  // Back and forth never folds it again.
  open?: string;
  // Autoplay only. text narrows target to the first match whose text
  // contains it.
  text?: string;
  action?: TourAction;
  // wait is the pause before the step, in ms.
  wait?: number;
  // chapter is the step's chapter, an index into Tour.chapters: the
  // autoplay tour's progress strip and the coachmark's label.
  chapter?: number;
};

export type Tour = {
  id: string;
  steps: TourStep[];
  // autoplay tours play by themselves, with a visible cursor, and loop
  // (autoplay.ts); the others are click-through coachmarks (view.tsx).
  autoplay?: boolean;
  // chapters names the tour's chapters: the autoplay tour's strip under
  // the frame, or the label over each coachmark.
  chapters?: string[];
};
