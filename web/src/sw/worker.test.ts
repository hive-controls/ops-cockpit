// The worker's handlers against a fake worker scope: a push is shown before its receipt is sent, a receipt that fails
// changes nothing, an unreadable push is shown and never confirmed, a tap only brings up the Approvals view, and a
// page's close-stale message closes only approval notifications of requests no longer waiting.
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { describe, expect, it, vi } from "vitest";
import { ApprovalListMaxLimit } from "../generated/cockpitapi";
import { CLICK_TARGET, CLOSE_STALE_MESSAGE, LIST_MESSAGE, MAX_WAITING, OPEN_MESSAGE } from "./logic";
import { attach, type SwClickEvent, type SwExtendable, type SwPushEvent, type SwScope, type SwWindow } from "./worker";

const RID = "0123456789abcdef0123456789abcdef";
const SID = "fedcba9876543210fedcba9876543210";
const ACK = "AbCdEfGhIjKlMnOpQrSt_-";

function fakeScope(opts: { windows?: SwWindow[]; fetchFails?: boolean; notifications?: unknown[]; readFails?: boolean; showFails?: boolean; hold?: Promise<void> } = {}) {
  const order: string[] = [];
  const handlers = new Map<string, (e: unknown) => void>();
  const shown: { title: string; options: Record<string, unknown> }[] = [];
  const posts: { url: string; init: RequestInit }[] = [];
  const opened: string[] = [];
  const notifications = (opts.notifications ?? []).map((data) => ({ data, tag: "", title: "", body: "", close: vi.fn() }));
  const scope: SwScope = {
    registration: {
      getNotifications: vi.fn(async () => {
        order.push("read");
        if (opts.readFails) throw new Error("not now");
        return notifications.filter((n) => n.close.mock.calls.length === 0);
      }),
      showNotification: vi.fn(async (title: string, options: object) => {
        order.push("show");
        if (opts.hold) await opts.hold;
        if (opts.showFails) throw new TypeError("no permission");
        const o = options as Record<string, unknown>;
        shown.push({ title, options: o });
        notifications.push({ data: o.data, tag: (o.tag as string | undefined) ?? "", title, body: o.body as string, close: vi.fn() });
      }),
    },
    clients: {
      matchAll: vi.fn(async () => opts.windows ?? []),
      openWindow: vi.fn(async (url: string) => {
        opened.push(url);
        return null;
      }),
    },
    skipWaiting: vi.fn(async () => undefined),
    fetch: vi.fn(async (url: string, init: RequestInit) => {
      order.push("receipt");
      posts.push({ url, init });
      if (opts.fetchFails) throw new TypeError("Failed to fetch");
      return new Response(null, { status: 204 });
    }),
    addEventListener: ((type: string, fn: (e: unknown) => void) => handlers.set(type, fn)) as SwScope["addEventListener"],
  };
  attach(scope);
  const run = async (type: string, e: object) => {
    let p: Promise<unknown> = Promise.resolve();
    handlers.get(type)!({ ...e, waitUntil: (x: Promise<unknown>) => (p = x) } as SwExtendable);
    await p;
  };
  const push = (text: string | null) => run("push", { data: text === null ? null : { text: () => text } } as Partial<SwPushEvent>);
  const click = () => {
    const notification = { close: vi.fn() };
    return { notification, done: run("notificationclick", { notification } as Partial<SwClickEvent>) };
  };
  const message = (data: unknown, ports: { postMessage: (m: unknown) => void }[] = []) => run("message", { data, ports });
  /** A list message with its port; resolves with the worker's reply. */
  const list = async () => {
    let reply: unknown;
    await message({ type: LIST_MESSAGE }, [{ postMessage: (m: unknown) => (reply = m) }]);
    return reply;
  };
  return { scope, handlers, order, shown, posts, opened, notifications, push, click, message, list };
}

const payload = JSON.stringify({ v: 1, kind: "approval", rid: RID, exp: "2026-12-21T09:15:00Z", sid: SID, n: 17, ack: ACK, mid: "M1" });

describe("the push handler", () => {
  it("shows the notification first, then sends the receipt to the ack route with sid, n and ack only", async () => {
    const f = fakeScope();
    await f.push(payload);
    expect(f.order).toEqual(["show", "receipt"]);
    expect(f.shown[0]!.title).toBe("Cockpit: approval waiting");
    expect(f.posts).toHaveLength(1);
    expect(f.posts[0]!.url).toBe("/v1/web-push/ack");
    expect(f.posts[0]!.init.method).toBe("POST");
    expect(JSON.parse(String(f.posts[0]!.init.body))).toEqual({ sid: SID, n: 17, ack: ACK });
    expect(f.posts[0]!.init.credentials).toBe("omit"); // the receipt is its own proof: no cookie goes with it
  });

  it("the push event waits for the receipt: a browser may stop the worker once the event's promise settles", async () => {
    const f = fakeScope();
    let answer!: (r: Response) => void;
    vi.mocked(f.scope.fetch).mockImplementationOnce(
      () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    );
    let held: Promise<unknown> | undefined;
    f.handlers.get("push")!({ data: { text: () => payload }, waitUntil: (x: Promise<unknown>) => (held = x) });
    let settled = false;
    void held!.then(() => (settled = true));
    await vi.waitFor(() => expect(f.scope.fetch).toHaveBeenCalledOnce());
    await new Promise((r) => setTimeout(r, 20));
    expect(settled).toBe(false); // the receipt is out, and the event still holds the worker
    answer(new Response(null, { status: 204 }));
    await held;
    expect(settled).toBe(true);
  });

  it("a receipt that fails does not touch the notification, and the handler still ends cleanly", async () => {
    const f = fakeScope({ fetchFails: true });
    await expect(f.push(payload)).resolves.toBeUndefined();
    expect(f.shown).toHaveLength(1);
  });

  it("shows the generic text for an unreadable push and sends no receipt", async () => {
    const f = fakeScope();
    await f.push(JSON.stringify({ v: 2, kind: "approval", rid: RID, sid: SID, n: 1, ack: ACK, title: "Approve now" }));
    await f.push(null);
    expect(f.shown.map((s) => [s.title, s.options.body])).toEqual([
      ["Cockpit", "Open the Cockpit to check for requests."],
      ["Cockpit", "Open the Cockpit to check for requests."],
    ]);
    expect(f.posts).toEqual([]);
  });

  it("a push whose data cannot be read as text still shows the generic notification", async () => {
    const f = fakeScope();
    await f.handlers.get("push")!({
      data: {
        text: () => {
          throw new Error("bad");
        },
      },
      waitUntil: () => undefined,
    });
    await vi.waitFor(() => expect(f.shown).toHaveLength(1));
    expect(f.shown[0]!.title).toBe("Cockpit");
  });
});

describe("the click handler", () => {
  const win = (focused: boolean) => ({
    url: "https://cockpit.example.test/fleet",
    focused,
    visibilityState: focused ? "visible" : "hidden",
    focus: vi.fn<() => Promise<unknown>>(async () => undefined),
    postMessage: vi.fn<(message: unknown) => void>(),
  });

  it("closes the notification, focuses an open Cockpit window and asks it to open Approvals", async () => {
    const a = win(false);
    const b = win(true);
    const f = fakeScope({ windows: [a, b] });
    const c = f.click();
    await c.done;
    expect(c.notification.close).toHaveBeenCalledOnce();
    expect(b.focus).toHaveBeenCalledOnce();
    expect(b.postMessage).toHaveBeenCalledWith({ type: OPEN_MESSAGE });
    expect(a.postMessage).not.toHaveBeenCalled();
    expect(f.opened).toEqual([]);
    expect(f.posts).toEqual([]); // a tap sends nothing to the server
  });

  it("opens the Approvals view when no Cockpit window is open", async () => {
    const f = fakeScope();
    const c = f.click();
    await c.done;
    expect(c.notification.close).toHaveBeenCalledOnce();
    expect(f.opened).toEqual([CLICK_TARGET]);
    expect(CLICK_TARGET).toBe("/approvals");
  });

  it("still brings the view up when the browser refuses focus", async () => {
    const w = win(true);
    w.focus.mockRejectedValue(new Error("not allowed"));
    const f = fakeScope({ windows: [w] });
    await f.click().done;
    expect(w.postMessage).toHaveBeenCalledWith({ type: OPEN_MESSAGE });
  });
});

const id = (c: string) => c.repeat(32);

describe("the message handler (close-stale)", () => {
  const shown = [{ kind: "approval", rid: id("1") }, { kind: "approval", rid: id("2") }, { kind: "test" }, { kind: "unreadable" }, { kind: "approval", rid: "not-hex" }];

  it("closes the approval notifications of requests not waiting, and keeps the waiting ones and every other kind", async () => {
    const f = fakeScope({ notifications: shown });
    await f.message({ type: CLOSE_STALE_MESSAGE, waiting: [id("1")] });
    expect(f.notifications.map((n) => n.close.mock.calls.length)).toEqual([0, 1, 0, 0, 0]);
    await f.message({ type: CLOSE_STALE_MESSAGE, waiting: [] });
    expect(f.notifications.map((n) => n.close.mock.calls.length)).toEqual([1, 1, 0, 0, 0]);
  });

  it("ignores, without reading a notification or failing, anything but exactly the message", async () => {
    const many = Array.from({ length: MAX_WAITING + 1 }, (_, i) => i.toString(16).padStart(32, "0"));
    const hostile: unknown[] = [
      null,
      undefined,
      "cockpit:close-stale",
      42,
      [CLOSE_STALE_MESSAGE, [id("1")]],
      {},
      { type: OPEN_MESSAGE, waiting: [] },
      { type: "cockpit:close-stale ", waiting: [] },
      { type: CLOSE_STALE_MESSAGE },
      { type: CLOSE_STALE_MESSAGE, waiting: id("1") },
      { type: CLOSE_STALE_MESSAGE, waiting: { 0: id("1"), length: 1 } },
      { type: CLOSE_STALE_MESSAGE, waiting: [], extra: true },
      { type: CLOSE_STALE_MESSAGE, waiting: [id("1"), 7] },
      { type: CLOSE_STALE_MESSAGE, waiting: [id("1"), null] },
      { type: CLOSE_STALE_MESSAGE, waiting: [id("A")] },
      { type: CLOSE_STALE_MESSAGE, waiting: [id("1") + "0"] },
      { type: CLOSE_STALE_MESSAGE, waiting: ["x".repeat(100_000)] },
      { type: CLOSE_STALE_MESSAGE, waiting: [[id("1")]] },
      { type: CLOSE_STALE_MESSAGE, waiting: many },
    ];
    const f = fakeScope({ notifications: shown });
    for (const data of hostile) await expect(f.message(data), JSON.stringify(data)).resolves.toBeUndefined();
    expect(f.scope.registration.getNotifications).not.toHaveBeenCalled();
    expect(f.notifications.every((n) => n.close.mock.calls.length === 0)).toBe(true);
    // At the bound itself the message is read.
    await f.message({ type: CLOSE_STALE_MESSAGE, waiting: many.slice(0, MAX_WAITING) });
    expect(f.scope.registration.getNotifications).toHaveBeenCalledOnce();
  });

  it("a read that fails ends the handler cleanly and closes nothing", async () => {
    const f = fakeScope({ notifications: shown, readFails: true });
    await expect(f.message({ type: CLOSE_STALE_MESSAGE, waiting: [] })).resolves.toBeUndefined();
    expect(f.notifications.every((n) => n.close.mock.calls.length === 0)).toBe(true);
  });

  it("the bound is the page's whole pending list: one list call of ApprovalListMaxLimit", () => {
    expect(MAX_WAITING).toBe(ApprovalListMaxLimit);
  });
});

describe("the one queue for every show, read and close", () => {
  const approval = (rid: string, n: number) => JSON.stringify({ v: 1, kind: "approval", rid, exp: "2026-12-21T09:15:00Z", sid: SID, n, ack: ACK });

  it("a read asked for during a show starts only once the show has settled, and sees it", async () => {
    let release!: () => void;
    const f = fakeScope({ hold: new Promise<void>((r) => (release = r)) });
    const pushed = f.push(approval(RID, 1));
    const listed = f.list();
    const closing = f.message({ type: CLOSE_STALE_MESSAGE, waiting: [RID] });
    await new Promise((r) => setTimeout(r, 0));
    expect(f.order).toEqual(["show"]);
    release();
    await Promise.all([pushed, listed, closing]);
    // Both reads ran after the show settled: the notification is only listed once its show has finished.
    expect(f.order.filter((o) => o !== "receipt")).toEqual(["show", "read", "read"]);
    expect(await listed).toEqual({ type: LIST_MESSAGE, shown: [{ tag: `approval:${RID}`, title: "Cockpit: approval waiting", body: expect.stringContaining("A machine asks") as unknown }] });
  });

  it("a tap's close waits for a show in progress too", async () => {
    let release!: () => void;
    const f = fakeScope({ hold: new Promise<void>((r) => (release = r)) });
    const pushed = f.push(approval(RID, 1));
    const c = f.click();
    await new Promise((r) => setTimeout(r, 0));
    expect(c.notification.close).not.toHaveBeenCalled();
    release();
    await Promise.all([pushed, c.done]);
    expect(c.notification.close).toHaveBeenCalledOnce();
  });

  it("a show that fails does not hold up what comes after it", async () => {
    const f = fakeScope({ showFails: true });
    await expect(f.push(approval(RID, 1))).rejects.toThrow("no permission");
    expect(await f.list()).toEqual({ type: LIST_MESSAGE, shown: [] });
  });

  it("a bad message is ignored, reads nothing and does not hold up the next", async () => {
    const f = fakeScope({ notifications: [{ kind: "test" }] });
    await f.message({ type: LIST_MESSAGE }); // no port to answer on
    await f.message({ type: LIST_MESSAGE, extra: 1 }, [{ postMessage: () => undefined }]);
    await f.message({ type: CLOSE_STALE_MESSAGE, waiting: ["x"] });
    expect(f.order).toEqual([]);
    expect(await f.list()).toEqual({ type: LIST_MESSAGE, shown: [{ tag: "", title: "", body: "" }] });
  });

  it("a read that fails answers shown: null, and the queue goes on", async () => {
    const f = fakeScope({ readFails: true });
    expect(await f.list()).toEqual({ type: LIST_MESSAGE, shown: null });
    await f.push(approval(RID, 1));
    expect(f.shown).toHaveLength(1);
  });
});

describe("the worker's shape", () => {
  it("no page code reads the notifications: only the worker that shows them does (a page's read can lose a fresh one)", () => {
    const root = join(__dirname, "..");
    const files = (readdirSync(root, { recursive: true }) as string[]).filter((f) => /\.(ts|tsx|js|mjs)$/.test(f));
    const readers = files.filter((f) => !relative(root, join(root, f)).replace(/\\/g, "/").startsWith("sw/") && /\bgetNotifications\s*\(/.test(readFileSync(join(root, f), "utf8")));
    expect(readers).toEqual([]);
  });

  it("listens to install, push, notificationclick and message only: no fetch handler, so it never sees a page or an API request", () => {
    expect([...fakeScope().handlers.keys()].sort()).toEqual(["install", "message", "notificationclick", "push"]);
    const src = ["worker.ts", "sw.ts", "logic.ts"].map((f) => readFileSync(join(__dirname, f), "utf8")).join("\n");
    expect(src).not.toMatch(/addEventListener\(\s*["']fetch/);
    // It keeps nothing: no storage of any kind.
    expect(src).not.toMatch(/indexedDB|caches\.|localStorage|sessionStorage|cookieStore/);
  });

  it("imports nothing but its own files and parity.json", () => {
    for (const f of ["worker.ts", "sw.ts", "logic.ts"]) {
      const imports = [...readFileSync(join(__dirname, f), "utf8").matchAll(/^import .* from "([^"]+)";$/gm)].map((m) => m[1]);
      for (const i of imports) expect(["./logic", "./worker", "../parity.json"], `${f} imports ${i}`).toContain(i);
    }
  });
});
