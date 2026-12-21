import { describe, expect, it } from "vitest";
import { decideFit, type ShellFit } from "./useShellFit";

const roomy: ShellFit = { tight: false, navStatic: false };
const m = (head: number, nav: number, navTight = nav / 2, height = 1000) => ({ head, nav, navTight, height });

describe("decideFit", () => {
  it("is tight only when the header and the nav take more than half the height", () => {
    expect(decideFit(roomy, m(300, 200))).toEqual(roomy);
    expect(decideFit(roomy, m(300, 201))).toEqual({ tight: true, navStatic: false });
  });

  it("leaves tight only below 40 %, so a size between 40 and 50 % keeps whichever it was", () => {
    const tight = decideFit(roomy, m(400, 200));
    expect(tight.tight).toBe(true);
    for (const share of [500, 450, 400]) {
      expect(decideFit(tight, m(share - 100, 100)).tight, `${share / 10} % from tight`).toBe(true);
      expect(decideFit(roomy, m(share - 100, 100)).tight, `${share / 10} % from roomy`).toBe(false);
    }
    expect(decideFit(tight, m(299, 100))).toEqual(roomy);
  });

  it("lets the nav scroll away only when tight and its glyph-only height is over a quarter, and keeps it so down to 20 %", () => {
    expect(decideFit(roomy, m(600, 300, 251))).toEqual({ tight: true, navStatic: true });
    expect(decideFit(roomy, m(600, 300, 250))).toEqual({ tight: true, navStatic: false });
    const away = { tight: true, navStatic: true };
    expect(decideFit(away, m(600, 300, 200))).toEqual(away);
    expect(decideFit(away, m(600, 300, 199))).toEqual({ tight: true, navStatic: false });
    // Leaving tight brings the nav back.
    expect(decideFit(away, m(100, 100, 300))).toEqual(roomy);
  });

  it("keeps the last decision when there is no height to measure against", () => {
    const tight = { tight: true, navStatic: false };
    expect(decideFit(tight, m(0, 0, 0, 0))).toEqual(tight);
  });
});
