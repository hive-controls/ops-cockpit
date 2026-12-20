// The rooms API for the browser tests: the page and its assets come from the REAL server (so the real CSP applies);
// the /v1/rooms answers come from tests/fakeRooms.ts, a fake that keeps the rules a screen depends on. A test makes
// the page's event stream wake it with `wake`.
import type { Page } from "@playwright/test";
import { FakeRooms } from "../tests/fakeRooms";
import { FULL_META, exampleFleet, metaWith } from "../tests/fixtures";
import "./mock"; // sets the fixture clock to the browser's

export const ROOMS_META = metaWith(["bus", "fleet.nodes", "memory", "memory.search.fts", "stream.typed", "rooms", "rooms.owner"]);
export const ROOMS_INVITES_META = metaWith(["bus", "fleet.nodes", "memory", "memory.search.fts", "stream.typed", "rooms", "rooms.owner", "rooms.invites"]);
export const ROOMS_READ_ONLY_META = metaWith(["fleet.nodes", "stream.typed", "rooms"]);

declare global {
  interface Window {
    __emit?: (type: string, data: string) => void;
  }
}

export async function mockRooms(page: Page, fake: FakeRooms, meta: unknown = ROOMS_META) {
  await page.addInitScript(() => {
    class FakeES {
      listeners: Record<string, ((e: { data: string }) => void)[]> = {};
      onerror: (() => void) | null = null;
      constructor() {
        window.__emit = (t, d) => {
          for (const fn of this.listeners[t] ?? []) fn({ data: d });
        };
        setTimeout(() => window.__emit?.("ping", "{}"), 30);
      }
      addEventListener(t: string, fn: (e: { data: string }) => void) {
        (this.listeners[t] ??= []).push(fn);
      }
      close() {}
    }
    (window as unknown as { EventSource: unknown }).EventSource = FakeES;
  });
  await page.route("**/v1/meta", (r) => r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(meta ?? FULL_META) }));
  await page.route(/\/v1\/fleet\/nodes$/, (r) => r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ nodes: exampleFleet() }) }));
  await page.route(/\/v1\/rooms(\/|\?|$)/, async (r) => {
    const req = r.request();
    const url = new URL(req.url());
    const reply = await fake.handle(req.method(), url.pathname + url.search, req.postData() ?? undefined);
    if (!reply) return r.fulfill({ status: 404, contentType: "application/json", body: JSON.stringify({ error: "not found", hint: "" }) });
    return r.fulfill({ status: reply.status ?? 200, contentType: "application/json", headers: { "Cache-Control": "no-store", ...(reply.headers ?? {}) }, body: JSON.stringify(reply.json ?? {}) });
  });
  fake.onChange = (room) => {
    setTimeout(() => void page.evaluate((d) => window.__emit?.("rooms", d), JSON.stringify(room ? { id: room } : {})).catch(() => {}), 20);
  };
}

export const wake = (page: Page, room?: string) => page.evaluate((d) => window.__emit?.("rooms", d), JSON.stringify(room ? { id: room } : {}));
