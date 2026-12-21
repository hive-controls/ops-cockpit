// The panel's state for this device (design section 7): every row of the table, and that the panel never claims more
// than it saw.
import { describe, expect, it } from "vitest";
import type { PushDevice } from "../api/webpush";
import { deviceWords, panelState, panelText, type PanelInput } from "./model";

const device = (over: Partial<PushDevice> = {}): PushDevice => ({
  id: "0123456789abcdef0123456789abcdef",
  host: "push.example.com",
  key_id: "0a1b2c3d",
  created_at: "2026-12-21T09:00:00Z",
  state: "present-inert",
  last_attempt_at: "",
  last_failure: "",
  last_accepted_at: "",
  last_delivered_at: "",
  ...over,
});
const base: PanelInput = { key: "ready", support: "supported", worker: "ready", permission: "default", subscription: "present", keyChanged: false, device: device(), storeFailed: false, gone: false };
const fmt = (iso: string) => (iso === "2026-12-21T14:02:00Z" ? "14:02" : undefined);
const T = "2026-12-21T14:02:00Z";
const say = (i: Partial<PanelInput>) => panelText(panelState({ ...base, ...i }), fmt);

describe("panelState and panelText", () => {
  it.each<[string, Partial<PanelInput>, string, string[]]>([
    ["the server is off (GET key 404)", { key: "off" }, "This server does not send notifications.", []],
    ["an iPhone outside a Home Screen app", { support: "home-screen-needed" }, "Add the Cockpit to your Home Screen, open it from there, sign in, then turn notifications on here.", []],
    ["a browser with no push", { support: "unsupported" }, "This browser cannot get notifications.", []],
    ["notifications blocked", { permission: "denied" }, "Notifications are blocked for this site in the browser's settings.", []],
    ["no subscription", { subscription: "none", device: undefined }, "Notifications are off on this device.", ["turn-on"]],
    ["the key changed", { subscription: "none", device: undefined, keyChanged: true }, "The server's key changed. Turn notifications on again.", ["turn-on"]],
    ["the last send failed", { device: device({ last_failure: "unreachable", last_attempt_at: T }) }, "The last notification to this device failed at 14:02: the push service could not be reached.", ["test", "turn-off"]],
    ["armed", { device: device({ state: "armed", last_accepted_at: T }) }, "On. The push service accepted the last notification at 14:02. This device has not confirmed it yet.", ["test", "turn-off"]],
    ["live", { device: device({ state: "live", last_delivered_at: T }) }, "On. The last notification arrived at 14:02.", ["test", "turn-off"]],
    ["stored, nothing sent yet (a 201 without a test push)", {}, "On. No notification has reached this device yet.", ["test", "turn-off"]],
    ["the server did not store it", { device: undefined, storeFailed: true }, "This browser is subscribed, but the server did not store it.", ["turn-on", "turn-off"]],
    ["removed elsewhere", { gone: true }, "The server no longer holds this device. Turn notifications on again.", ["turn-on", "turn-off"]],
    ["the worker did not start", { worker: "failed" }, "The page's notification worker did not start. Reload the page to try again.", []],
    ["the key could not be read", { key: "error" }, "The server's notification key could not be read, so notifications cannot be turned on now.", []],
  ])("%s", (_name, input, text, actions) => {
    expect(say(input)).toEqual({ text, actions });
  });

  it("each failure kind has its own words", () => {
    const words = ["unreachable", "refused", "auth", "too-large", "rate-limited", "something-new"].map((f) => say({ device: device({ last_failure: f, last_attempt_at: T }) }).text);
    expect(words).toEqual([
      "The last notification to this device failed at 14:02: the push service could not be reached.",
      "The last notification to this device failed at 14:02: the push service refused it.",
      "The last notification to this device failed at 14:02: the push service did not accept this server's key.",
      "The last notification to this device failed at 14:02: the push service said it was too large.",
      "The last notification to this device failed at 14:02: the push service asked this server to send less often.",
      "The last notification to this device failed at 14:02: a failure this page does not know.",
    ]);
  });

  it("never reads live or armed from anything but the server's state for this device", () => {
    // A stored subscription with times but state present-inert is not on: the server's state decides.
    expect(panelState({ ...base, device: device({ last_delivered_at: T, last_accepted_at: T }) }).kind).toBe("waiting");
    expect(panelState({ ...base, device: device({ state: "armed" }) }).kind).toBe("armed");
    expect(panelState({ ...base, device: device({ state: "live" }) }).kind).toBe("live");
    expect(panelState({ ...base, device: device({ state: "enabled" }) }).kind).toBe("unknown-state");
    expect(panelState({ ...base, device: undefined }).kind).toBe("checking");
  });

  it("checks in order: the server, the browser, the permission, the worker, then this device", () => {
    expect(panelState({ ...base, key: "off", support: "unsupported", permission: "denied" }).kind).toBe("server-off");
    expect(panelState({ ...base, support: "home-screen-needed", permission: "unsupported" }).kind).toBe("home-screen-needed");
    expect(panelState({ ...base, permission: "denied", worker: "failed" }).kind).toBe("denied");
    expect(panelState({ ...base, key: "loading" }).kind).toBe("loading");
    expect(panelState({ ...base, worker: "registering" }).kind).toBe("loading");
    expect(panelState({ ...base, subscription: "loading" }).kind).toBe("loading");
  });

  it("leaves the time out when the server sent none", () => {
    expect(say({ device: device({ state: "live" }) }).text).toBe("On. The last notification arrived.");
  });
});

describe("deviceWords", () => {
  it.each<[Partial<PushDevice>, string]>([
    [{ state: "live", last_delivered_at: T }, "Working: the last notification arrived at 14:02"],
    [{ state: "armed", last_accepted_at: T }, "Sent: the push service accepted it at 14:02, not confirmed yet"],
    [{ state: "present-inert", last_failure: "refused", last_attempt_at: T }, "Failing: the push service refused it at 14:02"],
    [{ state: "present-inert" }, "Nothing has arrived yet"],
    [{ state: "" }, "State not reported"],
  ])("%j", (over, words) => {
    expect(deviceWords(device(over), fmt)).toBe(words);
  });
});
