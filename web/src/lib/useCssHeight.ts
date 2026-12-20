import { useEffect } from "react";

/**
 * Publishes the height of an element that sticks to the screen as a custom property on <html>, so every offset
 * below it is derived from one number (`top: var(--shell-head)`) and cannot drift from what is drawn. The property is
 * set through the CSSOM, which the strict CSP allows (it blocks style attributes and <style> text, not this).
 * `pick` returns the element that is the sticky one right now (it may depend on the screen width); a stylesheet
 * default covers the first paint and a browser without ResizeObserver. `remove` drops it again on unmount.
 */
export function useCssHeight(name: string, pick: () => HTMLElement | null, observe: () => (HTMLElement | null)[], remove = false) {
  useEffect(() => {
    const root = document.documentElement;
    const update = () => {
      const el = pick();
      const h = el ? el.getBoundingClientRect().height : 0;
      if (h > 0) root.style.setProperty(name, `${Math.round(h * 100) / 100}px`);
      else root.style.removeProperty(name);
    };
    update();
    window.addEventListener("resize", update);
    const ro = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(update);
    for (const el of observe()) if (el) ro?.observe(el);
    return () => {
      window.removeEventListener("resize", update);
      ro?.disconnect();
      if (remove) root.style.removeProperty(name);
    };
    // The callbacks read refs; the effect runs once per mount.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [name]);
}
