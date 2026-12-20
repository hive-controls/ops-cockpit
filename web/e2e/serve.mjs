// Starts the real ops-cockpit binary for the browser tests: loopback only and a
// throw-away data directory. Credentials are generated at run time by
// playwright.config.ts and travel only in this process's environment (never a
// file in the repository, never printed). COCKPIT_E2E_SIGNIN=0 starts the
// server without a login secret, which is how a fresh install is.
import { spawn } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { listenFor, startTlsFront } from "./tlsFront.mjs";

const here = dirname(fileURLToPath(import.meta.url));
const exe = resolve(here, "..", "..", process.platform === "win32" ? "ops-cockpit.exe" : "ops-cockpit");
if (!existsSync(exe)) {
  console.error(`${exe} not found. Run \`make build\` (UI, then Go) first.`);
  process.exit(1);
}
const port = process.env.COCKPIT_E2E_PORT ?? "18740";
let dataDir = process.env.COCKPIT_E2E_DATA;
if (dataDir) mkdirSync(dataDir, { recursive: true });
else dataDir = mkdtempSync(join(tmpdir(), "cockpit-e2e-"));

const env = { ...process.env };
delete env.OPS_COCKPIT_LOGIN_SECRET;
delete env.OPS_COCKPIT_LOGIN_SECRET_FILE;
if (process.env.COCKPIT_E2E_SIGNIN !== "0") {
  if (!process.env.COCKPIT_E2E_LOGIN_SECRET) {
    console.error("COCKPIT_E2E_LOGIN_SECRET is not set (playwright.config.ts generates it).");
    process.exit(1);
  }
  env.OPS_COCKPIT_LOGIN_SECRET = process.env.COCKPIT_E2E_LOGIN_SECRET;
}
delete env.COCKPIT_E2E_LOGIN_SECRET;

// COCKPIT_E2E_TLS=1: the server is reached at https on its port, through the front (tlsFront.mjs).
const base = `${process.env.COCKPIT_E2E_TLS === "1" ? "https" : "http"}://127.0.0.1:${port}`;
const { listen, flags } = listenFor(base);
const front = startTlsFront(base);
const child = spawn(exe, ["serve", "--listen", listen, "--data-dir", dataDir, ...flags], {
  stdio: ["ignore", "ignore", process.env.COCKPIT_E2E_VERBOSE ? "inherit" : "ignore"],
  env,
});
const stop = () => {
  child.kill();
  front?.kill();
  try {
    rmSync(dataDir, { recursive: true, force: true });
  } catch {
    /* the OS cleans the temp directory */
  }
};
process.on("SIGTERM", () => { stop(); process.exit(0); });
process.on("SIGINT", () => { stop(); process.exit(0); });
process.on("exit", stop);
child.on("exit", (code) => process.exit(code ?? 1));
