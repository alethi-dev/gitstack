import type { Placement } from "./types";

export type Rect = { left: number; top: number; width: number; height: number };

export type Viewport = { width: number; height: number };

// spotPadded returns a rect expanded by `pad` pixels on all sides.
export function spotPadded(r: Rect, pad: number): Rect {
  return {
    left: r.left - pad,
    top: r.top - pad,
    width: r.width + pad * 2,
    height: r.height + pad * 2,
  };
}

// autoPick chooses the placement with the most space around the spot.
function autoPick(
  spot: Rect,
  tip: { width: number; height: number },
  vp: Viewport,
): Exclude<Placement, "auto"> {
  const spaceRight = vp.width - (spot.left + spot.width);
  const spaceLeft = spot.left;
  const spaceBottom = vp.height - (spot.top + spot.height);
  const spaceTop = spot.top;

  // For right/left we care about horizontal space; for top/bottom vertical.
  const scores: Record<Exclude<Placement, "auto">, number> = {
    right: spaceRight - tip.width,
    left: spaceLeft - tip.width,
    bottom: spaceBottom - tip.height,
    top: spaceTop - tip.height,
  };

  let best: Exclude<Placement, "auto"> = "bottom";
  let bestScore = -Infinity;
  for (const [side, score] of Object.entries(scores) as [Exclude<Placement, "auto">, number][]) {
    if (score > bestScore) {
      bestScore = score;
      best = side;
    }
  }
  return best;
}

// coachmarkPosition returns the {left, top} for placing the tooltip card
// next to the spotlight rect. Supports an "auto" placement that picks the
// side with the most viewport room.
// Margin kept between the coachmark card and the viewport edges when clamping.
const VIEWPORT_MARGIN = 12;

export function coachmarkPosition(
  spot: Rect,
  placement: Placement,
  tip: { width: number; height: number },
  viewport: Viewport,
): { left: number; top: number } {
  const resolved: Exclude<Placement, "auto"> =
    placement === "auto" ? autoPick(spot, tip, viewport) : placement;

  let left: number;
  let top: number;
  switch (resolved) {
    case "right":
      left = spot.left + spot.width + 12;
      top = spot.top;
      break;
    case "left":
      left = spot.left - tip.width - 12;
      top = spot.top;
      break;
    case "top":
      left = spot.left;
      top = spot.top - tip.height - 12;
      break;
    case "bottom":
    default:
      left = spot.left;
      top = spot.top + spot.height + 12;
      break;
  }

  // Clamp so the card stays fully on-screen even when the target sits near an
  // edge (otherwise the card clips on narrow windows or bottom-most rows).
  left = clamp(left, VIEWPORT_MARGIN, viewport.width - tip.width - VIEWPORT_MARGIN);
  top = clamp(top, VIEWPORT_MARGIN, viewport.height - tip.height - VIEWPORT_MARGIN);
  return { left, top };
}

function clamp(value: number, min: number, max: number): number {
  // Guard against max < min (viewport narrower than the card): prefer the min
  // edge so the card's top-left stays visible.
  if (max < min) return min;
  return Math.max(min, Math.min(value, max));
}
