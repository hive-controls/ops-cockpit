// The one module that calls fetch (src/api/parity.test.ts enforces it). Every
// call names a row of parity.json, so no network action exists without its
// route, CLI verb and step on record (UI spec 1.2).
import type { ErrorBody } from "../generated/cockpitapi";
import parity from "../parity.json";
import { noteServerDate } from "../lib/time";

export type ActionId = (typeof parity.actions)[number]["action_id"];

type Row = { action_id: string; method: string; route: string };
const rows = new Map<string, Row>(parity.actions.map((r) => [r.action_id, r]));

/** A non-2xx answer. `request` is the "METHOD /path" shown in error copy. */
export class ApiError extends Error {
  readonly status: number;
  readonly request: string;
  readonly body: Partial<ErrorBody> | undefined;
  readonly retryAfterSec: number | undefined;
  constructor(status: number, request: string, body?: Partial<ErrorBody>, retryAfterSec?: number) {
    super(body?.error || `${request} answered ${status}`);
    this.name = "ApiError";
    this.status = status;
    this.request = request;
    this.body = body;
    this.retryAfterSec = retryAfterSec;
  }
}

/** The server could not be reached at all (as opposed to answering with an error). */
export class NetworkError extends Error {
  readonly request: string;
  constructor(request: string) {
    super(`${request} could not reach the server`);
    this.name = "NetworkError";
    this.request = request;
  }
}

// A 401 on a request other than sign-in means the session is gone: the gate
// re-authenticates in place (UI spec 1.4).
type Listener = () => void;
const unauthenticated = new Set<Listener>();
export function onUnauthenticated(fn: Listener): () => void {
  unauthenticated.add(fn);
  return () => unauthenticated.delete(fn);
}
export function reportUnauthenticated(): void {
  unauthenticated.forEach((l) => l());
}

export interface RequestOptions {
  /** Values for {placeholders} in the route; each is path-escaped. */
  params?: Record<string, string>;
  /** Query string parameters. */
  query?: Record<string, string>;
  /** JSON request body. */
  body?: unknown;
  signal?: AbortSignal;
}

export function describe(action: ActionId, params?: Record<string, string>): { method: string; path: string; label: string } {
  const row = rows.get(action);
  if (!row) throw new Error(`unknown action ${action}`);
  const path = row.route.replace(/\{(\w+)\}/g, (_, k: string) => encodeURIComponent(params?.[k] ?? ""));
  return { method: row.method, path, label: `${row.method} ${path}` };
}

export async function request<T>(action: ActionId, opts: RequestOptions = {}): Promise<T> {
  const { method, path, label } = describe(action, opts.params);
  let url = path;
  if (opts.query) url += "?" + new URLSearchParams(opts.query).toString();
  const headers: Record<string, string> = { Accept: "application/json" };
  let body: string | undefined;
  if (opts.body !== undefined) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(opts.body);
  }
  let res: Response;
  try {
    res = await fetch(url, { method, headers, body, credentials: "same-origin", signal: opts.signal, cache: "no-store" });
  } catch (e) {
    if (opts.signal?.aborted) throw e;
    throw new NetworkError(label);
  }
  noteServerDate(res.headers.get("Date")); // ages are computed against the server's clock
  if (res.ok) {
    if (res.status === 204 || res.headers.get("Content-Length") === "0") return undefined as T;
    try {
      return (await res.json()) as T;
    } catch {
      throw new ApiError(res.status, label, { error: "the response was not valid JSON" });
    }
  }
  let errBody: Partial<ErrorBody> | undefined;
  try {
    const parsed: unknown = await res.json();
    if (parsed && typeof parsed === "object") {
      const o = parsed as Record<string, unknown>;
      errBody = {
        error: typeof o.error === "string" ? o.error : undefined,
        hint: typeof o.hint === "string" ? o.hint : undefined,
      };
    }
  } catch {
    /* not a JSON error body: the status alone is reported */
  }
  const ra = Number(res.headers.get("Retry-After"));
  const retryAfter = Number.isFinite(ra) && ra > 0 ? Math.ceil(ra) : undefined;
  if (res.status === 401 && action !== "session.create" && action !== "meta.get") reportUnauthenticated();
  throw new ApiError(res.status, label, errBody, retryAfter);
}
