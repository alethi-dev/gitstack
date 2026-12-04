import { describe, it, expect } from "vitest";
import { coachmarkPosition, spotPadded } from "./overlay";

const vp = { width: 1280, height: 800 };
const tip = { width: 280, height: 140 };

describe("coachmarkPosition", () => {
  it("places right of the spotlight", () => {
    const spot = { left: 50, top: 100, width: 200, height: 40 };
    expect(coachmarkPosition(spot, "right", tip, vp)).toEqual({
      left: 262, // 50 + 200 + 12
      top: 100,
    });
  });

  it("places left of the spotlight", () => {
    const spot = { left: 400, top: 200, width: 100, height: 30 };
    expect(coachmarkPosition(spot, "left", tip, vp)).toEqual({
      left: 108, // 400 - 280 - 12
      top: 200,
    });
  });

  it("places above the spotlight", () => {
    const spot = { left: 100, top: 300, width: 200, height: 40 };
    expect(coachmarkPosition(spot, "top", tip, vp)).toEqual({
      left: 100,
      top: 148, // 300 - 140 - 12
    });
  });

  it("places below the spotlight", () => {
    const spot = { left: 100, top: 100, width: 200, height: 40 };
    expect(coachmarkPosition(spot, "bottom", tip, vp)).toEqual({
      left: 100,
      top: 152, // 100 + 40 + 12
    });
  });

  describe("auto placement", () => {
    it("picks right when there is plenty of room to the right", () => {
      // Spot is on the left side of a wide viewport.
      const spot = { left: 50, top: 300, width: 150, height: 40 };
      const result = coachmarkPosition(spot, "auto", tip, { width: 1280, height: 800 });
      // Space right = 1280 - (50+150) = 1080; tip.width = 280 → score = 800
      // Space left = 50; score = 50 - 280 = -230
      // Should pick right.
      expect(result.left).toBe(50 + 150 + 12);
    });

    it("picks left when there is more room to the left", () => {
      // Spot is near the right edge.
      const spot = { left: 900, top: 300, width: 150, height: 40 };
      const result = coachmarkPosition(spot, "auto", tip, { width: 1280, height: 800 });
      // Space right = 1280 - (900+150) = 230; score = 230 - 280 = -50
      // Space left = 900; score = 900 - 280 = 620
      // Should pick left.
      expect(result.left).toBe(900 - 280 - 12);
    });

    it("picks bottom when vertical room is greatest", () => {
      // Spot near top-center where bottom has most room.
      const spot = { left: 490, top: 50, width: 300, height: 30 };
      const result = coachmarkPosition(spot, "auto", tip, { width: 1280, height: 800 });
      // Space bottom = 800 - (50+30) = 720; score = 720 - 140 = 580
      // Space top = 50; score = 50 - 140 = -90
      // Space right = 1280 - (490+300) = 490; score = 490 - 280 = 210
      // Space left = 490; score = 490 - 280 = 210
      // bottom wins with 580
      expect(result.top).toBe(50 + 30 + 12);
    });
  });
});

describe("spotPadded", () => {
  it("expands rect by pad on all sides", () => {
    const r = { left: 100, top: 200, width: 80, height: 40 };
    expect(spotPadded(r, 6)).toEqual({
      left: 94,
      top: 194,
      width: 92,
      height: 52,
    });
  });
});
