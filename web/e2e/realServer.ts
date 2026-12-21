// The real ops-cockpit server for the browser tests that run against it (rooms-real.spec.ts, rooms-owner.spec.ts): a binary built from this
// repository into a temp directory, started over a database of its own with a signed-in person (the login secret of this
// server only) and a machine token (how seats and daemons call). No credential is a literal here.
import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { randomBytes } from "node:crypto";
import { existsSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { request as playwrightRequest, expect, type APIRequestContext } from "@playwright/test";
import { SCENARIO_MACHINE } from "../tests/roomsScenario";
import { listenFor, startTlsFront } from "./tlsFront.mjs";

const ROOT = fileURLToPath(new URL("../../", import.meta.url));

export interface Real {
  dir: string;
  human: APIRequestContext; // a signed-in person, as the browser is
  machine: APIRequestContext; // a machine token: how seats post and register
  token: string; // that machine token, for a kit process that calls as the machine
  readToken: string; // the server's read token, for a kit process that reads
  exe: string; // the binary, for its admin commands (ops-cockpit token issue)
  loginSecret: string; // this server's own sign-in secret, for a test that signs in through the page
  cookies: Awaited<ReturnType<APIRequestContext["storageState"]>>["cookies"];
  stop: () => Promise<void>;
}

export const cleanEnv = () => {
  const e = { ...process.env };
  for (const k of Object.keys(e)) if (k.startsWith("OPS_COCKPIT_") || k.startsWith("COCKPIT_E2E_LOGIN")) delete e[k];
  return e;
};

let built = "";
function build(dir: string) {
  if (built && existsSync(built)) return built; // the first server's directory (and so the binary) is removed when it stops
  // The UI is embedded from internal/web/dist: `make build` (or npm run build) first, as for every browser test.
  if (!existsSync(join(ROOT, "internal", "web", "dist", "index.html"))) throw new Error("internal/web/dist is empty: run `make build` first");
  built = join(dir, `ops-cockpit-rooms${process.platform === "win32" ? ".exe" : ""}`);
  execFileSync("go", ["build", "-o", built, "./cmd/ops-cockpit"], { cwd: ROOT, env: cleanEnv(), stdio: "pipe" });
  return built;
}

/**
 * A server of its own over a new database in a temp directory, with a signed-in person and a machine token, at `base`
 * (harness.ts origin); an https base is served by the WebKit project's front (tlsFront.mjs).
 */
export async function startReal(base: string, opts: { flags?: string[]; env?: Record<string, string>; listen?: string } = {}): Promise<Real> {
  const lf = listenFor(base);
  const listen = opts.listen ?? lf.listen;
  const flags = [...lf.flags, ...(opts.flags ?? [])];
  const dir = mkdtempSync(join(tmpdir(), "cockpit-e2e-rooms-"));
  const exe = build(dir);
  const login = randomBytes(32).toString("hex"); // this server's own sign-in secret
  const readToken = randomBytes(32).toString("hex"); // and its own read token
  const token = execFileSync(exe, ["token", "issue", "--machine-id", SCENARIO_MACHINE, "--data-dir", dir], { encoding: "utf8", env: cleanEnv(), stdio: ["ignore", "pipe", "pipe"] }).trim();
  const front = startTlsFront(base);
  const server: ChildProcess = spawn(exe, ["serve", "--listen", listen, "--data-dir", dir, ...flags], { stdio: "ignore", env: { ...cleanEnv(), OPS_COCKPIT_LOGIN_SECRET: login, OPS_COCKPIT_READ_TOKEN: readToken, ...opts.env } });
  const ignoreHTTPSErrors = !!front; // the front's certificate is trusted by no one
  const health = await playwrightRequest.newContext({ ignoreHTTPSErrors });
  await expect(async () => expect((await health.get(`${base}/healthz`)).status()).toBe(200)).toPass({ timeout: 30_000 });
  await health.dispose();
  const machine = await playwrightRequest.newContext({ baseURL: base, ignoreHTTPSErrors, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
  const human = await playwrightRequest.newContext({ baseURL: base, ignoreHTTPSErrors, extraHTTPHeaders: { Origin: base } }); // a signed-in request that writes names its origin
  expect((await human.post("/v1/session", { data: { login_secret: login } })).status()).toBe(204);
  const cookies = (await human.storageState()).cookies;
  return {
    dir,
    human,
    machine,
    token,
    readToken,
    exe,
    loginSecret: login,
    cookies,
    stop: async () => {
      await machine.dispose();
      await human.dispose();
      front?.kill();
      if (server.exitCode === null) {
        const gone = new Promise<void>((r) => server.once("exit", () => r()));
        server.kill(); // our own child, by its handle
        await gone;
      }
      try {
        rmSync(dir, { recursive: true, force: true });
      } catch {
        /* the OS cleans the temp directory */
      }
    },
  };
}

export async function call(ctx: APIRequestContext, method: "GET" | "POST", path: string, data?: unknown) {
  const res = await ctx.fetch(path, { method, data });
  const text = await res.text();
  let json: unknown = text;
  try {
    json = JSON.parse(text);
  } catch {
    /* an empty or plain body */
  }
  // eslint-disable-next-line @typescript-eslint/no-explicit-any -- an answer is read by key in a script, not typed
  return { status: res.status(), json: json as Record<string, any> };
}

export const ok = async (p: ReturnType<typeof call>, what: string) => {
  const r = await p;
  expect(r.status, `${what}: ${JSON.stringify(r.json)}`).toBe(200);
  return r.json;
};
