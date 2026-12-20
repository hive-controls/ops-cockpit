// Mocked-network scenarios for the browser tests. The page and its assets come
// from the REAL server (so the real CSP applies); only /v1/* answers are
// mocked, because the API routes these views read are served by other lanes.
import type { Page, Route } from "@playwright/test";
import { ago, check, doctor, exampleFleet, FULL_META, hours, makeEntry, makeHit, makeMessage, makeNode, minutes, setFixtureNow, SHORT_META } from "../tests/fixtures";

setFixtureNow(Date.now()); // the browser compares fixture timestamps with its own real clock
import type { BusEnvelope, FleetMemoryHit, MemoryEntry, Node } from "../src/generated/cockpitapi";

export type Stream = "live" | "down" | "none";

export interface Scenario {
  meta?: unknown;
  nodes?: Node[] | "error" | "never" | "empty" | "unauthorized";
  node?: Node | "404";
  stream?: Stream;
  /** Memory search and entry answers ("refused" is a 400, "busy" a 503 with Retry-After, "error" a 502). */
  memory?: { hits?: readonly FleetMemoryHit[] | "refused" | "busy" | "error"; entry?: MemoryEntry | "404" };
  /** Bus list and message answers. */
  bus?: { messages?: readonly BusEnvelope[] | "error"; message?: BusEnvelope | "missing" };
}

const json = (route: Route, status: number, body: unknown) =>
  route.fulfill({ status, contentType: "application/json", headers: { "Cache-Control": "no-store" }, body: JSON.stringify(body) });

/** Controls the page's EventSource: "live" delivers a ping at once, "down" fails at once. */
export async function installStream(page: Page, mode: Stream) {
  await page.addInitScript((m) => {
    class FakeES {
      listeners: Record<string, ((e: { data: string }) => void)[]> = {};
      onerror: (() => void) | null = null;
      constructor() {
        setTimeout(() => {
          if (m === "live") for (const fn of this.listeners["ping"] ?? []) fn({ data: "{}" });
          else this.onerror?.();
        }, 30);
      }
      addEventListener(t: string, fn: (e: { data: string }) => void) {
        (this.listeners[t] ??= []).push(fn);
      }
      close() {}
    }
    (window as unknown as { EventSource: unknown }).EventSource = FakeES;
  }, mode);
}

export async function mockApi(page: Page, s: Scenario = {}) {
  if (s.stream && s.stream !== "none") await installStream(page, s.stream);
  await mockMemoryAndBus(page, s);
  const nodes = s.nodes ?? exampleFleet();
  await page.route("**/v1/meta", (r) => json(r, 200, s.meta ?? FULL_META));
  await page.route(/\/v1\/fleet\/nodes$/, async (r) => {
    if (nodes === "error") return json(r, 502, { error: "upstream unavailable", hint: "the inventory store did not answer" });
    if (nodes === "unauthorized") return json(r, 401, { error: "session expired", hint: "" });
    if (nodes === "never") return new Promise(() => {}); // loading state
    if (nodes === "empty") return json(r, 200, { nodes: [] });
    return json(r, 200, { nodes });
  });
  await page.route(/\/v1\/fleet\/nodes\/[^/]+$/, (r) => {
    if (s.node === "404") return json(r, 404, { error: "not found", hint: "" });
    const id = decodeURIComponent(new URL(r.request().url()).pathname.split("/").pop() ?? "");
    const found = s.node ?? (Array.isArray(nodes) ? nodes.find((n) => n.machine_id === id) : undefined);
    return found ? json(r, 200, found) : json(r, 404, { error: "not found", hint: "" });
  });
}

export async function mockMemoryAndBus(page: Page, s: Scenario) {
  const m = s.memory ?? {};
  await page.route(/\/v1\/memory\/search(\?|$)/, (r) => {
    if (m.hits === "refused") return json(r, 400, { error: "q has more than 32 distinct words", hint: "" });
    if (m.hits === "busy") return r.fulfill({ status: 503, contentType: "application/json", headers: { "Retry-After": "30" }, body: JSON.stringify({ error: "too many searches at once", hint: "try again in a moment" }) });
    if (m.hits === "error") return json(r, 502, { error: "upstream unavailable", hint: "" });
    return json(r, 200, { results: m.hits ?? [] });
  });
  await page.route(/\/v1\/memory\/[^/?]+$/, (r) => {
    if (m.entry === "404" || m.entry === undefined) return json(r, 404, { error: "not found", hint: "" });
    return json(r, 200, m.entry);
  });
  const b = s.bus ?? {};
  await page.route(/\/v1\/bus\/messages(\?|$)/, (r) => {
    const url = new URL(r.request().url());
    if (url.searchParams.get("id")) {
      if (b.message === "missing" || b.message === undefined) return json(r, 200, { messages: [] });
      return json(r, 200, { messages: [b.message] });
    }
    if (b.messages === "error") return json(r, 502, { error: "upstream unavailable", hint: "" });
    return json(r, 200, { messages: b.messages ?? [] });
  });
}

export const signedOut = { meta: SHORT_META };
export { exampleFleet, FULL_META, SHORT_META, makeNode, makeHit, makeEntry, makeMessage, check, doctor, ago, hours, minutes };
