---
title: Review bar: one status button and one next action
date: 2026-10-16
summary: The review bar shows approvals, required checks and the stack in one status button, offers your next step, and adds stack abandon and Revert.
surface: web
---

The bar at the bottom of a review now has two controls on the right: a status
button and the one action that comes next.

The status button shows three tiles, always in the same order: approvals,
required checks, and the stack. Each tile's color is its own state, so a
missing LGTM leaves passing checks green. The headline next to them names
what the review is waiting on, such as "1 more LGTM" or "1 failing". Open it
to see who approved, every required check, the optional checks apart from
them, and the stack. A repo that asks for no LGTMs shows no approvals tile.

![The status button open on a review waiting on one LGTM: approvals 0 of 1, required checks 2 of 2 passing, optional checks 1 passing, and the stack up to date.](/assets/changelog/review-bar-status.08d7b099.png)

The bar counts only required checks, from the same result that decides
whether the review can land.

![A review with a failing required check: the checks tile is red, the headline reads 1 failing, and the popover lists build failing and lint running.](/assets/changelog/review-bar-failing-check.d837a5ac.png)

The action is your next step:

- **Land N reviews** when every gate is met, for anyone who can land it.
- **Run CI** on a review in the middle of a stack that CI has not tested.
- **Auto-merge** when what is left clears on its own, such as an LGTM or
  running checks. Only the author or a repo owner can turn it on.
- **LGTM** for a reviewer.

The caret next to the action opens the Land menu: land a lower part of the
stack, and abandon this review or the whole stack. Repo owners can abandon a
stack, and a repo owner whose policy lets them land without its LGTMs or
checks finds that here too, as an Owner bypass that names what it skips.

![The Land menu: each part of the stack with its state, an Owner bypass that skips the LGTMs on two reviews, and the abandon items.](/assets/changelog/review-bar-land-menu.754ee53c.png)

A landed review has **Revert**. Pick how far down the stack to revert and
name the branch, and GitStack opens a revert stack you land like any other.

![The Revert picker on a landed review: revert up to R9 or R8, a new branch name, and Open revert stack.](/assets/changelog/review-bar-revert.d9f164e3.png)
