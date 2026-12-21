// A server outage longer than the slow refresh timer, against the REAL
// ops-cockpit binary that this test stops and starts itself (UI spec 1.4:
// "Live updates paused — refreshing every 60 s"). The rule: "Cannot determine
// what this server offers" is for boot only; after one successful boot a
// failed refetch of /v1/meta keeps the shell, the last data and the offline
// state, and the timer keeps asking until the server answers, with no click.
//
// The 60 s timer is not shortened by any setting of the app: the browser's
// clock is Playwright's (page.clock), run forward past the timer while the
// server is really down and really up. The server is the only thing here that
// is not simulated; no credential is a literal in this file.
import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { existsSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { request as playwrightRequest, expect, test } from "@playwright/test";
import { FallbackRefreshMsForTests } from "./outage.constants";
import { origin, serverAt, tls } from "./harness";
import { listenFor, startTlsFront } from "./tlsFront.mjs";

const PORT = 4; // not one of the config's servers: this file owns port 4 (harness.ts origin)
const LOGIN = process.env.COCKPIT_E2E_LOGIN_SECRET!;
const EXE = fileURLToPath(new URL(`../../ops-cockpit${process.platform === "win32" ? ".exe" : ""}`, import.meta.url));

test.use(serverAt(PORT));

let dir = "";
let server: ChildProcess | undefined;
let front: ChildProcess | undefined; // the WebKit project's https front: it goes down and comes back with the server

function env() {
  const e = { ...process.env };
  for (const k of Object.keys(e)) if (k.startsWith("OPS_COCKPIT_") || k.startsWith("COCKPIT_E2E_LOGIN")) delete e[k];
  return e;
}

async function start() {
  const base = origin(PORT);
  const { listen, flags } = listenFor(base);
  front = startTlsFront(base);
  server = spawn(EXE, ["serve", "--listen", listen, "--data-dir", dir, ...flags], { stdio: "ignore", env: { ...env(), OPS_COCKPIT_LOGIN_SECRET: LOGIN } });
  const health = await playwrightRequest.newContext({ ignoreHTTPSErrors: tls() });
  await expect(async () => expect((await health.get(`${base}/healthz`)).status()).toBe(200)).toPass({ timeout: 20_000 });
  await health.dispose();
}

async function stop() {
  front?.kill();
  front = undefined;
  const s = server;
  server = undefined;
  if (!s || s.exitCode !== null) return;
  const gone = new Promise<void>((r) => s.once("exit", () => r()));
  s.kill();
  await gone;
}

test.beforeAll(() => {
  if (!existsSync(EXE)) throw new Error(`${EXE} not found: run \`make build\` first`);
  dir = mkdtempSync(join(tmpdir(), "cockpit-e2e-outage-"));
});
test.afterAll(async () => {
  await stop();
  try {
    rmSync(dir, { recursive: true, force: true });
  } catch {
    /* the OS cleans the temp directory */
  }
});

test("the app survives an outage longer than the slow timer and resumes by itself when the server returns", async ({ page, context }) => {
  test.setTimeout(120_000);
  const token = execFileSync(EXE, ["token", "issue", "--machine-id", "outage-a", "--data-dir", dir], { encoding: "utf8", env: env(), stdio: ["ignore", "pipe", "pipe"] }).trim();
  await start();
  const BASE = origin(PORT);
  const machine = await playwrightRequest.newContext({ baseURL: BASE, ignoreHTTPSErrors: tls(), extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
  const pushed = await machine.post("/v1/fleet/nodes", { data: { label: "outage-host", inventory: { version: 1, os: "linux", arch: "amd64", collected_at: new Date().toISOString(), repos: [] } } });
  expect(pushed.status()).toBe(204);
  await machine.dispose();
  const web = await playwrightRequest.newContext({ baseURL: BASE, ignoreHTTPSErrors: tls() });
  expect((await web.post("/v1/session", { data: { login_secret: LOGIN } })).status()).toBe(204);
  await context.addCookies((await web.storageState()).cookies);
  await web.dispose();

  await page.clock.install(); // the page's timers are Playwright's from here: time is moved by hand below
  await page.goto("/fleet");
  const row = page.getByRole("link", { name: "outage-host" });
  const indicator = page.locator(".live-indicator .live-word__now"); // the word shown, not the spares that reserve its width
  await expect(row).toBeVisible();
  await expect(indicator).toHaveText("Live");

  // The server stops. The stream fails, the probe cannot reach it: Offline, rows kept.
  await stop();
  await expect(page.getByText(/Offline — the server cannot be reached/)).toBeVisible();

  // The slow timer fires while the server is still down (more than one period, so
  // the app asks for /v1/meta again and again): the shell, the rows and the offline
  // state stay; the boot-failure page never appears.
  for (let i = 0; i < 2; i++) {
    const failed = page.waitForEvent("requestfailed", (r) => new URL(r.url()).pathname === "/v1/meta");
    await page.clock.runFor(FallbackRefreshMsForTests + 1000);
    await failed;
    await expect(page.getByRole("heading", { name: "Cannot determine what this server offers" })).toHaveCount(0);
    await expect(page.getByRole("navigation", { name: "Primary" })).toBeVisible();
    await expect(row).toBeVisible();
    // Offline, or paused: the browser's clock moves 61 s at once, so the stream's own 50 s silence rule can
    // fire before the refused connection is reported. Either way the banner says updates are not live.
    await expect(page.getByText(/Offline — the server cannot be reached|Live updates paused — refreshing every 60 seconds/).first()).toBeVisible();
  }

  // The server returns. No click: the next ticks of the timer and the reconnect make the app Live again.
  await start();
  await expect(async () => {
    await page.clock.runFor(FallbackRefreshMsForTests + 1000);
    await expect(indicator).toHaveText("Live", { timeout: 2000 });
  }).toPass({ timeout: 60_000 });
  await expect(page.getByText(/Offline — the server cannot be reached|Live updates paused/)).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(0);
  await expect(row).toBeVisible();
});
