// Whether a pending card's controls may act yet, read from the screen once a frame. Three rules, each failing safe:
//   - the end of the command has been visible to the person: inside the visible part of the viewport and the topmost
//     thing at that point, so not under the sticky header, the bottom nav or any other bar (it then stays true);
//   - the page is not wider than the screen and the whole command box lies inside the visible width;
//   - the controls are settled: they have not moved in the page, and the page has been visible, for SETTLE_MS. A card
//     above that grows or shrinks, a banner, a font or viewport change, and the first render all move them; the person's
//     own scrolling does not (the place is measured in page coordinates).
// The list never reorders a card with live buttons by itself (ApprovalsView); this is the backstop for what it cannot
// prevent.
import { useEffect, useRef, useState, type RefObject } from "react";

/** How long controls stay disabled after they moved or the page became visible again. */
export const SETTLE_MS = 1000;

export interface ScreenGate {
  /** The command's end has been visible to the person (never goes back to false). */
  endSeen: boolean;
  /** The page is not wider than the screen, and the whole command box is inside the visible width. */
  fits: boolean;
  /** The card's buttons have not moved, and the page has been visible, for SETTLE_MS. */
  settled: boolean;
  /** The same for the refusal form's buttons (false while the form is closed). */
  formSettled: boolean;
}

export interface GateRefs {
  end: RefObject<Element | null>;
  box: RefObject<Element | null>;
  controls: RefObject<Element | null>;
  form: RefObject<Element | null>;
}

interface Place {
  x: number;
  y: number;
  w: number;
  h: number;
}

/** Where an element is in the page (not on the screen): scrolling does not change it, a layout change does. */
function placeOf(el: Element | null): Place | null {
  if (!el) return null;
  const r = el.getBoundingClientRect();
  return { x: r.left + window.scrollX, y: r.top + window.scrollY, w: r.width, h: r.height };
}

const moved = (a: Place | null, b: Place | null) =>
  a === null || b === null ? a !== b : Math.abs(a.x - b.x) > 1 || Math.abs(a.y - b.y) > 1 || Math.abs(a.w - b.w) > 1 || Math.abs(a.h - b.h) > 1;

function visibleWidth(): number {
  return document.documentElement.clientWidth || window.innerWidth;
}

/** The end mark is on screen, inside the visual viewport, and nothing is drawn over it. */
export function visibleToPerson(end: Element, box: Element): boolean {
  if (document.visibilityState === "hidden" || typeof document.elementFromPoint !== "function") return false;
  const r = end.getBoundingClientRect();
  const x = r.left + Math.max(r.width, 1) / 2;
  const y = r.top + r.height / 2;
  const w = visibleWidth();
  const h = document.documentElement.clientHeight || window.innerHeight;
  if (x < 0 || y < 0 || x >= w || y >= h) return false;
  const vv = window.visualViewport;
  if (vv && (x < vv.offsetLeft || y < vv.offsetTop || x >= vv.offsetLeft + vv.width || y >= vv.offsetTop + vv.height)) return false;
  const hit = document.elementFromPoint(x, y);
  return hit !== null && box.contains(hit);
}

/** The page is not wider than the screen, and the box lies inside the visible width. */
export function fitsScreen(box: Element): boolean {
  const w = visibleWidth();
  if (document.documentElement.scrollWidth > w + 1) return false;
  const r = box.getBoundingClientRect();
  return r.left >= -1 && r.right <= w + 1;
}

const CLOSED: ScreenGate = { endSeen: false, fits: true, settled: false, formSettled: false };

/** The gate for one card; `active` while the card has buttons. */
export function useScreenGate(refs: GateRefs, active: boolean): ScreenGate {
  const [gate, setGate] = useState<ScreenGate>(CLOSED);
  const seen = useRef(false);
  useEffect(() => {
    if (!active) return;
    const start = performance.now();
    let shownAt = start;
    const controls = { place: null as Place | null, at: start };
    const form = { place: null as Place | null, at: start };
    let last = "";
    let raf = 0;
    const onVisibility = () => {
      if (document.visibilityState === "visible") shownAt = performance.now();
    };
    document.addEventListener("visibilitychange", onVisibility);
    const frame = () => {
      const now = performance.now();
      for (const [t, el] of [
        [controls, refs.controls.current],
        [form, refs.form.current],
      ] as const) {
        const p = placeOf(el);
        if (moved(t.place, p)) {
          t.place = p;
          t.at = now;
        }
      }
      const box = refs.box.current;
      const end = refs.end.current;
      if (!seen.current && box && end && visibleToPerson(end, box)) seen.current = true;
      const visible = document.visibilityState !== "hidden";
      const next: ScreenGate = {
        endSeen: seen.current,
        fits: box ? fitsScreen(box) : false,
        settled: visible && controls.place !== null && now - Math.max(controls.at, shownAt) >= SETTLE_MS,
        formSettled: visible && form.place !== null && now - Math.max(form.at, shownAt) >= SETTLE_MS,
      };
      const key = `${next.endSeen}${next.fits}${next.settled}${next.formSettled}`;
      if (key !== last) {
        last = key;
        setGate(next);
      }
      raf = requestAnimationFrame(frame);
    };
    raf = requestAnimationFrame(frame);
    return () => {
      cancelAnimationFrame(raf);
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [active, refs.box, refs.controls, refs.end, refs.form]);
  return gate;
}
