// The Rooms view's keys (UI spec 7, "Keyboard"). They are listed in the one
// shortcut registry, so the help dialog shows them and a clash with another
// view throws; the view's own handler acts on them. Single keys are off when the
// owner turned them off (WCAG 2.1.4) and never fire inside a text box or a
// dialog; AltGr (which browsers report as Ctrl+Alt) never fires one, so a layout
// that types "[" with AltGr is not hijacked.
import { useEffect, useRef } from "react";
import { isEditable, registerShortcut, shortcuts, type Shortcut } from "../shortcuts/registry";
import { singleKeyShortcutsEnabled } from "../lib/prefs";

const SCOPE = "rooms";

export const ROOMS_SHORTCUTS: Shortcut[] = [
  { key: "c", scope: SCOPE, description: "Rooms: write a message", singleKey: true },
  { key: "b", scope: SCOPE, description: "Rooms: open the briefing", singleKey: true },
  { key: "s", scope: SCOPE, description: "Rooms: show or hide the seats", singleKey: true },
  { key: "n", scope: SCOPE, description: "Rooms: next prompt (Shift+N: previous prompt)", singleKey: true },
  { key: "a", scope: SCOPE, description: "Rooms: answer the first request to you", singleKey: true },
  { key: "w", scope: SCOPE, description: "Rooms: next room waiting on you", singleKey: true },
  { key: "[", scope: SCOPE, description: "Rooms: previous room (] next room)", singleKey: true },
  { key: "1", scope: SCOPE, description: "Rooms: open the 1st to 9th room of the list", singleKey: true },
  { key: "j", scope: SCOPE, description: "Rooms: next region (K: previous region)", singleKey: true },
  { key: "alt+ArrowUp", scope: SCOPE, description: "Rooms: previous room (Alt+Down: next room)", singleKey: false },
];

/** Adds the rooms keys to the registry once; a second call (a second visit) changes nothing. */
export function registerRoomsShortcuts(): void {
  const have = new Set(shortcuts().map((s) => s.key));
  for (const s of ROOMS_SHORTCUTS) if (!have.has(s.key)) registerShortcut(s);
}

export interface RoomsKeyActions {
  composer: () => void;
  briefing: () => void;
  seats: () => void;
  prompt: (dir: 1 | -1) => void;
  answer: () => void;
  waiting: () => void;
  step: (dir: 1 | -1) => void;
  open: (n: number) => void;
  region: (dir: 1 | -1) => void;
}

/** The key handler for the view; `actions` may change every render. */
export function useRoomsShortcuts(actions: RoomsKeyActions): void {
  const latest = useRef(actions);
  useEffect(() => {
    latest.current = actions;
  });
  useEffect(() => {
    registerRoomsShortcuts();
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.isComposing || document.querySelector("dialog[open]")) return;
      const a = latest.current;
      if (e.altKey && !e.ctrlKey && !e.metaKey && (e.key === "ArrowUp" || e.key === "ArrowDown")) {
        e.preventDefault();
        a.step(e.key === "ArrowUp" ? -1 : 1);
        return;
      }
      if (e.ctrlKey || e.metaKey || e.altKey || isEditable(e.target) || !singleKeyShortcutsEnabled()) return;
      const k = e.key;
      const run = (fn: () => void) => {
        e.preventDefault();
        fn();
      };
      if (/^[1-9]$/.test(k)) return run(() => a.open(Number(k)));
      switch (k) {
        case "c":
          return run(a.composer);
        case "b":
          return run(a.briefing);
        case "s":
          return run(a.seats);
        case "n":
          return run(() => a.prompt(1));
        case "N":
          return run(() => a.prompt(-1));
        case "a":
          return run(a.answer);
        case "w":
          return run(a.waiting);
        case "[":
          return run(() => a.step(-1));
        case "]":
          return run(() => a.step(1));
        case "j":
          return run(() => a.region(1));
        case "k":
          return run(() => a.region(-1));
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);
}
