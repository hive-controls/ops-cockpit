import { useSyncExternalStore } from "react";

const listeners = new Set<() => void>();

export function parseTime(iso: string | undefined | null): number | null {
  if (!iso) return null;
  const t = Date.parse(iso);
  return Number.isNaN(t) ? null : t;
}

/**
 * How far a timestamp may sit in the future before it is called out. Server
 * timestamps (inventory_received_at, last_seen) are compared against server
 * time, so only the Date header's one-second resolution and latency remain;
 * machine-clock timestamps (doctor.generated_at, checked_at) may legitimately
 * be a little ahead.
 */
export const FUTURE_TOLERANCE_MS = 2 * 60_000;

/**
 * Milliseconds from iso to now: negative when iso is in the future; null when
 * it is missing or unparsable. `now` is server time (see useNow).
 */
export function ageMs(iso: string | undefined | null, now: number): number | null {
  const t = parseTime(iso);
  return t === null ? null : now - t;
}

/** True when an age (from ageMs) puts the timestamp in the future beyond the tolerance. */
export function isFuture(age: number | null): boolean {
  return age !== null && age < -FUTURE_TOLERANCE_MS;
}

// The browser clock is not trusted: every age is computed against the server's
// clock, as seen in the Date header of the responses that carried the data.
let serverOffset = 0;

/** Records the server clock from a response's Date header (same-origin, so always readable). */
export function noteServerDate(header: string | null, receivedAt: number = Date.now()): void {
  const t = header ? Date.parse(header) : NaN;
  if (Number.isNaN(t)) return;
  setServerOffset(t - receivedAt);
}

export function setServerOffset(ms: number): void {
  if (ms === serverOffset) return;
  serverOffset = ms;
  current = Date.now() + serverOffset;
  listeners.forEach((l) => l());
}

/** Server time now, in epoch ms. */
export function serverNow(): number {
  return Date.now() + serverOffset;
}

const MIN = 60_000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;

/** A compact, locale-aware duration such as "12 min", "5 hr" or "3 days". */
export function formatAge(ms: number, locale?: string): string {
  ms = Math.max(0, ms);
  const unit = (n: number, u: Intl.NumberFormatOptions["unit"]) =>
    new Intl.NumberFormat(locale, { style: "unit", unit: u, unitDisplay: "short", maximumFractionDigits: 0 }).format(n);
  if (ms < MIN) return unit(Math.floor(ms / 1000), "second");
  if (ms < HOUR) return unit(Math.floor(ms / MIN), "minute");
  if (ms < DAY) return unit(Math.floor(ms / HOUR), "hour");
  return unit(Math.floor(ms / DAY), "day");
}

/**
 * How long ago a machine last reported, in whole units a person reads at a
 * glance: "just now" (under a minute), "N min ago", "N h ago", "N d ago". A
 * negative age (a clock that disagrees) is "just now", never "in 3 min".
 */
export function formatReportedAge(ms: number): string {
  if (!(ms >= MIN)) return "just now";
  if (ms < HOUR) return `${Math.floor(ms / MIN)} min ago`;
  if (ms < DAY) return `${Math.floor(ms / HOUR)} h ago`;
  return `${Math.floor(ms / DAY)} d ago`;
}

/** The full local date and time, for tooltips and screen readers. */
export function formatDateTime(iso: string, locale?: string): string {
  const t = parseTime(iso);
  if (t === null) return iso;
  return new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "medium" }).format(t);
}

export function formatClock(ms: number, locale?: string): string {
  return new Intl.DateTimeFormat(locale, { timeStyle: "medium" }).format(ms);
}

// One shared clock, so relative ages refresh together (at most every 30 s)
// and are never announced.
let current = Date.now();
let timer: ReturnType<typeof setInterval> | undefined;

function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  current = serverNow();
  if (!timer) {
    timer = setInterval(() => {
      current = serverNow();
      listeners.forEach((l) => l());
    }, 30_000);
  }
  return () => {
    listeners.delete(fn);
    if (listeners.size === 0 && timer) {
      clearInterval(timer);
      timer = undefined;
    }
  };
}

/** The current SERVER time in ms (browser clock corrected by the Date header), refreshed every 30 s while a component uses it. */
export function useNow(): number {
  return useSyncExternalStore(subscribe, () => current, () => current);
}
