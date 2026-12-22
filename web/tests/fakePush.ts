// A stand-in for the browser's service worker, PushManager and Notification in component tests (jsdom has none of
// them), under the real push/browser.ts. It records every call, so a test can prove that nothing prompts on load and
// that subscribe is called straight from the click. It never contacts a push service: its endpoint is on .invalid.
// A message the page posts to the active worker is handed to the real worker handlers (src/sw/worker.ts), cloned as a
// browser would, so a test sees what the worker then does with the notifications it showed.
import { vi, type Mock } from "vitest";
import { attach, type SwScope } from "../src/sw/worker";

export interface FakeNotification {
  data: unknown;
  tag: string;
  title: string;
  body: string;
  close: Mock<() => void>;
}

export interface FakePushOptions {
  permission?: NotificationPermission;
  /** A subscription the browser already holds, made with this server key (base64url). */
  existingKey?: string;
  /** subscribe() rejects with this DOMException name, and the permission becomes `deniedOnFail`. */
  subscribeFails?: string;
  deniedOnFail?: boolean;
  /** unsubscribe() rejects with an error of this name, and the browser keeps the subscription. */
  unsubscribeFails?: string;
  /** Notifications the worker showed (the data of each). */
  shown?: unknown[];
  /**
   * The active worker: this build's handlers (the default), an older worker that has no message handler (as during an
   * update, before the new one takes over), or none.
   */
  worker?: "current" | "old" | "none";
  /** The page is on an iPhone without a Home Screen app: no PushManager, no Notification. */
  iphoneSafari?: boolean;
  /** A desktop browser without push. */
  noPush?: boolean;
}

const b64u = (b: Uint8Array) => btoa(String.fromCharCode(...b)).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
const fromB64u = (s: string) => Uint8Array.from(atob(s.replaceAll("-", "+").replaceAll("_", "/")), (c) => c.charCodeAt(0));

/** A P-256 public key's shape (0x04 and 64 octets) and a 16-octet secret: the server is mocked, so the bytes are fixed. */
export const P256DH = new Uint8Array(65).fill(7).map((v, i) => (i === 0 ? 4 : v));
export const AUTH = new Uint8Array(16).fill(9);

export function installFakePush(o: FakePushOptions = {}) {
  let permission: NotificationPermission = o.permission ?? "default";
  let n = 0;
  const events: string[] = [];
  class Sub {
    readonly endpoint = `https://push.invalid/send/${++n}`;
    readonly options: { applicationServerKey: ArrayBuffer; userVisibleOnly: boolean };
    constructor(key: Uint8Array) {
      this.options = { applicationServerKey: key.slice().buffer, userVisibleOnly: true };
    }
    getKey(name: string) {
      return name === "p256dh" ? P256DH.slice().buffer : name === "auth" ? AUTH.slice().buffer : null;
    }
    unsubscribe = vi.fn(async () => {
      events.push("unsubscribe");
      // An Error with the DOMException's name: in a browser a DOMException is an Error, in jsdom it is not.
      if (o.unsubscribeFails) throw Object.assign(new Error("refused"), { name: o.unsubscribeFails });
      if (current === this) current = null;
      return true;
    });
  }
  let current: Sub | null = o.existingKey ? new Sub(fromB64u(o.existingKey)) : null;
  /** Whether the last subscribe() ran while a click was being dispatched (the person's own gesture). */
  const inGesture: boolean[] = [];
  let clicking = false;
  const onClickStart = () => (clicking = true);
  // Reset as the click's dispatch ends: a call made after an await (a microtask) runs later, outside the gesture.
  const onClickEnd = () => (clicking = false);
  document.addEventListener("click", onClickStart, true);
  document.addEventListener("click", onClickEnd, false);

  const pushManager = {
    subscribe: vi.fn((opts: { userVisibleOnly: boolean; applicationServerKey: Uint8Array }) => {
      inGesture.push(clicking);
      events.push("subscribe");
      if (o.subscribeFails) {
        if (o.deniedOnFail) permission = "denied";
        return Promise.reject(new DOMException("refused", o.subscribeFails));
      }
      permission = "granted";
      current = new Sub(new Uint8Array(opts.applicationServerKey));
      return Promise.resolve(current);
    }),
    getSubscription: vi.fn(async () => current),
  };
  const shown: FakeNotification[] = (o.shown ?? []).map((data) => ({ data, tag: "", title: "", body: "", close: vi.fn<() => void>() }));
  const open = () => shown.filter((s) => s.close.mock.calls.length === 0);
  const handlers = new Map<string, (e: unknown) => void>();
  const work: Promise<unknown>[] = [];
  if ((o.worker ?? "current") === "current") {
    attach({
      registration: { showNotification: async () => undefined, getNotifications: async () => open() },
      clients: { matchAll: async () => [], openWindow: async () => null },
      skipWaiting: async () => undefined,
      fetch: async () => undefined,
      addEventListener: ((type: string, fn: (e: unknown) => void) => handlers.set(type, fn)) as SwScope["addEventListener"],
    });
  }
  /** What the page posted to the active worker, in order. */
  const posted: unknown[] = [];
  const active =
    o.worker === "none"
      ? null
      : {
          postMessage: vi.fn((message: unknown) => {
            const data = structuredClone(message);
            posted.push(data);
            handlers.get("message")?.({ data, ports: [], waitUntil: (p: Promise<unknown>) => work.push(p) });
          }),
        };
  // The page must never read the notifications itself (a read that overlaps a show can lose one in Chromium).
  const registration = { scope: "/", pushManager, active, getNotifications: vi.fn(async () => open()) };
  const listeners = new Set<(e: MessageEvent) => void>();
  const container = {
    register: vi.fn(async () => {
      events.push("register");
      return registration;
    }),
    ready: Promise.resolve(registration),
    getRegistration: vi.fn(async () => registration),
    addEventListener: (_t: string, fn: (e: MessageEvent) => void) => listeners.add(fn),
    removeEventListener: (_t: string, fn: (e: MessageEvent) => void) => listeners.delete(fn),
    startMessages: vi.fn(),
  };
  const requestPermission = vi.fn(async () => {
    events.push("requestPermission");
    return permission;
  });

  if (!o.iphoneSafari && !o.noPush) {
    Object.defineProperty(navigator, "serviceWorker", { configurable: true, value: container });
    vi.stubGlobal("PushManager", class {});
    // A live getter (Object.assign would copy the value once).
    const FakeNotificationClass = class {};
    Object.defineProperty(FakeNotificationClass, "permission", { configurable: true, get: () => permission });
    Object.defineProperty(FakeNotificationClass, "requestPermission", { configurable: true, value: requestPermission });
    vi.stubGlobal("Notification", FakeNotificationClass);
  } else {
    // Safari on an iPhone has a service worker but no PushManager and no Notification outside a Home Screen app.
    Object.defineProperty(navigator, "serviceWorker", { configurable: true, value: o.iphoneSafari ? container : undefined });
  }
  if (o.iphoneSafari) Object.defineProperty(navigator, "userAgent", { configurable: true, value: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15" });

  return {
    pushManager,
    registration,
    container,
    requestPermission,
    shown,
    posted,
    /** Settles once the worker has handled every message posted so far. */
    workerDone: () => Promise.all(work),
    events,
    inGesture,
    get subscription() {
      return current;
    },
    keyOf: (s: { options: { applicationServerKey: ArrayBuffer } }) => b64u(new Uint8Array(s.options.applicationServerKey)),
    /** The worker asks this window to bring up the Approvals view (a tap on a notification). */
    message(data: unknown) {
      listeners.forEach((l) => l(new MessageEvent("message", { data })));
    },
    restore() {
      document.removeEventListener("click", onClickStart, true);
      document.removeEventListener("click", onClickEnd, false);
      delete (navigator as unknown as Record<string, unknown>).serviceWorker;
      if (o.iphoneSafari) delete (navigator as unknown as Record<string, unknown>).userAgent;
    },
  };
}
