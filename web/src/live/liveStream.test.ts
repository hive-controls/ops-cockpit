import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource } from "../../tests/network";
import { BACKOFF_START_MS, COALESCE_MS, FALLBACK_REFRESH_MS, LiveStream, type LiveDeps, type ProbeResult } from "./liveStream";

const PING = 25_000;

function setup(over: Partial<LiveDeps> = {}) {
  FakeEventSource.reset();
  const active = new Set<unknown>();
  let intervals = 0;
  const timers = {
    setTimeout: (fn: () => void, ms: number) => setTimeout(fn, ms),
    clearTimeout: (h: unknown) => clearTimeout(h as never),
    setInterval: (fn: () => void, ms: number) => {
      const h = setInterval(fn, ms);
      active.add(h);
      intervals++;
      return h;
    },
    clearInterval: (h: unknown) => {
      active.delete(h);
      clearInterval(h as never);
    },
  };
  let probeResult: ProbeResult = "other";
  const deps = {
    streamOffered: true,
    createEventSource: (u: string) => new FakeEventSource(u) as never,
    probe: vi.fn(async () => probeResult),
    onWake: vi.fn(),
    onRefresh: vi.fn(),
    onUnauthenticated: vi.fn(),
    timers,
    isVisible: () => true,
    random: () => 1, // no jitter unless a test asks for it
    ...over,
  } satisfies LiveDeps;
  const s = new LiveStream(deps);
  return { s, deps, active, intervalsStarted: () => intervals, setProbe: (r: ProbeResult) => (probeResult = r) };
}

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

describe("Live is a delivered event, not an open connection", () => {
  it("opens the stream and is Connecting until an event arrives", () => {
    const { s } = setup();
    s.start();
    expect(FakeEventSource.last?.url).toBe("/v1/fleet-events/stream");
    expect(s.getSnapshot().state).toBe("connecting");
    FakeEventSource.last!.emit("ping");
    expect(s.getSnapshot().state).toBe("live");
  });

  it("SH-5: with a half-open stream (no ping for 2x the interval) leaves Live and starts exactly one timer", () => {
    const { s, deps, active, intervalsStarted } = setup();
    s.start();
    FakeEventSource.last!.emit("ping");
    expect(s.getSnapshot().state).toBe("live");
    expect(active.size).toBe(0); // no timer while Live

    vi.advanceTimersByTime(2 * PING - 1);
    expect(s.getSnapshot().state).toBe("live");
    vi.advanceTimersByTime(2);
    expect(s.getSnapshot()).toMatchObject({ state: "paused", cause: "no-ping", refreshEverySec: 60 });
    expect(active.size).toBe(1);
    expect(intervalsStarted()).toBe(1);

    // The one timer refetches every 60 s while not Live.
    vi.advanceTimersByTime(FALLBACK_REFRESH_MS);
    expect(deps.onRefresh).toHaveBeenCalledTimes(1);
    expect(deps.onRefresh).toHaveBeenLastCalledWith("timer");
    vi.advanceTimersByTime(FALLBACK_REFRESH_MS);
    expect(vi.mocked(deps.onRefresh as LiveDeps["onRefresh"]).mock.calls.filter((c) => c[0] === "timer")).toHaveLength(2);
  });

  it("no timer runs and nothing polls while Live", () => {
    const { s, deps, active } = setup();
    s.start();
    // Keep the stream healthy with pings for 10 minutes.
    for (let t = 0; t < 600_000; t += PING) {
      FakeEventSource.last!.emit("ping");
      vi.advanceTimersByTime(PING);
    }
    expect(s.getSnapshot().state).toBe("live");
    expect(active.size).toBe(0);
    expect(deps.onRefresh).not.toHaveBeenCalled();
  });

  it("a connection that never delivers anything is Paused after 2x the interval, not Live", () => {
    const { s } = setup();
    s.start();
    vi.advanceTimersByTime(2 * PING + 1);
    expect(s.getSnapshot().state).toBe("paused");
  });

  it("the first event after a gap refetches every active query once and returns to Live, ending the timer", () => {
    const { s, deps, active } = setup();
    s.start();
    FakeEventSource.last!.emit("ping");
    vi.advanceTimersByTime(2 * PING + 1); // silence
    expect(s.getSnapshot().state).toBe("paused");
    vi.advanceTimersByTime(5_000); // backoff, then a new connection
    expect(FakeEventSource.instances).toHaveLength(2);
    FakeEventSource.last!.emit("ping");
    expect(s.getSnapshot().state).toBe("live");
    expect(deps.onRefresh).toHaveBeenCalledWith("reconnect");
    expect(active.size).toBe(0);
  });

  it("the timer does not refetch in a hidden tab", () => {
    const { s, deps } = setup({ isVisible: () => false });
    s.start();
    vi.advanceTimersByTime(2 * PING + 1);
    vi.advanceTimersByTime(3 * FALLBACK_REFRESH_MS);
    expect(deps.onRefresh).not.toHaveBeenCalled();
  });
});

describe("a stream error probes /v1/meta (an event stream never exposes a 401)", () => {
  it("SH-5: an expired session opens the session gate and does not reconnect by itself", async () => {
    const { s, deps, setProbe } = setup();
    setProbe("unauthenticated");
    s.start();
    FakeEventSource.last!.emit("ping");
    FakeEventSource.last!.fail();
    await vi.advanceTimersByTimeAsync(0);
    expect(deps.probe).toHaveBeenCalledTimes(1);
    expect(deps.onUnauthenticated).toHaveBeenCalledTimes(1);
    expect(s.getSnapshot()).toMatchObject({ state: "paused", cause: "session-expired" });
    await vi.advanceTimersByTimeAsync(120_000);
    expect(FakeEventSource.instances).toHaveLength(1); // waits for the gate: reconnectNow()
    s.reconnectNow();
    expect(FakeEventSource.instances).toHaveLength(2);
  });

  it("SH-5: a network failure shows Offline", async () => {
    const { s, deps, setProbe } = setup();
    setProbe("network");
    s.start();
    FakeEventSource.last!.fail();
    await vi.advanceTimersByTimeAsync(0);
    expect(s.getSnapshot()).toMatchObject({ state: "offline", cause: "unreachable" });
    expect(deps.onUnauthenticated).not.toHaveBeenCalled();
  });

  it("any other answer means paused, with a reconnect after the first backoff", async () => {
    const { s, setProbe } = setup();
    setProbe("ok");
    s.start();
    FakeEventSource.last!.fail();
    await vi.advanceTimersByTimeAsync(0);
    expect(s.getSnapshot()).toMatchObject({ state: "paused", cause: "stream-error" });
    await vi.advanceTimersByTimeAsync(BACKOFF_START_MS - 1);
    expect(FakeEventSource.instances).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(FakeEventSource.instances).toHaveLength(2);
  });

  it("backoff doubles from 5 s to a 60 s cap, and the first received event resets it", async () => {
    const { s, setProbe } = setup();
    setProbe("ok");
    s.start();
    const waits: number[] = [];
    for (let i = 0; i < 7; i++) {
      const before = FakeEventSource.instances.length;
      FakeEventSource.last!.fail();
      await vi.advanceTimersByTimeAsync(0);
      let waited = 0;
      while (FakeEventSource.instances.length === before) {
        await vi.advanceTimersByTimeAsync(1_000);
        waited += 1_000;
      }
      waits.push(waited);
    }
    expect(waits).toEqual([5_000, 10_000, 20_000, 40_000, 60_000, 60_000, 60_000]);
    FakeEventSource.last!.emit("ping"); // a delivered event resets the schedule
    FakeEventSource.last!.fail();
    await vi.advanceTimersByTimeAsync(BACKOFF_START_MS);
    expect(FakeEventSource.instances.length).toBe(9);
  });

  it("waits are jittered into [50 %, 100 %] of the backoff, per attempt", async () => {
    for (const [r, want] of [[0, 2_500], [0.5, 3_750], [0.998, 4_995]] as const) {
      const { s, setProbe } = setup({ random: () => r });
      setProbe("ok");
      s.start();
      const before = FakeEventSource.instances.length;
      FakeEventSource.last!.fail();
      await vi.advanceTimersByTimeAsync(0);
      await vi.advanceTimersByTimeAsync(want - 1);
      expect(FakeEventSource.instances.length, `random=${r}: reconnected early`).toBe(before);
      await vi.advanceTimersByTimeAsync(2);
      expect(FakeEventSource.instances.length, `random=${r}: not reconnected after ${want} ms`).toBe(before + 1);
      s.stop();
      FakeEventSource.reset();
    }
  });

  it("a stream that failed with a non-200 (EventSource goes CLOSED, never retries) is replaced by a new one, not by probing the route", async () => {
    const { s, deps, setProbe } = setup();
    setProbe("ok");
    s.start();
    const dead = FakeEventSource.last!;
    dead.fail(); // what the browser reports for a 503 or a wrong content type
    await vi.advanceTimersByTimeAsync(BACKOFF_START_MS);
    expect(FakeEventSource.instances).toHaveLength(2);
    expect(FakeEventSource.last).not.toBe(dead);
    expect(deps.probe).toHaveBeenCalledTimes(1); // the one /v1/meta probe per failure; nothing else is fetched
  });

  it("keeps exactly one fallback timer through repeated failures", async () => {
    const { s, active, setProbe } = setup();
    setProbe("ok");
    s.start();
    for (let i = 0; i < 5; i++) {
      FakeEventSource.last!.fail();
      await vi.advanceTimersByTimeAsync(40_000);
    }
    expect(active.size).toBe(1);
  });
});

describe("wakes are coalesced and carry nothing but a type and an id", () => {
  it("coalesces within 250 ms", () => {
    const { s, deps } = setup();
    s.start();
    const es = FakeEventSource.last!;
    es.emit("fleet-nodes", '{"id":"m-1"}');
    es.emit("fleet-nodes", '{"id":"m-2"}');
    es.emit("bus", "{}");
    expect(deps.onWake).not.toHaveBeenCalled();
    vi.advanceTimersByTime(COALESCE_MS);
    expect(deps.onWake).toHaveBeenCalledTimes(1);
    expect(deps.onWake).toHaveBeenCalledWith([{ type: "fleet-nodes", id: "m-1" }, { type: "fleet-nodes", id: "m-2" }, { type: "bus" }]);
  });

  it("SH-6: only type and a string id are read; fabricated content is ignored", () => {
    const { s, deps } = setup();
    s.start();
    FakeEventSource.last!.emit("fleet-nodes", JSON.stringify({ id: "m-1", machine_id: "evil", doctor: { checks: [] }, html: "<script>" }));
    FakeEventSource.last!.emit("fleet-nodes", JSON.stringify({ id: 42 }));
    FakeEventSource.last!.emit("fleet-nodes", "not json at all");
    vi.advanceTimersByTime(COALESCE_MS);
    expect(deps.onWake).toHaveBeenCalledWith([{ type: "fleet-nodes", id: "m-1" }, { type: "fleet-nodes" }, { type: "fleet-nodes" }]);
  });

  it("keep-alives are liveness, never wakes", () => {
    const { s, deps } = setup();
    s.start();
    for (const t of ["ping", "heartbeat", "keepalive"]) FakeEventSource.last!.emit(t);
    vi.advanceTimersByTime(COALESCE_MS * 2);
    expect(deps.onWake).not.toHaveBeenCalled();
    expect(s.getSnapshot().state).toBe("live");
    expect(s.getSnapshot().lastWakeAt).toBeUndefined();
  });

  it("an untyped event wakes with an empty type", () => {
    const { s, deps } = setup();
    s.start();
    FakeEventSource.last!.emit("message", "{}");
    vi.advanceTimersByTime(COALESCE_MS);
    expect(deps.onWake).toHaveBeenCalledWith([{ type: "" }]);
  });

  it("ignores events from a source it has already replaced", () => {
    const { s, deps } = setup();
    s.start();
    const old = FakeEventSource.last!;
    s.reconnectNow();
    old.emit("fleet-nodes", '{"id":"x"}');
    vi.advanceTimersByTime(COALESCE_MS);
    expect(deps.onWake).not.toHaveBeenCalled();
    expect(old.closed).toBe(true);
  });
});

describe("a server that does not offer typed events", () => {
  it("is Paused by design, opens no stream, and still has its one fallback timer", () => {
    const { s, active } = setup({ streamOffered: false });
    s.start();
    expect(FakeEventSource.instances).toHaveLength(0);
    expect(s.getSnapshot()).toMatchObject({ state: "paused", cause: "not-offered" });
    expect(active.size).toBe(1);
  });
});

describe("stop", () => {
  it("clears timers and closes the stream", () => {
    const { s, active } = setup();
    s.start();
    vi.advanceTimersByTime(2 * PING + 1);
    s.stop();
    expect(active.size).toBe(0);
    expect(FakeEventSource.instances.every((i) => i.closed)).toBe(true);
  });
});
