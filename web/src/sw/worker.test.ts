// The worker's handlers against a fake worker scope: a push is shown before its receipt is sent, a receipt that fails
// changes nothing, an unreadable push is shown and never confirmed, and a tap only brings up the Approvals view.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it, vi } from "vitest";
import { CLICK_TARGET, OPEN_MESSAGE } from "./logic";
import { attach, type SwClickEvent, type SwExtendable, type SwPushEvent, type SwScope, type SwWindow } from "./worker";

const RID = "0123456789abcdef0123456789abcdef";
const SID = "fedcba9876543210fedcba9876543210";
const ACK = "AbCdEfGhIjKlMnOpQrSt_-";

function fakeScope(opts: { windows?: SwWindow[]; fetchFails?: boolean } = {}) {
  const order: string[] = [];
  const handlers = new Map<string, (e: unknown) => void>();
  const shown: { title: string; options: Record<string, unknown> }[] = [];
  const posts: { url: string; init: RequestInit }[] = [];
  const opened: string[] = [];
  const scope: SwScope = {
    registration: {
      showNotification: vi.fn(async (title: string, options: object) => {
        order.push("show");
        shown.push({ title, options: options as Record<string, unknown> });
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
  return { scope, handlers, order, shown, posts, opened, push, click };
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

describe("the worker's shape", () => {
  it("listens to install, push and notificationclick only: no fetch handler, so it never sees a page or an API request", () => {
    expect([...fakeScope().handlers.keys()].sort()).toEqual(["install", "notificationclick", "push"]);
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
