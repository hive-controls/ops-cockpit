import { useEffect, useRef, useState, type RefObject } from "react";
import type { Node } from "../generated/cockpitapi";

// last_seen moves on every contact; it is liveness, not a change in what the
// row says, so it does not count as an update.
function fingerprint(n: Node): string {
  const { last_seen: _ignored, ...rest } = n;
  void _ignored;
  return JSON.stringify(rest);
}

/**
 * Keys of the items that changed in the latest refetch: absent from the
 * previous result, or with another fingerprint. The marker is persistent: it
 * clears on the next click, key press or focus change inside `scope`, or when
 * a later refetch shows no change (UI spec sections 4 and 6). The first load
 * is not an update, and neither is the first result after `resetKey` changes
 * (another query: a new filter set is not "everything is new"). `keyOf` and
 * `fingerprintOf` must be stable (module-level) functions.
 */
export function useChangedKeys<T>(
  items: readonly T[] | undefined,
  keyOf: (item: T) => string,
  fingerprintOf: (item: T) => string,
  scope: RefObject<HTMLElement | null>,
  resetKey: string = "",
): ReadonlySet<string> {
  const prev = useRef<{ reset: string; seen: Map<string, string> } | null>(null);
  const [changed, setChanged] = useState<ReadonlySet<string>>(new Set());

  useEffect(() => {
    if (!items) return;
    const seen = new Map(items.map((n) => [keyOf(n), fingerprintOf(n)]));
    const before = prev.current;
    prev.current = { reset: resetKey, seen };
    if (!before || before.reset !== resetKey) {
      setChanged((c) => (c.size === 0 ? c : new Set()));
      return; // the first load is not an update
    }
    const diff = new Set<string>();
    for (const [id, fp] of seen) if (before.seen.get(id) !== fp) diff.add(id);
    setChanged(diff);
  }, [items, resetKey, keyOf, fingerprintOf]);

  useEffect(() => {
    const el = scope.current;
    if (!el || changed.size === 0) return;
    const clear = () => setChanged(new Set());
    const events = ["pointerdown", "keydown", "focusin"] as const;
    // A listener added after the change must not be triggered by the focus change that caused it.
    const h = setTimeout(() => events.forEach((e) => el.addEventListener(e, clear, { once: true })), 0);
    return () => {
      clearTimeout(h);
      events.forEach((e) => el.removeEventListener(e, clear));
    };
  }, [changed, scope]);

  return changed;
}

const machineId = (n: Node): string => n.machine_id;

/** Machine ids whose record changed in the latest refetch (the Fleet Board's "Updated" marker). */
export function useChangedIds(nodes: readonly Node[] | undefined, scope: RefObject<HTMLElement | null>): ReadonlySet<string> {
  return useChangedKeys(nodes, machineId, fingerprint, scope);
}
