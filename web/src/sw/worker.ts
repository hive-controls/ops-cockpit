// The service worker's handlers (design sections 1.5, 2 and 3.6), given the worker's global scope so a test can hand
// them a fake one. There is deliberately no `fetch` handler: the worker never sees a page or an API request. It keeps
// nothing: no cache, no storage, no copy of a payload.
import parity from "../parity.json";
import { CLICK_TARGET, LIST_MESSAGE, OPEN_MESSAGE, closeStale, isListMessage, notificationFor, parsePayload, pickWindow, waitingOf, type Receipt } from "./logic";

// The worker's slice of the service worker types (the page's TypeScript program has the DOM's, not the worker's).
export interface SwWindow {
  readonly url: string;
  readonly focused: boolean;
  readonly visibilityState: string;
  focus(): Promise<unknown>;
  postMessage(message: unknown): void;
}
export interface SwNotification {
  close(): void;
}
export interface SwShown extends SwNotification {
  readonly data: unknown;
  readonly tag: string;
  readonly title: string;
  readonly body: string;
}
export interface SwExtendable {
  waitUntil(p: Promise<unknown>): void;
}
export interface SwPushEvent extends SwExtendable {
  readonly data: { text(): string } | null;
}
export interface SwClickEvent extends SwExtendable {
  readonly notification: SwNotification;
}
export interface SwPort {
  postMessage(message: unknown): void;
}
export interface SwMessageEvent extends SwExtendable {
  readonly data: unknown;
  readonly ports: readonly SwPort[];
}
export interface SwScope {
  readonly registration: {
    showNotification(title: string, options: object): Promise<void>;
    getNotifications(): Promise<readonly SwShown[]>;
  };
  readonly clients: {
    matchAll(options: { type: "window"; includeUncontrolled: boolean }): Promise<readonly SwWindow[]>;
    openWindow(url: string): Promise<unknown>;
  };
  skipWaiting(): Promise<void>;
  fetch(input: string, init: RequestInit): Promise<unknown>;
  addEventListener(type: "install", fn: (e: SwExtendable) => void): void;
  addEventListener(type: "push", fn: (e: SwPushEvent) => void): void;
  addEventListener(type: "notificationclick", fn: (e: SwClickEvent) => void): void;
  addEventListener(type: "message", fn: (e: SwMessageEvent) => void): void;
}

/** The route of a parity.json row, by its action id: the worker cannot load the page's http module (it pulls in React). */
export function routeOf(action: "webpush.ack"): { method: string; route: string } {
  const row = parity.actions.find((r) => r.action_id === action);
  if (!row) throw new Error(`no parity.json row ${action}`);
  return { method: row.method, route: row.route };
}

function textOf(e: SwPushEvent): string | null {
  try {
    return e.data ? e.data.text() : null;
  } catch {
    return null;
  }
}

/** Sends the receipt. Its answer is always 204, and a failure only leaves the device's state at "armed". */
export async function sendReceipt(scope: SwScope, r: Receipt): Promise<void> {
  const { method, route } = routeOf("webpush.ack");
  try {
    await scope.fetch(route, {
      method,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ sid: r.sid, n: r.n, ack: r.ack }),
      credentials: "omit",
      cache: "no-store",
    });
  } catch {
    /* offline or refused: the panel keeps saying the device has not confirmed it */
  }
}

/**
 * One queue for every notification operation the worker does: a show, a read, a close. In Chromium a read
 * (getNotifications) that overlaps a show still in progress can lose the new notification for good, from a page or from
 * this worker alike, so each operation starts only once the one before it has settled, and a page never reads itself.
 */
export type Queue = <T>(op: () => Promise<T>) => Promise<T>;

export function serialQueue(): Queue {
  let tail: Promise<unknown> = Promise.resolve();
  return <T>(op: () => Promise<T>) => {
    const run = tail.then(op);
    tail = run.then(
      () => undefined,
      () => undefined,
    );
    return run;
  };
}

/** On a push: show the notification first, then confirm it. The notification never waits for the receipt. */
export async function onPush(scope: SwScope, queue: Queue, text: string | null): Promise<void> {
  const p = parsePayload(text);
  const n = notificationFor(p);
  await queue(() => scope.registration.showNotification(n.title, n.options));
  if (p.kind !== "unreadable") await sendReceipt(scope, p.receipt);
}

/** On a tap: close it, then bring up the Approvals view in a Cockpit window, or open one. Nothing else. */
export async function onClick(scope: SwScope, queue: Queue, notification: SwNotification): Promise<void> {
  await queue(async () => notification.close());
  const windows = await scope.clients.matchAll({ type: "window", includeUncontrolled: true });
  const w = pickWindow(windows);
  if (w) {
    try {
      await w.focus();
    } catch {
      /* the browser may refuse focus; the message still brings the view up */
    }
    w.postMessage({ type: OPEN_MESSAGE });
    return;
  }
  await scope.clients.openWindow(CLICK_TARGET);
}

/**
 * On a page's message: close-stale closes the approval notifications of requests no longer waiting; list answers on the
 * port it came with. Both run in the queue. Any other message is ignored, and so is a failure: nothing is thrown back.
 */
export async function onMessage(scope: SwScope, queue: Queue, data: unknown, ports: readonly SwPort[]): Promise<void> {
  const waiting = waitingOf(data);
  if (waiting) {
    await queue(async () => closeStale(await scope.registration.getNotifications(), waiting)).catch(() => undefined);
    return;
  }
  if (!isListMessage(data) || ports.length !== 1) return;
  const shown = await queue(async () => (await scope.registration.getNotifications()).map((n) => ({ tag: n.tag, title: n.title, body: n.body }))).catch(() => null);
  ports[0]!.postMessage({ type: LIST_MESSAGE, shown });
}

export function attach(scope: SwScope): void {
  const queue = serialQueue();
  // A new worker takes over at once: it holds no state an old one would need to finish.
  scope.addEventListener("install", (e) => e.waitUntil(scope.skipWaiting()));
  scope.addEventListener("push", (e) => e.waitUntil(onPush(scope, queue, textOf(e))));
  scope.addEventListener("notificationclick", (e) => e.waitUntil(onClick(scope, queue, e.notification)));
  scope.addEventListener("message", (e) => e.waitUntil(onMessage(scope, queue, e.data, e.ports ?? [])));
}
