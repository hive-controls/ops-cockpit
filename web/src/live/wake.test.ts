// A burst of wakes must not become a request storm, and a steady stream of
// wakes must not starve a busy board. Both are asserted on REQUEST COUNT.
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { nodeKey, nodesKey } from "../api/nodes";
import { roomDetailKey, roomMessagesKey, roomRequestsKey, roomsListKey } from "../api/rooms";
import { invalidateForWakes } from "./wake";

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

function board(latencyMs: number) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0, networkMode: "always" } } });
  const log = { started: 0, completed: 0, cancelled: 0, version: 0 };
  let serverVersion = 0;
  const mk = (key: readonly unknown[]) =>
    new QueryObserver(qc, {
      queryKey: key,
      queryFn: async ({ signal }) => {
        log.started++;
        const v = serverVersion;
        await new Promise<void>((resolve, reject) => {
          const t = setTimeout(resolve, latencyMs);
          signal.addEventListener("abort", () => {
            clearTimeout(t);
            log.cancelled++;
            reject(new Error("aborted"));
          });
        });
        log.completed++;
        log.version = Math.max(log.version, v);
        return v;
      },
    });
  const list = mk(nodesKey);
  const unsub = list.subscribe(() => {});
  return { qc, log, list, bump: () => serverVersion++, stop: unsub };
}

describe("wake batches", () => {
  it("30 fleet-nodes wakes over 10 ids make ONE list request, not one per id, and cancel nothing", async () => {
    const { qc, log } = board(50);
    await vi.advanceTimersByTimeAsync(60); // the initial load
    expect(log.started).toBe(1);
    const wakes = Array.from({ length: 30 }, (_, i) => ({ type: "fleet-nodes", id: `m-${i % 10}` }));
    invalidateForWakes(qc, wakes);
    await vi.advanceTimersByTimeAsync(200);
    expect(log.started).toBe(2); // initial + exactly one for the whole batch
    expect(log.cancelled).toBe(0);
    qc.clear();
  });

  it("an open machine page is refetched once for its id, even if the id is repeated", async () => {
    const { qc } = board(10);
    let calls = 0;
    const o = new QueryObserver(qc, { queryKey: nodeKey("m-1"), queryFn: async () => ++calls });
    o.subscribe(() => {});
    await vi.advanceTimersByTimeAsync(20);
    invalidateForWakes(qc, Array.from({ length: 12 }, () => ({ type: "fleet-nodes", id: "m-1" })));
    await vi.advanceTimersByTimeAsync(50);
    expect(calls).toBe(2);
    qc.clear();
  });

  it("a steady wake stream (one every 400 ms, server takes 700 ms) still completes refetches and the board catches up", async () => {
    const { qc, log, list, bump } = board(700);
    await vi.advanceTimersByTimeAsync(800);
    for (let i = 0; i < 25; i++) {
      bump(); // the server data changes with every wake
      invalidateForWakes(qc, [{ type: "fleet-nodes", id: "m-1" }]);
      await vi.advanceTimersByTimeAsync(400);
    }
    await vi.advanceTimersByTimeAsync(2000); // the stream stops; let the last refetch land
    expect(log.cancelled).toBe(0);
    expect(log.completed).toBeGreaterThanOrEqual(8); // 10 s of wakes: refetches kept finishing
    expect(list.getCurrentResult().data).toBe(25); // and the board holds the latest server state
    expect(log.started).toBeLessThan(25); // coalesced, not one per wake
    qc.clear();
  });

  it("a wake that arrives while a refetch is in flight triggers exactly one trailing refetch (the in-flight one may predate the change)", async () => {
    const { qc, log, list, bump } = board(300);
    await vi.advanceTimersByTimeAsync(400);
    invalidateForWakes(qc, [{ type: "fleet-nodes" }]);
    await vi.advanceTimersByTimeAsync(100); // in flight, started before the change below
    bump();
    invalidateForWakes(qc, [{ type: "fleet-nodes" }]);
    invalidateForWakes(qc, [{ type: "fleet-nodes" }]); // repeated: still one trailing refetch
    await vi.advanceTimersByTimeAsync(1500);
    expect(log.started).toBe(3); // initial + in-flight + one trailing
    expect(log.cancelled).toBe(0);
    expect(list.getCurrentResult().data).toBe(1);
    qc.clear();
  });

  it("unknown wake types refetch nothing", async () => {
    const { qc, log } = board(10);
    await vi.advanceTimersByTimeAsync(20);
    invalidateForWakes(qc, [{ type: "approvals", id: "r1" }, { type: "armoury" }]);
    await vi.advanceTimersByTimeAsync(50);
    expect(log.started).toBe(1);
    qc.clear();
  });
});

describe("rooms wakes (UI spec 7, rooms design 5.9)", () => {
  function rooms() {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0, networkMode: "always" } } });
    const started: string[] = [];
    const keys = [roomsListKey, roomRequestsKey, roomDetailKey("r1"), roomMessagesKey("r1"), roomDetailKey("r2"), roomMessagesKey("r2")];
    const stops = keys.map((key) => {
      const o = new QueryObserver(qc, { queryKey: key, queryFn: async () => (started.push(key.join("/")), 1) });
      return o.subscribe(() => {});
    });
    return { qc, started, stop: () => stops.forEach((s) => s()) };
  }

  it("a wake with a room id refetches the list, the requests and that room, and leaves the other room alone", async () => {
    const { qc, started, stop } = rooms();
    await vi.advanceTimersByTimeAsync(5);
    started.length = 0;
    invalidateForWakes(qc, [{ type: "rooms", id: "r1" }]);
    await vi.advanceTimersByTimeAsync(20);
    expect(started.sort()).toEqual(["rooms/detail/r1", "rooms/list", "rooms/messages/r1", "rooms/requests"]);
    stop();
    qc.clear();
  });

  it("a wake with no room id refetches every rooms query", async () => {
    const { qc, started, stop } = rooms();
    await vi.advanceTimersByTimeAsync(5);
    started.length = 0;
    invalidateForWakes(qc, [{ type: "rooms" }]);
    await vi.advanceTimersByTimeAsync(20);
    expect(started).toHaveLength(6);
    stop();
    qc.clear();
  });

  it("a burst of wakes for one room is one refetch of each of its queries", async () => {
    const { qc, started, stop } = rooms();
    await vi.advanceTimersByTimeAsync(5);
    started.length = 0;
    invalidateForWakes(qc, Array.from({ length: 30 }, () => ({ type: "rooms", id: "r1" })));
    await vi.advanceTimersByTimeAsync(20);
    expect(started).toHaveLength(4);
    stop();
    qc.clear();
  });
});
