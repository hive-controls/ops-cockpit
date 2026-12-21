import { randomBytes } from "node:crypto";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { defineConfig, devices } from "@playwright/test";
import { TLS_SHIFT } from "./e2e/tlsFront.mjs";

// The browser tests drive the real ops-cockpit binary with the UI embedded
// (`make build` first). e2e/serve.mjs starts it on loopback in a throw-away
// data directory. This file is evaluated by the runner and again by every
// worker, so a value generated here is set in the environment once: workers
// inherit the runner's.
//
//   main      PORT      signed-in flows (sign-in, reload, sign-out, wrong secret)
//   unset     PORT + 1  a server with no login secret (sign-in answers 501)
//   limited   PORT + 2  rate limit (429) and busy database (503); its data
//                       directory is known to the tests so they can hold the
//                       database's write lock
//   seeded    PORT + 3  Memory and Bus: its data directory is known so a test can
//                       issue a machine token (ops-cockpit token issue) and seed
//                       memory, bus messages and a node through the real API
//   PORT + 4  is not started here: e2e/outage.spec.ts starts and stops its own server
//             there, to test an outage
//
// The WebKit project (Safari, iPhone size) runs only the specs where engines differ. Safari
// keeps no Secure cookie from http://127.0.0.1, so it reaches the same servers at https,
// TLS_SHIFT ports up, through e2e/tlsFront.mjs (a certificate held in memory, never on disk).
const PORT = Number(process.env.COCKPIT_E2E_PORT ?? 18740);
process.env.COCKPIT_E2E_LOGIN_SECRET ??= randomBytes(32).toString("hex");
process.env.COCKPIT_E2E_LIMITED_DATA ??= join(tmpdir(), `cockpit-e2e-limited-${randomBytes(6).toString("hex")}`);
process.env.COCKPIT_E2E_SEEDED_DATA ??= join(tmpdir(), `cockpit-e2e-seeded-${randomBytes(6).toString("hex")}`);
process.env.COCKPIT_E2E_PORT = String(PORT);

const server = (port: number, extra: Record<string, string> = {}) => ({
  command: "node e2e/serve.mjs",
  url: `http://127.0.0.1:${port}/healthz`,
  timeout: 30_000,
  reuseExistingServer: false,
  env: { COCKPIT_E2E_PORT: String(port), ...extra },
});
const tlsServer = (port: number, extra: Record<string, string> = {}) => ({
  ...server(port + TLS_SHIFT, { COCKPIT_E2E_TLS: "1", ...extra }),
  url: `https://127.0.0.1:${port + TLS_SHIFT}/healthz`,
  ignoreHTTPSErrors: true,
});

export default defineConfig({
  testDir: "./e2e",
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [["list"]],
  outputDir: "test-results",
  use: { baseURL: `http://127.0.0.1:${PORT}`, trace: "off" },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"] } },
    {
      name: "webkit",
      testMatch: ["session.spec.ts", "rooms-real.spec.ts", "rooms.spec.ts", "rooms-invites.spec.ts", "rooms-18.spec.ts", "states.spec.ts", "approvals.spec.ts", "shell-fit.spec.ts", "webpush.spec.ts"],
      // Left out: the dark half of the axe and layout matrices (a colour swap, not an engine difference), the tests that
      // use no browser, and another loopback name (behind the https front the server answers only its public origin).
      grepInvert: /, dark: |the fake rooms server answers|a fixture marker never appears|the loopback Host guard|a page opened at another loopback name/,
      metadata: { tls: true },
      use: { ...devices["iPhone 15"], baseURL: `https://127.0.0.1:${PORT + TLS_SHIFT}`, ignoreHTTPSErrors: true },
    },
  ],
  webServer: [
    server(PORT),
    server(PORT + 1, { COCKPIT_E2E_SIGNIN: "0" }),
    server(PORT + 2, { COCKPIT_E2E_DATA: process.env.COCKPIT_E2E_LIMITED_DATA }),
    server(PORT + 3, { COCKPIT_E2E_DATA: process.env.COCKPIT_E2E_SEEDED_DATA }),
    tlsServer(PORT),
    tlsServer(PORT + 1, { COCKPIT_E2E_SIGNIN: "0" }),
    tlsServer(PORT + 2, { COCKPIT_E2E_DATA: `${process.env.COCKPIT_E2E_LIMITED_DATA}-tls` }),
  ],
});
