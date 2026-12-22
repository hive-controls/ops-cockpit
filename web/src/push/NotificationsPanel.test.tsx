// The Notifications panel in the real app shell, over the real push/browser.ts with the browser's push parts replaced by
// a double (tests/fakePush.ts) and the server mocked: no prompt on load, subscribe straight from the tap, the states the
// server reports, the test push's limits, turning off, Remove, the stale notifications, the tap's navigation, removal at
// sign-out and the /approvals redirect.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, mockNetwork, type Call, type Reply } from "../../tests/network";
import { FULL_META, metaWith } from "../../tests/fixtures";
import { renderApp } from "../../tests/render";
import { exampleApproval } from "../../tests/approvalsFixtures";
import { AUTH, installFakePush, P256DH, type FakePushOptions } from "../../tests/fakePush";
import type { PushDevice } from "../api/webpush";
import type { Approval } from "../generated/cockpitapi";
import { CLOSE_STALE_MESSAGE, OPEN_MESSAGE } from "../sw/logic";

const META = metaWith([...(FULL_META.capabilities ?? []), "approvals"]);
const b64u = (b: Uint8Array) => btoa(String.fromCharCode(...b)).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
const SERVER_KEY = b64u(new Uint8Array(65).map((_, i) => (i === 0 ? 4 : i)));
const OTHER_KEY = b64u(new Uint8Array(65).map((_, i) => (i === 0 ? 4 : 200 - i)));
const KEY_ID = "0a1b2c3d";
const ID = (c: string) => c.repeat(32);

const dev = (over: Partial<PushDevice> = {}): PushDevice => ({
  id: ID("a"),
  host: "push.invalid",
  key_id: KEY_ID,
  created_at: "2026-12-21T09:00:00Z",
  state: "present-inert",
  last_attempt_at: "",
  last_failure: "",
  last_accepted_at: "",
  last_delivered_at: "",
  ...over,
});

interface ServerOpts {
  off?: boolean;
  approvals?: Approval[];
  others?: PushDevice[];
  /** What the server makes of a new subscription. */
  stored?: Partial<PushDevice>;
  put?: Reply;
  test?: Reply;
  meta?: unknown;
  /** The pending list cannot be read. */
  approvalsFail?: boolean;
}

/** A fake server: meta with approvals, the approvals lists, and the web push routes over an in-memory device table. */
function server(o: ServerOpts = {}) {
  const table = new Map<string, PushDevice>((o.others ?? []).map((d) => [d.id, d]));
  let next = 0;
  const net = mockNetwork(
    {
      "GET /v1/meta": { json: o.meta ?? META },
      "GET /v1/fleet/nodes": { json: { nodes: [] } },
      "GET /v1/fleet-events/stream": { status: 404 },
      "GET /v1/web-push/key": o.off ? { status: 404, json: { error: "not found" } } : { json: { public_key: SERVER_KEY, key_id: KEY_ID } },
      "PUT /v1/web-push/subscription": (c: Call) => {
        if (o.put) return o.put;
        const body = JSON.parse(c.body!) as { endpoint: string; replaces?: string };
        if (body.replaces) table.delete(body.replaces);
        const id = ID("abcdef0123"[next++ % 10]!);
        const d = dev({ id, ...o.stored });
        table.set(id, d);
        return { status: 201, json: d };
      },
      "POST /v1/web-push/devices": () => ({ json: { devices: [...table.values()] } }),
      "DELETE /v1/session": { status: 204 },
    },
    (c) => {
      const path = c.url.split("?")[0]!;
      if (c.method === "GET" && path === "/v1/approvals") {
        if (o.approvalsFail) return { status: 500, json: { error: "the store could not be read" } };
        const st = new URL(c.url, "http://x").searchParams.get("state");
        return { json: { approvals: (o.approvals ?? []).filter((a) => (st === "pending" ? a.state === "pending" : a.state !== "pending")) } };
      }
      const t = /^\/v1\/web-push\/subscription\/([0-9a-f]{32})\/test$/.exec(path);
      if (c.method === "POST" && t) return o.test ?? (table.has(t[1]!) ? { status: 202, json: { ...table.get(t[1]!)!, last_attempt_at: "2026-12-21T09:01:00Z" } } : { status: 404, json: { error: "not found" } });
      const d = /^\/v1\/web-push\/subscription\/([0-9a-f]{32})$/.exec(path);
      if (c.method === "DELETE" && d) return table.delete(d[1]!) ? { status: 204 } : { status: 404, json: { error: "not found" } };
      return undefined;
    },
  );
  return { net, table };
}

const pushCalls = (calls: Call[]) => calls.filter((c) => c.url.startsWith("/v1/web-push/")).map((c) => `${c.method} ${c.url}`);
const stateLine = () => document.querySelector<HTMLElement>("[data-push-state]")!;
const panel = () => screen.getByRole("region", { name: "Notifications" });
async function showsState(kind: string, text?: string) {
  await waitFor(() => expect(stateLine().dataset.pushState).toBe(kind), { timeout: 3000 });
  if (text !== undefined) expect(stateLine()).toHaveTextContent(text);
}

let push: ReturnType<typeof installFakePush> | undefined;
const fake = (o: FakePushOptions = {}) => (push = installFakePush(o));
beforeEach(() => {
  FakeEventSource.reset();
});
afterEach(() => {
  push?.restore();
  push = undefined;
  vi.unstubAllGlobals();
  window.localStorage.clear();
});

describe("on load", () => {
  it("registers the worker, never prompts and never subscribes: the panel says notifications are off", async () => {
    const p = fake();
    const { net } = server();
    renderApp("/approvals");
    await showsState("off", "Notifications are off on this device.");
    expect(p.container.register).toHaveBeenCalledWith("/sw.js", { scope: "/" });
    expect(p.requestPermission).not.toHaveBeenCalled();
    expect(p.pushManager.subscribe).not.toHaveBeenCalled();
    expect(within(panel()).getByRole("button", { name: "Turn on notifications" })).toBeEnabled();
    expect(pushCalls(net.calls)).not.toContain("PUT /v1/web-push/subscription");
  });

  it("registers the worker from any view of the shell, with no prompt", async () => {
    const p = fake();
    server();
    renderApp("/fleet");
    await waitFor(() => expect(p.container.register).toHaveBeenCalledOnce());
    expect(p.events).toEqual(["register"]);
  });

  it("without the server's key (404) says so and registers nothing", async () => {
    const p = fake();
    server({ off: true });
    renderApp("/approvals");
    await showsState("server-off", "This server does not send notifications.");
    expect(p.container.register).not.toHaveBeenCalled();
    expect(within(panel()).queryAllByRole("button")).toEqual([]);
  });

  it("on an iPhone outside a Home Screen app, gives the steps; on a browser without push, says it cannot", async () => {
    fake({ iphoneSafari: true });
    server();
    const first = renderApp("/approvals");
    await showsState("home-screen-needed", "Add the Cockpit to your Home Screen, open it from there, sign in, then turn notifications on here.");
    first.unmount();
    push!.restore();
    fake({ noPush: true });
    renderApp("/approvals");
    await showsState("unsupported", "This browser cannot get notifications.");
  });

  it("when notifications are blocked, says so and offers no button", async () => {
    fake({ permission: "denied" });
    server();
    renderApp("/approvals");
    await showsState("denied", "Notifications are blocked for this site in the browser's settings.");
    expect(within(panel()).queryByRole("button", { name: /Turn on/ })).toBeNull();
  });

  it("sends an existing subscription again, naming the id it had, and shows the server's state", async () => {
    window.localStorage.setItem("cockpit.webpush.device", ID("9"));
    const p = fake({ existingKey: SERVER_KEY, permission: "granted" });
    const { net } = server({ stored: { state: "live", last_delivered_at: "2026-12-21T09:02:00Z" } });
    renderApp("/approvals");
    await showsState("live", "On. The last notification arrived at");
    const put = net.calls.find((c) => c.method === "PUT")!;
    expect(JSON.parse(put.body!)).toEqual({ endpoint: p.subscription!.endpoint, p256dh: b64u(P256DH), auth: b64u(AUTH), key_id: KEY_ID, replaces: ID("9") });
    expect(window.localStorage.getItem("cockpit.webpush.device")).toBe(ID("a"));
    expect(p.requestPermission).not.toHaveBeenCalled();
  });

  it("drops a subscription made with another server key and asks for one tap, sending nothing", async () => {
    const p = fake({ existingKey: OTHER_KEY, permission: "granted" });
    const old = p.subscription!;
    const { net } = server();
    renderApp("/approvals");
    await showsState("key-changed", "The server's key changed. Turn notifications on again.");
    expect(old.unsubscribe).toHaveBeenCalledOnce();
    expect(pushCalls(net.calls)).not.toContain("PUT /v1/web-push/subscription");
  });

  it("a 409 for the key id is the same: dropped, and one tap asked for", async () => {
    const p = fake({ existingKey: SERVER_KEY, permission: "granted" });
    const old = p.subscription!;
    server({ put: { status: 409, json: { error: "key_id: the subscription was made with another server key" } } });
    renderApp("/approvals");
    await showsState("key-changed");
    expect(old.unsubscribe).toHaveBeenCalledOnce();
  });
});

describe("turning on", () => {
  it("subscribes inside the tap itself, stores the subscription and shows what the server reports (no test push assumed)", async () => {
    const p = fake();
    const { net } = server();
    renderApp("/approvals");
    await showsState("off");
    const button = within(panel()).getByRole("button", { name: "Turn on notifications" });
    fireEvent.click(button);
    // Synchronously, in the click: no await came before it.
    expect(p.pushManager.subscribe).toHaveBeenCalledOnce();
    expect(p.inGesture).toEqual([true]);
    const opts = p.pushManager.subscribe.mock.calls[0]![0];
    expect(opts.userVisibleOnly).toBe(true);
    expect(b64u(new Uint8Array(opts.applicationServerKey))).toBe(SERVER_KEY);
    await showsState("waiting", "On. No notification has reached this device yet.");
    expect(p.requestPermission).not.toHaveBeenCalled(); // subscribe asks the browser itself
    const put = net.calls.find((c) => c.method === "PUT")!;
    expect(JSON.parse(put.body!)).toEqual({ endpoint: "https://push.invalid/send/1", p256dh: b64u(P256DH), auth: b64u(AUTH), key_id: KEY_ID });
    await waitFor(() => expect(stateLine()).toHaveFocus());
    expect(within(panel()).getByRole("button", { name: "Send a test" })).toBeInTheDocument();
    expect(within(panel()).getByRole("button", { name: "Turn off on this device" })).toBeInTheDocument();
  });

  it("a person who refuses the browser's prompt sees the blocked text and nothing is sent", async () => {
    fake({ subscribeFails: "NotAllowedError", deniedOnFail: true });
    const { net } = server();
    renderApp("/approvals");
    await showsState("off");
    await userEvent.click(within(panel()).getByRole("button", { name: "Turn on notifications" }));
    await showsState("denied", "Notifications are blocked for this site in the browser's settings.");
    expect(pushCalls(net.calls)).not.toContain("PUT /v1/web-push/subscription");
  });

  it("the server's 10-device limit is said in words and the browser stays subscribed for a retry", async () => {
    fake();
    server({ put: { status: 409, json: { error: "this server holds 10 devices", hint: "remove a device first" } } });
    renderApp("/approvals");
    await showsState("off");
    await userEvent.click(within(panel()).getByRole("button", { name: "Turn on notifications" }));
    await showsState("not-stored", "This browser is subscribed, but the server did not store it.");
    expect(within(panel()).getByRole("status")).toHaveTextContent("The server did not store this browser's subscription: the server answered 409: this server holds 10 devices.");
  });
});

describe("the states the server reports", () => {
  it.each<[Partial<PushDevice>, string, string]>([
    [{ state: "present-inert", last_failure: "unreachable", last_attempt_at: "2026-12-21T09:01:00Z" }, "failed", "the push service could not be reached."],
    [{ state: "armed", last_accepted_at: "2026-12-21T09:01:00Z" }, "armed", "This device has not confirmed it yet."],
    [{ state: "live", last_delivered_at: "2026-12-21T09:01:00Z" }, "live", "On. The last notification arrived at"],
  ])("%j", async (stored, kind, text) => {
    fake({ existingKey: SERVER_KEY, permission: "granted" });
    server({ stored });
    renderApp("/approvals");
    await showsState(kind, text);
  });
});

describe("Send a test", () => {
  async function ready(o: ServerOpts = {}) {
    fake({ existingKey: SERVER_KEY, permission: "granted" });
    const s = server(o);
    renderApp("/approvals");
    await showsState("waiting");
    return { ...s, button: () => within(panel()).getByRole("button", { name: /Send a test|Sending/ }) };
  }

  it("asks the server for a test push to this device, then waits 30 seconds before offering it again", async () => {
    const { net, button } = await ready();
    await userEvent.click(button());
    await waitFor(() => expect(within(panel()).getByRole("status")).toHaveTextContent("The server queued a test notification. What happened to it appears above."));
    expect(pushCalls(net.calls)).toContain(`POST /v1/web-push/subscription/${ID("a")}/test`);
    expect(net.calls.find((c) => c.url.endsWith("/test"))!.body).toBe("{}");
    expect(button()).toBeDisabled();
  });

  it("a 429 (per device or for the whole server) is one sentence with the wait, and the button waits that long", async () => {
    const { button } = await ready({ test: { status: 429, json: { error: "this server sends at most 10 test pushes a minute" }, headers: { "Retry-After": "12" } } });
    await userEvent.click(button());
    await waitFor(() => expect(within(panel()).getByRole("status")).toHaveTextContent("No test can be sent now. Try again in 12 seconds."));
    expect(button()).toBeDisabled();
  });

  it("a 503 says the queue is full", async () => {
    const { button } = await ready({ test: { status: 503, json: { error: "the push queue is full" }, headers: { "Retry-After": "5" } } });
    await userEvent.click(button());
    await waitFor(() => expect(within(panel()).getByRole("status")).toHaveTextContent("The server's push queue is full. Try again in 5 seconds."));
  });
});

describe("turning off and removing", () => {
  it("Turn off removes the device on the server first, then unsubscribes the browser", async () => {
    const p = fake({ existingKey: SERVER_KEY, permission: "granted" });
    const { net, table } = server();
    renderApp("/approvals");
    await showsState("waiting");
    const atDelete: string[][] = [];
    net.set(`DELETE /v1/web-push/subscription/${ID("a")}`, () => {
      atDelete.push([...p.events]);
      table.delete(ID("a"));
      return { status: 204 };
    });
    await userEvent.click(within(panel()).getByRole("button", { name: "Turn off on this device" }));
    await waitFor(() => expect(atDelete).toHaveLength(1));
    expect(atDelete[0]).not.toContain("unsubscribe"); // the server forgets it while the browser still holds it
    await showsState("off", "Notifications are off on this device.");
    expect(pushCalls(net.calls)).toContain(`DELETE /v1/web-push/subscription/${ID("a")}`);
    expect(p.events.slice(-1)).toEqual(["unsubscribe"]);
    expect(table.size).toBe(0);
    expect(window.localStorage.getItem("cockpit.webpush.device")).toBeNull();
    await waitFor(() => expect(stateLine()).toHaveFocus());
  });

  it("lists the other devices with their state in words, and Remove deletes that one", async () => {
    fake({ existingKey: SERVER_KEY, permission: "granted" });
    const first = dev({ id: ID("6"), host: "push.example.org", state: "live", last_delivered_at: "2026-12-21T08:30:00Z" });
    const other = dev({ id: ID("7"), host: "push.example.com", state: "present-inert", last_failure: "refused", last_attempt_at: "2026-12-21T08:00:00Z" });
    const { net, table } = server({ others: [first, other] });
    renderApp("/approvals");
    await showsState("waiting");
    const heading = await within(panel()).findByRole("heading", { name: "Other devices: 2" });
    const item = within(heading.parentElement!).getAllByRole("listitem")[1]!;
    expect(item).toHaveTextContent("push.example.com");
    expect(item).toHaveTextContent(/Failing: the push service refused it at/);
    // The second device's own Remove removes the second device, not the first.
    await userEvent.click(within(item).getByRole("button", { name: /^Remove the device at push.example.com, added / }));
    await within(panel()).findByRole("heading", { name: "Other devices: 1" });
    expect(pushCalls(net.calls).filter((c) => c.startsWith("DELETE"))).toEqual([`DELETE /v1/web-push/subscription/${ID("7")}`]);
    expect([...table.keys()].sort()).toEqual([ID("6"), ID("a")]);
  });

  it("Turn off on a device the server no longer holds (its DELETE answers 404) still ends off, with the browser unsubscribed", async () => {
    const p = fake();
    const { table } = server();
    renderApp("/approvals");
    await showsState("off");
    await userEvent.click(within(panel()).getByRole("button", { name: "Turn on notifications" }));
    await showsState("waiting");
    table.delete(ID("a")); // removed from another device
    await waitFor(() => expect(stateLine().dataset.pushState).toBe("gone"), { timeout: 6000 });
    await userEvent.click(within(panel()).getByRole("button", { name: "Turn off on this device" }));
    await showsState("off", "Notifications are off on this device.");
    expect(p.events.slice(-1)).toEqual(["unsubscribe"]);
    expect(p.subscription).toBeNull();
  }, 15_000); // the device list refetches every 2 seconds after a tap

  it("when the server forgot the device but the browser kept its subscription, the note says exactly that", async () => {
    fake({ existingKey: SERVER_KEY, permission: "granted", unsubscribeFails: "InvalidStateError" });
    const { table } = server();
    renderApp("/approvals");
    await showsState("waiting");
    await userEvent.click(within(panel()).getByRole("button", { name: "Turn off on this device" }));
    await waitFor(() =>
      expect(within(panel()).getByRole("status")).toHaveTextContent("The server no longer sends to this device, but the browser kept its subscription: the browser reported InvalidStateError."),
    );
    expect(table.size).toBe(0);
  });

  it("this browser's own device is never listed among the other devices, also when its PUT failed", async () => {
    window.localStorage.setItem("cockpit.webpush.device", ID("a"));
    fake({ existingKey: SERVER_KEY, permission: "granted" });
    server({ others: [dev()], put: { status: 500, json: { error: "boom" } } });
    renderApp("/approvals");
    await showsState("not-stored");
    await within(panel()).findByRole("heading", { name: "Other devices: 0" });
    expect(within(panel()).queryByRole("button", { name: /^Remove the device at push.invalid/ })).toBeNull();
  });
});

describe("the notifications the page closes, and the tap", () => {
  it("asks the worker to close approval notifications of requests no longer waiting; the worker keeps the rest", async () => {
    const waiting = exampleApproval({ request_id: ID("1") });
    const p = fake({ permission: "granted", shown: [{ kind: "approval", rid: ID("1") }, { kind: "approval", rid: ID("2") }, { kind: "test" }] });
    server({ approvals: [waiting] });
    renderApp("/approvals");
    await waitFor(() => expect(p.posted).toEqual([{ type: CLOSE_STALE_MESSAGE, waiting: [ID("1")] }]));
    await p.workerDone();
    expect(p.shown.map((n) => n.close.mock.calls.length)).toEqual([0, 1, 0]);
    // The page never reads the notifications: the worker that shows them does.
    expect(p.registration.getNotifications).not.toHaveBeenCalled();
  });

  it("a pending list that could not be read posts nothing, and closes no notification", async () => {
    const p = fake({ permission: "granted", shown: [{ kind: "approval", rid: ID("1") }, { kind: "approval", rid: ID("2") }] });
    const { net } = server({ approvalsFail: true });
    renderApp("/approvals");
    await showsState("off");
    await waitFor(() => expect(net.calls.some((c) => c.url.startsWith("/v1/approvals?") && c.url.includes("state=pending"))).toBe(true));
    await new Promise((r) => setTimeout(r, 300));
    expect(p.posted).toEqual([]);
    expect(p.shown.map((n) => n.close.mock.calls.length)).toEqual([0, 0]);
  });

  it.each(["old", "none"] as const)("with an %s worker (an older one, during an update, lacks the message): nothing is closed and nothing fails", async (worker) => {
    const p = fake({ permission: "granted", worker, shown: [{ kind: "approval", rid: ID("2") }] });
    server({ approvals: [exampleApproval({ request_id: ID("1") })] });
    renderApp("/approvals");
    await showsState("off");
    if (worker === "old") await waitFor(() => expect(p.posted).toEqual([{ type: CLOSE_STALE_MESSAGE, waiting: [ID("1")] }]));
    else expect(p.registration.active).toBeNull();
    await p.workerDone();
    expect(p.shown[0]!.close).not.toHaveBeenCalled();
    expect(p.registration.getNotifications).not.toHaveBeenCalled();
  });

  it("the worker's message brings up the Approvals view, and nothing else does", async () => {
    const p = fake();
    server();
    renderApp("/fleet");
    await waitFor(() => expect(p.container.register).toHaveBeenCalled());
    act(() => p.message({ type: "something-else", path: "/bus" }));
    expect(window.location.pathname).toBe("/fleet");
    act(() => p.message({ type: OPEN_MESSAGE, path: "/bus" }));
    await waitFor(() => expect(window.location.pathname).toBe("/approvals"));
  });
});

describe("sign-out", () => {
  it("removes this browser's device and its subscription before it ends the session", async () => {
    const p = fake({ existingKey: SERVER_KEY, permission: "granted" });
    const { net } = server();
    renderApp("/approvals");
    await showsState("waiting");
    await userEvent.click(screen.getByRole("button", { name: "Account menu" }));
    await userEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(net.count("DELETE", "/v1/session")).toBe(1));
    const order = net.calls.filter((c) => c.method === "DELETE").map((c) => c.url);
    expect(order).toEqual([`/v1/web-push/subscription/${ID("a")}`, "/v1/session"]);
    expect(p.events).toContain("unsubscribe");
    expect(window.localStorage.getItem("cockpit.webpush.device")).toBeNull();
  });

  it("signs out even when the device cannot be removed", async () => {
    fake({ existingKey: SERVER_KEY, permission: "granted" });
    const { net } = server();
    renderApp("/approvals");
    await showsState("waiting");
    net.set(`DELETE /v1/web-push/subscription/${ID("a")}`, { networkError: true });
    await userEvent.click(screen.getByRole("button", { name: "Account menu" }));
    await userEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(net.count("DELETE", "/v1/session")).toBe(1));
  });
});

describe("/approvals without the capability", () => {
  it("redirects to the default view instead of Not Found, and asks nothing of web push", async () => {
    const p = fake();
    const { net } = server({ meta: FULL_META });
    renderApp("/approvals");
    await screen.findByRole("heading", { level: 1, name: /Fleet/ });
    expect(window.location.pathname).toBe("/fleet");
    expect(screen.queryByRole("heading", { name: "Page not found" })).toBeNull();
    expect(pushCalls(net.calls)).toEqual([]);
    expect(p.container.register).not.toHaveBeenCalled();
  });
});
