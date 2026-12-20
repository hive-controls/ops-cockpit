import "@testing-library/jest-dom/vitest";
import { afterEach } from "vitest";
import { cleanup } from "@testing-library/react";
import { setServerOffset } from "../lib/time";

afterEach(() => {
  cleanup();
  setServerOffset(0);
});

// jsdom has no layout: the scroll calls the rooms transcript makes are no-ops there.
window.scrollTo = () => {};
Element.prototype.scrollIntoView ??= () => {};
