// Whether the shell's sticky bars leave the page room to be read. With a large text size, a narrow screen or a short
// one, the header and the bottom nav can take most of the screen (or all of it: they can overlap), and a page that
// waits for something to be on screen (the approvals gate) can then never see it. One measure here, for every view:
//   - roomy: the header sticks at the top and the nav at the bottom, with its labels;
//   - tight, when the two would take more than half the screen's height: the header scrolls away with the page
//     (--shell-head is 0, so every sticky offset below it follows) and the bottom nav shows its glyphs only (the labels
//     stay the links' names); if even that nav takes more than a quarter of the height, it scrolls away too.
// What is measured is always the roomy layout (and, for the nav's own rule, the glyph-only nav), never the layout that
// was decided, so the decision cannot feed back into its own input. It leaves "tight" only below 40 % (and the nav's
// rule below 20 %): a shell that flipped would move every button on the page, and a page whose buttons move keeps
// disarming them.
import { useLayoutEffect, type RefObject } from "react";

export const TIGHT_ENTER = 0.5;
export const TIGHT_LEAVE = 0.4;
export const NAV_ENTER = 0.25;
export const NAV_LEAVE = 0.2;

export interface ShellFit {
  /** The header and the nav, as drawn when roomy, would take more than half the height. */
  tight: boolean;
  /** Tight, and the glyph-only nav would still take more than a quarter of the height: it does not stick. */
  navStatic: boolean;
}

export interface ShellMeasure {
  /** The header's height. */
  head: number;
  /** The bottom nav's height with its labels; 0 where it is not a bar at the bottom (a wide screen's side column). */
  nav: number;
  /** The bottom nav's height with glyphs only; 0 where it is not a bar at the bottom. */
  navTight: number;
  /** The height of the layout viewport. */
  height: number;
}

export function decideFit(prev: ShellFit, m: ShellMeasure): ShellFit {
  if (m.height <= 0) return prev;
  const share = (m.head + m.nav) / m.height;
  const tight = prev.tight ? share >= TIGHT_LEAVE : share > TIGHT_ENTER;
  if (!tight) return { tight, navStatic: false };
  const navShare = m.navTight / m.height;
  const navStatic = prev.tight && prev.navStatic ? navShare >= NAV_LEAVE : navShare > NAV_ENTER;
  return { tight, navStatic };
}

const px = (n: number) => `${Math.round(n * 100) / 100}px`;

/**
 * Decides the shell's fit on the shell element (data-fit="roomy" | "tight", data-nav="sticky" | "static") and publishes
 * --shell-head and --shell-nav on <html>: the height of what sticks at the top and at the bottom (0 when it does not
 * stick). Measured before the first paint, again when the header changes size (the text size, its content) and when
 * the window does. Only the header is observed: its size does not depend on the decision (sticky or not, it is as tall),
 * while the nav's does, and a size change of an observed element made inside the observer's own callback is an error
 * the browser reports ("ResizeObserver loop"). The nav's height follows the same text size as the header's. The height is the layout viewport's, not the visual viewport's: an on-screen keyboard or a pinch zoom
 * changes the latter, and the shell must not change its layout while the person types or zooms.
 */
export function useShellFit(shell: RefObject<HTMLElement | null>, header: RefObject<HTMLElement | null>, nav: RefObject<HTMLElement | null>) {
  useLayoutEffect(() => {
    const s = shell.current;
    const h = header.current;
    const n = nav.current;
    if (!s || !h || !n) return;
    const root = document.documentElement;
    let fit: ShellFit = { tight: false, navStatic: false };
    const show = (f: ShellFit) => {
      s.setAttribute("data-fit", f.tight ? "tight" : "roomy");
      s.setAttribute("data-nav", f.navStatic ? "static" : "sticky");
    };
    const measure = () => {
      // The roomy layout, then the glyph-only nav, read in this task: nothing is painted in between.
      show({ tight: false, navStatic: false });
      const head = h.getBoundingClientRect().height;
      const bar = getComputedStyle(n).position === "sticky";
      const navRoomy = bar ? n.getBoundingClientRect().height : 0;
      s.setAttribute("data-fit", "tight");
      const navTight = bar ? n.getBoundingClientRect().height : 0;
      fit = decideFit(fit, { head, nav: navRoomy, navTight, height: root.clientHeight || window.innerHeight });
      show(fit);
      root.style.setProperty("--shell-head", px(fit.tight ? 0 : head));
      root.style.setProperty("--shell-nav", px(!bar || fit.navStatic ? 0 : fit.tight ? navTight : navRoomy));
    };
    measure();
    window.addEventListener("resize", measure);
    const ro = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    ro?.observe(h);
    return () => {
      window.removeEventListener("resize", measure);
      ro?.disconnect();
    };
  }, [shell, header, nav]);
}
