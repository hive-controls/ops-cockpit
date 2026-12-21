// A screen for jsdom, which lays nothing out: every element sits below the fold until the test shows it, and the test can
// move an element, cover the screen with a bar, or make the page wider than the screen. It drives approvals/gate.ts the way
// a browser would; the real layout is proven in the browser tests (e2e/approvals.spec.ts).
import { vi } from "vitest";

// A shown element gets its own 20 px row on screen (rows 100, 130, …); every other element sits at y 5000.
const ROW = (i: number) => 100 + i * 30;
const OFF = 5000;

export interface FakeLayout {
  /** These elements are now on screen, each in its own row. */
  show(...els: Element[]): void;
  /** Every command end on the page is now on screen. */
  showAll(): void;
  /** Moves an element in the page by dy pixels (a layout change, not a scroll). */
  move(el: Element, dy: number): void;
  /** Something drawn over every point (a bar), or null for nothing. */
  cover(el: Element | null): void;
  /** The page's scroll width against a 1024 px screen. */
  pageWidth(px: number): void;
  restore(): void;
}

export function installFakeLayout(): FakeLayout {
  const shown: Element[] = [];
  const offset = new Map<Element, number>();
  let over: Element | null = null;
  let width = 1024;
  const original = Element.prototype.getBoundingClientRect;
  Element.prototype.getBoundingClientRect = function (this: Element) {
    const i = shown.indexOf(this);
    return DOMRect.fromRect({ x: 10, y: (i < 0 ? OFF : ROW(i)) + (offset.get(this) ?? 0), width: 100, height: 20 });
  };
  Object.defineProperty(document, "elementFromPoint", {
    configurable: true,
    value: (_x: number, y: number) => {
      if (over) return over;
      const i = shown.findIndex((el, n) => el.isConnected && y >= ROW(n) && y < ROW(n) + 20);
      return i < 0 ? document.body : shown[i]!;
    },
  });
  Object.defineProperty(document.documentElement, "clientWidth", { configurable: true, get: () => 1024 });
  Object.defineProperty(document.documentElement, "clientHeight", { configurable: true, get: () => 768 });
  Object.defineProperty(document.documentElement, "scrollWidth", { configurable: true, get: () => width });
  return {
    show: (...els) => shown.push(...els),
    showAll: () => shown.push(...document.querySelectorAll(".cmd__end")),
    move: (el, dy) => offset.set(el, (offset.get(el) ?? 0) + dy),
    cover: (el) => {
      over = el;
    },
    pageWidth: (px) => {
      width = px;
    },
    restore: () => {
      Element.prototype.getBoundingClientRect = original;
      Reflect.deleteProperty(document, "elementFromPoint");
      for (const k of ["clientWidth", "clientHeight", "scrollWidth"]) Reflect.deleteProperty(document.documentElement, k);
      vi.unstubAllGlobals();
    },
  };
}
