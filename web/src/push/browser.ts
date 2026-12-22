// The one module that touches the service worker, PushManager and Notification (as approvals/webauthn.ts is for
// passkeys), so tests can put a double under it. Registering the worker shows no prompt; the only call that can is
// subscribe(), and only the "Turn on notifications" button calls it, as the first thing its click does (design 1.3).
import { useSyncExternalStore } from "react";
import { fromBase64url, toBase64url } from "../approvals/bytes";
import { CLOSE_STALE_MESSAGE, OPEN_MESSAGE } from "../sw/logic";

/** Whether this browser can get notifications here, and if not, whether it is an iPhone or iPad outside a Home Screen app. */
export type Support = "supported" | "home-screen-needed" | "unsupported";

function appleMobile(): boolean {
  const ua = navigator.userAgent;
  // iPadOS reports itself as a Mac; a Mac has no touch points.
  return /iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1);
}

export function support(): Support {
  if (typeof window === "undefined" || typeof navigator === "undefined") return "unsupported";
  const ok = !!navigator.serviceWorker && "PushManager" in window && "Notification" in window;
  if (ok) return "supported";
  // iOS and iPadOS offer web push only in a web app added to the Home Screen: Safari itself has no PushManager.
  return appleMobile() ? "home-screen-needed" : "unsupported";
}

/** The notification permission, or "unsupported" without Notification. Reading it never prompts. */
export function permission(): NotificationPermission | "unsupported" {
  return typeof Notification === "undefined" ? "unsupported" : Notification.permission;
}

export type Registration =
  | { status: "idle" }
  | { status: "registering" }
  | { status: "ready"; reg: ServiceWorkerRegistration }
  | { status: "failed"; reason: string };

// One object for "idle", so the snapshot useSyncExternalStore reads is stable until something changes.
const IDLE: Registration = { status: "idle" };
let state: { container: ServiceWorkerContainer | undefined; reg: Registration } = { container: undefined, reg: IDLE };
const listeners = new Set<() => void>();
const set = (container: ServiceWorkerContainer, reg: Registration) => {
  if (state.container !== container) return;
  state = { container, reg };
  listeners.forEach((l) => l());
};
const current = (): Registration => (typeof navigator !== "undefined" && state.container === navigator.serviceWorker ? state.reg : IDLE);

/**
 * Registers /sw.js (scope "/") once per page, and waits for it to be active: subscribe needs an active worker, and must
 * not wait for one inside the tap. The caller has checked that the server offers web push and support() is "supported".
 */
export function register(): void {
  const container = navigator.serviceWorker;
  if (!container) return;
  if (state.container === container && state.reg.status !== "idle" && state.reg.status !== "failed") return;
  state = { container, reg: { status: "registering" } };
  listeners.forEach((l) => l());
  container
    .register("/sw.js", { scope: "/" })
    .then(() => container.ready)
    .then(
      (reg) => set(container, { status: "ready", reg }),
      (e: unknown) => set(container, { status: "failed", reason: e instanceof Error ? e.name : "error" }),
    );
}

function subscribeStore(fn: () => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}
export function useRegistration(): Registration {
  return useSyncExternalStore(subscribeStore, current, current);
}

/**
 * Subscribes. Call it straight from the click handler, before any await: the browser may show its prompt only from the
 * person's own gesture (Apple asks for the call to be made immediately in the handler).
 */
export function subscribe(reg: ServiceWorkerRegistration, serverKey: string): Promise<PushSubscription> {
  const key = fromBase64url(serverKey);
  if (!key) return Promise.reject(new Error("the server's key is not base64url"));
  return reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
}

export function getSubscription(reg: ServiceWorkerRegistration): Promise<PushSubscription | null> {
  return reg.pushManager.getSubscription();
}

/** What the server stores of a subscription: its endpoint and its two keys, base64url. */
export function subscriptionParts(sub: PushSubscription): { endpoint: string; p256dh: string; auth: string } | undefined {
  const p256dh = sub.getKey("p256dh");
  const auth = sub.getKey("auth");
  if (!p256dh || !auth || typeof sub.endpoint !== "string") return undefined;
  return { endpoint: sub.endpoint, p256dh: toBase64url(p256dh), auth: toBase64url(auth) };
}

/** Whether the subscription was made with this server key; undefined when the browser does not say. */
export function madeWithKey(sub: PushSubscription, serverKey: string): boolean | undefined {
  const k = sub.options?.applicationServerKey;
  const want = fromBase64url(serverKey);
  if (!k || !want) return undefined;
  const have = new Uint8Array(k);
  return have.length === want.length && have.every((b, i) => b === want[i]);
}

export async function unsubscribe(sub: PushSubscription): Promise<void> {
  await sub.unsubscribe();
}

/** This page's subscription, whether or not this page registered the worker yet (sign-out). */
export async function existingSubscription(): Promise<PushSubscription | null> {
  if (support() !== "supported") return null;
  const r = current();
  const reg = r.status === "ready" ? r.reg : await navigator.serviceWorker.getRegistration("/");
  return reg ? reg.pushManager.getSubscription() : null;
}

/**
 * Asks the worker to close every approval notification whose request is no longer waiting (no closing push exists:
 * design section 2). The page never reads the notifications itself: in Chromium a page's read that overlaps a fresh
 * show can lose that notification for good, so the worker, which shows them, reads them. With no active worker, or an
 * older one that does not know the message, nothing happens.
 */
export function postWaiting(reg: ServiceWorkerRegistration, waiting: ReadonlySet<string>): void {
  try {
    reg.active?.postMessage({ type: CLOSE_STALE_MESSAGE, waiting: [...waiting] });
  } catch {
    /* a worker that went away takes no message: the stale notifications stay, as with no worker */
  }
}

/** Calls `open` when the worker asks this window to bring up the Approvals view (a tap on a notification). */
export function onOpenApprovals(open: () => void): () => void {
  const container = navigator.serviceWorker;
  if (!container) return () => undefined;
  const fn = (e: MessageEvent) => {
    const d: unknown = e.data;
    if (d && typeof d === "object" && (d as { type?: unknown }).type === OPEN_MESSAGE) open();
  };
  container.addEventListener("message", fn);
  container.startMessages();
  return () => container.removeEventListener("message", fn);
}
