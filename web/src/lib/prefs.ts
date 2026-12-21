// Non-secret preferences. This is the only module that touches web storage,
// and nothing credential-shaped is ever passed to it.
import { useSyncExternalStore } from "react";

export type ThemeChoice = "system" | "light" | "dark";

const THEME_KEY = "cockpit.theme";
const SHORTCUTS_KEY = "cockpit.shortcuts";

const listeners = new Set<() => void>();
const emit = () => listeners.forEach((l) => l());

function read(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}
function write(key: string, value: string | null): void {
  try {
    if (value === null) window.localStorage.removeItem(key);
    else window.localStorage.setItem(key, value);
  } catch {
    /* storage unavailable: the preference lasts for this page only */
  }
}

export function getTheme(): ThemeChoice {
  const v = read(THEME_KEY);
  return v === "light" || v === "dark" ? v : "system";
}

export function applyTheme(choice: ThemeChoice): void {
  if (choice === "system") document.documentElement.removeAttribute("data-theme");
  else document.documentElement.setAttribute("data-theme", choice);
}

export function setTheme(choice: ThemeChoice): void {
  write(THEME_KEY, choice === "system" ? null : choice);
  applyTheme(choice);
  emit();
}

/** Single-key shortcuts are on unless the user turned them off (WCAG 2.1.4). */
export function singleKeyShortcutsEnabled(): boolean {
  return read(SHORTCUTS_KEY) !== "off";
}
export function setSingleKeyShortcuts(on: boolean): void {
  write(SHORTCUTS_KEY, on ? null : "off");
  emit();
}

// The last message of a room the owner looked at: a number in this browser, never sent anywhere. It only places the
// "New since you last looked" divider (UI spec 7); the server's read cursors are never involved.
const SEEN_PREFIX = "cockpit.rooms.seen.";
const SEEN_MAX = 1_000_000_000;

export function getRoomSeen(room: string): number | undefined {
  const n = Number(read(SEEN_PREFIX + room));
  return Number.isInteger(n) && n > 0 && n <= SEEN_MAX ? n : undefined;
}
export function setRoomSeen(room: string, seq: number): void {
  if (Number.isInteger(seq) && seq > 0 && seq <= SEEN_MAX && seq > (getRoomSeen(room) ?? 0)) write(SEEN_PREFIX + room, String(seq));
}

// This browser's web push subscription id on the server (32 hexadecimal characters, from the server's answer): sent as
// `replaces` when the browser subscribes again, and removed at turn-off and sign-out. Not a credential: every route that
// uses it needs the signed-in person.
const PUSH_DEVICE_KEY = "cockpit.webpush.device";

export function getPushDevice(): string | undefined {
  const v = read(PUSH_DEVICE_KEY);
  return v !== null && /^[0-9a-f]{32}$/.test(v) ? v : undefined;
}
export function setPushDevice(id: string | undefined): void {
  write(PUSH_DEVICE_KEY, id !== undefined && /^[0-9a-f]{32}$/.test(id) ? id : null);
}

function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}
export function useTheme(): ThemeChoice {
  return useSyncExternalStore(subscribe, getTheme, getTheme);
}
export function useSingleKeyShortcuts(): boolean {
  return useSyncExternalStore(subscribe, singleKeyShortcutsEnabled, singleKeyShortcutsEnabled);
}
