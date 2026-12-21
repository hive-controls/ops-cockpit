// The wake stream client (ADR-0007 Decision 5, UI spec 1.4 "Live updates and
// refetch"). The stream is wake-only: an event is a type and at most an id,
// never data. This class turns events into coalesced wakes, decides whether the
// stream is Live, and owns the one fallback timer. It has no React or network
// dependency of its own: everything outside is injected, so it is tested with
// a fake EventSource and fake timers.
import { RouteFleetEventsStream, StreamEventApprovals, StreamEventBus, StreamEventFleetNodes, StreamEventHeartbeat, StreamEventKeepalive, StreamEventPing, StreamEventRooms, StreamPingInterval } from "../generated/cockpitapi";

export type LiveState = "connecting" | "live" | "paused" | "offline";
export type LiveCause =
  | "not-offered" // the server does not advertise stream.typed
  | "no-ping" // nothing arrived within twice the ping interval
  | "stream-error" // the server is reachable but the stream failed
  | "session-expired"
  | "unreachable";

export interface LiveSnapshot {
  state: LiveState;
  cause: LiveCause | undefined;
  /** Epoch ms of the last wake event (not ping), if any. */
  lastWakeAt: number | undefined;
  /** Epoch ms of the last event of any kind, if any. */
  lastEventAt: number | undefined;
  /** Seconds between fallback refetches while not Live. */
  refreshEverySec: number;
}

export interface Wake {
  type: string;
  id?: string;
}

export type ProbeResult = "ok" | "unauthenticated" | "network" | "other";

export interface EventSourceLike {
  addEventListener(type: string, listener: (e: MessageEvent) => void): void;
  close(): void;
  onerror: ((e: Event) => void) | null;
}

export interface Timers {
  setTimeout(fn: () => void, ms: number): unknown;
  clearTimeout(h: unknown): void;
  setInterval(fn: () => void, ms: number): unknown;
  clearInterval(h: unknown): void;
}

export interface LiveDeps {
  /** False when the server does not advertise stream.typed. */
  streamOffered: boolean;
  createEventSource(url: string): EventSourceLike;
  /** GET /v1/meta, classified. Used only after a stream error. */
  probe(): Promise<ProbeResult>;
  /** Called with the coalesced wakes of one 250 ms window. */
  onWake(wakes: Wake[]): void;
  /** Refetch every active query: timer, Refresh now, reconnect or gap. */
  onRefresh(reason: "timer" | "manual" | "reconnect"): void;
  onUnauthenticated(): void;
  timers?: Timers;
  now?: () => number;
  isVisible?: () => boolean;
  /** Uniform [0, 1); Math.random by default. */
  random?: () => number;
}

export const COALESCE_MS = 250;
export const FALLBACK_REFRESH_MS = 60_000;
const PING_MS = StreamPingInterval;
const SILENCE_MS = 2 * PING_MS;
// Reconnect schedule. EventSource fails the connection for good (readyState CLOSED)
// on a non-200 status or a wrong content type and never retries by itself, so this
// class reconnects on its own: jittered exponential backoff from about 5 s to 60 s,
// reset by the first event received. The stream route is deliberately not probed
// with fetch: that would be a second request per attempt against a server that
// answers 503 + Retry-After at its subscriber cap.
export const BACKOFF_START_MS = 5_000;
export const BACKOFF_MAX_MS = 60_000;
/** Each wait is the backoff scaled into [JITTER_MIN, 1], so a fleet of browsers does not reconnect in step. */
export const JITTER_MIN = 0.5;

const KEEPALIVES: ReadonlySet<string> = new Set([StreamEventPing, StreamEventHeartbeat, StreamEventKeepalive]);
/** Named events the SPA consumes (step 3). Others are ignored; none carries content. */
const WAKE_TYPES = [StreamEventFleetNodes, StreamEventBus, StreamEventRooms, StreamEventApprovals] as const;

const realTimers: Timers = {
  setTimeout: (fn, ms) => setTimeout(fn, ms),
  clearTimeout: (h) => clearTimeout(h as ReturnType<typeof setTimeout>),
  setInterval: (fn, ms) => setInterval(fn, ms),
  clearInterval: (h) => clearInterval(h as ReturnType<typeof setInterval>),
};

export class LiveStream {
  private readonly d: LiveDeps;
  private readonly t: Timers;
  private readonly now: () => number;
  private snap: LiveSnapshot;
  private readonly subs = new Set<() => void>();
  private es: EventSourceLike | null = null;
  private watchdog: unknown;
  private reconnect: unknown;
  private fallback: unknown;
  private flushTimer: unknown;
  private pending: Wake[] = [];
  private backoff = BACKOFF_START_MS;
  private needsFullRefresh = false;
  private probing = false;
  private stopped = false;

  constructor(deps: LiveDeps) {
    this.d = deps;
    this.t = deps.timers ?? realTimers;
    this.now = deps.now ?? Date.now;
    this.snap = {
      state: "connecting",
      cause: undefined,
      lastWakeAt: undefined,
      lastEventAt: undefined,
      refreshEverySec: FALLBACK_REFRESH_MS / 1000,
    };
  }

  // useSyncExternalStore contract
  subscribe = (fn: () => void): (() => void) => {
    this.subs.add(fn);
    return () => this.subs.delete(fn);
  };
  getSnapshot = (): LiveSnapshot => this.snap;

  start(): void {
    this.stopped = false;
    if (!this.d.streamOffered) {
      this.set({ state: "paused", cause: "not-offered" });
      return;
    }
    this.connect();
  }

  stop(): void {
    this.stopped = true;
    this.closeSource();
    this.t.clearTimeout(this.reconnect);
    this.t.clearTimeout(this.flushTimer);
    this.t.clearInterval(this.fallback);
    this.fallback = undefined;
    this.pending = [];
  }

  /** Reconnect now (indicator popover, or after the session gate re-authenticated). */
  reconnectNow(): void {
    if (this.stopped || !this.d.streamOffered) return;
    this.t.clearTimeout(this.reconnect);
    this.backoff = BACKOFF_START_MS;
    this.connect();
  }

  refreshNow(): void {
    this.d.onRefresh("manual");
  }

  /** Number of live timers this instance holds (for the "exactly one timer" test). */
  get fallbackTimerActive(): boolean {
    return this.fallback !== undefined;
  }

  private set(patch: Partial<LiveSnapshot>): void {
    this.snap = { ...this.snap, ...patch };
    this.syncFallback();
    this.subs.forEach((s) => s());
  }

  /** Exactly one fixed timer while not Live (or connecting); none while Live. */
  private syncFallback(): void {
    const want = this.snap.state === "paused" || this.snap.state === "offline";
    if (want && this.fallback === undefined) {
      this.fallback = this.t.setInterval(() => {
        const visible = this.d.isVisible ? this.d.isVisible() : document.visibilityState === "visible";
        if (visible) this.d.onRefresh("timer");
      }, FALLBACK_REFRESH_MS);
    } else if (!want && this.fallback !== undefined) {
      this.t.clearInterval(this.fallback);
      this.fallback = undefined;
    }
  }

  private closeSource(): void {
    this.t.clearTimeout(this.watchdog);
    if (this.es) {
      this.es.onerror = null;
      this.es.close();
      this.es = null;
    }
  }

  private connect(): void {
    this.closeSource();
    if (this.stopped) return;
    this.set({ state: "connecting", cause: undefined });
    this.open();
  }

  private open(): void {
    const es = this.d.createEventSource(RouteFleetEventsStream);
    this.es = es;
    es.onerror = () => this.onError(es);
    for (const name of [...KEEPALIVES, ...WAKE_TYPES]) {
      es.addEventListener(name, (e) => this.onEvent(es, name, e));
    }
    // An untyped event is the plain wake form: refetch everything.
    es.addEventListener("message", (e) => this.onEvent(es, "message", e));
    this.armWatchdog();
  }

  private armWatchdog(): void {
    this.t.clearTimeout(this.watchdog);
    this.watchdog = this.t.setTimeout(() => this.onSilence(), SILENCE_MS);
  }

  /** A half-open connection stays open but delivers nothing: it is not Live. */
  private onSilence(): void {
    if (this.stopped) return;
    this.closeSource();
    this.needsFullRefresh = true;
    this.set({ state: "paused", cause: "no-ping" });
    this.scheduleReconnect();
  }

  private onEvent(es: EventSourceLike, type: string, e: MessageEvent): void {
    if (this.stopped || es !== this.es) return; // a stale source
    this.armWatchdog();
    const at = this.now();
    const wasLive = this.snap.state === "live";
    const isWake = !KEEPALIVES.has(type);
    this.set({ state: "live", cause: undefined, lastEventAt: at, ...(isWake ? { lastWakeAt: at } : {}) });
    if (!wasLive) {
      this.backoff = BACKOFF_START_MS;
      if (this.needsFullRefresh) {
        this.needsFullRefresh = false;
        this.d.onRefresh("reconnect");
      }
    }
    if (isWake) this.queueWake(type, e.data);
  }

  private queueWake(type: string, data: unknown): void {
    // Only the type and an optional string id are read; every other key, and
    // any content a forged event might carry, is ignored.
    let id: string | undefined;
    if (typeof data === "string") {
      try {
        const parsed: unknown = JSON.parse(data);
        if (parsed && typeof parsed === "object" && typeof (parsed as { id?: unknown }).id === "string") {
          id = (parsed as { id: string }).id;
        }
      } catch {
        /* not JSON: a wake with no id */
      }
    }
    this.pending.push(type === "message" ? { type: "" } : id === undefined ? { type } : { type, id });
    if (this.flushTimer === undefined) {
      this.flushTimer = this.t.setTimeout(() => {
        this.flushTimer = undefined;
        const batch = this.pending;
        this.pending = [];
        if (!this.stopped && batch.length) this.d.onWake(batch);
      }, COALESCE_MS);
    }
  }

  private onError(es: EventSourceLike): void {
    if (this.stopped || es !== this.es) return;
    this.closeSource();
    this.needsFullRefresh = true;
    void this.diagnose();
  }

  /** An event stream never exposes a 401, so ask /v1/meta what went wrong. */
  private async diagnose(): Promise<void> {
    if (this.probing) return;
    this.probing = true;
    let result: ProbeResult;
    try {
      result = await this.d.probe();
    } catch {
      result = "network";
    } finally {
      this.probing = false;
    }
    if (this.stopped) return;
    if (result === "unauthenticated") {
      this.set({ state: "paused", cause: "session-expired" });
      this.d.onUnauthenticated(); // the gate re-authenticates, then calls reconnectNow()
      return;
    }
    if (result === "network") this.set({ state: "offline", cause: "unreachable" });
    else this.set({ state: "paused", cause: "stream-error" });
    this.scheduleReconnect();
  }

  private scheduleReconnect(): void {
    this.t.clearTimeout(this.reconnect);
    const rand = this.d.random ?? Math.random;
    const wait = Math.round(this.backoff * (JITTER_MIN + (1 - JITTER_MIN) * rand()));
    this.backoff = Math.min(this.backoff * 2, BACKOFF_MAX_MS);
    this.reconnect = this.t.setTimeout(() => {
      if (this.stopped) return;
      // Stay paused/offline while retrying: only a delivered event makes the
      // stream Live, and the single fallback timer must keep running.
      this.closeSource();
      this.open();
    }, wait);
  }
}
