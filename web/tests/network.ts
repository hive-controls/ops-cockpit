// A mocked network for component tests: replaces fetch, records every call.
import { vi } from "vitest";

export interface Call {
  method: string;
  url: string;
  body: string | undefined;
  headers: Record<string, string>;
}
export type Reply = { status?: number; json?: unknown; headers?: Record<string, string>; networkError?: boolean };
export type Handler = (call: Call) => Reply | Promise<Reply>;

/**
 * `fallback` answers what no route names (a fake server for a whole family of routes); it returns undefined for a
 * request it does not know, which is then an unmocked request like any other.
 */
export function mockNetwork(routes: Record<string, Handler | Reply>, fallback?: (call: Call) => Reply | Promise<Reply | undefined> | undefined) {
  const calls: Call[] = [];
  const table = new Map(Object.entries(routes));
  const fn = vi.fn(async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const call: Call = {
      method: (init?.method ?? "GET").toUpperCase(),
      url,
      body: typeof init?.body === "string" ? init.body : undefined,
      headers: (init?.headers as Record<string, string>) ?? {},
    };
    calls.push(call);
    const path = url.split("?")[0] ?? url;
    const h = table.get(`${call.method} ${path}`) ?? table.get(`${call.method} ${url}`);
    const r = h ? (typeof h === "function" ? await h(call) : h) : await fallback?.(call);
    if (!r) throw new TypeError(`unmocked request ${call.method} ${url}`);
    if (r.networkError) throw new TypeError("Failed to fetch");
    const status = r.status ?? 200;
    const noBody = status === 204 || r.json === undefined;
    return new Response(noBody ? null : JSON.stringify(r.json), {
      status,
      headers: { ...(noBody ? {} : { "Content-Type": "application/json" }), ...r.headers },
    });
  });
  vi.stubGlobal("fetch", fn);
  return {
    calls,
    set(key: string, h: Handler | Reply) {
      table.set(key, h);
    },
    count: (method: string, path: string) => calls.filter((c) => c.method === method && c.url.split("?")[0] === path).length,
  };
}

export class FakeEventSource {
  static instances: FakeEventSource[] = [];
  static reset() {
    FakeEventSource.instances = [];
  }
  static get last(): FakeEventSource | undefined {
    return FakeEventSource.instances[FakeEventSource.instances.length - 1];
  }
  listeners = new Map<string, ((e: MessageEvent) => void)[]>();
  onerror: ((e: Event) => void) | null = null;
  closed = false;
  constructor(public url: string) {
    FakeEventSource.instances.push(this);
  }
  addEventListener(type: string, fn: (e: MessageEvent) => void) {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn]);
  }
  close() {
    this.closed = true;
  }
  emit(type: string, data = "{}") {
    for (const fn of this.listeners.get(type) ?? []) fn({ data } as MessageEvent);
  }
  fail() {
    this.onerror?.(new Event("error"));
  }
}
