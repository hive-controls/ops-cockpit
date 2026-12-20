// The WebKit project's https front (harness.ts origin). Safari keeps no Secure cookie from http://127.0.0.1 and the
// session cookie is always Secure, so a WebKit test reaches its server at an https base: the server listens BEHIND
// ports up on plain HTTP with --behind-tls-proxy and the base as its public origin, and scripts/tlsproxy serves the
// base with net/http/httptest's certificate, held in memory. No certificate or key is ever written to disk.
import { execFileSync, spawn } from "node:child_process";
import { existsSync, mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = fileURLToPath(new URL("../../", import.meta.url));
export const BEHIND = 10;
/** The WebKit project's servers sit this many ports above Chromium's (harness.ts origin, playwright.config.ts). */
export const TLS_SHIFT = 20;

/** Where a server for `base` listens, and the flags that put it behind the front when the base is https. */
export function listenFor(base) {
  const u = new URL(base);
  if (u.protocol !== "https:") return { listen: u.host, flags: [] };
  return { listen: `127.0.0.1:${Number(u.port) + BEHIND}`, flags: ["--behind-tls-proxy", "--public-origin", u.origin] };
}

let built = "";
/** Starts the front for an https base (the caller stops it); nothing for an http one. */
export function startTlsFront(base) {
  const u = new URL(base);
  if (u.protocol !== "https:") return undefined;
  if (!built || !existsSync(built)) {
    built = join(mkdtempSync(join(tmpdir(), "cockpit-e2e-tlsproxy-")), process.platform === "win32" ? "tlsproxy.exe" : "tlsproxy");
    execFileSync("go", ["build", "-o", built, "./scripts/tlsproxy"], { cwd: ROOT, stdio: "pipe" });
  }
  return spawn(built, ["-listen", u.host, "-to", listenFor(base).listen], { stdio: "ignore" });
}
