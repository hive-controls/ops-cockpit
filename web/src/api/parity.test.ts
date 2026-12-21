// X-11: every network action has a parity.json row, and fetch lives in one place.
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import parity from "../parity.json";

function sources(dir: string): string[] {
  return readdirSync(dir).flatMap((n) => {
    const p = join(dir, n);
    if (statSync(p).isDirectory()) return sources(p);
    return /\.(ts|tsx)$/.test(n) && !/\.test\./.test(n) ? [p] : [];
  });
}
const src = sources(join(__dirname, ".."));
const text = (p: string) => readFileSync(p, "utf8");
const norm = (p: string) => p.replaceAll("\\", "/");

describe("parity.json (UI spec 1.2, X-11)", () => {
  it("rows are well formed", () => {
    const ids = new Set<string>();
    for (const r of parity.actions) {
      expect(r.action_id).toMatch(/^[a-z._]+$/);
      expect(["GET", "POST", "PUT", "DELETE"]).toContain(r.method);
      expect(r.route).toMatch(/^\/v1\//);
      expect(["existing", "planned"]).toContain(r.status);
      expect(typeof r.step).toBe("number");
      expect(ids.has(r.action_id)).toBe(false);
      ids.add(r.action_id);
      // Only authentication and boot/transport plumbing may lack a CLI verb.
      if (!("exempt" in r)) expect(r.cli_verb).toBeTruthy();
    }
  });

  it("every action id used at a call site has a row, and every row is used", () => {
    const used = new Set<string>();
    for (const f of src) {
      if (norm(f).endsWith("/api/http.ts")) continue;
      // routeOf is the service worker's lookup (sw/worker.ts): it cannot load this module, which pulls in React.
      for (const m of text(f).matchAll(/\b(?:request|describe|routeOf)(?:<[^>(]*>)?\(\s*"([a-z._]+)"/g)) used.add(m[1]!);
      for (const m of text(f).matchAll(/\bnew EventSource|createEventSource\(/g)) if (m) used.add("stream.open");
    }
    const rows = new Set(parity.actions.map((r) => r.action_id));
    for (const id of used) expect(rows.has(id), `call site uses ${id} but parity.json has no row`).toBe(true);
    for (const id of rows) expect(used.has(id), `parity.json row ${id} is never used`).toBe(true);
  });

  it("fetch is called in exactly one module, and in the service worker for its one request", () => {
    // Any call of fetch, also as a method (the worker calls its scope's fetch). The service worker sends one request, the
    // delivery receipt, to the route of its parity.json row (routeOf), and cannot load api/http.ts (which loads React).
    const callers = src.filter((f) => /(^|[^\w])fetch\(/.test(text(f)) && !norm(f).endsWith("/api/http.ts"));
    expect(callers.map((f) => norm(f).split("/src/")[1])).toEqual(["sw/worker.ts"]);
    const worker = text(join(__dirname, "..", "sw", "worker.ts"));
    // One call (scope.fetch) and the one declaration of the scope's fetch in its type.
    expect(worker.match(/\bscope\.fetch\(/g)).toHaveLength(1);
    expect(worker.match(/fetch\(/g)).toHaveLength(2);
    expect(worker.match(/routeOf\("([a-z._]+)"\)/g)).toEqual(['routeOf("webpush.ack")']);
  });

  it("EventSource is created in one place and nowhere else", () => {
    const callers = src.filter((f) => /new EventSource\(/.test(text(f)));
    expect(callers.map((f) => norm(f).split("/src/")[1])).toEqual(["live/LiveProvider.tsx"]);
  });

  it("every route in parity.json is one the generated contract knows (or a path below it)", () => {
    const gen = text(join(__dirname, "..", "generated", "cockpitapi.ts"));
    // Web push is the browser's own channel to its server, not a contract route (like the session cookie): its routes are
    // the constants of internal/webpush/routes.go, and every one of them has a row.
    const lane = text(join(__dirname, "..", "..", "..", "internal", "webpush", "routes.go"));
    const consts = new Map([...lane.matchAll(/^\s*(Route\w+|TestSuffix)\s*=\s*"([^"]+)"/gm)].map((m) => [m[1]!, m[2]!]));
    const laneRoutes = new Set([...consts].filter(([k]) => k.startsWith("Route")).map(([, v]) => v));
    expect(laneRoutes.size).toBeGreaterThanOrEqual(4);
    const pushRows = parity.actions.filter((r) => r.route.startsWith("/v1/web-push/"));
    for (const r of pushRows) {
      const t = /^(\/v1\/web-push\/[a-z-]+)\/\{id\}(\/[a-z]+)?$/.exec(r.route);
      if (t) {
        expect(consts.get("RouteSubscription"), r.route).toBe(t[1]);
        if (t[2]) expect(consts.get("TestSuffix"), r.route).toBe(t[2]);
        continue;
      }
      expect(laneRoutes.has(r.route), `${r.route} is not a route constant of internal/webpush`).toBe(true);
    }
    for (const route of laneRoutes) expect(pushRows.some((r) => r.route === route), `${route} has no parity.json row`).toBe(true);
    for (const r of parity.actions) {
      if (r.route.startsWith("/v1/web-push/")) continue;
      // "/v1/rooms/{id}/messages" is RouteRooms + a path parameter + RoomsMessagesSuffix; "/v1/rooms/owner/pause" is
      // RouteRoomsOwner + an owner action the contract names (RoomOwner*).
      const owner = /^(\/v1\/rooms\/owner)\/([a-z_]+)$/.exec(r.route);
      if (owner) {
        expect(gen.includes(`"${owner[1]}"`), `${owner[1]} is not a route constant of the contract`).toBe(true);
        expect(gen.includes(`= "${owner[2]}";`), `${owner[2]} is not an owner action of the contract`).toBe(true);
        continue;
      }
      const room = /^(\/v1\/rooms)\/\{[a-z_]+\}(\/messages)?$/.exec(r.route);
      if (room) {
        expect(gen.includes(`"${room[1]}"`), `${room[1]} is not a route constant of the contract`).toBe(true);
        if (room[2]) expect(gen.includes(`RoomsMessagesSuffix = "${room[2]}"`), `${room[2]} is not RoomsMessagesSuffix`).toBe(true);
        continue;
      }
      // "/v1/approvals/{id}/approve" is RouteApprovals + an id + ApprovalsApproveSuffix (and the same for deny and for an
      // enrolment's EnrolmentsCompleteSuffix).
      const suffixed = /^(\/v1\/[a-z-]+)\/\{[a-z_]+\}(\/[a-z]+)$/.exec(r.route);
      if (suffixed) {
        expect(gen.includes(`"${suffixed[1]}"`), `${suffixed[1]} is not a route constant of the contract`).toBe(true);
        expect(new RegExp(`Suffix = "${suffixed[2]}";`).test(gen), `${suffixed[2]} is not a route suffix of the contract`).toBe(true);
        continue;
      }
      const base = r.route.replace(/\/\{[a-z_]+\}$/, "");
      expect(gen.includes(`"${base}"`), `${base} is not a route constant of the contract`).toBe(true);
    }
  });
});
