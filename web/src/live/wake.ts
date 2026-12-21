import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { hashKey } from "@tanstack/react-query";
import { StreamEventApprovals, StreamEventBus, StreamEventFleetNodes, StreamEventRooms } from "../generated/cockpitapi";
import { approvalsWakeKeys } from "../api/approvals";
import { nodeKey, nodesKey } from "../api/nodes";
import { roomsWakeKeys } from "../api/rooms";
import type { Wake } from "./liveStream";

// One trailing refetch per query key at most, while a refetch is in flight.
const trailing = new WeakMap<QueryClient, Set<string>>();

/**
 * Refetches one query for a wake without a request storm. A refetch already in
 * flight is never cancelled (cancelling on every wake starves a busy board: a
 * wake every few hundred ms would cancel every request before it answers). But
 * that request may have been sent before the change that caused this wake, so
 * exactly one more refetch runs once it settles.
 */
function refetchOnce(qc: QueryClient, key: QueryKey): void {
  const hash = hashKey(key);
  let pending = trailing.get(qc);
  if (!pending) trailing.set(qc, (pending = new Set()));
  const wasFetching = qc.isFetching({ queryKey: key, exact: true }) > 0;
  const run = qc.invalidateQueries({ queryKey: key, exact: true }, { cancelRefetch: false });
  if (!wasFetching || pending.has(hash)) return;
  pending.add(hash);
  void run.then(() => {
    pending.delete(hash);
    return qc.invalidateQueries({ queryKey: key, exact: true }, { cancelRefetch: false });
  });
}

/**
 * Maps a batch of wake events to query invalidation. A wake is a type and at
 * most an id; the only thing it can cause is a refetch through the normal
 * route, so a forged or replayed event costs one extra pull and changes
 * nothing else. The batch becomes a SET of query keys, each refetched once.
 */
export function invalidateForWakes(qc: QueryClient, wakes: Wake[]): void {
  const keys = new Map<string, QueryKey>();
  let everything = false;
  const add = (k: QueryKey) => keys.set(hashKey(k), k);
  for (const w of wakes) {
    switch (w.type) {
      case StreamEventFleetNodes:
        add(nodesKey);
        if (w.id) add(nodeKey(w.id));
        break;
      case StreamEventBus:
        add(["bus"]);
        break;
      case StreamEventRooms:
        // A wake names a room (id) or none (a seat with no room): the list, the requests and that room's detail and
        // transcript refetch; with no id every rooms query does.
        for (const k of roomsWakeKeys(w.id)) add(k);
        break;
      case StreamEventApprovals:
        // The data is a request id only: the lists and that request refetch through the normal route.
        for (const k of approvalsWakeKeys(w.id)) add(k);
        break;
      case "": // an untyped event: refetch everything active
        everything = true;
        break;
      default:
        break; // an unknown named type wakes nothing
    }
  }
  if (everything) {
    void qc.invalidateQueries(undefined, { cancelRefetch: false });
    return;
  }
  for (const k of keys.values()) {
    if (k[0] === "bus" || ((k[0] === "rooms" || k[0] === "approvals") && k.length === 1)) void qc.invalidateQueries({ queryKey: k }, { cancelRefetch: false });
    else refetchOnce(qc, k);
  }
}
