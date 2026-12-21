// The Notifications panel's state for THIS device (design section 7), as a pure function of what the page saw: the
// server's answer to GET key, the browser's support and permission, the worker, this browser's subscription and the
// server's record of it. The panel never claims more than it saw: a stored subscription is "armed" only once the push
// service accepted a message, and "live" only once the device confirmed one.
import type { PushDevice } from "../api/webpush";
import type { Support } from "./browser";

export type Action = "turn-on" | "test" | "turn-off";

export type PanelState =
  | { kind: "loading" }
  | { kind: "server-off" }
  | { kind: "key-error" }
  | { kind: "home-screen-needed" }
  | { kind: "unsupported" }
  | { kind: "worker-failed" }
  | { kind: "denied" }
  | { kind: "off" }
  | { kind: "key-changed" }
  | { kind: "checking" }
  | { kind: "not-stored" }
  | { kind: "gone" }
  | { kind: "failed"; at: string; failure: string }
  | { kind: "waiting" }
  | { kind: "armed"; at: string }
  | { kind: "live"; at: string }
  | { kind: "unknown-state" };

export interface PanelInput {
  key: "loading" | "off" | "error" | "ready";
  support: Support;
  worker: "idle" | "registering" | "ready" | "failed";
  permission: NotificationPermission | "unsupported";
  /** This browser's subscription: not read yet, none, or one (made with the server's current key or not). */
  subscription: "loading" | "none" | "present";
  keyChanged: boolean;
  /** The server's record of this browser's subscription, once the page sent it (PUT) or read the device list. */
  device: PushDevice | undefined;
  /** The PUT failed: the browser holds a subscription the server did not store. */
  storeFailed: boolean;
  /** The server's device list, read after the PUT, no longer holds this device (Remove elsewhere, or forget). */
  gone: boolean;
}

export function panelState(i: PanelInput): PanelState {
  if (i.key === "loading") return { kind: "loading" };
  if (i.key === "off") return { kind: "server-off" };
  if (i.key === "error") return { kind: "key-error" };
  if (i.support !== "supported") return { kind: i.support };
  if (i.permission === "denied") return { kind: "denied" };
  if (i.worker === "failed") return { kind: "worker-failed" };
  if (i.worker !== "ready" || i.subscription === "loading") return { kind: "loading" };
  if (i.keyChanged && i.subscription === "none") return { kind: "key-changed" };
  if (i.subscription === "none") return { kind: "off" };
  if (i.gone) return { kind: "gone" };
  if (!i.device) return i.storeFailed ? { kind: "not-stored" } : { kind: "checking" };
  const d = i.device;
  switch (d.state) {
    case "live":
      return { kind: "live", at: d.last_delivered_at };
    case "armed":
      return { kind: "armed", at: d.last_accepted_at };
    case "present-inert":
      return d.last_failure ? { kind: "failed", at: d.last_attempt_at, failure: d.last_failure } : { kind: "waiting" };
    default:
      return { kind: "unknown-state" };
  }
}

/** The failure kinds of the server's last send, in words. */
export const FAILURE_WORDS: Record<string, string> = {
  unreachable: "the push service could not be reached",
  refused: "the push service refused it",
  auth: "the push service did not accept this server's key",
  "too-large": "the push service said it was too large",
  "rate-limited": "the push service asked this server to send less often",
};
export const failureWords = (f: string) => FAILURE_WORDS[f] ?? "a failure this page does not know";

/** " at 14:02", or nothing when the server sent no time. */
const at = (iso: string, fmt: (iso: string) => string | undefined) => {
  const t = iso ? fmt(iso) : undefined;
  return t ? ` at ${t}` : "";
};

/** The sentence the panel shows for a state, and the buttons it offers. */
export function panelText(s: PanelState, fmt: (iso: string) => string | undefined): { text: string; actions: Action[] } {
  switch (s.kind) {
    case "loading":
      return { text: "Checking notifications on this device…", actions: [] };
    case "server-off":
      return { text: "This server does not send notifications.", actions: [] };
    case "key-error":
      return { text: "The server's notification key could not be read, so notifications cannot be turned on now.", actions: [] };
    case "home-screen-needed":
      return { text: "Add the Cockpit to your Home Screen, open it from there, sign in, then turn notifications on here.", actions: [] };
    case "unsupported":
      return { text: "This browser cannot get notifications.", actions: [] };
    case "worker-failed":
      return { text: "The page's notification worker did not start. Reload the page to try again.", actions: [] };
    case "denied":
      return { text: "Notifications are blocked for this site in the browser's settings.", actions: [] };
    case "off":
      return { text: "Notifications are off on this device.", actions: ["turn-on"] };
    case "key-changed":
      return { text: "The server's key changed. Turn notifications on again.", actions: ["turn-on"] };
    case "checking":
      return { text: "Checking this device with the server…", actions: [] };
    case "not-stored":
      return { text: "This browser is subscribed, but the server did not store it.", actions: ["turn-on", "turn-off"] };
    case "gone":
      return { text: "The server no longer holds this device. Turn notifications on again.", actions: ["turn-on", "turn-off"] };
    case "failed":
      return { text: `The last notification to this device failed${at(s.at, fmt)}: ${failureWords(s.failure)}.`, actions: ["test", "turn-off"] };
    case "waiting":
      return { text: "On. No notification has reached this device yet.", actions: ["test", "turn-off"] };
    case "armed":
      return { text: `On. The push service accepted the last notification${at(s.at, fmt)}. This device has not confirmed it yet.`, actions: ["test", "turn-off"] };
    case "live":
      return { text: `On. The last notification arrived${at(s.at, fmt)}.`, actions: ["test", "turn-off"] };
    case "unknown-state":
      return { text: "The server reports a state this page does not know for this device.", actions: ["turn-off"] };
  }
}

/** One other device's state, in words: never by colour alone. */
export function deviceWords(d: PushDevice, fmt: (iso: string) => string | undefined): string {
  switch (d.state) {
    case "live":
      return `Working: the last notification arrived${at(d.last_delivered_at, fmt)}`;
    case "armed":
      return `Sent: the push service accepted it${at(d.last_accepted_at, fmt)}, not confirmed yet`;
    case "present-inert":
      return d.last_failure ? `Failing: ${failureWords(d.last_failure)}${at(d.last_attempt_at, fmt)}` : "Nothing has arrived yet";
    default:
      return "State not reported";
  }
}
