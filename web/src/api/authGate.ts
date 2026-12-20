// Whether the session was lost while the app was open. The gate re-authenticates
// in place, so the route and any in-memory drafts stay exactly where they were.
import { useSyncExternalStore } from "react";

let expired = false;
const listeners = new Set<() => void>();

export function markExpired(): void {
  if (expired) return;
  expired = true;
  listeners.forEach((l) => l());
}
export function clearExpired(): void {
  if (!expired) return;
  expired = false;
  listeners.forEach((l) => l());
}
export function isExpired(): boolean {
  return expired;
}
export function useSessionExpired(): boolean {
  return useSyncExternalStore(
    (fn) => {
      listeners.add(fn);
      return () => listeners.delete(fn);
    },
    () => expired,
    () => expired,
  );
}
