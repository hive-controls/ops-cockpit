// The service worker's pure logic: it reads a push's payload strictly and writes the notification from fixed strings.
// A push carries data only, never text the server chose (internal/webpush payload.go): the only variable text a person
// can see is the machine id, which the operator fixed when issuing the machine's token, and it is shown after a fixed
// label, below a sentence that is complete without it. Nothing here imports the page's code, so the worker stays small.

/** The view a tap opens. A notification never approves or refuses anything: it only brings this view up. */
export const CLICK_TARGET = "/approvals";

/** What the worker posts to an open Cockpit window to bring up the Approvals view; the page navigates to CLICK_TARGET. */
export const OPEN_MESSAGE = "cockpit:open-approvals";

/** The fixed text of every notification (design section 2). */
export const TEXT = {
  approvalTitle: "Cockpit: approval waiting",
  approvalBody: "A machine asks you to approve a command. Open the Cockpit to read it.",
  testTitle: "Cockpit: notifications work",
  testBody: "This device will be told when a machine asks for approval.",
  unreadableTitle: "Cockpit",
  unreadableBody: "Open the Cockpit to check for requests.",
  machineLabel: "From machine: ",
  machineCut: " (shortened)",
} as const;

/** The receipt the worker sends once it has shown a notification (POST /v1/web-push/ack). */
export interface Receipt {
  sid: string;
  n: number;
  ack: string;
}

export type Payload =
  | { kind: "approval"; rid: string; exp: number; mid: string | undefined; midCut: boolean; receipt: Receipt }
  | { kind: "test"; receipt: Receipt }
  | { kind: "unreadable" };

const UNREADABLE: Payload = { kind: "unreadable" };
const HEX32 = /^[0-9a-f]{32}$/;
const ACK = /^[A-Za-z0-9_-]{22}$/;
const UTC_SECOND = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/;
// The server's machine id rule (auth.ValidMachineID), cut to 40 characters by the server before it is sent.
const MACHINE_ID = /^[A-Za-z0-9._:@+~-]{1,40}$/;
const APPROVAL_KEYS = new Set(["v", "kind", "rid", "exp", "sid", "n", "ack", "mid", "mid_cut"]);
const TEST_KEYS = new Set(["v", "kind", "sid", "n", "ack"]);

function receiptOf(o: Record<string, unknown>): Receipt | undefined {
  const { sid, n, ack } = o;
  if (typeof sid !== "string" || !HEX32.test(sid)) return undefined;
  if (typeof n !== "number" || !Number.isSafeInteger(n) || n < 1) return undefined;
  if (typeof ack !== "string" || !ACK.test(ack)) return undefined;
  return { sid, n, ack };
}

/** The machine id when it passes the server's rule; anything else makes the whole payload unreadable. */
export function validMachineId(v: unknown): v is string {
  return typeof v === "string" && MACHINE_ID.test(v) && v !== "." && v !== "..";
}

/**
 * Reads a push's payload. Anything but exactly the shape the server sends (version 1, a known kind, the known keys and
 * nothing else, each value of its own form) is "unreadable": the worker then shows the generic text and sends no
 * receipt, so the panel keeps saying the device has not confirmed a message.
 */
export function parsePayload(text: string | null | undefined): Payload {
  if (typeof text !== "string" || text.length === 0 || text.length > 4096) return UNREADABLE;
  let raw: unknown;
  try {
    raw = JSON.parse(text);
  } catch {
    return UNREADABLE;
  }
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return UNREADABLE;
  const o = raw as Record<string, unknown>;
  if (o.v !== 1) return UNREADABLE;
  const keys = Object.keys(o);
  const receipt = receiptOf(o);
  if (!receipt) return UNREADABLE;
  if (o.kind === "test") {
    return keys.every((k) => TEST_KEYS.has(k)) ? { kind: "test", receipt } : UNREADABLE;
  }
  if (o.kind !== "approval" || !keys.every((k) => APPROVAL_KEYS.has(k))) return UNREADABLE;
  if (typeof o.rid !== "string" || !HEX32.test(o.rid)) return UNREADABLE;
  if (typeof o.exp !== "string" || !UTC_SECOND.test(o.exp)) return UNREADABLE;
  const exp = Date.parse(o.exp);
  if (!Number.isFinite(exp)) return UNREADABLE;
  if ("mid" in o && !validMachineId(o.mid)) return UNREADABLE;
  // mid_cut is sent only as true, and only with a machine id.
  if ("mid_cut" in o && (o.mid_cut !== true || !("mid" in o))) return UNREADABLE;
  return { kind: "approval", rid: o.rid, exp, mid: o.mid as string | undefined, midCut: o.mid_cut === true, receipt };
}

/** A notification as the worker shows it: a title and options, all from fixed strings and the checked values. */
export interface Shown {
  title: string;
  options: { body: string; tag?: string; data: { kind: Payload["kind"]; rid?: string }; icon: string };
}

const ICON = "/icon-192.png";

/** The time of day in the device's own zone and language, as "14:32". */
export function clock(ms: number, locale?: string, timeZone?: string): string {
  return new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit", timeZone }).format(ms);
}

/**
 * The notification for a payload. The approval's sentence is complete on its own and comes first; the machine id, when
 * the server sent one, follows on a line of its own after a fixed label, so it can never read as the title or as the
 * start of an instruction. The notification's data holds the kind and the request id only, so the page can close the
 * notification once the request is no longer waiting; the worker itself keeps nothing.
 */
export function notificationFor(p: Payload, fmt: (ms: number) => string = (ms) => clock(ms)): Shown {
  switch (p.kind) {
    case "approval": {
      let body = `${TEXT.approvalBody} Expires at ${fmt(p.exp)}.`;
      if (p.mid !== undefined) body += `\n${TEXT.machineLabel}${p.mid}${p.midCut ? TEXT.machineCut : ""}`;
      return { title: TEXT.approvalTitle, options: { body, tag: `approval:${p.rid}`, data: { kind: "approval", rid: p.rid }, icon: ICON } };
    }
    case "test":
      return { title: TEXT.testTitle, options: { body: TEXT.testBody, tag: "cockpit:test", data: { kind: "test" }, icon: ICON } };
    default:
      return { title: TEXT.unreadableTitle, options: { body: TEXT.unreadableBody, data: { kind: "unreadable" }, icon: ICON } };
  }
}

/** The window a tap brings up: the focused Cockpit window, else a visible one, else the first. */
export function pickWindow<T extends { focused: boolean; visibilityState: string }>(windows: readonly T[]): T | undefined {
  return windows.find((w) => w.focused) ?? windows.find((w) => w.visibilityState === "visible") ?? windows[0];
}

/** The request id an approval notification was shown for (from its own data), or undefined for any other notification. */
export function approvalIdOf(data: unknown): string | undefined {
  if (!data || typeof data !== "object") return undefined;
  const d = data as { kind?: unknown; rid?: unknown };
  return d.kind === "approval" && typeof d.rid === "string" && HEX32.test(d.rid) ? d.rid : undefined;
}

/**
 * What the page posts to the worker, with the request ids its pending list holds: the worker then closes every approval
 * notification whose request is not among them (no closing push exists: design section 2). The page never reads the
 * notifications itself: in Chromium a page's read that overlaps a fresh show can lose that notification for good.
 */
export const CLOSE_STALE_MESSAGE = "cockpit:close-stale";

/**
 * What a page posts, with a MessagePort, to learn what the worker has shown: the reply on that port is
 * `{ type: LIST_MESSAGE, shown }`, the tag, title and body of each (what a page of this origin could read itself), or
 * `shown: null` when they could not be read.
 */
export const LIST_MESSAGE = "cockpit:list-notifications";

/** A list message: exactly `{ type: LIST_MESSAGE }`. */
export function isListMessage(data: unknown): boolean {
  return !!data && typeof data === "object" && !Array.isArray(data) && Object.keys(data).length === 1 && (data as { type?: unknown }).type === LIST_MESSAGE;
}

/** The most ids one message may carry: the page's pending list is one page of at most ApprovalListMaxLimit (a test pins it). */
export const MAX_WAITING = 100;

/**
 * Reads a close-stale message, which any page of this origin could have sent: exactly `{ type, waiting }`, the known
 * type, and an array of at most MAX_WAITING request ids of the server's form. Anything else is undefined (ignored).
 */
export function waitingOf(data: unknown): ReadonlySet<string> | undefined {
  if (!data || typeof data !== "object" || Array.isArray(data)) return undefined;
  const keys = Object.keys(data);
  if (keys.length !== 2 || !keys.includes("type") || !keys.includes("waiting")) return undefined;
  const { type, waiting } = data as { type: unknown; waiting: unknown };
  if (type !== CLOSE_STALE_MESSAGE || !Array.isArray(waiting) || waiting.length > MAX_WAITING) return undefined;
  const ids = new Set<string>();
  for (let i = 0; i < waiting.length; i++) {
    const id: unknown = waiting[i];
    if (typeof id !== "string" || !HEX32.test(id)) return undefined;
    ids.add(id);
  }
  return ids;
}

/** Closes every approval notification whose request is not waiting, and keeps every other notification. */
export function closeStale(shown: readonly { readonly data: unknown; close(): void }[], waiting: ReadonlySet<string>): number {
  let closed = 0;
  for (const n of shown) {
    const rid = approvalIdOf(n.data);
    if (rid !== undefined && !waiting.has(rid)) {
      n.close();
      closed++;
    }
  }
  return closed;
}
